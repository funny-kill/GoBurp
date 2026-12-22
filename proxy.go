package main

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Decision struct {
	Action string // forward | drop
	Raw    []byte
}

type PendingReq struct {
	ID     string `json:"id"`
	Time   string `json:"time"`
	Method string `json:"method"`
	URL    string `json:"url"`
	Host   string `json:"host"`
	Scheme string `json:"scheme"`
	Raw    string `json:"raw"`
	ch     chan Decision
}

type Proxy struct {
	ca    *CA
	store *Store

	mu      sync.Mutex
	ln      net.Listener
	running bool
	addr    string
	port    int
	lan     bool

	interceptOn atomic.Bool
	keyword     atomic.Value // string
	upstream    atomic.Value // string

	pmu     sync.Mutex
	pending map[string]*PendingReq
	order   []string
}

func NewProxy(ca *CA, store *Store) *Proxy {
	p := &Proxy{ca: ca, store: store, pending: map[string]*PendingReq{}}
	p.keyword.Store("")
	p.upstream.Store("")
	return p
}

func randID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------------- 生命周期 ----------------

func (p *Proxy) Start(port int, lan bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		return errors.New("代理已在运行")
	}
	host := "127.0.0.1"
	if lan {
		host = "0.0.0.0"
	}
	var lastErr error
	for try := 0; try < 20; try++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, port+try))
		if err != nil {
			lastErr = err
			continue
		}
		p.ln = ln
		p.running = true
		p.port = port + try
		p.lan = lan
		p.addr = ln.Addr().String()
		go p.acceptLoop(ln)
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("无法监听端口")
	}
	return lastErr
}

func (p *Proxy) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		p.ln.Close()
	}
	p.ln = nil
	p.running = false
	p.addr = ""
}

func (p *Proxy) State() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	kw, _ := p.keyword.Load().(string)
	up, _ := p.upstream.Load().(string)
	return map[string]any{
		"running":           p.running,
		"addr":              p.addr,
		"port":              p.port,
		"lan":               p.lan,
		"intercept":         p.interceptOn.Load(),
		"keyword":           kw,
		"upstream":          up,
		"effectiveUpstream": p.EffectiveUpstream(),
		"pool":              appPool.Summary(),
	}
}

func (p *Proxy) SetIntercept(on bool) { p.interceptOn.Store(on) }
func (p *Proxy) SetKeyword(kw string) { p.keyword.Store(kw) }
func (p *Proxy) SetUpstream(u string) { p.upstream.Store(u) }

// EffectiveUpstream 返回实际使用的上游来源：
// 手动填写了上游地址时优先单条；否则代理池里有启用的代理就返回池标记。
func (p *Proxy) EffectiveUpstream() string {
	if v, ok := p.upstream.Load().(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if appPool != nil && appPool.EnabledCount() > 0 {
		return upstreamPoolMarker
	}
	return ""
}

// ---------------- 连接处理 ----------------

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (p *Proxy) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go p.handle(conn)
	}
}

func (p *Proxy) handle(conn net.Conn) {
	defer func() {
		_ = recover()
		_ = conn.Close()
	}()
	br := bufio.NewReaderSize(conn, 32*1024)
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	raw, err := readMessage(br, false)
	if err != nil || len(raw) == 0 {
		conn.Close()
		return
	}
	m, err := ParseRequest(raw)
	if err != nil {
		conn.Close()
		return
	}

	if strings.EqualFold(m.Method, "CONNECT") {
		hostport := m.Target
		hostOnly := hostport
		if h, _, e := net.SplitHostPort(hostport); e == nil {
			hostOnly = h
		}
		conn.SetReadDeadline(time.Time{})
		if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			conn.Close()
			return
		}
		leaf, err := p.ca.LeafFor(hostOnly)
		if err != nil {
			conn.Close()
			return
		}
		tlsConn := tls.Server(&bufferedConn{Conn: conn, r: br}, &tls.Config{
			Certificates: []tls.Certificate{*leaf},
			NextProtos:   []string{"http/1.1"},
		})
		tlsConn.SetDeadline(time.Now().Add(20 * time.Second))
		if err := tlsConn.Handshake(); err != nil {
			conn.Close()
			return
		}
		tlsConn.SetDeadline(time.Time{})
		p.serveHTTP(bufio.NewReaderSize(tlsConn, 32*1024), tlsConn, "https", hostport, nil)
		return
	}

	p.serveHTTP(br, conn, "http", "", raw)
}

func (p *Proxy) match(urlStr string) bool {
	kw, _ := p.keyword.Load().(string)
	kw = strings.TrimSpace(kw)
	if kw == "" {
		return true
	}
	low := strings.ToLower(urlStr)
	for _, part := range strings.Split(kw, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part != "" && strings.Contains(low, part) {
			return true
		}
	}
	return false
}

func (p *Proxy) serveHTTP(br *bufio.Reader, client net.Conn, scheme, defaultHost string, first []byte) {
	raw := first
	for i := 0; i < 500; i++ {
		if raw == nil {
			client.SetReadDeadline(time.Now().Add(120 * time.Second))
			var err error
			raw, err = readMessage(br, false)
			if err != nil || len(raw) == 0 {
				return
			}
		}
		m, err := ParseRequest(raw)
		if err != nil {
			raw = nil
			continue
		}

		hostport := m.Get("Host")
		if hostport == "" {
			hostport = defaultHost
		}
		fullURL := scheme + "://" + hostport + m.Target
		if strings.HasPrefix(m.Target, "http://") || strings.HasPrefix(m.Target, "https://") {
			fullURL = m.Target
			if u, e := ParseRequest(raw); e == nil {
				if s2, h2, _, e2 := u.TargetURL(scheme); e2 == nil {
					scheme = s2
					hostport = h2
				}
			}
		}
		if hostport == "" {
			raw = nil
			continue
		}

		sendRaw := raw
		dropped := false
		note := ""
		source := "proxy"
		var hitRule *BreakRule

		// 断点注入：URL 命中规则时替换请求报文（可留空=不改请求）并/或修改响应（优先于手动拦截）
		pathQuery := m.Target
		if _, _, pq, e := m.TargetURL(scheme); e == nil {
			pathQuery = pq
		}
		if rule := appBreak.Match(m.Method, hostport, pathQuery); rule != nil {
			hitRule = rule
			appBreak.Hit(rule.ID)
			if strings.TrimSpace(rule.Raw) != "" {
				if nr, nm, ns, nh, nurl, e := applyBreakTemplate(rule.Raw, scheme, hostport); e == nil {
					sendRaw, m = nr, nm
					scheme, hostport, fullURL = ns, nh, nurl
					source = "breakpoint"
					note = "断点替换"
					if rule.Name != "" {
						note += ": " + rule.Name
					}
				} else {
					note = "断点模板无效: " + e.Error()
					if rule.RespMode != "" && rule.RespMode != "none" {
						source = "breakpoint" // 请求模板坏了，但响应修改仍要生效
					}
				}
			} else {
				source = "breakpoint"
				note = "断点"
				if rule.Name != "" {
					note += ": " + rule.Name
				}
			}
		}

		if source == "proxy" && p.interceptOn.Load() && p.match(fullURL) {
			pr := &PendingReq{
				ID:     randID(),
				Time:   time.Now().Format("15:04:05"),
				Method: m.Method,
				URL:    fullURL,
				Host:   hostport,
				Scheme: scheme,
				Raw:    string(raw),
				ch:     make(chan Decision, 1),
			}
			p.push(pr)
			d := p.wait(pr)
			p.pop(pr.ID)
			if d.Action == "drop" {
				dropped = true
				note = "已丢弃"
			} else if len(d.Raw) > 0 {
				if string(d.Raw) != string(raw) {
					note = "已修改"
				}
				sendRaw = d.Raw
				if m2, e := ParseRequest(sendRaw); e == nil {
					m = m2
					// 改包可能改了 Host / 路径：既影响历史显示，也影响实际转发目标
					hp := m.Get("Host")
					if hp == "" {
						hp = hostport
					}
					if s2, _, path2, e2 := m.TargetURL(scheme); e2 == nil {
						scheme = s2
						hostport = hp
						fullURL = s2 + "://" + hp + path2
					}
				}
			}
		}

		start := time.Now()
		var respRaw []byte
		var ferr error
		if !dropped {
			respRaw, ferr = p.forward(sendRaw, scheme, hostport)
		} else {
			body := "请求已被 GoBurp 丢弃"
			respRaw = []byte("HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
		}
		dur := time.Since(start).Milliseconds()
		if ferr != nil {
			body := "GoBurp 转发失败: " + ferr.Error()
			respRaw = []byte("HTTP/1.1 502 Bad Gateway\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
			if note == "" {
				note = "转发失败"
			} else {
				note += "，转发失败"
			}
		}

		// 断点响应修改：拿到上游响应后，按规则替换整包响应或替换正文
		if hitRule != nil && ferr == nil && !dropped && hitRule.RespMode != "" && hitRule.RespMode != "none" {
			if nr, changed, e := applyBreakResp(respRaw, hitRule, m.Method); e != nil {
				note += "，响应修改失败: " + e.Error()
			} else if changed {
				respRaw = nr
				if hitRule.RespMode == "raw" {
					note += "，整包响应已替换"
				} else {
					note += "，响应正文已替换"
				}
			} else {
				note += "，响应未找到查找内容"
			}
		}

		status, _, headers, body := decodeBody(respRaw)
		reqBody := ""
		if mb, e := ParseRequest(sendRaw); e == nil && len(mb.Body) > 0 {
			reqBody = fmt.Sprintf("%dB", len(mb.Body))
		}
		_ = reqBody

		e := &HistEntry{
			Source:   source,
			Method:   m.Method,
			URL:      fullURL,
			Host:     hostport,
			Scheme:   scheme,
			Status:   status,
			Mime:     headerValue(headers, "content-type"),
			Length:   len(body),
			Duration: dur,
			Note:     note,
			ReqRaw:   sendRaw,
			RespRaw:  respRaw,
			RespBody: body,
		}
		p.store.Add(e)

		client.SetWriteDeadline(time.Now().Add(60 * time.Second))
		if _, err := client.Write(respRaw); err != nil {
			return
		}

		if strings.EqualFold(m.Get("Connection"), "close") ||
			strings.EqualFold(headerValue(headers, "Connection"), "close") {
			return
		}
		hasBoundary := headerValue(headers, "content-length") != "" ||
			strings.Contains(strings.ToLower(headerValue(headers, "transfer-encoding")), "chunked")
		if !hasBoundary {
			return
		}
		raw = nil
	}
}

func (p *Proxy) forward(raw []byte, scheme, hostport string) ([]byte, error) {
	m, err := ParseRequest(raw)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(m.Target, "http://") || strings.HasPrefix(m.Target, "https://") {
		if _, _, path, e := m.TargetURL(scheme); e == nil {
			raw = rewriteTarget(raw, path)
		}
	}
	addr, sni := ensurePort(scheme, hostport)
	up := p.EffectiveUpstream()
	conn, upProxy, err := dialTarget(scheme, addr, sni, 30*time.Second, up)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := conn.Write(adaptRequestForUpstream(raw, scheme, hostport, upProxy)); err != nil {
		return nil, err
	}
	resp, err := readMessage(bufio.NewReaderSize(conn, 32*1024), strings.EqualFold(m.Method, "HEAD"))
	if len(resp) == 0 && err != nil {
		return nil, err
	}
	return resp, nil
}

// ---------------- 拦截队列 ----------------

func (p *Proxy) push(pr *PendingReq) {
	p.pmu.Lock()
	p.pending[pr.ID] = pr
	p.order = append(p.order, pr.ID)
	p.pmu.Unlock()
}

func (p *Proxy) pop(id string) {
	p.pmu.Lock()
	delete(p.pending, id)
	for i, v := range p.order {
		if v == id {
			p.order = append(p.order[:i], p.order[i+1:]...)
			break
		}
	}
	p.pmu.Unlock()
}

func (p *Proxy) wait(pr *PendingReq) Decision {
	select {
	case d := <-pr.ch:
		return d
	case <-time.After(300 * time.Second):
		return Decision{Action: "forward", Raw: []byte(pr.Raw)}
	}
}

// PendingList 返回当前待处理请求（最新在前）
func (p *Proxy) PendingList() []*PendingReq {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	out := make([]*PendingReq, 0, len(p.order))
	for i := len(p.order) - 1; i >= 0; i-- {
		if pr, ok := p.pending[p.order[i]]; ok {
			out = append(out, pr)
		}
	}
	return out
}

// Resolve 放行或丢弃某个待处理请求
func (p *Proxy) Resolve(id, action string, newRaw string) error {
	p.pmu.Lock()
	pr, ok := p.pending[id]
	p.pmu.Unlock()
	if !ok {
		return errors.New("该请求已不存在")
	}
	d := Decision{Action: action}
	if action != "drop" {
		if strings.TrimSpace(newRaw) != "" {
			d.Raw = []byte(newRaw)
		} else {
			d.Raw = []byte(pr.Raw)
		}
	}
	select {
	case pr.ch <- d:
	default:
	}
	return nil
}

// ForwardAll 放行全部待处理请求
func (p *Proxy) ForwardAll() int {
	list := p.PendingList()
	for _, pr := range list {
		p.Resolve(pr.ID, "forward", "")
	}
	return len(list)
}

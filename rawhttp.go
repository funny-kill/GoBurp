package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ======================= 数据结构 =======================

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ReqMeta struct {
	Method  string
	Target  string
	Proto   string
	Headers []Header
	Body    []byte
}

type SendResult struct {
	OK          bool     `json:"ok"`
	Error       string   `json:"error,omitempty"`
	URL         string   `json:"url"`
	Scheme      string   `json:"scheme"`
	Host        string   `json:"host"`
	Status      int      `json:"status"`
	StatusText  string   `json:"statusText"`
	Headers     []Header `json:"headers"`
	RawB64      string   `json:"rawB64"`
	BodyB64     string   `json:"bodyB64"`
	BodyText    string   `json:"bodyText"`
	IsText      bool     `json:"isText"`
	BodyLen     int      `json:"bodyLen"`
	ContentType string   `json:"contentType"`
	DurationMs  float64  `json:"durationMs"`
	FixedCL     bool     `json:"fixedCl"`
	SentB64     string   `json:"sentB64"`

	RawBytes []byte `json:"-"`
	RespBody []byte `json:"-"`
}

// ======================= 报文解析 =======================

// splitHead 拆分 head / body，兼容 \r\n\r\n 与 \n\n
func splitHead(raw []byte) (head, body []byte) {
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		return raw[:i], raw[i+4:]
	}
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		return raw[:i], raw[i+2:]
	}
	return raw, nil
}

func headLines(b []byte) []string {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// ParseRequest 解析原始请求报文
func ParseRequest(raw []byte) (*ReqMeta, error) {
	head, body := splitHead(raw)
	lines := headLines(head)
	if len(lines) == 0 {
		return nil, errors.New("空请求")
	}
	parts := strings.SplitN(strings.TrimSpace(lines[0]), " ", 3)
	if len(parts) < 2 {
		return nil, errors.New("请求行格式错误，应形如 GET /path HTTP/1.1")
	}
	m := &ReqMeta{
		Method: parts[0],
		Target: parts[1],
		Proto:  "HTTP/1.1",
		Body:   body,
	}
	if len(parts) == 3 && strings.HasPrefix(parts[2], "HTTP/") {
		m.Proto = parts[2]
	}
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		m.Headers = append(m.Headers, Header{Name: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}
	normalizeMultipartBody(m)
	return m, nil
}

func (m *ReqMeta) Get(name string) string {
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func (m *ReqMeta) Set(name, value string) {
	for i := range m.Headers {
		if strings.EqualFold(m.Headers[i].Name, name) {
			m.Headers[i].Value = value
			return
		}
	}
	m.Headers = append(m.Headers, Header{Name: name, Value: value})
}

func (m *ReqMeta) Has(name string) bool {
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, name) {
			return true
		}
	}
	return false
}

// origContentLength 返回报文中原始的 Content-Length（-1 表示不存在）
func (m *ReqMeta) origContentLength() int {
	if v := m.Get("Content-Length"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return -1
}

func (m *ReqMeta) isChunked() bool {
	return strings.Contains(strings.ToLower(m.Get("Transfer-Encoding")), "chunked")
}

// Build 重新序列化报文，并自动修正 Content-Length
func (m *ReqMeta) Build() (out []byte, fixedCL bool) {
	proto := m.Proto
	if proto == "" {
		proto = "HTTP/1.1"
	}
	var sb strings.Builder
	sb.WriteString(m.Method + " " + m.Target + " " + proto + "\r\n")
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, "content-length") {
			continue
		}
		sb.WriteString(h.Name + ": " + h.Value + "\r\n")
	}
	if !m.isChunked() {
		orig := m.origContentLength()
		if len(m.Body) > 0 || orig >= 0 {
			real := len(m.Body)
			sb.WriteString("Content-Length: " + strconv.Itoa(real) + "\r\n")
			if orig >= 0 && orig != real {
				fixedCL = true
			}
		}
	}
	sb.WriteString("\r\n")
	buf := []byte(sb.String())
	return append(buf, m.Body...), fixedCL
}

// TargetURL 推导出 scheme / host(host:port) / path
func (m *ReqMeta) TargetURL(defaultScheme string) (scheme, hostport, path string, err error) {
	t := m.Target
	if strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
		u, e := url.Parse(t)
		if e != nil {
			return "", "", "", e
		}
		scheme = u.Scheme
		hostport = u.Host
		path = u.RequestURI()
		return scheme, hostport, path, nil
	}
	hostport = m.Get("Host")
	if hostport == "" {
		return "", "", "", errors.New("缺少 Host 头，无法确定目标主机")
	}
	scheme = defaultScheme
	if scheme == "" {
		scheme = "http"
	}
	path = t
	return scheme, hostport, path, nil
}

func ensurePort(scheme, hostport string) (addr, sni string) {
	hostport = strings.TrimSpace(hostport)
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port), host
}

// ======================= 读取完整报文 =======================

// readMessage 从流中读取一条完整 HTTP 报文，保留原始字节（含 chunked 编码）
// headOnly 为 true 时（HEAD 请求的响应）不读取响应体
func readMessage(r *bufio.Reader, headOnly bool) ([]byte, error) {
	var buf bytes.Buffer
	line, err := r.ReadBytes('\n')
	if len(line) == 0 && err != nil {
		return nil, err
	}
	buf.Write(line)
	if len(bytes.TrimSpace(line)) == 0 {
		return nil, errors.New("空行")
	}

	// 响应行里 1xx/204/304 没有响应体
	noBody := headOnly
	if first := strings.TrimSpace(string(line)); strings.HasPrefix(first, "HTTP/") {
		parts := strings.SplitN(first, " ", 3)
		if len(parts) >= 2 {
			if code, e := strconv.Atoi(parts[1]); e == nil {
				if code == 204 || code == 304 || (code >= 100 && code < 200) {
					noBody = true
				}
			}
		}
	}

	cl := int64(-1)
	chunked := false
	for {
		line, err = r.ReadBytes('\n')
		if len(line) > 0 {
			buf.Write(line)
			t := strings.TrimRight(string(line), "\r\n")
			if t == "" {
				break
			}
			if k, v, ok := strings.Cut(t, ":"); ok {
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "content-length":
					if n, e := strconv.ParseInt(strings.TrimSpace(v), 10, 64); e == nil {
						cl = n
					}
				case "transfer-encoding":
					if strings.Contains(strings.ToLower(v), "chunked") {
						chunked = true
					}
				}
			}
		}
		if err != nil {
			return buf.Bytes(), err
		}
	}

	if noBody {
		return buf.Bytes(), nil
	}

	if chunked {
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				buf.Write(line)
			}
			if err != nil {
				return buf.Bytes(), err
			}
			s := strings.TrimRight(string(line), "\r\n")
			if i := strings.IndexByte(s, ';'); i >= 0 {
				s = s[:i]
			}
			n, e := strconv.ParseInt(strings.TrimSpace(s), 16, 64)
			if e != nil {
				return buf.Bytes(), nil
			}
			if n == 0 {
				for {
					l, e := r.ReadBytes('\n')
					if len(l) > 0 {
						buf.Write(l)
					}
					if e != nil {
						return buf.Bytes(), nil
					}
					if strings.TrimRight(string(l), "\r\n") == "" {
						return buf.Bytes(), nil
					}
				}
			}
			chunk := make([]byte, n+2)
			got, e := io.ReadFull(r, chunk)
			buf.Write(chunk[:got])
			if e != nil {
				return buf.Bytes(), e
			}
		}
	}

	if cl > 0 {
		body := make([]byte, cl)
		got, e := io.ReadFull(r, body)
		buf.Write(body[:got])
		if e != nil {
			return buf.Bytes(), e
		}
	}
	return buf.Bytes(), nil
}

// ======================= 响应解析 =======================

func parseHeaderBlock(raw []byte) []Header {
	head, _ := splitHead(raw)
	lines := headLines(head)
	var out []Header
	for i, l := range lines {
		if i == 0 || strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		out = append(out, Header{Name: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}
	return out
}

func headerValue(hs []Header, name string) string {
	for _, h := range hs {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func decodeBody(raw []byte) (status int, statusText string, headers []Header, body []byte) {
	headers = parseHeaderBlock(raw)
	head, rawBody := splitHead(raw)
	lines := headLines(head)
	if len(lines) == 0 {
		return 0, "", headers, nil
	}
	parts := strings.SplitN(lines[0], " ", 3)
	if len(parts) >= 2 {
		status, _ = strconv.Atoi(parts[1])
	}
	if len(parts) == 3 {
		statusText = parts[2]
	}
	body = rawBody
	// 解 chunked
	if strings.Contains(strings.ToLower(headerValue(headers, "transfer-encoding")), "chunked") {
		if b, err := decodeChunked(rawBody); err == nil {
			body = b
		}
	}
	// 解压缩
	ce := strings.ToLower(headerValue(headers, "content-encoding"))
	if strings.Contains(ce, "gzip") {
		if zr, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
			if b, err2 := io.ReadAll(io.LimitReader(zr, 32<<20)); err2 == nil {
				body = b
			}
		}
	} else if strings.Contains(ce, "deflate") {
		if zr := flate.NewReader(bytes.NewReader(body)); zr != nil {
			if b, err2 := io.ReadAll(io.LimitReader(zr, 32<<20)); err2 == nil {
				body = b
			}
		}
	}
	return status, statusText, headers, body
}

func decodeChunked(b []byte) ([]byte, error) {
	var out bytes.Buffer
	r := bufio.NewReader(bytes.NewReader(b))
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return out.Bytes(), nil
		}
		s := strings.TrimRight(line, "\r\n")
		if i := strings.IndexByte(s, ';'); i >= 0 {
			s = s[:i]
		}
		n, e := strconv.ParseInt(strings.TrimSpace(s), 16, 64)
		if e != nil {
			return out.Bytes(), nil
		}
		if n == 0 {
			return out.Bytes(), nil
		}
		buf := make([]byte, n+2)
		if _, e := io.ReadFull(r, buf); e != nil {
			return out.Bytes(), nil
		}
		out.Write(buf[:n])
	}
}

func isTextual(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	sample := data
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return false
	}
	bad := 0
	for _, c := range sample {
		if c < 0x09 || (c > 0x0d && c < 0x20) {
			bad++
		}
	}
	return bad*20 < len(sample)
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// ======================= 连接与发送 =======================

func dialTarget(scheme, addr, sni string, timeout time.Duration, upstream string) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if upstream != "" {
		conn, err = d.Dial("tcp", upstream)
		if err != nil {
			return nil, fmt.Errorf("连接上游代理失败: %w", err)
		}
		if scheme == "https" {
			fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
			br := bufio.NewReader(conn)
			line, e := br.ReadString('\n')
			if e != nil {
				conn.Close()
				return nil, fmt.Errorf("上游代理 CONNECT 失败: %w", e)
			}
			if !strings.Contains(line, " 200") {
				conn.Close()
				return nil, fmt.Errorf("上游代理拒绝连接: %s", strings.TrimSpace(line))
			}
			for {
				l, e := br.ReadString('\n')
				if e != nil || strings.TrimSpace(l) == "" {
					break
				}
			}
		}
	} else {
		conn, err = d.Dial("tcp", addr)
		if err != nil {
			return nil, err
		}
	}
	if scheme == "https" {
		tc := tls.Client(conn, &tls.Config{
			ServerName:         sni,
			InsecureSkipVerify: true,
			NextProtos:         []string{"http/1.1"},
		})
		tc.SetDeadline(time.Now().Add(timeout))
		if err := tc.Handshake(); err != nil {
			conn.Close()
			return nil, fmt.Errorf("TLS 握手失败: %w", err)
		}
		tc.SetDeadline(time.Time{})
		return tc, nil
	}
	return conn, nil
}

// rewriteTarget 替换请求行中的目标（用于绝对 URI -> origin-form）
func rewriteTarget(raw []byte, newTarget string) []byte {
	head, body := splitHead(raw)
	lines := headLines(head)
	if len(lines) == 0 {
		return raw
	}
	parts := strings.SplitN(strings.TrimSpace(lines[0]), " ", 3)
	if len(parts) < 2 {
		return raw
	}
	parts[1] = newTarget
	lines[0] = strings.Join(parts, " ")
	out := strings.Join(lines, "\r\n") + "\r\n\r\n"
	return append([]byte(out), body...)
}

// normalizeCRLF 仅把头部区域的裸 LF 规范化为 CRLF（body 保持原始字节）
func normalizeCRLF(raw []byte) []byte {
	head, body := splitHead(raw)
	if bytes.Contains(head, []byte("\r\n")) {
		return raw
	}
	if !bytes.Contains(head, []byte("\n")) {
		return raw
	}
	h := strings.ReplaceAll(string(head), "\n", "\r\n")
	return append([]byte(h+"\r\n\r\n"), body...)
}

// DoRequest 发送原始请求并读取响应
// connectTo 非空时用它作为 TCP 连接地址（Host 头保持不变），用于连 IP 打指定域名
func DoRequest(raw []byte, defaultScheme string, timeout time.Duration, upstream, connectTo string) *SendResult {
	res := &SendResult{OK: false}
	raw = normalizeCRLF(raw)
	m, err := ParseRequest(raw)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	// 把 body 里的 {{@file:id}} 换成文件真实字节，长度由下面的 Build 重算
	if body, missing := injectFiles(m.Body); len(missing) > 0 {
		res.Error = "文件占位已失效（文件缓存被清空或程序重启过）：" + strings.Join(missing, ", ") + "，请重新拖入文件"
		return res
	} else {
		m.Body = body
	}
	scheme, hostport, path, err := m.TargetURL(defaultScheme)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	// 统一改写为 origin-form，并重算 Content-Length（避免用户改包后长度不一致）
	m.Target = path
	if !m.Has("Host") {
		m.Set("Host", hostport)
	}
	sendRaw, fixedCL := m.Build()
	addr, sni := ensurePort(scheme, hostport)
	if ct := strings.TrimSpace(connectTo); ct != "" {
		// 只替换连接地址，SNI 仍按 Host 头的域名走
		if a, _ := ensurePort(scheme, ct); a != "" {
			addr = a
		}
	}

	start := time.Now()
	conn, err := dialTarget(scheme, addr, sni, timeout, upstream)
	if err != nil {
		res.Error = err.Error()
		res.DurationMs = float64(time.Since(start).Microseconds()) / 1000
		return res
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write(sendRaw); err != nil {
		res.Error = "写入失败: " + err.Error()
		return res
	}
	br := bufio.NewReaderSize(conn, 32*1024)
	var rawResp []byte
	var rerr error
	for hop := 0; hop < 5; hop++ {
		rawResp, rerr = readMessage(br, m.Method == "HEAD")
		if rerr != nil || len(rawResp) == 0 {
			break
		}
		// 跳过 100 Continue 之类的中间响应
		head, _ := splitHead(rawResp)
		lines := headLines(head)
		isInterim := false
		if len(lines) > 0 && strings.HasPrefix(lines[0], "HTTP/") {
			parts := strings.SplitN(lines[0], " ", 3)
			if len(parts) >= 2 {
				if code, e := strconv.Atoi(parts[1]); e == nil && code >= 100 && code < 200 {
					isInterim = true
				}
			}
		}
		if !isInterim {
			break
		}
	}
	dur := time.Since(start)

	res.DurationMs = float64(dur.Microseconds()) / 1000
	res.Scheme = scheme
	res.Host = hostport
	res.URL = scheme + "://" + hostport + path
	res.SentB64 = b64(sendRaw)
	res.FixedCL = fixedCL
	if len(rawResp) == 0 {
		if rerr != nil {
			res.Error = "读取响应失败: " + rerr.Error()
		} else {
			res.Error = "服务器未返回任何数据"
		}
		return res
	}
	status, statusText, headers, body := decodeBody(rawResp)
	res.OK = true
	res.Status = status
	res.StatusText = statusText
	res.Headers = headers
	res.RawB64 = b64(rawResp)
	res.RawBytes = rawResp
	res.RespBody = body
	res.BodyB64 = b64(body)
	res.BodyLen = len(body)
	res.ContentType = headerValue(headers, "content-type")
	res.IsText = isTextual(body)
	if res.IsText {
		res.BodyText = string(body)
	}
	if rerr != nil && res.Status == 0 {
		res.Error = "响应不完整: " + rerr.Error()
	}
	return res
}

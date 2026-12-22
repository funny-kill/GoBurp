package main

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 上游代理池：支持 HTTP / HTTPS / SOCKS4 / SOCKS5，带轮换、失效自动切换与导入解析。
// 代理池保存在数据目录 upstream_pool.json；轮换计数与选中状态在运行期维护。

const upstreamPoolMarker = "\x00goburp-pool"

type UpstreamProxy struct {
	ID      string `json:"id"`
	Type    string `json:"type"` // http | https | socks4 | socks5
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user,omitempty"`
	Pass    string `json:"pass,omitempty"`
	Enabled bool   `json:"enabled"`
	Label   string `json:"label,omitempty"`   // 归属地等备注
	DelayMs int    `json:"delayMs,omitempty"` // 延时（毫秒）

	Fails       int       `json:"-"`                     // 连续失败次数（运行期）
	LastError   string    `json:"-"`                     // 最近一次错误
	Invalid     bool      `json:"invalid,omitempty"`     // 最近一次一键验证未通过（已自动停用）
	VerifyError string    `json:"verifyError,omitempty"` // 最近一次验证失败原因
	lastFailAt  time.Time // 最近失败时间，用于冷却跳过
}

type upstreamPoolFile struct {
	Mode     string           `json:"mode"`
	Every    int              `json:"every"`
	ActiveID string           `json:"activeId,omitempty"`
	Proxies  []*UpstreamProxy `json:"proxies"`
}

type UpstreamPool struct {
	mu       sync.Mutex
	path     string
	Mode     string // rotate：使用 Every 次后轮换；fixed：不轮换（固定一个，失效才切换）
	Every    int    // 默认 5
	Proxies  []*UpstreamProxy
	ActiveID string
	Used     int // 当前代理已发送的请求次数（rotate 模式）
}

var appPool *UpstreamPool

const upstreamFailCooldown = 30 * time.Second

// 一键验证：经代理向测试地址发 HEAD 请求，默认用百度（国内可直连且海外也能访问）
var poolVerifyTarget = "www.baidu.com:80"

const (
	poolVerifyTimeout = 5 * time.Second
	poolVerifyWorkers = 16
)

func NewUpstreamPool() *UpstreamPool {
	return &UpstreamPool{Mode: "rotate", Every: 5}
}

func normUpstreamType(t string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "http":
		return "http", nil
	case "https":
		return "https", nil
	case "socks4", "socks4a":
		return "socks4", nil
	case "socks5", "socks5h":
		return "socks5", nil
	}
	return "", fmt.Errorf("不支持的代理类型: %s", t)
}

func defaultPortForType(t string) int {
	switch t {
	case "https":
		return 443
	case "http":
		return 80
	default:
		return 1080
	}
}

func newUpstreamID(used map[string]bool) string {
	for i := 0; i < 20; i++ {
		b := make([]byte, 4)
		if _, err := rand.Read(b); err == nil {
			id := "p" + hex.EncodeToString(b)
			if !used[id] {
				return id
			}
		}
	}
	return "p" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func (p *UpstreamProxy) HostPort() string {
	return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
}

// Spec 完整连接串（含账号密码），用于实际拨号与持久化展示
func (p *UpstreamProxy) Spec() string {
	auth := ""
	if p.User != "" || p.Pass != "" {
		auth = url.UserPassword(p.User, p.Pass).String() + "@"
	}
	return p.Type + "://" + auth + p.HostPort()
}

// DisplaySpec 打码后的展示串
func (p *UpstreamProxy) DisplaySpec() string {
	auth := ""
	if p.User != "" || p.Pass != "" {
		if p.Pass != "" {
			auth = p.User + ":***@"
		} else {
			auth = p.User + "@"
		}
	}
	return p.Type + "://" + auth + p.HostPort()
}

// ParseUpstreamSpec 解析单条上游代理地址，支持 http/https/socks4/socks5 前缀、user:pass@ 与无前缀 host:port。
// defType 用于无前缀地址，留空按 http（兼容旧的 127.0.0.1:7890 写法）。
func ParseUpstreamSpec(spec, defType string) (*UpstreamProxy, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return nil, errors.New("代理地址为空")
	}
	p := &UpstreamProxy{Enabled: true}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("代理地址解析失败: %w", err)
		}
		typ, err := normUpstreamType(u.Scheme)
		if err != nil {
			return nil, err
		}
		p.Type = typ
		p.Host = strings.Trim(u.Hostname(), "[]")
		if p.Host == "" {
			return nil, fmt.Errorf("代理地址缺少主机: %s", s)
		}
		portStr := u.Port()
		if portStr == "" {
			p.Port = defaultPortForType(typ)
		} else {
			n, err := strconv.Atoi(portStr)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("代理端口无效: %s", portStr)
			}
			p.Port = n
		}
		if u.User != nil {
			p.User = u.User.Username()
			p.Pass, _ = u.User.Password()
		}
		return p, nil
	}

	// 无协议前缀：可选 user:pass@，后接 host:port
	rest := s
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		ui := rest[:at]
		rest = rest[at+1:]
		if ui != "" {
			if u, pw, ok := strings.Cut(ui, ":"); ok {
				p.User, p.Pass = u, pw
			} else {
				p.User = ui
			}
		}
	}
	host, portStr, err := net.SplitHostPort(rest)
	if err != nil {
		return nil, fmt.Errorf("代理地址应形如 主机:端口（%s）", s)
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return nil, fmt.Errorf("代理地址缺少主机: %s", s)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("代理端口无效: %s", portStr)
	}
	t := strings.TrimSpace(defType)
	if t == "" {
		t = "http"
	}
	typ, err := normUpstreamType(t)
	if err != nil {
		return nil, err
	}
	p.Type, p.Host, p.Port = typ, host, port
	return p, nil
}

// ---------------- 持久化 ----------------

func (up *UpstreamPool) Load(path string) {
	up.mu.Lock()
	defer up.mu.Unlock()
	up.path = path
	up.Mode = "rotate"
	up.Every = 5
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var f upstreamPoolFile
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("上游代理池文件解析失败，已忽略: %v", err)
		return
	}
	if f.Mode == "fixed" || f.Mode == "rotate" {
		up.Mode = f.Mode
	}
	if f.Every > 0 {
		up.Every = f.Every
	}
	if up.Every < 1 {
		up.Every = 5
	}
	if up.Every > 9999 {
		up.Every = 9999
	}
	used := map[string]bool{}
	up.Proxies = up.Proxies[:0]
	for _, p := range f.Proxies {
		if p == nil {
			continue
		}
		typ, err := normUpstreamType(p.Type)
		if err != nil || strings.TrimSpace(p.Host) == "" || p.Port < 1 || p.Port > 65535 {
			continue
		}
		p.Type = typ
		p.Host = strings.Trim(strings.TrimSpace(p.Host), "[]")
		if p.ID == "" || used[p.ID] {
			p.ID = newUpstreamID(used)
		}
		used[p.ID] = true
		up.Proxies = append(up.Proxies, p)
	}
	up.ActiveID = f.ActiveID
	up.Used = 0
}

func (up *UpstreamPool) persistLocked() {
	if up.path == "" {
		return
	}
	f := upstreamPoolFile{Mode: up.Mode, Every: up.Every, ActiveID: up.ActiveID, Proxies: up.Proxies}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return
	}
	tmp := up.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("上游代理池保存失败: %v", err)
		return
	}
	if err := os.Rename(tmp, up.path); err != nil {
		log.Printf("上游代理池保存失败: %v", err)
	}
}

// ---------------- 代理池操作 ----------------

func (up *UpstreamPool) EnabledCount() int {
	if up == nil {
		return 0
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	n := 0
	for _, p := range up.Proxies {
		if p.Enabled {
			n++
		}
	}
	return n
}

func (up *UpstreamPool) uniqueIDLocked() string {
	used := map[string]bool{}
	for _, p := range up.Proxies {
		used[p.ID] = true
	}
	return newUpstreamID(used)
}

// ImportText 自动解析代理池文本：支持带延时/归属地的行、完整 URL、无前缀 host:port 与 user:pass@host:port。
func (up *UpstreamPool) ImportText(text, defaultType string) map[string]any {
	items, ignored := ParseProxyList(text, defaultType)
	up.mu.Lock()
	defer up.mu.Unlock()
	added, updated, skipped := 0, 0, 0
	for _, it := range items {
		it.ID = up.uniqueIDLocked()
		it.Enabled = true
		var existing *UpstreamProxy
		for _, p := range up.Proxies {
			if p.Type == it.Type && strings.EqualFold(p.Host, it.Host) && p.Port == it.Port && p.User == it.User {
				existing = p
				break
			}
		}
		if existing != nil {
			changed := false
			if it.Pass != "" && existing.Pass != it.Pass {
				existing.Pass = it.Pass
				// 密码更新后清掉旧的验证失效标记，允许重新验证
				existing.Invalid = false
				existing.VerifyError = ""
				changed = true
			}
			if it.Label != "" && existing.Label != it.Label {
				existing.Label = it.Label
				changed = true
			}
			if it.DelayMs > 0 && existing.DelayMs != it.DelayMs {
				existing.DelayMs = it.DelayMs
				changed = true
			}
			if changed {
				updated++
			} else {
				skipped++
			}
			continue
		}
		up.Proxies = append(up.Proxies, it)
		added++
	}
	if added > 0 || updated > 0 {
		up.persistLocked()
	}
	return map[string]any{
		"added": added, "updated": updated, "skipped": skipped, "ignored": ignored,
		"total": len(up.Proxies), "enabled": up.enabledCountLocked(),
	}
}

func (up *UpstreamPool) enabledCountLocked() int {
	n := 0
	for _, p := range up.Proxies {
		if p.Enabled {
			n++
		}
	}
	return n
}

func (up *UpstreamPool) SetEnabled(id string, enabled bool) error {
	up.mu.Lock()
	defer up.mu.Unlock()
	for _, p := range up.Proxies {
		if p.ID == id {
			if p.Enabled != enabled {
				p.Enabled = enabled
				up.persistLocked()
			}
			return nil
		}
	}
	return errors.New("代理不存在: " + id)
}

func (up *UpstreamPool) BatchEnable(typ string, enabled bool) int {
	typ = strings.TrimSpace(strings.ToLower(typ))
	up.mu.Lock()
	defer up.mu.Unlock()
	matched, changed := 0, false
	for _, p := range up.Proxies {
		if typ != "" && typ != "all" && p.Type != typ {
			continue
		}
		matched++
		if p.Enabled != enabled {
			p.Enabled = enabled
			changed = true
		}
	}
	if changed {
		up.persistLocked()
	}
	return matched
}

func (up *UpstreamPool) Delete(id string) bool {
	up.mu.Lock()
	defer up.mu.Unlock()
	for i, p := range up.Proxies {
		if p.ID == id {
			up.Proxies = append(up.Proxies[:i], up.Proxies[i+1:]...)
			if up.ActiveID == id {
				up.ActiveID = ""
				up.Used = 0
			}
			up.persistLocked()
			return true
		}
	}
	return false
}

func (up *UpstreamPool) Clear(typ string) int {
	typ = strings.TrimSpace(strings.ToLower(typ))
	up.mu.Lock()
	defer up.mu.Unlock()
	if typ == "" || typ == "all" {
		n := len(up.Proxies)
		up.Proxies = nil
		up.ActiveID = ""
		up.Used = 0
		if n > 0 {
			up.persistLocked()
		}
		return n
	}
	kept := up.Proxies[:0]
	removed := 0
	activeRemoved := false
	for _, p := range up.Proxies {
		if p.Type == typ {
			removed++
			if p.ID == up.ActiveID {
				activeRemoved = true
			}
			continue
		}
		kept = append(kept, p)
	}
	up.Proxies = kept
	if activeRemoved {
		up.ActiveID = ""
		up.Used = 0
	}
	if removed > 0 {
		up.persistLocked()
	}
	return removed
}

// ---------------- 一键验证 / 删除失效 ----------------

// verifyProxyConnectivity 经代理访问 target（host:port, 明文 HTTP）验证其可用性
func verifyProxyConnectivity(p *UpstreamProxy, target string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = poolVerifyTimeout
	}
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return fmt.Errorf("验证目标地址无效: %w", err)
	}
	conn, err := dialThroughUpstream(p, "http", target, "", timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	raw := fmt.Sprintf("HEAD / HTTP/1.1\r\nHost: %s\r\nUser-Agent: GoBurp-Verify/1.0\r\nAccept: */*\r\nConnection: close\r\n\r\n", host)
	req := adaptRequestForUpstream([]byte(raw), "http", target, p)
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("验证请求发送失败: %w", err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return fmt.Errorf("验证响应读取失败: %w", err)
	}
	line = strings.TrimSpace(line)
	parts := strings.Fields(line)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		if len(line) > 60 {
			line = line[:60]
		}
		return fmt.Errorf("验证响应异常: %s", line)
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil || code < 100 || code > 599 {
		return fmt.Errorf("验证响应状态码异常: %s", parts[1])
	}
	if code == 407 {
		return errors.New("代理认证失败 (407)")
	}
	if code >= 500 {
		return fmt.Errorf("代理返回错误状态 %d", code)
	}
	return nil
}

// VerifyAll 一键验证指定类型（all / 空表示全部）的代理：通过则清除失效标记，
// 不通过则标记失效并自动把开关调成关闭。
func (up *UpstreamPool) VerifyAll(typ string, timeout time.Duration) map[string]any {
	return up.verifyAll(typ, timeout, poolVerifyTarget)
}

func (up *UpstreamPool) verifyAll(typ string, timeout time.Duration, target string) map[string]any {
	typ = strings.ToLower(strings.TrimSpace(typ))
	if typ != "" && typ != "all" {
		if nt, err := normUpstreamType(typ); err == nil {
			typ = nt
		}
	}
	if timeout <= 0 {
		timeout = poolVerifyTimeout
	}
	up.mu.Lock()
	var targets []*UpstreamProxy
	for _, p := range up.Proxies {
		if typ == "" || typ == "all" || p.Type == typ {
			targets = append(targets, p)
		}
	}
	up.mu.Unlock()

	start := time.Now()
	result := map[string]any{
		"type": typ, "verified": len(targets), "passed": 0, "failed": 0,
		"disabled": 0, "elapsedMs": 0, "failures": []map[string]any{},
	}
	if len(targets) == 0 {
		return result
	}
	type outcome struct {
		p   *UpstreamProxy
		err error
		ms  int64
	}
	ch := make(chan outcome, len(targets))
	sem := make(chan struct{}, poolVerifyWorkers)
	for _, p := range targets {
		go func(p *UpstreamProxy) {
			sem <- struct{}{}
			vp := *p // 用快照拨号，避免与并发改动竞争
			t0 := time.Now()
			err := verifyProxyConnectivity(&vp, target, timeout)
			<-sem
			ch <- outcome{p: p, err: err, ms: time.Since(t0).Milliseconds()}
		}(p)
	}
	outcomes := make([]outcome, 0, len(targets))
	for range targets {
		outcomes = append(outcomes, <-ch)
	}
	passed, failed, disabled := 0, 0, 0
	failures := make([]map[string]any, 0)
	up.mu.Lock()
	for _, o := range outcomes {
		p := o.p
		// 验证期间可能被删掉，跳过已不在列表里的代理
		exists := false
		for _, cur := range up.Proxies {
			if cur == p {
				exists = true
				break
			}
		}
		if !exists {
			continue
		}
		if o.err == nil {
			passed++
			p.Invalid = false
			p.VerifyError = ""
			p.Fails = 0
			p.LastError = ""
			p.lastFailAt = time.Time{}
			continue
		}
		failed++
		p.Invalid = true
		p.VerifyError = o.err.Error()
		if p.Enabled {
			p.Enabled = false
			disabled++
		}
		if p.ID == up.ActiveID {
			up.ActiveID = ""
			up.Used = 0
		}
		failures = append(failures, map[string]any{
			"id": p.ID, "spec": p.DisplaySpec(), "error": p.VerifyError, "ms": o.ms,
		})
	}
	if passed > 0 || failed > 0 {
		up.persistLocked()
	}
	up.mu.Unlock()
	result["passed"] = passed
	result["failed"] = failed
	result["disabled"] = disabled
	result["elapsedMs"] = time.Since(start).Milliseconds()
	result["failures"] = failures
	return result
}

// PruneInvalid 一键删除指定类型（all / 空表示全部）下验证失效的代理
func (up *UpstreamPool) PruneInvalid(typ string) int {
	typ = strings.ToLower(strings.TrimSpace(typ))
	if typ != "" && typ != "all" {
		if nt, err := normUpstreamType(typ); err == nil {
			typ = nt
		}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	kept := make([]*UpstreamProxy, 0, len(up.Proxies))
	removed := 0
	for _, p := range up.Proxies {
		if p.Invalid && (typ == "" || typ == "all" || p.Type == typ) {
			removed++
			if p.ID == up.ActiveID {
				up.ActiveID = ""
				up.Used = 0
			}
			continue
		}
		kept = append(kept, p)
	}
	if removed > 0 {
		up.Proxies = kept
		up.persistLocked()
	}
	return removed
}

func (up *UpstreamPool) Configure(mode string, every int) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "" && mode != "rotate" && mode != "fixed" {
		return fmt.Errorf("轮换方式无效: %s（应为 rotate / fixed）", mode)
	}
	if every < 0 || every > 9999 {
		return fmt.Errorf("轮换次数应在 1–9999 之间")
	}
	if mode == "rotate" && every == 0 {
		// every==0 表示不改；若本身为 0 兜底
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	changed := false
	if mode != "" && up.Mode != mode {
		up.Mode = mode
		up.Used = 0
		changed = true
	}
	if every > 0 && up.Every != every {
		up.Every = every
		up.Used = 0
		changed = true
	}
	if up.Every < 1 {
		up.Every = 5
		changed = true
	}
	if changed {
		up.persistLocked()
	}
	return nil
}

// Next 取本次请求要用的代理（exclude 用于失败重试时跳过已试过的代理）
func (up *UpstreamPool) Next(exclude map[string]bool) *UpstreamProxy {
	up.mu.Lock()
	defer up.mu.Unlock()
	now := time.Now()
	var all, avail []*UpstreamProxy
	for _, p := range up.Proxies {
		if !p.Enabled || exclude[p.ID] {
			continue
		}
		all = append(all, p)
		if p.lastFailAt.IsZero() || now.Sub(p.lastFailAt) >= upstreamFailCooldown {
			avail = append(avail, p)
		}
	}
	if len(avail) == 0 {
		avail = all
	}
	if len(avail) == 0 {
		return nil
	}
	pickNext := func(cur string) *UpstreamProxy {
		idx := -1
		for i, p := range avail {
			if p.ID == cur {
				idx = i
				break
			}
		}
		if idx >= 0 {
			return avail[(idx+1)%len(avail)]
		}
		return avail[0]
	}
	if len(exclude) > 0 {
		np := pickNext(up.ActiveID)
		up.ActiveID = np.ID
		up.Used = 1
		return np
	}
	var cur *UpstreamProxy
	for _, p := range avail {
		if p.ID == up.ActiveID {
			cur = p
			break
		}
	}
	if up.Mode == "fixed" {
		if cur == nil {
			cur = avail[0]
			up.ActiveID = cur.ID
		}
		up.Used = 1
		return cur
	}
	// rotate
	if cur == nil {
		cur = avail[0]
		up.ActiveID = cur.ID
		up.Used = 1
		return cur
	}
	if up.Used >= up.Every {
		np := pickNext(cur.ID)
		up.ActiveID = np.ID
		up.Used = 1
		return np
	}
	up.Used++
	return cur
}

func (up *UpstreamPool) ReportFail(p *UpstreamProxy, err error) {
	if p == nil {
		return
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	p.Fails++
	p.LastError = err.Error()
	p.lastFailAt = time.Now()
}

func (up *UpstreamPool) ReportOK(p *UpstreamProxy) {
	if p == nil {
		return
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	p.Fails = 0
	p.LastError = ""
	p.lastFailAt = time.Time{}
}

func (up *UpstreamPool) State() map[string]any {
	if up == nil {
		return map[string]any{"mode": "rotate", "every": 5, "total": 0, "enabled": 0, "byType": map[string]any{}, "proxies": []any{}}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	return up.stateLocked()
}

func (up *UpstreamPool) stateLocked() map[string]any {
	now := time.Now()
	types := []string{"http", "https", "socks4", "socks5"}
	byType := map[string]map[string]int{}
	for _, t := range types {
		byType[t] = map[string]int{"total": 0, "enabled": 0}
	}
	total, enabled, invalid := 0, 0, 0
	proxiesOut := make([]map[string]any, 0, len(up.Proxies))
	var active map[string]any
	for _, p := range up.Proxies {
		total++
		bt := byType[p.Type]
		if bt == nil {
			bt = map[string]int{"total": 0, "enabled": 0}
			byType[p.Type] = bt
		}
		bt["total"]++
		if p.Enabled {
			enabled++
			bt["enabled"]++
		}
		if p.Invalid {
			invalid++
		}
		isActive := p.ID == up.ActiveID && p.Enabled
		item := map[string]any{
			"id":          p.ID,
			"type":        p.Type,
			"host":        p.Host,
			"port":        p.Port,
			"user":        p.User,
			"hasPass":     p.Pass != "",
			"enabled":     p.Enabled,
			"label":       p.Label,
			"delayMs":     p.DelayMs,
			"fails":       p.Fails,
			"lastError":   p.LastError,
			"invalid":     p.Invalid,
			"verifyError": p.VerifyError,
			"active":      isActive,
			"cooling":     !p.lastFailAt.IsZero() && now.Sub(p.lastFailAt) < upstreamFailCooldown,
			"spec":        p.DisplaySpec(),
			"hostPort":    p.HostPort(),
		}
		proxiesOut = append(proxiesOut, item)
		if isActive {
			active = map[string]any{
				"id": p.ID, "type": p.Type, "host": p.Host, "port": p.Port,
				"label": p.Label, "spec": p.DisplaySpec(), "hostPort": p.HostPort(),
				"used": up.Used, "every": up.Every, "mode": up.Mode,
			}
		}
	}
	out := map[string]any{
		"mode":     up.Mode,
		"every":    up.Every,
		"activeId": up.ActiveID,
		"used":     up.Used,
		"total":    total,
		"enabled":  enabled,
		"invalid":  invalid,
		"byType":   byType,
		"proxies":  proxiesOut,
	}
	if active != nil {
		out["active"] = active
	} else {
		out["active"] = nil
	}
	return out
}

// Summary 给 Proxy 状态 / 前端小标签用的精简信息
func (up *UpstreamPool) Summary() map[string]any {
	if up == nil {
		return map[string]any{"total": 0, "enabled": 0, "mode": "rotate", "every": 5}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	out := map[string]any{
		"total": len(up.Proxies), "enabled": up.enabledCountLocked(),
		"mode": up.Mode, "every": up.Every, "used": up.Used,
	}
	for _, p := range up.Proxies {
		if p.ID == up.ActiveID && p.Enabled {
			out["active"] = map[string]any{
				"id": p.ID, "type": p.Type, "spec": p.DisplaySpec(),
				"hostPort": p.HostPort(), "label": p.Label,
			}
			break
		}
	}
	return out
}

// ---------------- 代理池文本自动解析 ----------------

var (
	proxySchemeRe = regexp.MustCompile(`(?i)(?:https?|socks4a?|socks5h?)://[^\s"'<>]+`)
	proxyBareRe   = regexp.MustCompile(`(?:(?P<user>[^\s:@/]+):(?P<pass>[^\s@/]*)@)?(?P<addr>(?:\d{1,3}\.){3}\d{1,3}|localhost|(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,}):(?P<port>\d{1,5})`)
	latencyRe     = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)(ms)?$`)
)

// ParseProxyList 解析整段代理池文本，返回候选代理与无法识别的行数
func ParseProxyList(text, defaultType string) ([]*UpstreamProxy, int) {
	defType := strings.TrimSpace(defaultType)
	if defType == "" {
		defType = "socks5"
	}
	if _, err := normUpstreamType(defType); err != nil {
		defType = "socks5"
	}
	var out []*UpstreamProxy
	ignored := 0
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rest := line
		var p *UpstreamProxy
		if m := proxySchemeRe.FindStringIndex(line); m != nil {
			token := strings.TrimRight(line[m[0]:m[1]], ").,;，。；")
			parsed, err := ParseUpstreamSpec(token, defType)
			if err == nil {
				p = parsed
				rest = line[:m[0]] + " " + line[m[1]:]
			}
		}
		if p == nil {
			locs := proxyBareRe.FindStringSubmatchIndex(line)
			if locs == nil {
				ignored++
				continue
			}
			user := ""
			pass := ""
			if locs[2] >= 0 {
				user = line[locs[2]:locs[3]]
			}
			if locs[4] >= 0 {
				pass = line[locs[4]:locs[5]]
			}
			addr := line[locs[6]:locs[7]]
			portStr := line[locs[8]:locs[9]]
			port, err := strconv.Atoi(portStr)
			if err != nil || port < 1 || port > 65535 {
				ignored++
				continue
			}
			if ip := net.ParseIP(addr); addr != "localhost" && ip == nil {
				// 主机名形态，直接接受；IPv4 形态再校验一次
				if regexp.MustCompile(`^\d+(?:\.\d+){3}$`).MatchString(addr) {
					ignored++
					continue
				}
			}
			typ, err := normUpstreamType(defType)
			if err != nil {
				ignored++
				continue
			}
			p = &UpstreamProxy{Type: typ, Host: addr, Port: port, User: user, Pass: pass, Enabled: true}
			rest = line[:locs[0]] + " " + line[locs[1]:]
		}
		p.Label, p.DelayMs = parseProxyMeta(rest)
		out = append(out, p)
	}
	return out, ignored
}

// parseProxyMeta 从行内剩余文本识别延时与归属地
func parseProxyMeta(rest string) (string, int) {
	fields := strings.Fields(strings.NewReplacer("\t", " ", ",", " ", "，", " ", "|", " ").Replace(rest))
	delay := 0
	var labelParts []string
	for _, f := range fields {
		t := strings.Trim(f, "-_=~·.。;；:：")
		if t == "" {
			continue
		}
		if delay == 0 {
			if m := latencyRe.FindStringSubmatch(f); m != nil {
				if fv, err := strconv.ParseFloat(m[1], 64); err == nil {
					if m[2] != "" {
						delay = int(fv + 0.5)
					} else if fv >= 1_000_000 {
						// 延时工具常用纳秒表示：544844900 → 545ms
						delay = int(fv/1e6 + 0.5)
					} else {
						delay = int(fv + 0.5)
					}
					continue
				}
			}
		}
		// 忽略残留的分隔符与表头词
		clean := strings.Trim(f, "-_=~·|")
		if clean == "" {
			continue
		}
		labelParts = append(labelParts, clean)
	}
	label := strings.TrimSpace(strings.Join(labelParts, " "))
	label = strings.Trim(label, "-_=~·|,，。；;")
	if len([]rune(label)) > 80 {
		label = string([]rune(label)[:80])
	}
	return label, delay
}

// ---------------- 代理协议拨号 ----------------

// dialDirect 直连目标（可选 TLS）
func dialDirect(scheme, addr, sni string, timeout time.Duration) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout}
	conn, err := d.Dial("tcp", addr)
	if err != nil {
		return nil, err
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

// dialTarget 按上游配置拨号：
//   - upstream 为空：直连
//   - upstreamPoolMarker：从代理池按轮换策略选择，失败自动切换重试
//   - 其他：单条上游代理（host:port 或带 scheme:// 的地址）
//
// 返回的 *UpstreamProxy 用于调用方调整请求格式（HTTP 代理 + http 目标需要 absolute-form）。
func dialTarget(scheme, addr, sni string, timeout time.Duration, upstream string) (net.Conn, *UpstreamProxy, error) {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		conn, err := dialDirect(scheme, addr, sni, timeout)
		return conn, nil, err
	}
	if upstream == upstreamPoolMarker {
		if appPool == nil || appPool.EnabledCount() == 0 {
			conn, err := dialDirect(scheme, addr, sni, timeout)
			return conn, nil, err
		}
		return dialViaPool(scheme, addr, sni, timeout)
	}
	p, err := ParseUpstreamSpec(upstream, "http")
	if err != nil {
		return nil, nil, fmt.Errorf("上游代理地址无效: %w", err)
	}
	conn, err := dialThroughUpstream(p, scheme, addr, sni, timeout)
	if err != nil {
		return nil, p, fmt.Errorf("上游代理 %s: %w", p.DisplaySpec(), err)
	}
	return conn, p, nil
}

func dialViaPool(scheme, addr, sni string, timeout time.Duration) (net.Conn, *UpstreamProxy, error) {
	tried := map[string]bool{}
	var lastErr error
	var lastProxy *UpstreamProxy
	deadline := time.Now().Add(timeout)
	for {
		p := appPool.Next(tried)
		if p == nil {
			break
		}
		tried[p.ID] = true
		rem := time.Until(deadline)
		if rem <= 0 {
			if lastErr == nil {
				lastErr = errors.New("请求上游代理超时")
			}
			break
		}
		attempt := rem
		if appPool.EnabledCount() > 1 && attempt > 8*time.Second {
			attempt = 8 * time.Second
		}
		conn, err := dialThroughUpstream(p, scheme, addr, sni, attempt)
		if err == nil {
			appPool.ReportOK(p)
			return conn, p, nil
		}
		werr := fmt.Errorf("上游代理 %s 失败: %w", p.DisplaySpec(), err)
		appPool.ReportFail(p, werr)
		lastErr = werr
		lastProxy = p
	}
	if lastErr != nil {
		return nil, lastProxy, lastErr
	}
	return nil, nil, errors.New("代理池里没有可用的上游代理")
}

func dialThroughUpstream(p *UpstreamProxy, scheme, addr, sni string, timeout time.Duration) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout}
	raw, err := d.Dial("tcp", p.HostPort())
	if err != nil {
		return nil, fmt.Errorf("连接代理失败: %w", err)
	}
	conn := net.Conn(raw)
	success := false
	defer func() {
		if !success {
			conn.Close()
		}
	}()
	conn.SetDeadline(time.Now().Add(timeout))

	// HTTPS 代理：先与代理建立 TLS
	if p.Type == "https" {
		tc := tls.Client(conn, &tls.Config{
			ServerName:         p.Host,
			InsecureSkipVerify: true,
			NextProtos:         []string{"http/1.1"},
		})
		if err := tc.Handshake(); err != nil {
			return nil, fmt.Errorf("HTTPS 代理 TLS 握手失败: %w", err)
		}
		conn = tc
	}

	switch p.Type {
	case "http", "https":
		if scheme == "https" {
			bconn, err := httpProxyConnect(conn, addr, p)
			if err != nil {
				return nil, err
			}
			conn = bconn
		}
		// http 目标：不建立隧道，稍后用 absolute-form 直接发给代理
	case "socks4":
		if err := socks4Handshake(conn, addr, p); err != nil {
			return nil, err
		}
	case "socks5":
		if err := socks5Handshake(conn, addr, p); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("未知代理类型: %s", p.Type)
	}

	// HTTPS 目标：在隧道上做目标站点的 TLS
	if scheme == "https" {
		tc := tls.Client(conn, &tls.Config{
			ServerName:         sni,
			InsecureSkipVerify: true,
			NextProtos:         []string{"http/1.1"},
		})
		if err := tc.Handshake(); err != nil {
			return nil, fmt.Errorf("TLS 握手失败: %w", err)
		}
		conn = tc
	}
	conn.SetDeadline(time.Time{})
	success = true
	return conn, nil
}

func httpProxyConnect(conn net.Conn, target string, p *UpstreamProxy) (net.Conn, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if p.User != "" || p.Pass != "" {
		cred := base64.StdEncoding.EncodeToString([]byte(p.User + ":" + p.Pass))
		b.WriteString("Proxy-Authorization: Basic " + cred + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := conn.Write([]byte(b.String())); err != nil {
		return nil, fmt.Errorf("CONNECT 发送失败: %w", err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("CONNECT 响应读取失败: %w", err)
	}
	if !strings.Contains(line, " 200") {
		return nil, fmt.Errorf("代理拒绝 CONNECT: %s", strings.TrimSpace(line))
	}
	for i := 0; i < 100; i++ {
		l, err := br.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("CONNECT 响应头读取失败: %w", err)
		}
		if strings.TrimSpace(l) == "" {
			break
		}
	}
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

func socks4Handshake(conn net.Conn, addr string, p *UpstreamProxy) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("SOCKS4 目标地址无效: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("SOCKS4 目标端口无效: %s", portStr)
	}
	host = strings.Trim(host, "[]")
	req := []byte{0x04, 0x01, byte(port >> 8), byte(port)}
	domain := ""
	if ip := net.ParseIP(host); ip != nil {
		ip4 := ip.To4()
		if ip4 == nil {
			return errors.New("SOCKS4 不支持 IPv6 目标")
		}
		req = append(req, ip4...)
	} else {
		// SOCKS4a：目标域名交给代理解析
		req = append(req, 0, 0, 0, 1)
		domain = host
	}
	if p.User != "" {
		req = append(req, []byte(p.User)...)
	}
	req = append(req, 0)
	if domain != "" {
		req = append(req, []byte(domain)...)
		req = append(req, 0)
	}
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("SOCKS4 请求发送失败: %w", err)
	}
	resp := make([]byte, 8)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return fmt.Errorf("SOCKS4 握手失败: %w", err)
	}
	if resp[1] != 90 {
		reasons := map[byte]string{91: "请求被拒绝", 92: "无法连接 identd", 93: "用户 ID 不匹配"}
		reason := reasons[resp[1]]
		if reason == "" {
			reason = fmt.Sprintf("错误码 %d", resp[1])
		}
		return fmt.Errorf("SOCKS4 代理拒绝连接: %s", reason)
	}
	return nil
}

func socks5Handshake(conn net.Conn, addr string, p *UpstreamProxy) error {
	hasAuth := p.User != "" || p.Pass != ""
	methods := []byte{0x00}
	if hasAuth {
		methods = []byte{0x00, 0x02}
	}
	greet := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greet); err != nil {
		return fmt.Errorf("SOCKS5 问候发送失败: %w", err)
	}
	rep := make([]byte, 2)
	if _, err := io.ReadFull(conn, rep); err != nil {
		return fmt.Errorf("SOCKS5 握手失败: %w", err)
	}
	if rep[0] != 0x05 {
		return fmt.Errorf("SOCKS5 响应版本异常: %d", rep[0])
	}
	switch rep[1] {
	case 0x00:
		// 无需认证
	case 0x02:
		if !hasAuth {
			return errors.New("SOCKS5 代理需要认证，但未配置账号密码")
		}
		if len(p.User) > 255 || len(p.Pass) > 255 {
			return errors.New("SOCKS5 账号或密码过长")
		}
		auth := []byte{0x01, byte(len(p.User))}
		auth = append(auth, []byte(p.User)...)
		auth = append(auth, byte(len(p.Pass)))
		auth = append(auth, []byte(p.Pass)...)
		if _, err := conn.Write(auth); err != nil {
			return fmt.Errorf("SOCKS5 认证信息发送失败: %w", err)
		}
		ar := make([]byte, 2)
		if _, err := io.ReadFull(conn, ar); err != nil {
			return fmt.Errorf("SOCKS5 认证响应读取失败: %w", err)
		}
		if ar[1] != 0x00 {
			return errors.New("SOCKS5 账号密码认证失败")
		}
	case 0xFF:
		return errors.New("SOCKS5 代理不接受任何认证方式")
	default:
		return fmt.Errorf("SOCKS5 代理选择了不支持的认证方式: %d", rep[1])
	}

	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("SOCKS5 目标地址无效: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("SOCKS5 目标端口无效: %s", portStr)
	}
	host = strings.Trim(host, "[]")
	req := []byte{0x05, 0x01, 0x00}
	ip := net.ParseIP(host)
	if ip4 := ip.To4(); ip4 != nil {
		req = append(req, 0x01)
		req = append(req, ip4...)
	} else if ip != nil {
		req = append(req, 0x04)
		req = append(req, ip.To16()...)
	} else {
		if len(host) > 255 {
			return errors.New("SOCKS5 目标域名过长")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, []byte(host)...)
	}
	req = append(req, byte(port>>8), byte(port))
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("SOCKS5 CONNECT 发送失败: %w", err)
	}
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return fmt.Errorf("SOCKS5 CONNECT 响应读取失败: %w", err)
	}
	if hdr[1] != 0x00 {
		reasons := map[byte]string{
			1: "通用失败", 2: "规则不允许连接", 3: "网络不可达", 4: "主机不可达",
			5: "连接被拒绝", 6: "TTL 过期", 7: "不支持的命令", 8: "不支持的地址类型",
		}
		reason := reasons[hdr[1]]
		if reason == "" {
			reason = fmt.Sprintf("错误码 %d", hdr[1])
		}
		return fmt.Errorf("SOCKS5 代理拒绝连接: %s", reason)
	}
	switch hdr[3] {
	case 0x01:
		skip := make([]byte, 4+2)
		if _, err := io.ReadFull(conn, skip); err != nil {
			return fmt.Errorf("SOCKS5 响应读取失败: %w", err)
		}
	case 0x04:
		skip := make([]byte, 16+2)
		if _, err := io.ReadFull(conn, skip); err != nil {
			return fmt.Errorf("SOCKS5 响应读取失败: %w", err)
		}
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			return fmt.Errorf("SOCKS5 响应读取失败: %w", err)
		}
		skip := make([]byte, int(lb[0])+2)
		if _, err := io.ReadFull(conn, skip); err != nil {
			return fmt.Errorf("SOCKS5 响应读取失败: %w", err)
		}
	default:
		return fmt.Errorf("SOCKS5 响应地址类型异常: %d", hdr[3])
	}
	return nil
}

// adaptRequestForUpstream 经 HTTP/HTTPS 代理访问明文 HTTP 时改写为 absolute-form，并带上代理认证头
func adaptRequestForUpstream(raw []byte, scheme, hostport string, p *UpstreamProxy) []byte {
	if p == nil || (p.Type != "http" && p.Type != "https") || scheme != "http" {
		return raw
	}
	m, err := ParseRequest(raw)
	if err != nil {
		return raw
	}
	target := m.Target
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		if !strings.HasPrefix(target, "/") {
			target = "/" + target
		}
		target = "http://" + hostport + target
	}
	out := rewriteTarget(raw, target)
	if p.User != "" || p.Pass != "" {
		if mm, e := ParseRequest(out); e == nil {
			cred := base64.StdEncoding.EncodeToString([]byte(p.User + ":" + p.Pass))
			mm.Set("Proxy-Authorization", "Basic "+cred)
			if b, _ := mm.Build(); len(b) > 0 {
				out = b
			}
		}
	}
	return out
}

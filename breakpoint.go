package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 断点注入：代理收到请求时，若 URL 命中断点规则，就把整包替换成用户预先写好的报文并直接转发（不进手动拦截队列）。
// 规则持久化在数据目录的 breakpoints.json，重启后仍在。

type BreakRule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`    // 备注名，可空
	Enabled bool   `json:"enabled"` // 规则开关
	Method  string `json:"method"`  // ANY / GET / POST ...
	Host    string `json:"host"`    // 可选：主机包含（忽略大小写，含端口）
	Path    string `json:"path"`    // 必填：匹配 路径+查询串
	Mode    string `json:"mode"`    // contains | prefix | exact | glob | regex
	Raw     string `json:"raw"`     // 替换用的完整请求报文（可留空：不改请求，只改响应）
	Hits    int64  `json:"hits"`
	LastHit string `json:"lastHit"`

	// 响应修改（可选）：命中 URL 后，对服务端返回的响应做替换
	RespMode  string `json:"respMode"`  // none（默认）| body（正文查找替换）| raw（整包替换响应）
	RespFind  string `json:"respFind"`  // body：查找的原文（替代正则时写正则）
	RespRepl  string `json:"respRepl"`  // body：替换成的文本（可空，表示删除；正则可带 $1 分组）
	RespRegex bool   `json:"respRegex"` // body：查找内容按正则解析
	RespRaw   string `json:"respRaw"`   // raw：替换用的完整响应报文

	re     *regexp.Regexp // glob / regex 预编译
	respRe *regexp.Regexp // 响应正文正则预编译
}

type breakFile struct {
	On    bool         `json:"on"`
	Rules []*BreakRule `json:"rules"`
}

type Breakpoints struct {
	mu    sync.RWMutex
	on    atomic.Bool
	rules []*BreakRule
	path  string // 持久化文件，空则不落盘
}

var appBreak = NewBreakpoints()

func NewBreakpoints() *Breakpoints { return &Breakpoints{} }

// Load 从 JSON 文件读入规则（文件不存在则用空配置）
func (b *Breakpoints) Load(path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.path = path
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var bf breakFile
	if err := json.Unmarshal(data, &bf); err != nil {
		log.Printf("断点规则文件解析失败，已忽略: %v", err)
		return
	}
	b.on.Store(bf.On)
	b.rules = b.rules[:0]
	for _, r := range bf.Rules {
		if r == nil || r.ID == "" {
			continue
		}
		if r.Mode == "" {
			r.Mode = "contains"
		}
		if r.Method == "" {
			r.Method = "ANY"
		}
		r.RespMode = strings.ToLower(strings.TrimSpace(r.RespMode))
		if r.RespMode == "" {
			r.RespMode = "none"
		}
		if err := r.compile(); err != nil {
			// 手改坏了正则就跳过这条，避免整个文件失效
			log.Printf("断点规则 %s 忽略: %v", r.ID, err)
			continue
		}
		b.rules = append(b.rules, r)
	}
}

func (b *Breakpoints) persistLocked() {
	if b.path == "" {
		return
	}
	bf := breakFile{On: b.on.Load(), Rules: b.rules}
	data, err := json.MarshalIndent(bf, "", "  ")
	if err != nil {
		return
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("断点规则保存失败: %v", err)
		return
	}
	if err := os.Rename(tmp, b.path); err != nil {
		log.Printf("断点规则保存失败: %v", err)
	}
}

func (b *Breakpoints) On() bool { return b.on.Load() }

func (b *Breakpoints) SetOn(on bool) {
	b.on.Store(on)
	b.mu.Lock()
	b.persistLocked()
	b.mu.Unlock()
}

// List 返回规则副本（前端展示 / 序列化用）
func (b *Breakpoints) List() []BreakRule {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]BreakRule, 0, len(b.rules))
	for _, r := range b.rules {
		out = append(out, *r)
	}
	return out
}

// State 给 /api/breakpoints 用
func (b *Breakpoints) State() map[string]any {
	return map[string]any{"on": b.On(), "rules": b.List()}
}

// compile 预编译 glob / regex 模式，以及响应正文正则
func (r *BreakRule) compile() error {
	r.re = nil
	switch r.Mode {
	case "regex":
		re, err := regexp.Compile(r.Path)
		if err != nil {
			return fmt.Errorf("正则写错了: %v", err)
		}
		r.re = re
	case "glob":
		g, err := regexp.Compile(globToRegex(r.Path))
		if err != nil {
			return fmt.Errorf("通配写法有误: %v", err)
		}
		r.re = g
	}
	r.respRe = nil
	if r.RespMode == "body" && r.RespRegex && r.RespFind != "" {
		re, err := regexp.Compile(r.RespFind)
		if err != nil {
			return fmt.Errorf("响应正文正则写错了: %v", err)
		}
		r.respRe = re
	}
	return nil
}

func globToRegex(pat string) string {
	var sb strings.Builder
	sb.WriteString("^")
	for _, c := range pat {
		switch c {
		case '*':
			sb.WriteString(".*")
		case '?':
			sb.WriteString(".")
		default:
			sb.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	sb.WriteString("$")
	return sb.String()
}

func matchBreakPath(r *BreakRule, p string) bool {
	pat := r.Path
	if pat == "" {
		return false
	}
	switch r.Mode {
	case "exact":
		return p == pat
	case "prefix":
		return strings.HasPrefix(p, pat)
	case "glob", "regex":
		return r.re != nil && r.re.MatchString(p)
	default: // contains
		return strings.Contains(p, pat)
	}
}

// Save 新建或更新一条规则（ID 为空即新建）
func (b *Breakpoints) Save(in BreakRule) (*BreakRule, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Method = strings.ToUpper(strings.TrimSpace(in.Method))
	if in.Method == "" {
		in.Method = "ANY"
	}
	in.Host = strings.TrimSpace(in.Host)
	in.Path = strings.TrimSpace(in.Path)
	in.Mode = strings.ToLower(strings.TrimSpace(in.Mode))
	if in.Mode == "" {
		in.Mode = "contains"
	}
	switch in.Mode {
	case "contains", "prefix", "exact", "glob", "regex":
	default:
		return nil, errors.New("匹配方式不支持")
	}
	if in.Path == "" {
		return nil, errors.New("URL 路径不能为空")
	}
	in.RespMode = strings.ToLower(strings.TrimSpace(in.RespMode))
	switch in.RespMode {
	case "":
		in.RespMode = "none"
	case "none", "body", "raw":
	default:
		return nil, errors.New("响应修改方式不支持")
	}
	if in.RespMode == "none" {
		in.RespFind, in.RespRepl, in.RespRegex, in.RespRaw = "", "", false, ""
	}
	if strings.TrimSpace(in.Raw) != "" {
		if _, err := ParseRequest(normalizeCRLF([]byte(in.Raw))); err != nil {
			return nil, fmt.Errorf("替换报文解析失败: %v", err)
		}
	}
	if strings.TrimSpace(in.Raw) == "" && in.RespMode == "none" {
		return nil, errors.New("替换报文与响应修改至少要填一项（只改响应时，替换报文留空即可）")
	}
	if in.RespMode == "body" {
		if in.RespFind == "" {
			return nil, errors.New("响应正文的查找内容不能为空")
		}
	} else if in.RespMode == "raw" {
		if strings.TrimSpace(in.RespRaw) == "" {
			return nil, errors.New("整包响应模板不能为空")
		}
		if _, err := buildBreakRespTemplate(in.RespRaw); err != nil {
			return nil, err
		}
	}
	if err := in.compile(); err != nil {
		return nil, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if in.ID != "" {
		for i, r := range b.rules {
			if r.ID == in.ID {
				in.ID, in.Hits, in.LastHit = r.ID, r.Hits, r.LastHit
				nr := in
				b.rules[i] = &nr
				b.persistLocked()
				cp := nr
				return &cp, nil
			}
		}
		// 带了 ID 但找不到（可能被删了）：按新建处理
		in.Hits, in.LastHit = 0, ""
	}
	in.ID = "br-" + randID()
	nr := in
	b.rules = append(b.rules, &nr)
	b.persistLocked()
	cp := nr
	return &cp, nil
}

func (b *Breakpoints) Delete(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, r := range b.rules {
		if r.ID == id {
			b.rules = append(b.rules[:i], b.rules[i+1:]...)
			b.persistLocked()
			return nil
		}
	}
	return errors.New("规则不存在或已被删除")
}

// Move 调整规则顺序（先命中的优先），dir<0 上移，>0 下移
func (b *Breakpoints) Move(id string, dir int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, r := range b.rules {
		if r.ID != id {
			continue
		}
		j := i + dir
		if j < 0 || j >= len(b.rules) || dir == 0 {
			return nil
		}
		b.rules[i], b.rules[j] = b.rules[j], b.rules[i]
		b.persistLocked()
		return nil
	}
	return errors.New("规则不存在或已被删除")
}

// Match 找出第一条命中的启用规则（返回副本）；总开关未开或无命中返回 nil
func (b *Breakpoints) Match(method, hostport, pathQuery string) *BreakRule {
	if !b.on.Load() {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	lowHost := strings.ToLower(hostport)
	for _, r := range b.rules {
		if !r.Enabled {
			continue
		}
		if r.Method != "" && !strings.EqualFold(r.Method, "ANY") && !strings.EqualFold(r.Method, method) {
			continue
		}
		if r.Host != "" && !strings.Contains(lowHost, strings.ToLower(r.Host)) {
			continue
		}
		if matchBreakPath(r, pathQuery) {
			cp := *r
			return &cp
		}
	}
	return nil
}

// Hit 记录命中次数与最近命中时间
func (b *Breakpoints) Hit(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.rules {
		if r.ID == id {
			r.Hits++
			r.LastHit = time.Now().Format("15:04:05")
			return
		}
	}
}

// applyBreakTemplate 把断点模板整理成可直接转发的报文：
//   - LF 规范成 CRLF
//   - 注入 {{@file:id}} 文件占位（若模板里有）
//   - 模板没写 Host 头时沿用原请求的 Host（目标主机不变）
//   - 统一成 origin-form、按实际 body 重算 Content-Length
//
// 返回实际发出的报文、解析结果，以及替换后请求的目标 scheme / host / 完整 URL
func applyBreakTemplate(tpl, defaultScheme, origHostport string) (sendRaw []byte, m *ReqMeta, scheme, hostport, fullURL string, err error) {
	raw := normalizeCRLF([]byte(tpl))
	m, err = ParseRequest(raw)
	if err != nil {
		return nil, nil, "", "", "", err
	}
	if !m.Has("Host") && origHostport != "" {
		m.Set("Host", origHostport)
	}
	if body, missing := injectFiles(m.Body); len(missing) > 0 {
		return nil, nil, "", "", "", fmt.Errorf("文件占位已失效（%s），请重新拖入文件", strings.Join(missing, ", "))
	} else {
		m.Body = body
	}
	sc, hp, path, e := m.TargetURL(defaultScheme)
	if e != nil {
		return nil, nil, "", "", "", e
	}
	m.Target = path
	sendRaw, _ = m.Build()
	return sendRaw, m, sc, hp, sc + "://" + hp + path, nil
}

// ---------------- 响应修改 ----------------

// buildRespRaw 把响应行 / 头 / body 重新拼成发给客户端的报文：
// 去掉旧的 Content-Length 与 Transfer-Encoding，按实际 body 重算 Content-Length。
func buildRespRaw(statusLine string, headers []Header, body []byte, withCL bool) []byte {
	var sb strings.Builder
	sb.WriteString(statusLine + "\r\n")
	for _, h := range headers {
		if h.Name == "" {
			continue
		}
		switch strings.ToLower(h.Name) {
		case "content-length", "transfer-encoding":
			continue
		}
		sb.WriteString(h.Name + ": " + h.Value + "\r\n")
	}
	if withCL {
		sb.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n")
	}
	sb.WriteString("\r\n")
	return append([]byte(sb.String()), body...)
}

// buildBreakRespTemplate 校验并整理「整包响应」模板：LF→CRLF、注入 {{@file:id}}、
// 按实际 body 重算 Content-Length（204/304/1xx 不带 body 与 Content-Length）。
func buildBreakRespTemplate(tpl string) ([]byte, error) {
	raw := normalizeCRLF([]byte(tpl))
	head, body := splitHead(raw)
	lines := headLines(head)
	if len(lines) == 0 {
		return nil, errors.New("整包响应模板为空")
	}
	statusLine := strings.TrimSpace(lines[0])
	if !strings.HasPrefix(statusLine, "HTTP/") {
		return nil, errors.New("响应模板首行应形如 HTTP/1.1 200 OK")
	}
	parts := strings.SplitN(statusLine, " ", 3)
	if len(parts) < 2 {
		return nil, errors.New("响应状态行格式错误，应形如 HTTP/1.1 200 OK")
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, errors.New("响应状态码无效: " + parts[1])
	}
	var hs []Header
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		hs = append(hs, Header{Name: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}
	if b2, missing := injectFiles(body); len(missing) > 0 {
		return nil, fmt.Errorf("文件占位已失效（%s），请重新拖入文件", strings.Join(missing, ", "))
	} else {
		body = b2
	}
	noBody := code == 204 || code == 304 || (code >= 100 && code < 200)
	if noBody {
		body = nil
	}
	return buildRespRaw(statusLine, hs, body, !noBody), nil
}

// applyBreakResp 按规则修改服务端响应：
//   - raw：整包替换成预设响应模板
//   - body：在响应正文里查找并替换（自动解 chunked / gzip / deflate，改完重算 Content-Length）
//
// 返回修改后的响应、是否发生变化；没匹配到查找内容时 changed=false 且不报错。
func applyBreakResp(respRaw []byte, r *BreakRule, method string) ([]byte, bool, error) {
	if r == nil || r.RespMode == "" || r.RespMode == "none" {
		return respRaw, false, nil
	}
	if r.RespMode == "raw" {
		out, err := buildBreakRespTemplate(r.RespRaw)
		if err != nil {
			return respRaw, false, err
		}
		if strings.EqualFold(method, "HEAD") {
			head, _ := splitHead(out)
			out = append(normalizeCRLF(head), "\r\n\r\n"...)
		}
		return out, true, nil
	}
	if r.RespMode != "body" {
		return respRaw, false, nil
	}
	if r.RespFind == "" {
		return respRaw, false, errors.New("响应正文的查找内容为空")
	}
	status, _, headers, body := decodeBody(respRaw)
	head, _ := splitHead(respRaw)
	lines := headLines(head)
	if len(lines) == 0 {
		return respRaw, false, errors.New("响应解析失败")
	}
	if status == 204 || status == 304 || (status >= 100 && status < 200) || strings.EqualFold(method, "HEAD") {
		return respRaw, false, nil
	}
	statusLine := strings.TrimSpace(lines[0])
	var nb []byte
	if r.respRe != nil {
		if !r.respRe.Match(body) {
			return respRaw, false, nil
		}
		nb = r.respRe.ReplaceAll(body, []byte(r.RespRepl))
	} else {
		if !bytes.Contains(body, []byte(r.RespFind)) {
			return respRaw, false, nil
		}
		nb = bytes.ReplaceAll(body, []byte(r.RespFind), []byte(r.RespRepl))
	}
	// 重建响应：保留状态行与原有响应头。body 已经解压/解 chunked，
	// 因此去掉 Transfer-Encoding；若原来是 gzip/deflate 也去掉 Content-Encoding，
	// 最后按新 body 重算 Content-Length。
	outHeaders := make([]Header, 0, len(headers))
	for _, h := range headers {
		switch strings.ToLower(h.Name) {
		case "content-length", "transfer-encoding":
			continue
		case "content-encoding":
			ce := strings.ToLower(h.Value)
			if strings.Contains(ce, "gzip") || strings.Contains(ce, "deflate") {
				continue
			}
		}
		outHeaders = append(outHeaders, h)
	}
	out := buildRespRaw(statusLine, outHeaders, nb, true)
	return out, true, nil
}

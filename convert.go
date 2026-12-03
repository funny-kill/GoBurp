package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ======================= 结果结构 =======================

// ConvertResult 转换结果
// Kind=request：Raw 回写到请求编辑器；Kind=code：Text 在弹窗里展示并可复制
type ConvertResult struct {
	OK    bool   `json:"ok"`
	Kind  string `json:"kind,omitempty"`
	Raw   string `json:"raw,omitempty"`
	Text  string `json:"text,omitempty"`
	Lang  string `json:"lang,omitempty"`
	Title string `json:"title,omitempty"`
	Note  string `json:"note,omitempty"`
	Error string `json:"error,omitempty"`
}

func convErr(format string, a ...any) *ConvertResult {
	return &ConvertResult{OK: false, Error: fmt.Sprintf(format, a...)}
}

func codeRes(title, lang, text, note string) *ConvertResult {
	return &ConvertResult{OK: true, Kind: "code", Title: title, Lang: lang, Text: text, Note: note}
}

func reqRes(m *ReqMeta, note string) *ConvertResult {
	out, _ := m.Build()
	return &ConvertResult{OK: true, Kind: "request", Raw: string(out), Note: note}
}

// ======================= 保序 JSON 模型 =======================

// jnode 保留键顺序的 JSON 节点，避免转换后字段被字典序打乱
type jnode struct {
	kind byte // o 对象 / a 数组 / s 字符串 / n 数字 / b 布尔 / z null
	raw  string
	str  string
	keys []string
	kids []*jnode
}

func quoteJSON(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimRight(buf.String(), "\n")
}

func strNode(s string) *jnode { return &jnode{kind: 's', str: s, raw: quoteJSON(s)} }

func (n *jnode) write(sb *strings.Builder, ind int) {
	pad := func(k int) { sb.WriteString(strings.Repeat("  ", k)) }
	switch n.kind {
	case 'o':
		if len(n.keys) == 0 {
			sb.WriteString("{}")
			return
		}
		sb.WriteString("{\n")
		for i, k := range n.keys {
			pad(ind + 1)
			sb.WriteString(quoteJSON(k))
			sb.WriteString(": ")
			n.kids[i].write(sb, ind+1)
			if i != len(n.keys)-1 {
				sb.WriteByte(',')
			}
			sb.WriteByte('\n')
		}
		pad(ind)
		sb.WriteByte('}')
	case 'a':
		if len(n.kids) == 0 {
			sb.WriteString("[]")
			return
		}
		sb.WriteString("[\n")
		for i, c := range n.kids {
			pad(ind + 1)
			c.write(sb, ind+1)
			if i != len(n.kids)-1 {
				sb.WriteByte(',')
			}
			sb.WriteByte('\n')
		}
		pad(ind)
		sb.WriteByte(']')
	default:
		sb.WriteString(n.raw)
	}
}

func (n *jnode) String() string {
	var sb strings.Builder
	n.write(&sb, 0)
	return sb.String()
}

// compact 无缩进单行 JSON，用于把嵌套结构塞进表单字段或 URL 参数
func (n *jnode) compact() string {
	var sb strings.Builder
	n.writeCompact(&sb)
	return sb.String()
}

func (n *jnode) writeCompact(sb *strings.Builder) {
	switch n.kind {
	case 'o':
		sb.WriteByte('{')
		for i, k := range n.keys {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(quoteJSON(k))
			sb.WriteByte(':')
			n.kids[i].writeCompact(sb)
		}
		sb.WriteByte('}')
	case 'a':
		sb.WriteByte('[')
		for i, c := range n.kids {
			if i > 0 {
				sb.WriteByte(',')
			}
			c.writeCompact(sb)
		}
		sb.WriteByte(']')
	default:
		sb.WriteString(n.raw)
	}
}

// decodeOrdered 按出现顺序解析 JSON
func decodeOrdered(b []byte) (*jnode, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	n, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("JSON 结构不完整或尾部有多余内容")
	}
	return n, nil
}

func decodeValue(dec *json.Decoder) (*jnode, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case json.Delim:
		switch v {
		case '{':
			n := &jnode{kind: 'o'}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				child, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				n.keys = append(n.keys, k)
				n.kids = append(n.kids, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		case '[':
			n := &jnode{kind: 'a'}
			for dec.More() {
				child, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				n.kids = append(n.kids, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		}
		return nil, errors.New("无法识别的 JSON 结构")
	case string:
		return strNode(v), nil
	case json.Number:
		return &jnode{kind: 'n', raw: v.String()}, nil
	case bool:
		return &jnode{kind: 'b', raw: strconv.FormatBool(v)}, nil
	case nil:
		return &jnode{kind: 'z', raw: "null"}, nil
	}
	return nil, errors.New("无法识别的 JSON 值类型")
}

// scalarText 标量的可读文本（字符串取原值，嵌套结构压成单行 JSON，null 取空）
func (n *jnode) scalarText() string {
	switch n.kind {
	case 's':
		return n.str
	case 'o', 'a':
		return n.compact()
	case 'z':
		return ""
	}
	return n.raw
}

// ======================= 表单 / 查询串 =======================

func parseFormPairs(s string) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(s, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		ku, err := url.QueryUnescape(k)
		if err != nil {
			ku = k
		}
		vu, err := url.QueryUnescape(v)
		if err != nil {
			vu = v
		}
		out = append(out, [2]string{ku, vu})
	}
	return out
}

func encodeFormPairs(pairs [][2]string) string {
	var sb strings.Builder
	for i, p := range pairs {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(url.QueryEscape(p[0]))
		sb.WriteByte('=')
		sb.WriteString(url.QueryEscape(p[1]))
	}
	return sb.String()
}

// pairsToObject 同名参数合并为数组，保持首次出现顺序
func pairsToObject(pairs [][2]string) *jnode {
	n := &jnode{kind: 'o'}
	idx := map[string]int{}
	for _, p := range pairs {
		child := strNode(p[1])
		if i, ok := idx[p[0]]; ok {
			cur := n.kids[i]
			if cur.kind == 'a' {
				cur.kids = append(cur.kids, child)
			} else {
				n.kids[i] = &jnode{kind: 'a', kids: []*jnode{cur, child}}
			}
			continue
		}
		idx[p[0]] = len(n.kids)
		n.keys = append(n.keys, p[0])
		n.kids = append(n.kids, child)
	}
	return n
}

// nodeToPairs 只支持顶层对象
func nodeToPairs(n *jnode) ([][2]string, error) {
	if n.kind != 'o' {
		return nil, errors.New("请求体不是 JSON 对象，无法转为表单或 URL 参数")
	}
	var out [][2]string
	// 键名适配：XML 属性前缀 @ 去掉，纯文本节点用 value 作名
	field := func(k string) string {
		k = strings.TrimPrefix(k, "@")
		if k == "#text" {
			return "value"
		}
		return k
	}
	for i, k := range n.keys {
		v := n.kids[i]
		name := field(k)
		if v.kind == 'a' {
			if len(v.kids) == 0 {
				out = append(out, [2]string{name, ""})
			}
			for _, c := range v.kids {
				out = append(out, [2]string{name, c.scalarText()})
			}
			continue
		}
		out = append(out, [2]string{name, v.scalarText()})
	}
	return out, nil
}

// ======================= XML =======================

type xmlElement struct {
	XMLName  xml.Name
	Attrs    []xml.Attr   `xml:",any,attr"`
	Text     string       `xml:",chardata"`
	Children []xmlElement `xml:",any"`
}

func xmlToNodeBytes(b []byte) (*jnode, error) {
	var root xmlElement
	if err := xml.Unmarshal(b, &root); err != nil {
		return nil, err
	}
	return wrapXML(&root), nil
}

func wrapXML(el *xmlElement) *jnode {
	n := &jnode{kind: 'o'}
	for _, a := range el.Attrs {
		n.keys = append(n.keys, "@"+a.Name.Local)
		n.kids = append(n.kids, strNode(a.Value))
	}
	text := strings.TrimSpace(el.Text)
	if text != "" {
		n.keys = append(n.keys, "#text")
		n.kids = append(n.kids, strNode(text))
	}
	var order []string
	groups := map[string][]*jnode{}
	for i := range el.Children {
		c := &el.Children[i]
		nm := c.XMLName.Local
		if _, ok := groups[nm]; !ok {
			order = append(order, nm)
		}
		groups[nm] = append(groups[nm], wrapXML(c))
	}
	for _, nm := range order {
		g := groups[nm]
		n.keys = append(n.keys, nm)
		if len(g) == 1 {
			n.kids = append(n.kids, g[0])
		} else {
			n.kids = append(n.kids, &jnode{kind: 'a', kids: g})
		}
	}
	if len(n.keys) == 0 {
		return strNode(text)
	}
	// 只有文本内容时直接退化为字符串，避免出现 {"#text": "..."} 这种冗余结构
	if len(n.keys) == 1 && n.keys[0] == "#text" {
		return n.kids[0]
	}
	return n
}

func escapeXML(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// nodeToXML 输出缩进良好的 XML
func nodeToXML(n *jnode, name string, ind int, sb *strings.Builder) {
	pad := strings.Repeat("  ", ind)
	if n.kind != 'o' {
		sb.WriteString(fmt.Sprintf("%s<%s>%s</%s>\n", pad, name, escapeXML(n.scalarText()), name))
		return
	}
	var attrs, children []string
	text := ""
	for i, k := range n.keys {
		v := n.kids[i]
		switch {
		case strings.HasPrefix(k, "@"):
			attrs = append(attrs, fmt.Sprintf(` %s="%s"`, k[1:], escapeXML(v.scalarText())))
		case k == "#text":
			text = v.scalarText()
		default:
			children = append(children, k)
		}
	}
	open := pad + "<" + name + strings.Join(attrs, "")
	if len(children) == 0 && text == "" {
		sb.WriteString(open + "/>\n")
		return
	}
	if len(children) == 0 {
		sb.WriteString(open + ">" + escapeXML(text) + "</" + name + ">\n")
		return
	}
	sb.WriteString(open + ">\n")
	for _, k := range children {
		i := indexOfKey(n.keys, k)
		v := n.kids[i]
		if v.kind == 'a' {
			for _, c := range v.kids {
				nodeToXML(c, k, ind+1, sb)
			}
		} else {
			nodeToXML(v, k, ind+1, sb)
		}
	}
	sb.WriteString(pad + "</" + name + ">\n")
}

func indexOfKey(keys []string, k string) int {
	for i, s := range keys {
		if s == k {
			return i
		}
	}
	return 0
}

// ======================= multipart/form-data =======================

// normalizeMultipartBody 编辑器里的换行会被归一成 LF，而 multipart 的分段边界必须是 CRLF，
// 整包只有 LF 时补回 CRLF，否则发出去服务端解析不了
func normalizeMultipartBody(m *ReqMeta) {
	ct := strings.ToLower(m.Get("Content-Type"))
	if !strings.HasPrefix(strings.TrimSpace(ct), "multipart/") || len(m.Body) == 0 {
		return
	}
	if bytes.Contains(m.Body, []byte("\r\n")) || !bytes.Contains(m.Body, []byte("\n")) {
		return
	}
	m.Body = bytes.ReplaceAll(m.Body, []byte("\n"), []byte("\r\n"))
}

// multipartBoundary 从 Content-Type 取 boundary，取不到时用 body 首行兜底
func multipartBoundary(m *ReqMeta) (string, bool) {
	ct := m.Get("Content-Type")
	if ct == "" {
		return "", false
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil || !strings.HasPrefix(strings.ToLower(mt), "multipart/") {
		return "", false
	}
	bd := params["boundary"]
	if bd == "" {
		bd = deriveBoundary(m.Body)
	}
	if bd == "" {
		return "", false
	}
	return bd, true
}

func deriveBoundary(b []byte) string {
	line := b
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		line = b[:i]
	}
	s := strings.TrimSpace(string(line))
	if strings.HasPrefix(s, "--") {
		return strings.TrimPrefix(s, "--")
	}
	return ""
}

// parseMultipart 逐段解析，文件段按文本取值并记录文件名
func parseMultipart(b []byte, boundary string) ([][2]string, []string, error) {
	r := multipart.NewReader(bytes.NewReader(b), boundary)
	var pairs [][2]string
	var files []string
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return nil, nil, err
		}
		name := p.FormName()
		if name == "" {
			name = p.Header.Get("Content-Disposition")
		}
		if fn := p.FileName(); fn != "" {
			files = append(files, name+"="+fn)
		}
		pairs = append(pairs, [2]string{name, string(data)})
	}
	return pairs, files, nil
}

// newBoundary 生成不会和内容撞车的分隔线
func newBoundary() string {
	return fmt.Sprintf("----GoBurpBoundary%x", time.Now().UnixNano())
}

// buildMultipart 用键值对拼 multipart body
func buildMultipart(pairs [][2]string, boundary string) []byte {
	var b bytes.Buffer
	for _, p := range pairs {
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString(fmt.Sprintf("Content-Disposition: form-data; name=%q\r\n\r\n", p[0]))
		b.WriteString(p[1])
		b.WriteString("\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes()
}

// ======================= 小工具 =======================

func delHeader(m *ReqMeta, name string) {
	out := m.Headers[:0]
	for _, h := range m.Headers {
		if !strings.EqualFold(h.Name, name) {
			out = append(out, h)
		}
	}
	m.Headers = out
}

func splitTargetQuery(t string) (base, query string) {
	if i := strings.IndexByte(t, '?'); i >= 0 {
		return t[:i], t[i+1:]
	}
	return t, ""
}

func fullURL(m *ReqMeta, scheme string) (string, error) {
	sc, host, path, err := m.TargetURL(scheme)
	if err != nil {
		return "", err
	}
	return sc + "://" + host + path, nil
}

// bodyNode 把请求体解析成有序节点树，源格式自动识别：multipart / JSON / XML / 表单 / 查询串 / 纯文本
func bodyNode(m *ReqMeta) (*jnode, string, error) {
	body := strings.TrimSpace(string(m.Body))
	ct := strings.ToLower(m.Get("Content-Type"))

	if bd, ok := multipartBoundary(m); ok {
		pairs, _, err := parseMultipart(m.Body, bd)
		if err != nil {
			return nil, "", errors.New("multipart 解析失败：" + err.Error())
		}
		return pairsToObject(pairs), "multipart", nil
	}

	switch {
	case body == "":
		_, q := splitTargetQuery(m.Target)
		if q == "" {
			// 空报文也给一个空对象，保证任意目标格式都能转出来
			return &jnode{kind: 'o'}, "空", nil
		}
		return pairsToObject(parseFormPairs(q)), "URL 参数", nil
	case strings.HasPrefix(body, "{") || strings.HasPrefix(body, "["):
		n, err := decodeOrdered([]byte(body))
		if err != nil {
			return nil, "", errors.New("JSON 解析失败：" + err.Error())
		}
		return n, "JSON", nil
	case strings.HasPrefix(body, "<"):
		n, err := xmlToNodeBytes([]byte(body))
		if err != nil {
			return nil, "", errors.New("XML 解析失败：" + err.Error())
		}
		return n, "XML", nil
	case strings.Contains(ct, "x-www-form-urlencoded") || looksLikeForm(body):
		if pairs := parseFormPairs(body); len(pairs) > 0 {
			return pairsToObject(pairs), "表单", nil
		}
	}
	return strNode(body), "文本", nil
}

// looksLikeForm 判断是不是 a=1&b=2 这种单行键值串
func looksLikeForm(s string) bool {
	if !strings.Contains(s, "=") || strings.ContainsAny(s, "\r\n") {
		return false
	}
	for _, part := range strings.Split(s, "&") {
		if part != "" && !strings.Contains(part, "=") {
			return false
		}
	}
	return true
}

// ======================= 各转换入口 =======================

func Convert(raw, scheme, to string) *ConvertResult {
	m, err := ParseRequest([]byte(raw))
	if err != nil {
		return convErr("解析请求失败：%s", err.Error())
	}
	if scheme == "" {
		scheme = "https"
	}
	switch to {
	case "json":
		return convBodyJSON(m)
	case "form":
		return convBodyForm(m)
	case "query":
		return convBodyQuery(m)
	case "xml":
		return convBodyXML(m)
	case "multipart":
		return convBodyMultipart(m)
	case "packet":
		return convPacket(m, scheme)
	case "curl":
		return convCurl(m, scheme)
	case "python":
		return convPython(m, scheme)
	case "golang":
		return convGo(m, scheme)
	}
	return convErr("不支持的转换类型：%s", to)
}

func convBodyJSON(m *ReqMeta) *ConvertResult {
	node, src, err := bodyNode(m)
	if err != nil {
		return convErr("%s", err.Error())
	}

	note := src + " → JSON"
	switch src {
	case "JSON":
		note = "JSON 已按 2 空格缩进美化"
	case "URL 参数":
		m.Target = strings.SplitN(m.Target, "?", 2)[0]
		if strings.EqualFold(m.Method, "GET") || strings.EqualFold(m.Method, "HEAD") {
			m.Method = "POST"
		}
		note = "URL 参数已移到请求体（方法改为 POST）"
	case "表单":
		note = fmt.Sprintf("表单已转为 JSON（%d 个字段）", len(node.keys))
	case "空":
		if strings.EqualFold(m.Method, "GET") || strings.EqualFold(m.Method, "HEAD") {
			m.Method = "POST"
		}
		note = "请求体为空，已生成空 JSON 对象 {}（方法改为 POST）"
	}

	m.Body = []byte(node.String())
	delHeader(m, "Transfer-Encoding")
	m.Set("Content-Type", "application/json; charset=utf-8")
	return reqRes(m, note)
}

func convBodyForm(m *ReqMeta) *ConvertResult {
	node, src, err := bodyNode(m)
	if err != nil {
		return convErr("%s", err.Error())
	}
	pairs, err := nodeToPairs(node)
	if err != nil {
		return convErr("请求体是%s，不是键值结构，无法转为表单", src)
	}
	m.Body = []byte(encodeFormPairs(pairs))
	delHeader(m, "Transfer-Encoding")
	m.Set("Content-Type", "application/x-www-form-urlencoded")
	if strings.EqualFold(m.Method, "GET") || strings.EqualFold(m.Method, "HEAD") {
		m.Method = "POST"
	}
	note := fmt.Sprintf("%s → 表单（%d 个字段）", src, len(pairs))
	if src == "表单" {
		note = fmt.Sprintf("表单已重新编码（%d 个字段）", len(pairs))
	}
	if src == "URL 参数" {
		m.Target = strings.SplitN(m.Target, "?", 2)[0]
		note = fmt.Sprintf("URL 参数已移到请求体（%d 个字段），方法改为 POST", len(pairs))
	}
	if src == "空" {
		note = "请求体为空，已生成空表单（方法改为 POST）"
	}
	return reqRes(m, note)
}

func convBodyQuery(m *ReqMeta) *ConvertResult {
	node, src, err := bodyNode(m)
	if err != nil {
		return convErr("%s", err.Error())
	}
	pairs, err := nodeToPairs(node)
	if err != nil {
		return convErr("请求体是%s，不是键值结构，无法转为 URL 参数", src)
	}
	base, _ := splitTargetQuery(m.Target)
	q := encodeFormPairs(pairs)
	m.Target = base
	if q != "" {
		m.Target = base + "?" + q
	}
	m.Body = nil
	m.Method = "GET"
	delHeader(m, "Content-Type")
	delHeader(m, "Transfer-Encoding")
	delHeader(m, "Content-Length")
	note := fmt.Sprintf("%s → URL 参数（%d 个字段），方法改为 GET", src, len(pairs))
	if src == "URL 参数" {
		note = fmt.Sprintf("URL 参数已重新编码（%d 个字段）", len(pairs))
	}
	if src == "空" {
		note = "请求体为空，已清空 URL 查询参数，方法改为 GET"
	}
	return reqRes(m, note)
}

// formatXML 用 token 流重排 XML，保留原根节点、属性顺序和注释
func formatXML(src []byte) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(src))
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := enc.EncodeToken(tok); err != nil {
			return nil, err
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	out := bytes.TrimSpace(buf.Bytes())
	if !bytes.HasPrefix(out, []byte("<?xml")) {
		out = append([]byte(`<?xml version="1.0" encoding="UTF-8"?>`+"\n"), out...)
	}
	return out, nil
}

func convBodyXML(m *ReqMeta) *ConvertResult {
	node, src, err := bodyNode(m)
	if err != nil {
		return convErr("%s", err.Error())
	}

	// 源本来就是 XML：保留原根节点名，只做缩进
	if src == "XML" {
		out, ferr := formatXML([]byte(strings.TrimSpace(string(m.Body))))
		if ferr != nil {
			return convErr("XML 格式化失败：%s", ferr.Error())
		}
		m.Body = out
		delHeader(m, "Transfer-Encoding")
		m.Set("Content-Type", "application/xml; charset=utf-8")
		return reqRes(m, "XML 已按缩进格式化")
	}

	root := "root"
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	nodeToXML(node, root, 0, &sb)
	m.Body = []byte(strings.TrimRight(sb.String(), "\n"))
	delHeader(m, "Transfer-Encoding")
	m.Set("Content-Type", "application/xml; charset=utf-8")
	note := src + " → XML（根节点 root）"
	if src == "空" {
		if strings.EqualFold(m.Method, "GET") || strings.EqualFold(m.Method, "HEAD") {
			m.Method = "POST"
		}
		note = "请求体为空，已生成空 XML（根节点 root），方法改为 POST"
	}
	if src == "URL 参数" {
		m.Target = strings.SplitN(m.Target, "?", 2)[0]
		if strings.EqualFold(m.Method, "GET") || strings.EqualFold(m.Method, "HEAD") {
			m.Method = "POST"
		}
		note = "URL 参数已移到请求体（根节点 root），方法改为 POST"
	}
	return reqRes(m, note)
}

// nodeToPairsLoose 非对象（数组 / 标量）也能落到字段上，保证任意源都能转出 multipart
func nodeToPairsLoose(n *jnode, fallback string) [][2]string {
	if pairs, err := nodeToPairs(n); err == nil {
		return pairs
	}
	if n.kind == 'a' {
		var out [][2]string
		for _, c := range n.kids {
			out = append(out, [2]string{fallback, c.scalarText()})
		}
		if len(out) == 0 {
			out = append(out, [2]string{fallback, ""})
		}
		return out
	}
	return [][2]string{{fallback, n.scalarText()}}
}

// convBodyMultipart 任意源 → multipart/form-data；源本身是 multipart 时保留原始分段
func convBodyMultipart(m *ReqMeta) *ConvertResult {
	node, src, err := bodyNode(m)
	if err != nil {
		return convErr("%s", err.Error())
	}
	if src == "multipart" {
		delHeader(m, "Transfer-Encoding")
		return reqRes(m, "multipart 已保留原始分段（文件名与分段头不变），仅重算 Content-Length")
	}
	pairs := nodeToPairsLoose(node, "data")
	bd := newBoundary()
	m.Body = buildMultipart(pairs, bd)
	delHeader(m, "Transfer-Encoding")
	m.Set("Content-Type", "multipart/form-data; boundary="+bd)
	if strings.EqualFold(m.Method, "GET") || strings.EqualFold(m.Method, "HEAD") {
		m.Method = "POST"
	}
	note := fmt.Sprintf("%s → multipart（%d 个字段）", src, len(pairs))
	if src == "空" {
		note = "请求体为空，已生成空 multipart"
	}
	if src == "URL 参数" {
		m.Target = strings.SplitN(m.Target, "?", 2)[0]
		note = fmt.Sprintf("URL 参数已移到 multipart 请求体（%d 个字段），方法改为 POST", len(pairs))
	}
	return reqRes(m, note)
}

func convPacket(m *ReqMeta, scheme string) *ConvertResult {
	full, _ := fullURL(m, scheme)
	root := &jnode{kind: 'o'}
	addStr := func(k, v string) {
		root.keys = append(root.keys, k)
		root.kids = append(root.kids, strNode(v))
	}
	addStr("method", m.Method)
	addStr("url", full)
	addStr("proto", m.Proto)

	hs := &jnode{kind: 'o'}
	dup := map[string]int{}
	for _, h := range m.Headers {
		if i, ok := dup[strings.ToLower(h.Name)]; ok {
			cur := hs.kids[i]
			if cur.kind == 'a' {
				cur.kids = append(cur.kids, strNode(h.Value))
			} else {
				hs.kids[i] = &jnode{kind: 'a', kids: []*jnode{cur, strNode(h.Value)}}
			}
			continue
		}
		dup[strings.ToLower(h.Name)] = len(hs.kids)
		hs.keys = append(hs.keys, h.Name)
		hs.kids = append(hs.kids, strNode(h.Value))
	}
	root.keys = append(root.keys, "headers")
	root.kids = append(root.kids, hs)

	body := strings.TrimSpace(string(m.Body))
	if body != "" {
		if n, err := decodeOrdered([]byte(body)); err == nil {
			root.keys = append(root.keys, "body")
			root.kids = append(root.kids, n)
		} else {
			addStr("body", body)
		}
	}
	return codeRes("请求报文（JSON 结构）", "json", root.String()+"\n", "整包结构已展开为 JSON，可直接粘进脚本或笔记")
}

func convCurl(m *ReqMeta, scheme string) *ConvertResult {
	full, err := fullURL(m, scheme)
	if err != nil {
		return convErr("无法确定目标地址：%s", err.Error())
	}
	var b strings.Builder
	b.WriteString("curl -X " + m.Method + " " + shellQuote(full))
	for _, h := range m.Headers {
		switch strings.ToLower(h.Name) {
		case "host", "content-length":
			continue
		}
		b.WriteString(" \\\n  -H " + shellQuote(h.Name+": "+h.Value))
	}
	if len(m.Body) > 0 {
		b.WriteString(" \\\n  --data-binary " + shellQuote(string(m.Body)))
	}
	b.WriteString("\n")
	note := "Windows cmd 不支持单引号，请用 Git Bash / WSL 执行，或把单引号换成双引号"
	if !isTextual(m.Body) && len(m.Body) > 0 {
		note = "请求体含二进制字节，建议先保存成文件再用 --data-binary @file 发送"
	}
	return codeRes("cURL 命令", "bash", b.String(), note)
}

func convPython(m *ReqMeta, scheme string) *ConvertResult {
	full, err := fullURL(m, scheme)
	if err != nil {
		return convErr("无法确定目标地址：%s", err.Error())
	}
	var b strings.Builder
	b.WriteString("import requests\n\n")
	b.WriteString("url = " + strconv.Quote(full) + "\n")
	b.WriteString("headers = {\n")
	for _, h := range m.Headers {
		switch strings.ToLower(h.Name) {
		case "host", "content-length", "transfer-encoding":
			continue
		}
		b.WriteString("    " + strconv.Quote(h.Name) + ": " + strconv.Quote(h.Value) + ",\n")
	}
	b.WriteString("}\n")
	if len(m.Body) > 0 {
		b.WriteString("body = " + pyQuote(string(m.Body)) + "\n\n")
		fmt.Fprintf(&b, "resp = requests.%s(url, headers=headers, data=body.encode(), verify=False, timeout=30)\n",
			strings.ToLower(m.Method))
	} else {
		fmt.Fprintf(&b, "resp = requests.%s(url, headers=headers, verify=False, timeout=30)\n",
			strings.ToLower(m.Method))
	}
	b.WriteString("print(resp.status_code, len(resp.content))\n")
	b.WriteString("print(resp.text[:2000])\n")
	return codeRes("Python requests", "python", b.String(), "已加 verify=False，抓自签证书站点时可直接跑")
}

func convGo(m *ReqMeta, scheme string) *ConvertResult {
	full, err := fullURL(m, scheme)
	if err != nil {
		return convErr("无法确定目标地址：%s", err.Error())
	}
	var b strings.Builder
	b.WriteString("package main\n\nimport (\n\t\"fmt\"\n\t\"io\"\n\t\"net/http\"\n\t\"strings\"\n)\n\n")
	b.WriteString("func main() {\n")
	if len(m.Body) > 0 {
		if strings.Contains(string(m.Body), "`") {
			b.WriteString("\tbody := strings.NewReader(" + strconv.Quote(string(m.Body)) + ")\n")
		} else {
			b.WriteString("\tbody := strings.NewReader(`" + string(m.Body) + "`)\n")
		}
	} else {
		b.WriteString("\tbody := strings.NewReader(\"\")\n")
	}
	fmt.Fprintf(&b, "\treq, err := http.NewRequest(%q, %q, body)\n", m.Method, full)
	b.WriteString("\tif err != nil {\n\t\tpanic(err)\n\t}\n")
	for _, h := range m.Headers {
		switch strings.ToLower(h.Name) {
		case "host", "content-length", "transfer-encoding":
			continue
		}
		fmt.Fprintf(&b, "\treq.Header.Set(%q, %q)\n", h.Name, h.Value)
	}
	b.WriteString("\n\tresp, err := http.DefaultClient.Do(req)\n")
	b.WriteString("\tif err != nil {\n\t\tpanic(err)\n\t}\n\tdefer resp.Body.Close()\n")
	b.WriteString("\tdata, _ := io.ReadAll(resp.Body)\n")
	b.WriteString("\tfmt.Println(resp.Status, len(data))\n\tfmt.Println(string(data[:min(len(data), 2000)]))\n}\n")
	return codeRes("Go net/http", "go", b.String(), "")
}

// shellQuote 单引号包裹，内部单引号转义
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// pyQuote 生成 Python 字符串字面量（尽量可读，保留换行为 \n）
func pyQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

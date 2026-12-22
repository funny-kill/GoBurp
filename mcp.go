package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// ======================= 内置 MCP 服务 =======================
//
// 实现 MCP（Model Context Protocol）的 Streamable HTTP 传输，无状态：
// 客户端 POST JSON-RPC 到 /mcp，服务端直接回 application/json。
// 目的是把 GoBurp 的发包 / 加解密 / 抓包能力暴露给其他 Agent 调用。

const mcpProtocolVersion = "2025-06-18"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpTool struct {
	Name   string
	Title  string
	Desc   string
	Schema map[string]any
	Run    func(args map[string]any) (string, bool)
}

// args 是解析后的参数表，值可能是 string / float64 / bool / []any / map[string]any
func mcpStr(args map[string]any, k string) string {
	if v, ok := args[k]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func mcpStrDefault(args map[string]any, k, def string) string {
	if s := mcpStr(args, k); s != "" {
		return s
	}
	return def
}

func mcpInt(args map[string]any, k string, def int) int {
	if v, ok := args[k]; ok {
		if f, ok := v.(float64); ok {
			return int(f)
		}
	}
	return def
}

func mcpBool(args map[string]any, k string, def bool) bool {
	if v, ok := args[k]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

func mcpJSONText(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// truncateText 按字节上限截断，保证不切坏 UTF-8
func truncateText(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

var cryptoOpNames = []string{
	"url.encode", "url.encodeStrict", "url.encodeComponent", "url.decode",
	"b64.encode", "b64.decode", "b64url.encode", "b64url.decode",
	"hex.encode", "hex.encodeLower", "hex.decode",
	"base32.encode", "base32.decode",
	"html.encode", "html.decode", "unicode.encode", "unicode.decode",
	"json.escape", "json.unescape", "fullwidth.encode", "fullwidth.decode",
	"gzip.encode", "gzip.decode",
	"hash.md5", "hash.sha1", "hash.sha256", "hash.sha512", "hash.crc32",
	"hmac.md5", "hmac.sha1", "hmac.sha256",
	"aes.cbc.enc", "aes.cbc.dec", "aes.ecb.enc", "aes.ecb.dec",
	"aes.ctr.enc", "aes.ctr.dec", "aes.gcm.enc", "aes.gcm.dec",
	"des.cbc.enc", "des.cbc.dec", "3des.cbc.enc", "3des.cbc.dec",
	"rc4.enc", "rc4.dec", "xor.enc", "xor.dec",
	"jwt.decode",
}

var convertTargets = []string{"json", "form", "query", "xml", "multipart", "packet", "curl", "python", "golang"}

// objSchema 拼一个 object 类型的 inputSchema
func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func enumProp(desc string, vals []string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": vals}
}

func intProp(desc string, def int) map[string]any {
	return map[string]any{"type": "integer", "description": desc, "default": def}
}

func boolProp(desc string, def bool) map[string]any {
	return map[string]any{"type": "boolean", "description": desc, "default": def}
}

// mcpTools 是所有可被 Agent 调用的工具
func mcpTools() []mcpTool {
	return []mcpTool{
		{
			Name:  "goburp_send",
			Title: "发送原始 HTTP 报文",
			Desc: "直接发送一条原始 HTTP 请求报文（请求行 + 头 + 空行 + body），返回状态码、响应头与响应体。" +
				"会自动按 body 真实长度重算 Content-Length；HTTPS 走 GoBurp 内置的证书逻辑抓明文。",
			Schema: objSchema(map[string]any{
				"raw":          strProp("完整原始报文，例如 \"GET /path HTTP/1.1\\nHost: example.com\\n\\n\"。行尾 \\r\\n 或 \\n 都行"),
				"scheme":       enumProp("报文里没有完整 URL 时使用的协议", []string{"https", "http"}),
				"timeout":      intProp("超时秒数", 30),
				"upstream":     strProp("临时指定单条上游代理（如 socks5h://user:pass@192.0.2.10:1080）；留空使用 Proxy 页配置的代理池 / 手动上游"),
				"connectTo":    strProp("强制连接的 IP:端口（Host 头保持不变），DNS 不通时用"),
				"maxBodyBytes": intProp("响应体最多返回多少字节，超出会截断", 65536),
				"addToHistory": boolProp("是否记入 GoBurp 的 History 面板", true),
			}, "raw"),
			Run: toolSend,
		},
		{
			Name:  "goburp_build",
			Title: "由 URL 生成请求报文",
			Desc:  "给定 URL（可带请求体），生成一条可直接发送的原始请求报文模板，省去手写请求行和 Host 头。",
			Schema: objSchema(map[string]any{
				"url":    strProp("完整 URL，含 http:// 或 https://"),
				"method": strProp("请求方法，默认 GET；带 body 时默认 POST"),
				"body":   strProp("请求体内容，可为空"),
			}, "url"),
			Run: toolBuild,
		},
		{
			Name:  "goburp_parse",
			Title: "解析请求报文",
			Desc:  "把原始报文拆成 method / URL / 头列表 / 请求体，方便在改包前先看清结构。",
			Schema: objSchema(map[string]any{
				"raw":    strProp("原始请求报文"),
				"scheme": enumProp("解析 URL 时使用的协议", []string{"https", "http"}),
			}, "raw"),
			Run: toolParse,
		},
		{
			Name:  "goburp_convert",
			Title: "报文格式互转",
			Desc: "把请求报文转成另一种形态：请求体转 JSON / 表单 / URL 参数 / XML / multipart，" +
				"或整包导出成 JSON 结构、cURL 命令、Python requests、Go net/http 代码。源格式自动识别。",
			Schema: objSchema(map[string]any{
				"raw":    strProp("原始请求报文"),
				"to":     enumProp("目标格式", convertTargets),
				"scheme": enumProp("导出 URL 时使用的协议", []string{"https", "http"}),
			}, "raw", "to"),
			Run: toolConvert,
		},
		{
			Name:  "goburp_crypto",
			Title: "加解密 / 编解码",
			Desc:  "执行一次编码 / 解码 / 哈希 / HMAC / 对称加密 / JWT 解析。操作名见 op 的枚举值。",
			Schema: objSchema(map[string]any{
				"op":    enumProp("操作", cryptoOpNames),
				"input": strProp("输入内容"),
				"key":   strProp("密钥，哈希类无需；HMAC / 对称加密必填"),
				"iv":    strProp("IV，CBC / CTR / GCM 模式可填"),
				"fmt":   enumProp("密文表示格式", []string{"base64", "hex"}),
			}, "op", "input"),
			Run: toolCrypto,
		},
		{
			Name:  "goburp_history_list",
			Title: "查看请求历史",
			Desc:  "列出 GoBurp 记录的请求（含 Proxy 抓到的与 Agent 发的），可按来源、URL 关键字过滤。",
			Schema: objSchema(map[string]any{
				"limit":  intProp("最多返回多少条，默认 20", 20),
				"source": enumProp("按来源过滤", []string{"all", "repeater", "proxy", "breakpoint", "intruder", "mcp"}),
				"query":  strProp("URL / Host 关键字，模糊匹配"),
			}),
			Run: toolHistoryList,
		},
		{
			Name:   "goburp_history_get",
			Title:  "取某条历史的完整报文",
			Desc:   "按 id 取出历史记录的完整请求报文与响应报文，用于复现或对比。",
			Schema: objSchema(map[string]any{"id": intProp("历史记录 id", 0)}, "id"),
			Run:    toolHistoryGet,
		},
		{
			Name:   "goburp_proxy_state",
			Title:  "查看代理状态",
			Desc:   "返回抓包代理是否在运行、监听地址、拦截开关、关键字与上游代理，以及根证书路径。",
			Schema: objSchema(map[string]any{}),
			Run:    toolProxyState,
		},
		{
			Name:  "goburp_proxy_start",
			Title: "启动抓包代理",
			Desc:  "启动 HTTP/HTTPS MITM 代理。客户端把系统代理指向返回的地址即可抓包；HTTPS 需要先信任根证书。",
			Schema: objSchema(map[string]any{
				"port": intProp("监听端口，默认 8080", 8080),
				"lan":  boolProp("是否开放给局域网访问", false),
			}),
			Run: toolProxyStart,
		},
		{
			Name:   "goburp_proxy_stop",
			Title:  "停止抓包代理",
			Desc:   "关闭 MITM 代理，正在挂起的拦截请求会被放行。",
			Schema: objSchema(map[string]any{}),
			Run:    toolProxyStop,
		},
		{
			Name:  "goburp_proxy_config",
			Title: "配置拦截行为",
			Desc:  "开关 Intercept、设置拦截关键字（逗号分隔，留空拦全部）、设置上游代理。",
			Schema: objSchema(map[string]any{
				"intercept": boolProp("是否拦截请求", false),
				"keyword":   strProp("拦截关键字，逗号分隔；空字符串表示全部拦截"),
				"upstream":  strProp("临时指定单条上游代理（如 socks5h://user:pass@192.0.2.10:1080）；留空使用代理池"),
			}),
			Run: toolProxyConfig,
		},
		{
			Name:  "goburp_proxy_pool",
			Title: "管理上游代理池",
			Desc: "管理上游代理池（HTTP / HTTPS / SOCKS4 / SOCKS5）。支持查看列表、批量导入代理文本（自动识别带延时/归属地的行、" +
				"URL 形式与 host:port，无协议前缀按 defaultType 处理）、单个/批量开关、一键验证（经每个代理访问测试地址，验证不通过的自动把开关调成关闭并标记失效）、" +
				"一键删除失效代理、删除单个、清空，以及轮换配置：" +
				"rotate 表示每个代理发送每 N 个请求后自动轮换下一个（默认 5），fixed 表示不轮换、固定一个代理，代理失效（连接或握手失败）时都会自动切换下一个并重试当前请求。",
			Schema: objSchema(map[string]any{
				"action":      enumProp("操作：list 查看、import 导入、toggle 单个开关、batch 批量开关、verify 一键验证、prune 删除失效代理、config 轮换配置、delete 删除、clear 清空", []string{"list", "import", "toggle", "batch", "verify", "prune", "config", "delete", "clear"}),
				"text":        strProp("import：代理池文本，每行一个；可含延时/归属地，例如「544844900 198.51.100.10:1080 示例地区 示例运营商」或「socks5h://user:pass@203.0.113.20:213」"),
				"defaultType": enumProp("import：没有协议前缀的行按哪种类型导入，默认 socks5", []string{"socks5", "http", "https", "socks4"}),
				"id":          strProp("toggle / delete：代理 id（list 返回）"),
				"type":        enumProp("batch / verify / prune / clear：按类型过滤，all 表示全部", []string{"all", "http", "https", "socks4", "socks5"}),
				"enabled":     boolProp("toggle / batch：启用（true）或停用（false）", true),
				"mode":        enumProp("config：rotate 按次数轮换 / fixed 不轮换", []string{"rotate", "fixed"}),
				"every":       intProp("config：rotate 模式下每个代理发送多少次请求后轮换，默认 5", 5),
				"timeout":     intProp("verify：单个代理验证超时（秒），默认 5", 5),
			}, "action"),
			Run: toolProxyPool,
		},
		{
			Name:   "goburp_intercept_list",
			Title:  "查看被拦截的请求",
			Desc:   "列出当前挂起等待处理的请求，拿 id 后可改包放行或丢弃。",
			Schema: objSchema(map[string]any{}),
			Run:    toolInterceptList,
		},
		{
			Name:  "goburp_intercept_resolve",
			Title: "放行或丢弃被拦截的请求",
			Desc:  "对某条挂起的请求执行 forward（可同时提交改后的报文）或 drop。",
			Schema: objSchema(map[string]any{
				"id":     strProp("待处理请求 id"),
				"action": enumProp("处理方式", []string{"forward", "drop"}),
				"raw":    strProp("改后的完整报文；留空表示原样放行"),
			}, "id"),
			Run: toolInterceptResolve,
		},
		{
			Name:   "goburp_files_list",
			Title:  "查看已插入的文件",
			Desc:   "列出通过「插入文件」上传到内存缓存的文件及其占位符 {{@file:id}}，可用于在报文里引用二进制内容。",
			Schema: objSchema(map[string]any{}),
			Run:    toolFilesList,
		},
	}
}

func findTool(name string) *mcpTool {
	for _, t := range mcpTools() {
		if t.Name == name {
			return &t
		}
	}
	return nil
}

// ======================= 各工具实现 =======================

func toolSend(args map[string]any) (string, bool) {
	raw := mcpStr(args, "raw")
	if strings.TrimSpace(raw) == "" {
		return "参数 raw 不能为空", true
	}
	timeout := mcpInt(args, "timeout", 30)
	if timeout <= 0 {
		timeout = 30
	}
	maxBody := mcpInt(args, "maxBodyBytes", 65536)
	up := strings.TrimSpace(mcpStr(args, "upstream"))
	if up == "" {
		up = appProxy.EffectiveUpstream()
	}
	res := DoRequest([]byte(raw), mcpStrDefault(args, "scheme", "https"),
		time.Duration(timeout)*time.Second, up, mcpStr(args, "connectTo"))

	if res.OK && mcpBool(args, "addToHistory", true) {
		appStore.Add(&HistEntry{
			Source:   "mcp",
			Method:   methodOf(raw),
			URL:      res.URL,
			Host:     res.Host,
			Scheme:   res.Scheme,
			Status:   res.Status,
			Mime:     res.ContentType,
			Length:   res.BodyLen,
			Duration: int64(res.DurationMs),
			ReqRaw:   []byte(raw),
			RespRaw:  res.RawBytes,
			RespBody: res.RespBody,
		})
	}

	headers := make([]map[string]string, 0, len(res.Headers))
	for _, h := range res.Headers {
		headers = append(headers, map[string]string{"name": h.Name, "value": h.Value})
	}
	out := map[string]any{
		"ok":          res.OK,
		"url":         res.URL,
		"status":      res.Status,
		"statusText":  res.StatusText,
		"contentType": res.ContentType,
		"bodyLen":     res.BodyLen,
		"durationMs":  res.DurationMs,
		"headers":     headers,
		"fixedCL":     res.FixedCL,
	}
	if res.Error != "" {
		out["error"] = res.Error
	}
	if res.IsText {
		text, cut := truncateText(res.BodyText, maxBody)
		out["body"] = text
		if cut {
			out["bodyTruncated"] = true
		}
	} else if res.OK {
		n := maxBody
		if n > len(res.RespBody) {
			n = len(res.RespBody)
		}
		out["bodyBase64"] = base64.StdEncoding.EncodeToString(res.RespBody[:n])
		out["bodyIsBinary"] = true
		if n < res.BodyLen {
			out["bodyTruncated"] = true
		}
	}
	return mcpJSONText(out), !res.OK
}

func toolBuild(args map[string]any) (string, bool) {
	u := strings.TrimSpace(mcpStr(args, "url"))
	if u == "" {
		return "参数 url 不能为空", true
	}
	raw, scheme, err := buildFromURL(u, mcpStr(args, "method"), mcpStr(args, "body"))
	if err != nil {
		return err.Error(), true
	}
	return mcpJSONText(map[string]any{"ok": true, "raw": raw, "scheme": scheme}), false
}

func toolParse(args map[string]any) (string, bool) {
	raw := mcpStr(args, "raw")
	m, err := ParseRequest([]byte(normalizeCRLF([]byte(raw))))
	if err != nil {
		return "解析失败：" + err.Error(), true
	}
	hs := make([]map[string]string, 0, len(m.Headers))
	for _, h := range m.Headers {
		hs = append(hs, map[string]string{"name": h.Name, "value": h.Value})
	}
	scheme, hostport, path, terr := m.TargetURL(mcpStrDefault(args, "scheme", "https"))
	out := map[string]any{
		"ok":      true,
		"method":  m.Method,
		"target":  m.Target,
		"proto":   m.Proto,
		"host":    hostport,
		"scheme":  scheme,
		"url":     scheme + "://" + hostport + path,
		"headers": hs,
		"bodyLen": len(m.Body),
		"isText":  isTextual(m.Body),
	}
	if terr != nil {
		out["urlError"] = terr.Error()
	}
	if isTextual(m.Body) {
		out["body"] = string(m.Body)
	} else if len(m.Body) > 0 {
		out["bodyBase64"] = b64(m.Body)
	}
	return mcpJSONText(out), false
}

func toolConvert(args map[string]any) (string, bool) {
	raw := mcpStr(args, "raw")
	if strings.TrimSpace(raw) == "" {
		return "参数 raw 不能为空", true
	}
	res := Convert(raw, mcpStrDefault(args, "scheme", "https"), mcpStr(args, "to"))
	return mcpJSONText(res), !res.OK
}

func toolCrypto(args map[string]any) (string, bool) {
	op := mcpStr(args, "op")
	if op == "" {
		return "参数 op 不能为空", true
	}
	res := RunCrypto(CryptoReq{
		Op:    op,
		Input: mcpStr(args, "input"),
		Key:   mcpStr(args, "key"),
		IV:    mcpStr(args, "iv"),
		Fmt:   mcpStrDefault(args, "fmt", "base64"),
	})
	return mcpJSONText(res), !res.OK
}

func toolHistoryList(args map[string]any) (string, bool) {
	limit := mcpInt(args, "limit", 20)
	if limit <= 0 {
		limit = 20
	}
	src := mcpStrDefault(args, "source", "all")
	q := strings.ToLower(strings.TrimSpace(mcpStr(args, "query")))
	items := []map[string]any{}
	for _, e := range appStore.List() {
		if src != "" && src != "all" && e.Source != src {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.URL+" "+e.Host), q) {
			continue
		}
		items = append(items, map[string]any{
			"id":       e.ID,
			"time":     e.Time,
			"source":   e.Source,
			"method":   e.Method,
			"url":      e.URL,
			"status":   e.Status,
			"mime":     e.Mime,
			"length":   e.Length,
			"duration": e.Duration,
		})
		if len(items) >= limit {
			break
		}
	}
	return mcpJSONText(map[string]any{"ok": true, "total": appStore.Count(), "returned": len(items), "items": items}), false
}

func toolHistoryGet(args map[string]any) (string, bool) {
	id := mcpInt(args, "id", 0)
	e := appStore.Get(int64(id))
	if e == nil {
		return fmt.Sprintf("没有 id=%d 的历史记录", id), true
	}
	out := map[string]any{
		"ok":         true,
		"id":         e.ID,
		"time":       e.Time,
		"source":     e.Source,
		"method":     e.Method,
		"url":        e.URL,
		"status":     e.Status,
		"mime":       e.Mime,
		"length":     e.Length,
		"durationMs": e.Duration,
		"request":    string(e.ReqRaw),
	}
	if isTextual(e.RespBody) {
		out["responseBody"] = string(e.RespBody)
	} else if len(e.RespBody) > 0 {
		out["responseBodyBase64"] = b64(e.RespBody)
	}
	out["responseRaw"] = string(e.RespRaw)
	return mcpJSONText(out), false
}

func toolProxyState(args map[string]any) (string, bool) {
	st := appProxy.State()
	st["ok"] = true
	st["caCert"] = appCA.CertPath
	return mcpJSONText(st), false
}

func toolProxyStart(args map[string]any) (string, bool) {
	port := mcpInt(args, "port", 8080)
	if err := appProxy.Start(port, mcpBool(args, "lan", false)); err != nil {
		return "启动失败：" + err.Error(), true
	}
	st := appProxy.State()
	st["ok"] = true
	return mcpJSONText(st), false
}

func toolProxyStop(args map[string]any) (string, bool) {
	appProxy.Stop()
	st := appProxy.State()
	st["ok"] = true
	return mcpJSONText(st), false
}

func toolProxyConfig(args map[string]any) (string, bool) {
	if v, ok := args["intercept"]; ok {
		if b, ok := v.(bool); ok {
			appProxy.SetIntercept(b)
		}
	}
	if v, ok := args["keyword"]; ok {
		if s, ok := v.(string); ok {
			appProxy.SetKeyword(s)
		}
	}
	if v, ok := args["upstream"]; ok {
		if s, ok := v.(string); ok {
			appProxy.SetUpstream(strings.TrimSpace(s))
		}
	}
	st := appProxy.State()
	st["ok"] = true
	return mcpJSONText(st), false
}

func toolProxyPool(args map[string]any) (string, bool) {
	action := strings.ToLower(strings.TrimSpace(mcpStrDefault(args, "action", "list")))
	switch action {
	case "list":
		return mcpJSONText(map[string]any{
			"ok":                true,
			"state":             appPool.State(),
			"effectiveUpstream": appProxy.EffectiveUpstream(),
			"manualUpstream":    appProxy.State()["upstream"],
		}), false
	case "import":
		text := mcpStr(args, "text")
		if strings.TrimSpace(text) == "" {
			return "参数 text 不能为空", true
		}
		res := appPool.ImportText(text, mcpStrDefault(args, "defaultType", "socks5"))
		return mcpJSONText(map[string]any{"ok": true, "result": res, "state": appPool.State()}), false
	case "toggle":
		id := strings.TrimSpace(mcpStr(args, "id"))
		if id == "" {
			return "参数 id 不能为空（先用 action=list 查看代理 id）", true
		}
		enabled := mcpBool(args, "enabled", true)
		if err := appPool.SetEnabled(id, enabled); err != nil {
			return err.Error(), true
		}
		return mcpJSONText(map[string]any{"ok": true, "id": id, "enabled": enabled, "state": appPool.State()}), false
	case "batch":
		typ := strings.ToLower(strings.TrimSpace(mcpStrDefault(args, "type", "all")))
		if typ == "" {
			typ = "all"
		}
		if typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				return err.Error(), true
			}
			typ = nt
		}
		enabled := mcpBool(args, "enabled", true)
		matched := appPool.BatchEnable(typ, enabled)
		return mcpJSONText(map[string]any{"ok": true, "type": typ, "enabled": enabled, "matched": matched, "state": appPool.State()}), false
	case "verify":
		typ := strings.ToLower(strings.TrimSpace(mcpStrDefault(args, "type", "all")))
		if typ == "" {
			typ = "all"
		}
		if typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				return err.Error(), true
			}
			typ = nt
		}
		timeout := time.Duration(mcpInt(args, "timeout", 5)) * time.Second
		if timeout <= 0 {
			timeout = poolVerifyTimeout
		}
		if timeout > 60*time.Second {
			timeout = 60 * time.Second
		}
		res := appPool.VerifyAll(typ, timeout)
		return mcpJSONText(map[string]any{"ok": true, "type": typ, "result": res, "state": appPool.State()}), false
	case "prune":
		typ := strings.ToLower(strings.TrimSpace(mcpStrDefault(args, "type", "all")))
		if typ == "" {
			typ = "all"
		}
		if typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				return err.Error(), true
			}
			typ = nt
		}
		removed := appPool.PruneInvalid(typ)
		return mcpJSONText(map[string]any{"ok": true, "type": typ, "removed": removed, "state": appPool.State()}), false
	case "config":
		mode := strings.ToLower(strings.TrimSpace(mcpStr(args, "mode")))
		every := mcpInt(args, "every", 0)
		if err := appPool.Configure(mode, every); err != nil {
			return err.Error(), true
		}
		return mcpJSONText(map[string]any{"ok": true, "state": appPool.State()}), false
	case "delete":
		id := strings.TrimSpace(mcpStr(args, "id"))
		if id == "" {
			return "参数 id 不能为空", true
		}
		if !appPool.Delete(id) {
			return "代理不存在: " + id, true
		}
		return mcpJSONText(map[string]any{"ok": true, "state": appPool.State()}), false
	case "clear":
		typ := strings.ToLower(strings.TrimSpace(mcpStrDefault(args, "type", "all")))
		if typ == "" {
			typ = "all"
		}
		if typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				return err.Error(), true
			}
			typ = nt
		}
		removed := appPool.Clear(typ)
		return mcpJSONText(map[string]any{"ok": true, "removed": removed, "state": appPool.State()}), false
	default:
		return "未知 action: " + action + "（可选 list / import / toggle / batch / verify / prune / config / delete / clear）", true
	}
}

func toolInterceptList(args map[string]any) (string, bool) {
	items := []map[string]any{}
	for _, pr := range appProxy.PendingList() {
		items = append(items, map[string]any{
			"id":     pr.ID,
			"time":   pr.Time,
			"method": pr.Method,
			"url":    pr.URL,
			"host":   pr.Host,
			"scheme": pr.Scheme,
			"raw":    pr.Raw,
		})
	}
	st := appProxy.State()
	return mcpJSONText(map[string]any{"ok": true, "enabled": st["intercept"], "count": len(items), "items": items}), false
}

func toolInterceptResolve(args map[string]any) (string, bool) {
	id := mcpStr(args, "id")
	if id == "" {
		return "参数 id 不能为空", true
	}
	action := mcpStrDefault(args, "action", "forward")
	if err := appProxy.Resolve(id, action, mcpStr(args, "raw")); err != nil {
		return err.Error(), true
	}
	return mcpJSONText(map[string]any{"ok": true, "id": id, "action": action}), false
}

func toolFilesList(args map[string]any) (string, bool) {
	files := appFiles.all()
	items := []map[string]any{}
	for _, f := range files {
		items = append(items, map[string]any{
			"id":    f.ID,
			"name":  f.Name,
			"mime":  f.MIME,
			"size":  f.Size,
			"at":    f.At,
			"token": f.Token(),
		})
	}
	return mcpJSONText(map[string]any{"ok": true, "count": len(items), "items": items}), false
}

// ======================= JSON-RPC 处理 =======================

func mcpResult(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func mcpFail(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   mcpError{Code: code, Message: msg},
	})
}

// handleMCP 是 /mcp 的入口，兼容 MCP Streamable HTTP 的无状态用法
func handleMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
	case http.MethodGet, http.MethodDelete:
		// 不提供服务端主动推送，也没有会话可删
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(mcpError{Code: -32000, Message: "只支持 POST"})
		return
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var req mcpRequest
	if err := readJSON(r, &req); err != nil {
		mcpFail(w, nil, -32700, "JSON 解析失败："+err.Error())
		return
	}
	if req.ID == nil {
		// 通知类消息（initialized / cancelled）不需要回复
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		ver := mcpProtocolVersion
		if p.ProtocolVersion != "" {
			ver = p.ProtocolVersion
		}
		mcpResult(w, req.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{"name": "goburp", "version": appVersion},
			"instructions": "GoBurp 是本地 HTTP 发包 / 抓包工具。用 goburp_send 直接发原始报文（改动后会自动重算 " +
				"Content-Length，可以打 HTTPS）；goburp_crypto 做编解码与加解密；goburp_proxy_*、goburp_proxy_pool 与 " +
				"goburp_intercept_* 用来配置上游代理池、抓包、改包、放行。所有请求都会记进 History。仅供授权范围内的安全测试使用。",
		})
	case "ping":
		mcpResult(w, req.ID, map[string]any{})
	case "tools/list":
		list := make([]map[string]any, 0, len(mcpTools()))
		for _, t := range mcpTools() {
			list = append(list, map[string]any{
				"name":        t.Name,
				"title":       t.Title,
				"description": t.Desc,
				"inputSchema": t.Schema,
			})
		}
		mcpResult(w, req.ID, map[string]any{"tools": list})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			mcpFail(w, req.ID, -32602, "参数错误："+err.Error())
			return
		}
		t := findTool(p.Name)
		if t == nil {
			mcpFail(w, req.ID, -32602, "未知工具："+p.Name)
			return
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		text, isErr := t.Run(p.Arguments)
		mcpResult(w, req.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		})
	case "resources/list":
		mcpResult(w, req.ID, map[string]any{"resources": []any{}})
	case "prompts/list":
		mcpResult(w, req.ID, map[string]any{"prompts": []any{}})
	default:
		mcpFail(w, req.ID, -32601, "不支持的方法："+req.Method)
	}
}

// handleMCPInfo 给界面用：返回接入地址与工具清单
func handleMCPInfo(w http.ResponseWriter, r *http.Request) {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/mcp", appPort)
	tools := make([]map[string]any, 0)
	for _, t := range mcpTools() {
		tools = append(tools, map[string]any{
			"name":        t.Name,
			"title":       t.Title,
			"description": t.Desc,
		})
	}
	writeJSON(w, map[string]any{
		"ok":              true,
		"endpoint":        endpoint,
		"protocolVersion": mcpProtocolVersion,
		"tools":           tools,
	})
}

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg})
}

func registerAPI(mux *http.ServeMux) {

	// ---------- 全局状态 ----------
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"ok":           true,
			"proxy":        appProxy.State(),
			"historyCount": appStore.Count(),
			"caPath":       appCA.CertPath,
			"dataDir":      dataDir,
			"port":         appPort,
		})
	})

	// 前端启动后上报自身环境，便于确认界面已正常渲染（写入日志）
	mux.HandleFunc("POST /api/client/info", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title  string  `json:"title"`
			Width  int     `json:"width"`
			Height int     `json:"height"`
			DPR    float64 `json:"dpr"`
			Panels int     `json:"panels"`
			UA     string  `json:"ua"`
		}
		if err := readJSON(r, &in); err == nil {
			log.Printf("UI ready: title=%q viewport=%dx%d dpr=%.2f panels=%d", in.Title, in.Width, in.Height, in.DPR, in.Panels)
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// ---------- 发送请求 ----------
	mux.HandleFunc("POST /api/send", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Raw       string `json:"raw"`
			Scheme    string `json:"scheme"`
			Timeout   int    `json:"timeout"`
			Upstream  string `json:"upstream"`
			ConnectTo string `json:"connectTo"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if strings.TrimSpace(in.Raw) == "" {
			fail(w, 400, "请求报文为空")
			return
		}
		timeout := time.Duration(in.Timeout) * time.Second
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		up := in.Upstream
		if up == "" {
			up = appProxy.EffectiveUpstream()
		}
		res := DoRequest([]byte(in.Raw), in.Scheme, timeout, up, in.ConnectTo)
		if res.OK {
			appStore.Add(&HistEntry{
				Source:   "repeater",
				Method:   methodOf(in.Raw),
				URL:      res.URL,
				Host:     res.Host,
				Scheme:   res.Scheme,
				Status:   res.Status,
				Mime:     res.ContentType,
				Length:   res.BodyLen,
				Duration: int64(res.DurationMs),
				ReqRaw:   []byte(in.Raw),
				RespRaw:  res.RawBytes,
				RespBody: res.RespBody,
			})
		}
		writeJSON(w, res)
	})

	// ---------- 解析请求报文 ----------
	mux.HandleFunc("POST /api/parse", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Raw    string `json:"raw"`
			Scheme string `json:"scheme"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		m, err := ParseRequest([]byte(in.Raw))
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		scheme, host, path, terr := m.TargetURL(in.Scheme)
		out := map[string]any{
			"ok":      terr == nil,
			"method":  m.Method,
			"target":  m.Target,
			"proto":   m.Proto,
			"headers": m.Headers,
			"bodyLen": len(m.Body),
		}
		if terr == nil {
			out["scheme"] = scheme
			out["host"] = host
			out["url"] = scheme + "://" + host + path
		} else {
			out["error"] = terr.Error()
		}
		writeJSON(w, out)
	})

	// ---------- 报文格式转换 ----------
	mux.HandleFunc("POST /api/convert", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Raw    string `json:"raw"`
			Scheme string `json:"scheme"`
			To     string `json:"to"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if strings.TrimSpace(in.Raw) == "" {
			fail(w, 400, "请求报文为空")
			return
		}
		writeJSON(w, Convert(in.Raw, in.Scheme, in.To))
	})

	// ---------- 加解密 / 编解码 ----------
	mux.HandleFunc("POST /api/crypto", func(w http.ResponseWriter, r *http.Request) {
		var in CryptoReq
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, RunCrypto(in))
	})

	// ---------- 由 URL 生成请求模板 ----------
	mux.HandleFunc("POST /api/build", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			URL    string `json:"url"`
			Method string `json:"method"`
			Body   string `json:"body"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		raw, scheme, err := buildFromURL(in.URL, in.Method, in.Body)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "raw": raw, "scheme": scheme})
	})

	// ---------- 文件占位（右键「插入文件」） ----------
	mux.HandleFunc("POST /api/file", handleFileUpload)

	mux.HandleFunc("GET /api/files", handleFileList)

	mux.HandleFunc("POST /api/files/clear", func(w http.ResponseWriter, r *http.Request) {
		n := appFiles.clear()
		writeJSON(w, map[string]any{"ok": true, "removed": n})
	})

	// 读回缓存文件的文本内容（爆破时用来导入字典，超过 8MB 只取前 8MB）
	mux.HandleFunc("GET /api/files/text", func(w http.ResponseWriter, r *http.Request) {
		f := appFiles.get(r.URL.Query().Get("id"))
		if f == nil {
			fail(w, 404, "文件不存在或缓存已被清空")
			return
		}
		data := f.data
		const limit = 8 << 20
		truncated := false
		if len(data) > limit {
			data = data[:limit]
			truncated = true
		}
		writeJSON(w, map[string]any{
			"ok":        true,
			"name":      f.Name,
			"size":      f.Size,
			"truncated": truncated,
			"text":      string(data),
		})
	})

	// ---------- 历史 ----------
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		list := appStore.List()
		writeJSON(w, map[string]any{"ok": true, "items": list})
	})

	mux.HandleFunc("GET /api/history/detail", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		e := appStore.Get(id)
		if e == nil {
			fail(w, 404, "记录不存在")
			return
		}
		writeJSON(w, map[string]any{
			"ok":       true,
			"id":       e.ID,
			"reqB64":   b64(e.ReqRaw),
			"respB64":  b64(e.RespRaw),
			"bodyB64":  b64(e.RespBody),
			"meta":     e,
			"note":     e.Note,
			"respText": string(e.RespBody),
		})
	})

	// 重发历史里的某条请求：直接按当时实际发出的报文再打一次（不切页签）
	mux.HandleFunc("POST /api/history/resend", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID int64 `json:"id"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		e := appStore.Get(in.ID)
		if e == nil {
			fail(w, 404, "记录不存在")
			return
		}
		if len(e.ReqRaw) == 0 {
			fail(w, 400, "这条记录没有保存请求报文，无法重发")
			return
		}
		up := appProxy.EffectiveUpstream()
		res := DoRequest(e.ReqRaw, e.Scheme, 30*time.Second, up, "")
		if res.OK {
			appStore.Add(&HistEntry{
				Source:   "repeater",
				Method:   e.Method,
				URL:      res.URL,
				Host:     res.Host,
				Scheme:   res.Scheme,
				Status:   res.Status,
				Mime:     res.ContentType,
				Length:   res.BodyLen,
				Duration: int64(res.DurationMs),
				Note:     "重发 #" + strconv.FormatInt(e.ID, 10),
				ReqRaw:   append([]byte(nil), e.ReqRaw...),
				RespRaw:  res.RawBytes,
				RespBody: res.RespBody,
			})
		}
		writeJSON(w, res)
	})

	mux.HandleFunc("POST /api/history/clear", func(w http.ResponseWriter, r *http.Request) {
		appStore.Clear()
		writeJSON(w, map[string]any{"ok": true})
	})

	// 导出项目：全部历史 + 请求/响应原文，下载为 JSON 文件
	mux.HandleFunc("GET /api/history/export", func(w http.ResponseWriter, r *http.Request) {
		pf := appStore.ExportProject()
		name := "goburp-project-" + time.Now().Format("20060102-150405") + ".json"
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-History-Count", strconv.Itoa(pf.Count))
		_ = json.NewEncoder(w).Encode(pf)
	})

	// 导入项目：接受导出的项目文件（也兼容直接是历史数组的 JSON），重复条目自动跳过
	mux.HandleFunc("POST /api/history/import", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 512<<20)
		defer r.Body.Close()
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			fail(w, 400, "读取导入文件失败: "+err.Error())
			return
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			fail(w, 400, "导入内容为空")
			return
		}
		var entries []ProjectEntry
		if raw[0] == '[' {
			if err := json.Unmarshal(raw, &entries); err != nil {
				fail(w, 400, "项目文件格式错误: "+err.Error())
				return
			}
		} else {
			var pf ProjectFile
			if err := json.Unmarshal(raw, &pf); err != nil {
				fail(w, 400, "项目文件格式错误: "+err.Error())
				return
			}
			if pf.Format != "" && pf.Format != projectFormat {
				fail(w, 400, "不是 GoBurp 项目文件（format="+pf.Format+"）")
				return
			}
			if pf.Format == "" && pf.History == nil {
				fail(w, 400, "不是 GoBurp 项目文件：缺少 history 字段")
				return
			}
			entries = pf.History
		}
		added, skipped := appStore.ImportProject(entries)
		writeJSON(w, map[string]any{
			"ok":       true,
			"imported": added,
			"skipped":  skipped,
			"total":    appStore.Count(),
		})
	})

	// ---------- 代理控制 ----------
	mux.HandleFunc("POST /api/proxy/start", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Port int  `json:"port"`
			LAN  bool `json:"lan"`
		}
		_ = readJSON(r, &in)
		if in.Port <= 0 {
			in.Port = 8080
		}
		if err := appProxy.Start(in.Port, in.LAN); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "proxy": appProxy.State()})
	})

	mux.HandleFunc("POST /api/proxy/stop", func(w http.ResponseWriter, r *http.Request) {
		appProxy.Stop()
		writeJSON(w, map[string]any{"ok": true, "proxy": appProxy.State()})
	})

	mux.HandleFunc("POST /api/proxy/config", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Intercept *bool   `json:"intercept"`
			Keyword   *string `json:"keyword"`
			Upstream  *string `json:"upstream"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if in.Intercept != nil {
			appProxy.SetIntercept(*in.Intercept)
		}
		if in.Keyword != nil {
			appProxy.SetKeyword(*in.Keyword)
		}
		if in.Upstream != nil {
			appProxy.SetUpstream(strings.TrimSpace(*in.Upstream))
		}
		writeJSON(w, map[string]any{"ok": true, "proxy": appProxy.State()})
	})

	// ---------- 上游代理池 ----------
	poolPayload := func(extra map[string]any) map[string]any {
		out := map[string]any{
			"ok":                true,
			"state":             appPool.State(),
			"effectiveUpstream": appProxy.EffectiveUpstream(),
		}
		if v, ok := appProxy.upstream.Load().(string); ok {
			out["manualUpstream"] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	mux.HandleFunc("GET /api/upstream/pool", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, poolPayload(nil))
	})

	mux.HandleFunc("POST /api/upstream/pool/import", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text        string `json:"text"`
			DefaultType string `json:"defaultType"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if strings.TrimSpace(in.Text) == "" {
			fail(w, 400, "请粘贴要导入的代理池内容")
			return
		}
		res := appPool.ImportText(in.Text, in.DefaultType)
		writeJSON(w, poolPayload(map[string]any{"result": res}))
	})

	mux.HandleFunc("POST /api/upstream/pool/toggle", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID      string `json:"id"`
			Enabled *bool  `json:"enabled"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if strings.TrimSpace(in.ID) == "" {
			fail(w, 400, "缺少代理 id")
			return
		}
		if in.Enabled == nil {
			fail(w, 400, "缺少 enabled 参数")
			return
		}
		if err := appPool.SetEnabled(in.ID, *in.Enabled); err != nil {
			fail(w, 404, err.Error())
			return
		}
		writeJSON(w, poolPayload(nil))
	})

	mux.HandleFunc("POST /api/upstream/pool/batch", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Type    string `json:"type"`
			Enabled *bool  `json:"enabled"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if in.Enabled == nil {
			fail(w, 400, "缺少 enabled 参数")
			return
		}
		typ := strings.ToLower(strings.TrimSpace(in.Type))
		if typ != "" && typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				fail(w, 400, err.Error())
				return
			}
			typ = nt
		}
		matched := appPool.BatchEnable(typ, *in.Enabled)
		writeJSON(w, poolPayload(map[string]any{"matched": matched}))
	})

	mux.HandleFunc("POST /api/upstream/pool/config", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Mode  *string `json:"mode"`
			Every *int    `json:"every"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		mode := ""
		if in.Mode != nil {
			mode = strings.TrimSpace(*in.Mode)
		}
		every := 0
		if in.Every != nil {
			every = *in.Every
			if every < 1 || every > 9999 {
				fail(w, 400, "轮换次数应在 1–9999 之间")
				return
			}
		}
		if err := appPool.Configure(mode, every); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, poolPayload(nil))
	})

	mux.HandleFunc("POST /api/upstream/pool/delete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID string `json:"id"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if !appPool.Delete(strings.TrimSpace(in.ID)) {
			fail(w, 404, "代理不存在")
			return
		}
		writeJSON(w, poolPayload(nil))
	})

	mux.HandleFunc("POST /api/upstream/pool/clear", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Type string `json:"type"`
		}
		_ = readJSON(r, &in)
		typ := strings.ToLower(strings.TrimSpace(in.Type))
		if typ != "" && typ != "all" {
			if nt, err := normUpstreamType(typ); err == nil {
				typ = nt
			}
		}
		removed := appPool.Clear(typ)
		writeJSON(w, poolPayload(map[string]any{"removed": removed}))
	})

	mux.HandleFunc("POST /api/upstream/pool/verify", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Type    string `json:"type"`
			Timeout int    `json:"timeout"`
		}
		if err := readJSON(r, &in); err != nil && err.Error() != "EOF" {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		typ := strings.ToLower(strings.TrimSpace(in.Type))
		if typ != "" && typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				fail(w, 400, err.Error())
				return
			}
			typ = nt
		}
		timeout := time.Duration(in.Timeout) * time.Second
		if timeout <= 0 {
			timeout = poolVerifyTimeout
		}
		if timeout > 60*time.Second {
			timeout = 60 * time.Second
		}
		res := appPool.VerifyAll(typ, timeout)
		writeJSON(w, poolPayload(map[string]any{"result": res}))
	})

	mux.HandleFunc("POST /api/upstream/pool/prune", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Type string `json:"type"`
		}
		if err := readJSON(r, &in); err != nil && err.Error() != "EOF" {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		typ := strings.ToLower(strings.TrimSpace(in.Type))
		if typ != "" && typ != "all" {
			nt, err := normUpstreamType(typ)
			if err != nil {
				fail(w, 400, err.Error())
				return
			}
			typ = nt
		}
		removed := appPool.PruneInvalid(typ)
		writeJSON(w, poolPayload(map[string]any{"removed": removed}))
	})

	// ---------- 拦截 ----------
	mux.HandleFunc("GET /api/intercept", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"ok":      true,
			"items":   appProxy.PendingList(),
			"enabled": appProxy.interceptOn.Load(),
		})
	})

	mux.HandleFunc("POST /api/intercept/resolve", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID     string `json:"id"`
			Action string `json:"action"`
			Raw    string `json:"raw"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if in.Action == "" {
			in.Action = "forward"
		}
		if err := appProxy.Resolve(in.ID, in.Action, in.Raw); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("POST /api/intercept/forwardall", func(w http.ResponseWriter, r *http.Request) {
		n := appProxy.ForwardAll()
		writeJSON(w, map[string]any{"ok": true, "count": n})
	})

	// ---------- 断点注入 ----------
	mux.HandleFunc("GET /api/breakpoints", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "on": appBreak.On(), "rules": appBreak.List()})
	})

	mux.HandleFunc("POST /api/breakpoints/config", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			On *bool `json:"on"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if in.On != nil {
			appBreak.SetOn(*in.On)
		}
		writeJSON(w, map[string]any{"ok": true, "on": appBreak.On(), "rules": appBreak.List()})
	})

	mux.HandleFunc("POST /api/breakpoints/save", func(w http.ResponseWriter, r *http.Request) {
		// 不传 enabled 时默认启用（JSON 里没这个字段就不会覆盖预设的 true）
		in := BreakRule{Enabled: true}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		rule, err := appBreak.Save(in)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "rule": rule, "rules": appBreak.List()})
	})

	mux.HandleFunc("POST /api/breakpoints/delete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID string `json:"id"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if err := appBreak.Delete(in.ID); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "rules": appBreak.List()})
	})

	mux.HandleFunc("POST /api/breakpoints/move", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID  string `json:"id"`
			Dir int    `json:"dir"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if err := appBreak.Move(in.ID, in.Dir); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "rules": appBreak.List()})
	})

	// ---------- 爆破（Intruder） ----------
	mux.HandleFunc("POST /api/intruder/start", func(w http.ResponseWriter, r *http.Request) {
		var in IntrRequest
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if strings.TrimSpace(in.Raw) == "" {
			fail(w, 400, "请求模板为空")
			return
		}
		job, err := appIntr.start(&in)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{
			"ok":    true,
			"id":    job.ID,
			"total": job.Total,
			"slots": job.Tpl.slots(),
		})
	})

	mux.HandleFunc("POST /api/intruder/stop", func(w http.ResponseWriter, r *http.Request) {
		job := appIntr.current()
		if job == nil || !job.running.Load() {
			writeJSON(w, map[string]any{"ok": true, "stopped": false})
			return
		}
		job.stop("手动停止")
		writeJSON(w, map[string]any{"ok": true, "stopped": true})
	})

	mux.HandleFunc("GET /api/intruder/state", func(w http.ResponseWriter, r *http.Request) {
		job := appIntr.current()
		if job == nil {
			writeJSON(w, map[string]any{"ok": true, "id": "", "running": false, "results": []any{}})
			return
		}
		since, _ := strconv.Atoi(r.URL.Query().Get("since"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 5000 {
			limit = 2000
		}
		writeJSON(w, job.snapshot(since, limit))
	})

	// 单条结果的完整请求/响应（只保留最近 200 条）
	mux.HandleFunc("GET /api/intruder/detail", func(w http.ResponseWriter, r *http.Request) {
		job := appIntr.current()
		if job == nil {
			fail(w, 404, "还没有爆破任务")
			return
		}
		idx, _ := strconv.Atoi(r.URL.Query().Get("idx"))
		d, ok := job.detail(idx)
		if !ok {
			fail(w, 404, fmt.Sprintf("第 %d 条的完整报文已释放（只保留最近 %d 条）", idx, maxIntrDetails))
			return
		}
		writeJSON(w, map[string]any{"ok": true, "detail": d})
	})

	// ---------- 爆破（Intruder）结束 ----------

	// ---------- Host 碰撞 ----------
	// 用同一个连接目标，逐个替换 Host 头发请求，对比响应差异
	mux.HandleFunc("POST /api/collide", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Raw       string   `json:"raw"`
			Scheme    string   `json:"scheme"`
			ConnectTo string   `json:"connectTo"`
			Hosts     []string `json:"hosts"`
			Timeout   int      `json:"timeout"`
			Threads   int      `json:"threads"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, 400, "参数错误: "+err.Error())
			return
		}
		if strings.TrimSpace(in.Raw) == "" {
			fail(w, 400, "请求报文为空")
			return
		}
		if strings.TrimSpace(in.ConnectTo) == "" {
			fail(w, 400, "请先填写连接目标，比如 10.0.0.1:8080")
			return
		}
		hosts := cleanHostList(in.Hosts)
		if len(hosts) == 0 {
			fail(w, 400, "Host 列表为空")
			return
		}
		if len(hosts) > 500 {
			hosts = hosts[:500]
		}
		timeout := time.Duration(in.Timeout) * time.Second
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		up := appProxy.EffectiveUpstream()
		threads := in.Threads
		if threads <= 0 {
			threads = 8
		}
		if threads > 32 {
			threads = 32
		}

		makeRaw := func(host string) ([]byte, bool) {
			m, err := ParseRequest(normalizeCRLF([]byte(in.Raw)))
			if err != nil {
				return nil, false
			}
			m.Set("Host", host)
			raw, _ := m.Build()
			return raw, true
		}

		type row struct {
			Host       string  `json:"host"`
			Status     int     `json:"status"`
			StatusText string  `json:"statusText"`
			Length     int     `json:"length"`
			Title      string  `json:"title"`
			MS         float64 `json:"ms"`
			Error      string  `json:"error"`
			Distinct   bool    `json:"distinct"`
		}
		items := make([]row, len(hosts))
		sem := make(chan struct{}, threads)
		var wg sync.WaitGroup
		start := time.Now()
		for i, h := range hosts {
			wg.Add(1)
			go func(i int, h string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				items[i].Host = h
				raw, ok := makeRaw(h)
				if !ok {
					items[i].Error = "报文解析失败"
					return
				}
				res := DoRequest(raw, in.Scheme, timeout, up, in.ConnectTo)
				items[i].MS = res.DurationMs
				if !res.OK {
					items[i].Error = res.Error
					return
				}
				items[i].Status = res.Status
				items[i].StatusText = res.StatusText
				items[i].Length = res.BodyLen
				items[i].Title = pageTitle(res.RespBody)
			}(i, h)
		}
		wg.Wait()
		elapsed := float64(time.Since(start).Microseconds()) / 1000

		// 基线：用报文里原来的 Host 再发一次
		base := row{Host: hostHeaderOf(in.Raw)}
		if raw, ok := makeRaw(base.Host); ok && base.Host != "" {
			res := DoRequest(raw, in.Scheme, timeout, up, in.ConnectTo)
			if res.OK {
				base.Status = res.Status
				base.StatusText = res.StatusText
				base.Length = res.BodyLen
				base.Title = pageTitle(res.RespBody)
				base.MS = res.DurationMs
			} else {
				base.Error = res.Error
			}
		}

		// 跟基线比：状态码不同 / 长度差超过 1/6 / 标题不同，都算碰撞命中
		distinct := 0
		for i := range items {
			it := &items[i]
			if it.Error != "" {
				continue
			}
			if it.Status != base.Status {
				it.Distinct = true
			} else if base.Length > 0 && abs(it.Length-base.Length)*6 > base.Length {
				it.Distinct = true
			} else if it.Title != base.Title {
				it.Distinct = true
			}
			if it.Distinct {
				distinct++
			}
		}

		writeJSON(w, map[string]any{
			"ok":       true,
			"base":     base,
			"items":    items,
			"total":    len(hosts),
			"distinct": distinct,
			"elapsed":  elapsed,
		})
	})

	// ---------- 证书 ----------
	mux.HandleFunc("GET /api/ca.crt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="goburp-ca.crt"`)
		_, _ = w.Write(appCA.CertPEM())
	})

	mux.HandleFunc("GET /api/ca/der", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="goburp-ca.cer"`)
		_, _ = w.Write(appCA.der)
	})

	// 一键安装到当前用户的「受信任的根证书颁发机构」（无需管理员权限）
	mux.HandleFunc("POST /api/ca/install", func(w http.ResponseWriter, r *http.Request) {
		out, err := exec.Command("certutil", "-user", "-addstore", "-f", "Root", appCA.CertPath).CombinedOutput()
		if err != nil {
			log.Printf("certutil addstore failed: %v | %s", err, string(out))
			fail(w, 500, "安装失败，可点「下载 .crt」后双击手动导入")
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": "证书已装入当前用户的受信任根证书区"})
	})

	mux.HandleFunc("POST /api/ca/uninstall", func(w http.ResponseWriter, r *http.Request) {
		out, err := exec.Command("certutil", "-user", "-delstore", "Root", "GoBurp Root CA").CombinedOutput()
		if err != nil {
			log.Printf("certutil delstore failed: %v | %s", err, string(out))
			fail(w, 500, "移除失败，可手动到 certmgr.msc 删除「GoBurp Root CA」")
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": "已移除 GoBurp Root CA"})
	})

	// 打开数据目录
	mux.HandleFunc("POST /api/app/open-dir", func(w http.ResponseWriter, r *http.Request) {
		_ = exec.Command("explorer", dataDir).Start()
		writeJSON(w, map[string]any{"ok": true})
	})

	// ---------- MCP：把发包 / 加解密 / 抓包能力暴露给其他 Agent ----------
	mux.HandleFunc("/mcp", handleMCP)
	mux.HandleFunc("GET /api/mcp/info", handleMCPInfo)
}

func methodOf(raw string) string {
	m, err := ParseRequest([]byte(raw))
	if err != nil {
		return "?"
	}
	return m.Method
}

// buildFromURL 由 URL 生成一条原始请求报文模板（界面地址栏与 MCP 工具共用）
func buildFromURL(rawURL, method, body string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("URL 无效，请填写完整地址（含 http:// 或 https://）")
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
		if body != "" {
			method = "POST"
		}
	}
	path := u.RequestURI()
	var sb strings.Builder
	sb.WriteString(method + " " + path + " HTTP/1.1\r\n")
	sb.WriteString("Host: " + u.Host + "\r\n")
	sb.WriteString("User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36\r\n")
	sb.WriteString("Accept: */*\r\n")
	if body != "" {
		sb.WriteString("Content-Type: application/x-www-form-urlencoded\r\n")
		sb.WriteString(fmt.Sprintf("Content-Length: %d\r\n", len(body)))
	}
	sb.WriteString("Connection: close\r\n")
	sb.WriteString("\r\n")
	sb.WriteString(body)
	scheme := u.Scheme
	if scheme == "" {
		scheme = "https"
	}
	return sb.String(), scheme, nil
}

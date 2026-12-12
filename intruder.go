package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ======================= 爆破（Intruder）=======================
//
// 模板里的 §...§ 之间是要被替换的内容，§ 里的原文就是该位置的默认值。
// v1 支持两种攻击类型：
//   sniper（狙击）：每次只替换一个位置，其余位置保持默认值
//   ram（攻城锤）：所有位置同时填同一个 payload
// payload 源支持三处：粘贴字典、数字区间、字符集枚举。

const maxIntrRequests = 200000 // 硬上限，超过直接拒绝，避免手滑打出天文数字

// PayloadSpec 描述一套 payload 从哪来
type PayloadSpec struct {
	Kind   string `json:"kind"`   // lines | range | charset
	Lines  string `json:"lines"`  // 字典：一行一个
	Dedupe bool   `json:"dedupe"` // 字典去重

	From int `json:"from"` // 数字区间
	To   int `json:"to"`
	Step int `json:"step"`
	Base int `json:"base"` // 10 或 16
	Pad  int `json:"pad"`  // 定宽补零

	Charset string `json:"charset"` // 字符集枚举
	MinLen  int    `json:"minLen"`
	MaxLen  int    `json:"maxLen"`

	Prefix string `json:"prefix"`
	Suffix string `json:"suffix"`
}

// IntrMatch 判定规则
type IntrMatch struct {
	StatusDiff bool   `json:"statusDiff"` // 状态码与基线不同
	LenDelta   int    `json:"lenDelta"`   // 长度差 >= 该值算命中，0 表示不启用
	Keyword    string `json:"keyword"`    // 响应体包含该关键字
	Regex      string `json:"regex"`      // 响应体匹配该正则
	Persist    bool   `json:"persist"`    // 命中项写进 History
}

// IntrRequest 一次爆破任务的全部输入
type IntrRequest struct {
	Raw       string      `json:"raw"`
	Attack    string      `json:"attack"` // sniper | ram
	Payload   PayloadSpec `json:"payload"`
	Scheme    string      `json:"scheme"`
	Timeout   int         `json:"timeout"`
	Upstream  string      `json:"upstream"`
	ConnectTo string      `json:"connectTo"`
	Conc      int         `json:"conc"`
	DelayMs   int         `json:"delayMs"`
	StopAfter int         `json:"stopAfter"` // 连续失败 N 次自动停，0=不启用
	Match     IntrMatch   `json:"match"`
	Force     bool        `json:"force"` // 超过 10 万时前端二次确认后置 true
}

// IntrResult 单条结果（只留轻量字段，完整报文不留在内存里）
type IntrResult struct {
	Idx    int      `json:"idx"`
	Fill   []string `json:"fill"`  // 各位置实际填入的值
	Label  string   `json:"label"` // 展示用，如 "2: admin"
	Status int      `json:"status"`
	Len    int      `json:"len"`
	Ms     int64    `json:"ms"`
	Err    string   `json:"err,omitempty"`
	Hit    bool     `json:"hit"`
	Reason string   `json:"reason,omitempty"`
	HistID int64    `json:"histId,omitempty"`
	HasDet bool     `json:"hasDet,omitempty"` // 详情（原始请求 + 响应）还在内存里
}

// IntrDetail 单条结果的完整报文，只保留最近 maxIntrDetails 条，避免把内存吃爆
type IntrDetail struct {
	Idx     int    `json:"idx"`
	Req     string `json:"req"`
	Resp    string `json:"resp,omitempty"`
	RespB64 string `json:"respB64,omitempty"`
	IsText  bool   `json:"isText"`
	Trunc   bool   `json:"trunc,omitempty"`
	Err     string `json:"err,omitempty"`
	URL     string `json:"url,omitempty"`
}

const (
	maxIntrDetails = 200      // 只保留最近 200 条的完整报文
	maxDetailBytes = 48 << 10 // 单条响应最多留 48KB
)

func makeIntrDetail(idx int, sent []byte, res *SendResult) *IntrDetail {
	d := &IntrDetail{Idx: idx, URL: res.URL, Err: res.Error}
	if len(sent) > 0 {
		d.Req = string(sent)
	}
	raw := res.RawBytes
	if len(raw) > maxDetailBytes {
		raw = raw[:maxDetailBytes]
		d.Trunc = true
	}
	if len(raw) > 0 {
		if res.IsText {
			d.Resp = string(raw)
			d.IsText = true
		} else {
			d.RespB64 = base64.StdEncoding.EncodeToString(raw)
		}
	}
	return d
}

// ======================= 模板 =======================

const intrMark = "§"

type intrTemplate struct {
	parts    []string // 长度 = 位置数 + 1
	defaults []string // 每个位置的默认值
}

func parseIntrTemplate(raw string) (*intrTemplate, error) {
	if !strings.Contains(raw, intrMark) {
		return nil, errors.New("模板里没有 §...§ 标记：先用「标记 §」把要替换的位置框起来")
	}
	segs := strings.Split(raw, intrMark)
	if len(segs)%2 == 0 {
		return nil, fmt.Errorf("§ 必须成对出现，现在有 %d 个", len(segs)-1)
	}
	t := &intrTemplate{}
	for i, s := range segs {
		if i%2 == 0 {
			t.parts = append(t.parts, s)
		} else {
			t.defaults = append(t.defaults, s)
		}
	}
	if len(t.defaults) == 0 {
		return nil, errors.New("没有找到任何 payload 位置")
	}
	return t, nil
}

func (t *intrTemplate) slots() int { return len(t.defaults) }

// apply 按给定的填入值渲染出一条完整报文
func (t *intrTemplate) apply(fills []string) string {
	var b strings.Builder
	b.Grow(len(t.parts[0]) + 256)
	for i := range t.defaults {
		b.WriteString(t.parts[i])
		if i < len(fills) {
			b.WriteString(fills[i])
		} else {
			b.WriteString(t.defaults[i])
		}
	}
	b.WriteString(t.parts[len(t.parts)-1])
	return b.String()
}

// ======================= payload 展开 =======================

func expandPayload(p *PayloadSpec) ([]string, error) {
	switch p.Kind {
	case "range":
		return expandRange(p)
	case "charset":
		return expandCharset(p)
	default:
		return expandLines(p)
	}
}

func expandLines(p *PayloadSpec) ([]string, error) {
	raw := strings.ReplaceAll(p.Lines, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	seen := map[string]bool{}
	out := make([]string, 0, 256)
	for _, line := range strings.Split(raw, "\n") {
		v := strings.TrimSpace(line)
		if v == "" {
			continue
		}
		if p.Dedupe {
			if seen[v] {
				continue
			}
			seen[v] = true
		}
		out = append(out, p.Prefix+v+p.Suffix)
		if len(out) > maxIntrRequests {
			return nil, fmt.Errorf("payload 超过 %d 条上限", maxIntrRequests)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("字典为空：粘贴内容或选择字典文件")
	}
	return out, nil
}

func expandRange(p *PayloadSpec) ([]string, error) {
	step := p.Step
	if step == 0 {
		step = 1
	}
	from, to := p.From, p.To
	if step > 0 && from > to {
		return nil, fmt.Errorf("区间非法：起始 %d 大于结束 %d（步长为正）", from, to)
	}
	if step < 0 && from < to {
		return nil, fmt.Errorf("区间非法：起始 %d 小于结束 %d（步长为负）", from, to)
	}
	base := p.Base
	if base != 16 {
		base = 10
	}
	out := make([]string, 0, 256)
	for v := from; ; v += step {
		if step > 0 && v > to {
			break
		}
		if step < 0 && v < to {
			break
		}
		s := strconv.FormatInt(int64(v), base)
		if p.Pad > len(s) {
			s = strings.Repeat("0", p.Pad-len(s)) + s
		}
		out = append(out, p.Prefix+s+p.Suffix)
		if len(out) > maxIntrRequests {
			return nil, fmt.Errorf("区间展开超过 %d 条上限，请缩小范围", maxIntrRequests)
		}
		if v == to {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("区间没有产生任何 payload")
	}
	return out, nil
}

func expandCharset(p *PayloadSpec) ([]string, error) {
	src := strings.ReplaceAll(p.Charset, " ", "")
	chars := make([]rune, 0, len(src))
	seen := map[rune]bool{}
	for _, r := range src {
		if !seen[r] {
			seen[r] = true
			chars = append(chars, r)
		}
	}
	if len(chars) == 0 {
		return nil, errors.New("字符集为空")
	}
	minLen, maxLen := p.MinLen, p.MaxLen
	if minLen < 1 {
		minLen = 1
	}
	if maxLen < minLen {
		maxLen = minLen
	}

	// 先算总量，超限就别开始生成了
	n := int64(len(chars))
	total := int64(0)
	pow := int64(1)
	for l := 1; l <= maxLen; l++ {
		pow *= n
		if pow > maxIntrRequests {
			pow = maxIntrRequests + 1
		}
		if l >= minLen {
			total += pow
			if total > maxIntrRequests {
				return nil, fmt.Errorf("字符集枚举超过 %d 条上限（%d 个字符 × %d~%d 位），请缩短长度或减少字符",
					maxIntrRequests, len(chars), minLen, maxLen)
			}
		}
	}

	out := make([]string, 0, total)
	buf := make([]rune, 0, maxLen)
	var walk func(depth int)
	walk = func(depth int) {
		if len(out) > maxIntrRequests {
			return
		}
		if depth >= minLen {
			out = append(out, p.Prefix+string(buf)+p.Suffix)
		}
		if depth == maxLen {
			return
		}
		for _, c := range chars {
			buf = append(buf, c)
			walk(depth + 1)
			buf = buf[:len(buf)-1]
		}
	}
	walk(0)
	return out, nil
}

// combo 一次请求要填入的一组值
type combo struct {
	fills []string
	label string
	ord   int // 在字典/枚举里的序号，从 1 开始；并发时也按它显示，跟字典顺序一致
}

// buildCombos 按攻击类型生成请求组合；返回总量用于上限校验
func buildCombos(attack string, slots int, defaults, payload []string) ([]combo, error) {
	out := make([]combo, 0, len(payload)*slots)
	switch attack {
	case "ram":
		for _, v := range payload {
			fills := make([]string, slots)
			for i := range fills {
				fills[i] = v
			}
			if len(fills) > 1 {
				out = append(out, combo{fills: fills, label: "全填 " + v})
			} else {
				out = append(out, combo{fills: fills, label: v})
			}
		}
	case "sniper", "":
		for si := 0; si < slots; si++ {
			for _, v := range payload {
				fills := make([]string, slots)
				copy(fills, defaults)
				fills[si] = v
				label := v
				if slots > 1 {
					label = fmt.Sprintf("位置%d: %s", si+1, v)
				}
				out = append(out, combo{fills: fills, label: label})
			}
		}
	default:
		return nil, fmt.Errorf("未知攻击类型 %q", attack)
	}
	if len(out) == 0 {
		return nil, errors.New("没有任何请求可发")
	}
	for i := range out {
		out[i].ord = i + 1
	}
	if len(out) > maxIntrRequests {
		return nil, fmt.Errorf("共 %d 个请求，超过 %d 上限", len(out), maxIntrRequests)
	}
	return out, nil
}

// ======================= 任务 =======================

type IntrJob struct {
	ID      string
	Req     IntrRequest
	Tpl     *intrTemplate
	Total   int
	Started time.Time

	done    atomic.Int64
	hits    atomic.Int64
	fails   atomic.Int64
	running atomic.Bool
	cancel  context.CancelFunc

	mu         sync.Mutex
	results    []IntrResult
	base       *IntrResult
	stopReason string
	ended      time.Time
	re         *regexp.Regexp
	failStreak int
	details    map[int]*IntrDetail
	detOrder   []int
}

type intrRunner struct {
	mu  sync.Mutex
	cur *IntrJob
	seq int64
}

var appIntr = &intrRunner{}

func (r *intrRunner) current() *IntrJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

func (r *intrRunner) start(req *IntrRequest) (*IntrJob, error) {
	if cur := r.current(); cur != nil && cur.running.Load() {
		return nil, errors.New("已有爆破任务在跑，先停掉它")
	}
	tpl, err := parseIntrTemplate(req.Raw)
	if err != nil {
		return nil, err
	}
	payload, err := expandPayload(&req.Payload)
	if err != nil {
		return nil, err
	}
	combos, err := buildCombos(req.Attack, tpl.slots(), tpl.defaults, payload)
	if err != nil {
		return nil, err
	}
	if len(combos) > 100000 && !req.Force {
		return nil, fmt.Errorf("本任务共 %d 条请求，超过 10 万，确认后请勾选「强制开跑」", len(combos))
	}
	if req.Conc <= 0 {
		req.Conc = 10
	}
	if req.Conc > 64 {
		req.Conc = 64
	}
	if req.Timeout <= 0 {
		req.Timeout = 15
	}
	if req.Match.Regex != "" {
		if _, err := regexp.Compile(req.Match.Regex); err != nil {
			return nil, fmt.Errorf("正则写错了: %v", err)
		}
	}

	r.mu.Lock()
	r.seq++
	id := fmt.Sprintf("intr-%d-%d", time.Now().UnixNano(), r.seq)
	job := &IntrJob{ID: id, Req: *req, Tpl: tpl, Total: len(combos), Started: time.Now()}
	if req.Match.Regex != "" {
		job.re = regexp.MustCompile(req.Match.Regex)
	}
	job.running.Store(true)
	r.cur = job
	r.mu.Unlock()

	go job.run(combos)
	return job, nil
}

func (j *IntrJob) stop(reason string) {
	j.mu.Lock()
	if j.stopReason == "" {
		j.stopReason = reason
	}
	c := j.cancel
	j.mu.Unlock()
	if c != nil {
		c()
	}
}

func (j *IntrJob) run(combos []combo) {
	ctx, cancel := context.WithCancel(context.Background())
	j.mu.Lock()
	j.cancel = cancel
	j.mu.Unlock()
	defer func() {
		cancel()
		j.running.Store(false)
		j.mu.Lock()
		j.ended = time.Now()
		j.mu.Unlock()
	}()

	var wg sync.WaitGroup
	ch := make(chan combo, j.Req.Conc*2)
	for i := 0; i < j.Req.Conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range ch {
				if ctx.Err() != nil {
					return
				}
				j.fire(ctx, c)
				if j.Req.DelayMs > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Duration(j.Req.DelayMs) * time.Millisecond):
					}
				}
			}
		}()
	}

feed:
	for _, c := range combos {
		select {
		case <-ctx.Done():
			break feed
		case ch <- c:
		}
	}
	close(ch)
	wg.Wait()
}

func (j *IntrJob) fire(ctx context.Context, c combo) {
	if ctx.Err() != nil {
		return
	}
	raw := j.Tpl.apply(c.fills)
	up := j.Req.Upstream
	if up == "" {
		if v, ok := appProxy.upstream.Load().(string); ok {
			up = v
		}
	}
	res := DoRequest([]byte(raw), j.Req.Scheme, time.Duration(j.Req.Timeout)*time.Second, up, j.Req.ConnectTo)

	out := IntrResult{
		Idx:    c.ord,
		Fill:   c.fills,
		Label:  c.label,
		Status: res.Status,
		Len:    res.BodyLen,
		Ms:     int64(res.DurationMs),
		Err:    res.Error,
	}
	if !res.OK && out.Err == "" {
		out.Err = "请求失败"
	}

	j.mu.Lock()
	var base *IntrResult
	if j.base == nil && out.Err == "" {
		b := out
		j.base = &b
		base = j.base
	} else {
		base = j.base
	}
	hit, reason := j.judge(&out, res, base)
	out.Hit = hit
	out.Reason = reason
	if hit && j.Req.Match.Persist {
		out.HistID = appStore.Add(&HistEntry{
			Source:   "intruder",
			Method:   methodOf(raw),
			URL:      res.URL,
			Host:     res.Host,
			Scheme:   res.Scheme,
			Status:   res.Status,
			Mime:     res.ContentType,
			Length:   res.BodyLen,
			Duration: int64(res.DurationMs),
			Note:     "intruder " + c.label,
			ReqRaw:   []byte(raw),
			RespRaw:  res.RawBytes,
			RespBody: res.RespBody,
		})
	}
	// 完整的请求/响应只留最近若干条，够点开看就行
	sent := []byte(raw)
	if res.SentB64 != "" {
		if b, err := base64.StdEncoding.DecodeString(res.SentB64); err == nil && len(b) > 0 {
			sent = b
		}
	}
	if j.details == nil {
		j.details = make(map[int]*IntrDetail)
	}
	j.details[out.Idx] = makeIntrDetail(out.Idx, sent, res)
	j.detOrder = append(j.detOrder, out.Idx)
	for len(j.detOrder) > maxIntrDetails {
		old := j.detOrder[0]
		j.detOrder = j.detOrder[1:]
		delete(j.details, old)
	}
	out.HasDet = true

	j.results = append(j.results, out)
	if hit {
		j.hits.Add(1)
	}
	if out.Err != "" {
		j.fails.Add(1)
	}
	stop := ""
	if j.Req.StopAfter > 0 {
		if out.Err != "" {
			j.failStreak++
			if j.failStreak >= j.Req.StopAfter {
				stop = fmt.Sprintf("连续 %d 次请求失败，已自动暂停", j.failStreak)
			}
		} else {
			j.failStreak = 0
		}
	}
	j.mu.Unlock()

	j.done.Add(1)
	if stop != "" {
		j.stop(stop)
	}
}

// detail 取单条结果的完整报文；超出保留窗口就找不到了
func (j *IntrJob) detail(idx int) (*IntrDetail, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	d, ok := j.details[idx]
	return d, ok
}

// judge 判定这条响应是否值得看
func (j *IntrJob) judge(out *IntrResult, res *SendResult, base *IntrResult) (bool, string) {
	if out.Err != "" {
		return false, ""
	}
	m := j.Req.Match
	if m.StatusDiff && base != nil && out.Status != base.Status {
		return true, fmt.Sprintf("状态码 %d → %d", base.Status, out.Status)
	}
	if m.LenDelta > 0 && base != nil && abs(out.Len-base.Len) >= m.LenDelta {
		return true, fmt.Sprintf("长度 %+d", out.Len-base.Len)
	}
	if m.Keyword != "" || j.re != nil {
		body := res.RespBody
		if len(body) > 1<<20 {
			body = body[:1<<20]
		}
		text := string(body)
		if m.Keyword != "" && strings.Contains(text, m.Keyword) {
			return true, "命中关键字"
		}
		if j.re != nil && j.re.MatchString(text) {
			return true, "命中正则"
		}
	}
	return false, ""
}

// ======================= 状态快照 =======================

type intrSnapshot struct {
	OK         bool         `json:"ok"`
	ID         string       `json:"id"`
	Running    bool         `json:"running"`
	Total      int          `json:"total"`
	Done       int          `json:"done"`
	Hits       int          `json:"hits"`
	Fails      int          `json:"fails"`
	Base       *IntrResult  `json:"base,omitempty"`
	Results    []IntrResult `json:"results"`
	More       bool         `json:"more"`
	StopReason string       `json:"stopReason,omitempty"`
	ElapsedMs  int64        `json:"elapsedMs"`
	Attack     string       `json:"attack"`
	Slots      int          `json:"slots"`
	Scheme     string       `json:"scheme"`
	ConnectTo  string       `json:"connectTo"`
}

// snapshot 取 since 之后的结果；limit 控制单次返回量，避免一次吐几十万条
func (j *IntrJob) snapshot(since, limit int) intrSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	if since < 0 {
		since = 0
	}
	total := len(j.results)
	if since > total {
		since = total
	}
	end := total
	if limit > 0 && end-since > limit {
		end = since + limit
	}
	out := intrSnapshot{
		OK:         true,
		ID:         j.ID,
		Running:    j.running.Load(),
		Total:      j.Total,
		Done:       int(j.done.Load()),
		Hits:       int(j.hits.Load()),
		Fails:      int(j.fails.Load()),
		Results:    append([]IntrResult{}, j.results[since:end]...),
		More:       end < total,
		StopReason: j.stopReason,
		Attack:     j.Req.Attack,
		Slots:      j.Tpl.slots(),
		Scheme:     j.Req.Scheme,
		ConnectTo:  j.Req.ConnectTo,
	}
	if j.base != nil {
		b := *j.base
		out.Base = &b
	}
	endTime := time.Now()
	if !j.ended.IsZero() {
		endTime = j.ended
	}
	out.ElapsedMs = endTime.Sub(j.Started).Milliseconds()
	return out
}

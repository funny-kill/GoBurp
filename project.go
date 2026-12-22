package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"time"
)

const (
	projectFormat  = "goburp-project"
	projectVersion = 1
)

// ProjectEntry 是项目文件里的一条历史记录（请求 / 响应原文用 Base64 保存，保证二进制不失真）
type ProjectEntry struct {
	Time     string `json:"time"`
	Source   string `json:"source"`
	Method   string `json:"method"`
	URL      string `json:"url"`
	Host     string `json:"host,omitempty"`
	Scheme   string `json:"scheme,omitempty"`
	Status   int    `json:"status"`
	Mime     string `json:"mime,omitempty"`
	Length   int    `json:"length"`
	Duration int64  `json:"duration"`
	Note     string `json:"note,omitempty"`
	ReqB64   string `json:"reqB64,omitempty"`
	RespB64  string `json:"respB64,omitempty"`
	BodyB64  string `json:"bodyB64,omitempty"`
}

// ProjectFile 是「导出项目」生成的文件结构
type ProjectFile struct {
	Format     string         `json:"format"`
	Version    int            `json:"version"`
	App        string         `json:"app,omitempty"`
	AppVersion string         `json:"appVersion,omitempty"`
	ExportedAt string         `json:"exportedAt,omitempty"`
	Count      int            `json:"count"`
	History    []ProjectEntry `json:"history"`
}

// ExportProject 按时间从旧到新导出全部历史，导入时按同样顺序回放即可保持列表顺序
func (s *Store) ExportProject() ProjectFile {
	s.mu.RLock()
	entries := make([]ProjectEntry, 0, len(s.entries))
	for _, e := range s.entries {
		entries = append(entries, ProjectEntry{
			Time:     e.Time,
			Source:   e.Source,
			Method:   e.Method,
			URL:      e.URL,
			Host:     e.Host,
			Scheme:   e.Scheme,
			Status:   e.Status,
			Mime:     e.Mime,
			Length:   e.Length,
			Duration: e.Duration,
			Note:     e.Note,
			ReqB64:   b64(e.ReqRaw),
			RespB64:  b64(e.RespRaw),
			BodyB64:  b64(e.RespBody),
		})
	}
	s.mu.RUnlock()
	return ProjectFile{
		Format:     projectFormat,
		Version:    projectVersion,
		App:        "GoBurp",
		AppVersion: appVersion,
		ExportedAt: time.Now().Format(time.RFC3339),
		Count:      len(entries),
		History:    entries,
	}
}

// ImportProject 把导出的历史追加进当前列表；与已有记录完全相同的条目自动跳过，返回新增与跳过数量
func (s *Store) ImportProject(entries []ProjectEntry) (added, skipped int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]struct{}, len(s.entries)+len(entries))
	for _, e := range s.entries {
		seen[histKey(e)] = struct{}{}
	}
	for i := range entries {
		pe := &entries[i]
		req, err1 := decodeProjectB64(pe.ReqB64)
		resp, err2 := decodeProjectB64(pe.RespB64)
		body, err3 := decodeProjectB64(pe.BodyB64)
		if err1 != nil || err2 != nil || err3 != nil || strings.TrimSpace(pe.URL) == "" {
			skipped++
			continue
		}
		src := strings.TrimSpace(pe.Source)
		if src == "" {
			src = "import"
		}
		he := &HistEntry{
			Time:     pe.Time,
			Source:   src,
			Method:   pe.Method,
			URL:      pe.URL,
			Host:     pe.Host,
			Scheme:   pe.Scheme,
			Status:   pe.Status,
			Mime:     pe.Mime,
			Length:   pe.Length,
			Duration: pe.Duration,
			Note:     pe.Note,
			ReqRaw:   req,
			RespRaw:  resp,
			RespBody: body,
		}
		if he.Time == "" {
			he.Time = time.Now().Format("15:04:05")
		}
		key := histKey(he)
		if _, ok := seen[key]; ok {
			skipped++
			continue
		}
		seen[key] = struct{}{}
		s.addLocked(he)
		added++
	}
	return added, skipped
}

func decodeProjectB64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if out, err := base64.StdEncoding.DecodeString(s); err == nil {
		return out, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// histKey 用于导入去重：元信息 + 请求 / 响应 / 正文的哈希
func histKey(e *HistEntry) string {
	h := sha256.New()
	_, _ = h.Write([]byte(e.Time))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.Source))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.Method))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.URL))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.Note))
	_, _ = h.Write([]byte{0})
	h.Write([]byte{byte(e.Status >> 24), byte(e.Status >> 16), byte(e.Status >> 8), byte(e.Status)})
	for _, b := range [][]byte{e.ReqRaw, e.RespRaw, e.RespBody} {
		sum := sha256.Sum256(b)
		_, _ = h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

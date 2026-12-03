package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 报文里用 {{@file:xxxxxxxx}} 代表一段二进制内容。
// 文本框始终是纯文本（可编辑、可搜索、可整包复制），
// 真实字节在发送前由 injectFiles 换进去，Content-Length 随 Build 重算。
var fileTokenRe = regexp.MustCompile(`\{\{@file:([0-9a-f]{8})\}\}`)

type blobFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int    `json:"size"`
	At   int64  `json:"at"`
	data []byte
}

// Token 返回报文里应写入的占位符
func (f *blobFile) Token() string { return "{{@file:" + f.ID + "}}" }

type blobStore struct {
	mu      sync.Mutex
	m       map[string]*blobFile
	order   []string
	maxFile int64
	maxAll  int64
	total   int64
}

var appFiles = &blobStore{
	m:       map[string]*blobFile{},
	maxFile: 100 << 20, // 单文件 100MB
	maxAll:  512 << 20, // 总量 512MB，超出按插入顺序淘汰最早的
}

func randomToken() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b)
}

func (s *blobStore) put(name, mimeType string, data []byte) (*blobFile, error) {
	if int64(len(data)) > s.maxFile {
		return nil, fmt.Errorf("超过单文件 %d MB 上限", s.maxFile>>20)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	for s.total+int64(len(data)) > s.maxAll && len(s.order) > 0 {
		old := s.order[0]
		s.order = s.order[1:]
		if f, ok := s.m[old]; ok {
			s.total -= int64(f.Size)
			delete(s.m, old)
		}
	}

	f := &blobFile{Name: name, MIME: mimeType, Size: len(data), At: time.Now().Unix(), data: data}
	for {
		f.ID = randomToken()
		if _, dup := s.m[f.ID]; !dup {
			break
		}
	}
	s.m[f.ID] = f
	s.order = append(s.order, f.ID)
	s.total += int64(len(data))
	return f, nil
}

func (s *blobStore) get(id string) *blobFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[id]
}

func (s *blobStore) all() []*blobFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*blobFile, 0, len(s.order))
	for _, id := range s.order {
		if f, ok := s.m[id]; ok {
			out = append(out, f)
		}
	}
	return out
}

func (s *blobStore) clear() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.m)
	s.m = map[string]*blobFile{}
	s.order = nil
	s.total = 0
	return n
}

// injectFiles 把 body 里的占位符替换成文件真实字节。
// 同时返回不存在的令牌 ID，便于给出「占位已失效」的明确报错。
func injectFiles(body []byte) ([]byte, []string) {
	if !bytes.Contains(body, []byte("{{@file:")) {
		return body, nil
	}
	var missing []string
	out := fileTokenRe.ReplaceAllFunc(body, func(tok []byte) []byte {
		id := string(tok[len("{{@file:") : len(tok)-2])
		if f := appFiles.get(id); f != nil {
			return f.data
		}
		missing = append(missing, id)
		return tok
	})
	return out, missing
}

// guessMime 优先按扩展名，其次嗅探内容
func guessMime(name string, data []byte) string {
	if ext := strings.ToLower(filepath.Ext(name)); ext != "" {
		if t := mime.TypeByExtension(ext); t != "" {
			ct, _, _ := strings.Cut(t, ";")
			return strings.TrimSpace(ct)
		}
	}
	if len(data) > 0 {
		if t := http.DetectContentType(data); t != "" {
			ct, _, _ := strings.Cut(t, ";")
			return strings.TrimSpace(ct)
		}
	}
	return "application/octet-stream"
}

// cleanName 去掉路径成分、引号和换行，避免破坏 Content-Disposition 头
func cleanName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r == '"' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, name)
	if strings.TrimSpace(name) == "" {
		return "unnamed"
	}
	return name
}

func handleFileUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, appFiles.maxFile+(8<<20))
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		fail(w, 400, "读取上传内容失败: "+err.Error())
		return
	}
	var srcs []*multipart.FileHeader
	if r.MultipartForm != nil {
		for _, key := range []string{"file", "files", "f"} {
			srcs = append(srcs, r.MultipartForm.File[key]...)
		}
	}
	if len(srcs) == 0 {
		fail(w, 400, "没有收到文件")
		return
	}

	out := make([]map[string]any, 0, len(srcs))
	for _, fh := range srcs {
		f, err := fh.Open()
		if err != nil {
			fail(w, 400, "打开临时文件失败: "+err.Error())
			return
		}
		raw, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			fail(w, 400, "读取文件失败: "+err.Error())
			return
		}

		name := cleanName(fh.Filename)
		mimeType := strings.TrimSpace(fh.Header.Get("Content-Type"))
		if mimeType == "" || mimeType == "application/octet-stream" {
			mimeType = guessMime(name, raw)
		}
		bf, err := appFiles.put(name, mimeType, raw)
		if err != nil {
			fail(w, 400, name+"："+err.Error())
			return
		}
		out = append(out, map[string]any{
			"id":    bf.ID,
			"name":  bf.Name,
			"mime":  bf.MIME,
			"size":  bf.Size,
			"token": bf.Token(),
		})
	}
	writeJSON(w, map[string]any{"ok": true, "files": out})
}

func handleFileList(w http.ResponseWriter, r *http.Request) {
	list := appFiles.all()
	out := make([]map[string]any, 0, len(list))
	for _, f := range list {
		out = append(out, map[string]any{
			"id":    f.ID,
			"name":  f.Name,
			"mime":  f.MIME,
			"size":  f.Size,
			"at":    f.At,
			"token": f.Token(),
		})
	}
	writeJSON(w, map[string]any{"ok": true, "files": out})
}

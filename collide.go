package main

import (
	"bytes"
	"strings"
)

// cleanHostList 清洗碰撞用的 Host 列表：支持逗号 / 空格 / 换行分隔，跳过注释行，自动去重
func cleanHostList(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, block := range in {
		// 先按行处理，整行注释或行尾注释都去掉
		for _, line := range strings.Split(strings.ReplaceAll(block, "\r\n", "\n"), "\n") {
			if i := strings.Index(line, "#"); i >= 0 {
				line = line[:i]
			}
			if i := strings.Index(line, "//"); i >= 0 {
				line = line[:i]
			}
			fields := strings.FieldsFunc(line, func(r rune) bool {
				switch r {
				case ',', ' ', '\t', ';':
					return true
				}
				return false
			})
			for _, token := range fields {
				h := strings.TrimSpace(token)
				if h == "" {
					continue
				}
				key := strings.ToLower(h)
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, h)
			}
		}
	}
	return out
}

// hostHeaderOf 取出报文里的 Host 头，作为碰撞基线
func hostHeaderOf(raw string) string {
	m, err := ParseRequest(normalizeCRLF([]byte(raw)))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(m.Get("Host"))
}

// pageTitle 从响应体里提取 <title>，用来判断站点是否不同
func pageTitle(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	if len(body) > 256*1024 {
		body = body[:256*1024]
	}
	i := indexFold(body, "<title")
	if i < 0 {
		return ""
	}
	rest := body[i+len("<title"):]
	j := bytes.IndexByte(rest, '>')
	if j < 0 {
		return ""
	}
	rest = rest[j+1:]
	k := indexFold(rest, "</title>")
	if k < 0 {
		k = len(rest)
	}
	t := strings.Join(strings.Fields(string(rest[:k])), " ")
	if r := []rune(t); len(r) > 120 {
		t = string(r[:120]) + "…"
	}
	return t
}

// indexFold ASCII 大小写不敏感的子串查找（比 ToLower 安全，不会改动非 ASCII 字节）
func indexFold(b []byte, needle string) int {
	n := len(needle)
	if n == 0 || len(b) < n {
		return -1
	}
	for i := 0; i+n <= len(b); i++ {
		ok := true
		for j := 0; j < n; j++ {
			c, d := b[i+j], needle[j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if d >= 'A' && d <= 'Z' {
				d += 'a' - 'A'
			}
			if c != d {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ======================= 请求 / 响应 =======================

type CryptoReq struct {
	Op    string `json:"op"`
	Input string `json:"input"`
	Key   string `json:"key"`
	IV    string `json:"iv"`
	Fmt   string `json:"fmt"` // 密文表示：base64 / hex
}

type CryptoRes struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
	Len    int    `json:"len"`
}

func cryptErr(format string, a ...any) CryptoRes {
	return CryptoRes{OK: false, Error: fmt.Sprintf(format, a...)}
}

// ======================= 入口 =======================

func RunCrypto(req CryptoReq) CryptoRes {
	in := req.Input
	switch req.Op {

	// ---------- URL ----------
	case "url.encode":
		return okRes(escapeURL(in, 0), "空格编码为 +，保留 -_.~")
	case "url.encodeStrict":
		return okRes(escapeURL(in, 1), "每个字节都强制编码为 %XX（含字母数字）")
	case "url.encodeComponent":
		return okRes(escapeURL(in, 2), "按 encodeURIComponent 规则，空格为 %20")
	case "url.decode":
		s, err := unescapeURL(in)
		if err != nil {
			return cryptErr("URL 解码失败：%s", err)
		}
		return okRes(s, "")

	// ---------- Base64 ----------
	case "b64.encode":
		return okRes(base64.StdEncoding.EncodeToString([]byte(in)), "")
	case "b64.decode":
		b, err := decodeB64(in, base64.StdEncoding)
		if err != nil {
			return cryptErr("Base64 解码失败：%s", err)
		}
		return textRes(b)
	case "b64url.encode":
		return okRes(base64.URLEncoding.EncodeToString([]byte(in)), "URL-safe，含 = 填充")
	case "b64url.decode":
		b, err := decodeB64(in, base64.URLEncoding)
		if err != nil {
			return cryptErr("Base64URL 解码失败：%s", err)
		}
		return textRes(b)

	// ---------- Hex / Base32 ----------
	case "hex.encode":
		return okRes(strings.ToUpper(hex.EncodeToString([]byte(in))), "")
	case "hex.encodeLower":
		return okRes(hex.EncodeToString([]byte(in)), "")
	case "hex.decode":
		b, err := hex.DecodeString(stripSpace(in))
		if err != nil {
			return cryptErr("Hex 解码失败：%s", err)
		}
		return textRes(b)
	case "base32.encode":
		return okRes(base32.StdEncoding.EncodeToString([]byte(in)), "")
	case "base32.decode":
		b, err := base32.StdEncoding.DecodeString(strings.ToUpper(stripSpace(in)))
		if err != nil {
			return cryptErr("Base32 解码失败：%s", err)
		}
		return textRes(b)

	// ---------- HTML / Unicode / JSON ----------
	case "html.encode":
		return okRes(htmlEncode(in), "")
	case "html.decode":
		return okRes(htmlDecode(in), "")
	case "unicode.encode":
		return okRes(unicodeEncode(in), "")
	case "unicode.decode":
		return okRes(unicodeDecode(in), "")
	case "json.escape":
		b, _ := json.Marshal(in)
		s := string(b)
		return okRes(s[1:len(s)-1], "结果不含首尾引号")
	case "json.unescape":
		s, err := jsonUnescape(in)
		if err != nil {
			return cryptErr("JSON 反转义失败：%s", err)
		}
		return okRes(s, "")

	// ---------- 全角 ----------
	case "fullwidth.encode":
		return okRes(fullwidthEncode(in), "")
	case "fullwidth.decode":
		return okRes(fullwidthDecode(in), "")

	// ---------- Gzip ----------
	case "gzip.encode":
		b, err := gzipBytes([]byte(in))
		if err != nil {
			return cryptErr("Gzip 压缩失败：%s", err)
		}
		return okRes(base64.StdEncoding.EncodeToString(b), fmt.Sprintf("%d 字节 → %d 字节（Base64）", len(in), len(b)))
	case "gzip.decode":
		raw, err := decodeB64(in, base64.StdEncoding)
		if err != nil {
			return cryptErr("Base64 解码失败：%s", err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return cryptErr("不是合法的 Gzip 数据：%s", err)
		}
		defer zr.Close()
		out, err := io.ReadAll(io.LimitReader(zr, 32<<20))
		if err != nil {
			return cryptErr("解压失败：%s", err)
		}
		return textRes(out)

	// ---------- 哈希 ----------
	case "hash.md5":
		s := md5.Sum([]byte(in))
		return okRes(hex.EncodeToString(s[:]), "32 位小写")
	case "hash.sha1":
		s := sha1.Sum([]byte(in))
		return okRes(hex.EncodeToString(s[:]), "40 位")
	case "hash.sha256":
		s := sha256.Sum256([]byte(in))
		return okRes(hex.EncodeToString(s[:]), "64 位")
	case "hash.sha512":
		s := sha512.Sum512([]byte(in))
		return okRes(hex.EncodeToString(s[:]), "128 位")
	case "hash.crc32":
		v := crc32.ChecksumIEEE([]byte(in))
		return okRes(fmt.Sprintf("%08x", v), "CRC32/IEEE")

	// ---------- HMAC ----------
	case "hmac.md5":
		return hmacHex(md5.New, in, req.Key)
	case "hmac.sha1":
		return hmacHex(sha1.New, in, req.Key)
	case "hmac.sha256":
		return hmacHex(sha256.New, in, req.Key)

	// ---------- 对称加密 ----------
	case "aes.cbc.enc", "aes.cbc.dec", "aes.ecb.enc", "aes.ecb.dec",
		"aes.ctr.enc", "aes.ctr.dec", "aes.gcm.enc", "aes.gcm.dec",
		"des.cbc.enc", "des.cbc.dec", "3des.cbc.enc", "3des.cbc.dec",
		"rc4", "rc4.enc", "rc4.dec", "xor", "xor.enc", "xor.dec":
		return runCipher(req)

	// ---------- JWT ----------
	case "jwt.decode":
		return jwtDecode(in)
	}
	return cryptErr("不支持的操作：%s", req.Op)
}

func okRes(out, note string) CryptoRes {
	return CryptoRes{OK: true, Output: out, Note: note, Len: utf8.RuneCountInString(out)}
}

func textRes(b []byte) CryptoRes {
	if !utf8.Valid(b) {
		return CryptoRes{OK: true, Output: hex.EncodeToString(b), Len: len(b),
			Note: "结果不是合法 UTF-8，已按 Hex 展示"}
	}
	return CryptoRes{OK: true, Output: string(b), Len: utf8.RuneCountInString(string(b))}
}

func stripSpace(s string) string {
	return strings.NewReplacer(" ", "", "\n", "", "\r", "", "\t", "").Replace(s)
}

// ======================= URL =======================

// mode 0 标准（空格 +）1 强制全编码 2 component（空格 %20）
func escapeURL(s string, mode int) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch mode {
		case 1:
			fmt.Fprintf(&sb, "%%%02X", c)
			continue
		case 2:
			if isComponentSafe(c) {
				sb.WriteByte(c)
				continue
			}
			fmt.Fprintf(&sb, "%%%02X", c)
			continue
		}
		// 标准 query escape
		switch {
		case c == ' ':
			sb.WriteByte('+')
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'),
			c == '-', c == '_', c == '.', c == '~':
			sb.WriteByte(c)
		default:
			fmt.Fprintf(&sb, "%%%02X", c)
		}
	}
	return sb.String()
}

func isComponentSafe(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '-', '_', '.', '!', '~', '*', '\'', '(', ')':
		return true
	}
	return false
}

func unescapeURL(s string) (string, error) {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' {
			if i+2 >= len(s) {
				return "", fmt.Errorf("位置 %d 处的 %% 后不足两位", i)
			}
			v, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil {
				return "", fmt.Errorf("位置 %d 处的 %% 后不是合法十六进制", i)
			}
			sb.WriteByte(byte(v))
			i += 2
			continue
		}
		if c == '+' {
			sb.WriteByte(' ')
			continue
		}
		sb.WriteByte(c)
	}
	return sb.String(), nil
}

// ======================= HTML =======================

var htmlNamed = map[string]string{
	"amp": "&", "lt": "<", "gt": ">", "quot": "\"", "apos": "'", "nbsp": " ",
	"copy": "©", "reg": "®", "trade": "™", "hellip": "…", "mdash": "—", "ndash": "–",
	"laquo": "«", "raquo": "»", "middot": "·", "times": "×", "divide": "÷", "deg": "°",
}

func htmlEncode(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			sb.WriteString("&amp;")
		case '<':
			sb.WriteString("&lt;")
		case '>':
			sb.WriteString("&gt;")
		case '"':
			sb.WriteString("&quot;")
		case '\'':
			sb.WriteString("&#39;")
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func htmlDecode(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '&' {
			sb.WriteByte(s[i])
			i++
			continue
		}
		end := strings.IndexByte(s[i:], ';')
		if end < 0 || end > 12 {
			sb.WriteByte(s[i])
			i++
			continue
		}
		ent := s[i+1 : i+end]
		i += end + 1
		if strings.HasPrefix(ent, "#x") || strings.HasPrefix(ent, "#X") {
			if v, err := strconv.ParseUint(ent[2:], 16, 32); err == nil {
				sb.WriteRune(rune(v))
				continue
			}
		} else if strings.HasPrefix(ent, "#") {
			if v, err := strconv.ParseUint(ent[1:], 10, 32); err == nil {
				sb.WriteRune(rune(v))
				continue
			}
		} else if v, ok := htmlNamed[strings.ToLower(ent)]; ok {
			sb.WriteString(v)
			continue
		}
		sb.WriteString("&" + ent + ";")
	}
	return sb.String()
}

// ======================= Unicode 转义 =======================

// unicodeEncode 全量转义：所有字符都变成 \uXXXX，ASCII 也不放过，
// 这样对纯英文也一定有变化，且能和 unicodeDecode 严格互逆
func unicodeEncode(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			if r > 0xFFFF {
				v := r - 0x10000
				fmt.Fprintf(&sb, `\u%04X\u%04X`, 0xD800+(v>>10), 0xDC00+(v&0x3FF))
				continue
			}
			fmt.Fprintf(&sb, `\u%04X`, r)
		}
	}
	return sb.String()
}

func unicodeDecode(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); {
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, `\\`):
			sb.WriteByte('\\')
			i += 2
			continue
		case strings.HasPrefix(rest, `\n`):
			sb.WriteByte('\n')
			i += 2
			continue
		case strings.HasPrefix(rest, `\r`):
			sb.WriteByte('\r')
			i += 2
			continue
		case strings.HasPrefix(rest, `\t`):
			sb.WriteByte('\t')
			i += 2
			continue
		case strings.HasPrefix(rest, `\u{`):
			if end := strings.IndexByte(rest, '}'); end > 3 {
				if v, err := strconv.ParseUint(rest[3:end], 16, 32); err == nil {
					sb.WriteRune(rune(v))
					i += end + 1
					continue
				}
			}
		case strings.HasPrefix(rest, `\U`) && len(rest) >= 10:
			// \U0001F600 这种 8 位写法
			if v, err := strconv.ParseUint(rest[2:10], 16, 32); err == nil {
				sb.WriteRune(rune(v))
				i += 10
				continue
			}
			fallthrough
		case len(rest) >= 6 && (strings.HasPrefix(rest, `\u`) || strings.HasPrefix(rest, `\U`) || strings.HasPrefix(rest, "%u") || strings.HasPrefix(rest, "%U")):
			if v, err := strconv.ParseUint(rest[2:6], 16, 32); err == nil {
				r := rune(v)
				i += 6
				// 代理对
				if r >= 0xD800 && r <= 0xDBFF && i+6 <= len(s) {
					nxt := s[i:]
					if strings.HasPrefix(nxt, `\u`) || strings.HasPrefix(nxt, "%u") {
						if lo, err := strconv.ParseUint(nxt[2:6], 16, 32); err == nil && lo >= 0xDC00 && lo <= 0xDFFF {
							r = ((r - 0xD800) << 10) + (rune(lo) - 0xDC00) + 0x10000
							i += 6
						}
					}
				}
				sb.WriteRune(r)
				continue
			}
		}
		sb.WriteByte(s[i])
		i++
	}
	return sb.String()
}

func jsonUnescape(s string) (string, error) {
	quoted := `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	// 先尝试原样，失败再按已含引号处理
	if v, err := strconv.Unquote(quoted); err == nil {
		return v, nil
	}
	return strconv.Unquote(`"` + s + `"`)
}

// ======================= 全角 =======================

func fullwidthEncode(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			sb.WriteRune('\u3000')
		case r >= 0x21 && r <= 0x7E:
			sb.WriteRune(r + 0xFEE0)
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func fullwidthDecode(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == '\u3000':
			sb.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			sb.WriteRune(r - 0xFEE0)
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// ======================= 压缩 / 哈希 =======================

func gzipBytes(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func hmacHex(newHash func() hash.Hash, in, key string) CryptoRes {
	if key == "" {
		return cryptErr("HMAC 需要填写密钥")
	}
	m := hmac.New(newHash, []byte(key))
	m.Write([]byte(in))
	return okRes(hex.EncodeToString(m.Sum(nil)), "密钥长度 "+strconv.Itoa(len(key))+" 字节")
}

func decodeB64(s string, enc *base64.Encoding) ([]byte, error) {
	s = stripSpace(s)
	if b, err := enc.DecodeString(s); err == nil {
		return b, nil
	}
	// 兼容缺省填充 / URL-safe
	raw := strings.NewReplacer("-", "+", "_", "/").Replace(s)
	if m := len(raw) % 4; m != 0 {
		raw += strings.Repeat("=", 4-m)
	}
	return base64.StdEncoding.DecodeString(raw)
}

// ======================= 对称加密 =======================

func runCipher(req CryptoReq) CryptoRes {
	// 没有 .dec 后缀的一律按“加密/正向”处理，rc4 与 xor 两个裸操作也能单独用
	enc := !strings.HasSuffix(req.Op, ".dec")
	parts := strings.Split(req.Op, ".")
	algo := parts[0]
	mode := ""
	if len(parts) > 1 {
		mode = parts[1]
	}
	fmtName := req.Fmt
	if fmtName == "" {
		fmtName = "base64"
	}
	decodeFmt := func(s string) ([]byte, error) {
		if fmtName == "hex" {
			return hex.DecodeString(stripSpace(s))
		}
		return decodeB64(s, base64.StdEncoding)
	}
	encodeFmt := func(b []byte) string {
		if fmtName == "hex" {
			return hex.EncodeToString(b)
		}
		return base64.StdEncoding.EncodeToString(b)
	}

	key := []byte(req.Key)
	if len(key) == 0 {
		return cryptErr("请填写密钥")
	}

	var out []byte
	var err error
	var note string

	switch algo {
	case "aes", "des", "3des":
		if len(req.Input) == 0 {
			return cryptErr("输入为空")
		}
		var k []byte
		var derived bool
		switch algo {
		case "aes":
			k, derived = aesKey(key)
		case "des":
			k = deriveKey(key, 8)
			derived = len(key) != 8
		case "3des":
			k = deriveKey(key, 24)
			derived = len(key) != 24
		}
		if derived {
			note = "密钥长度不符合要求，已用 SHA-256 派生"
		}
		if enc {
			out, err = blockEncrypt(algo, mode, []byte(req.Input), k, req.IV)
		} else {
			raw, e := decodeFmt(req.Input)
			if e != nil {
				return cryptErr("密文不是合法的 %s：%s", strings.ToUpper(fmtName), e)
			}
			out, err = blockDecrypt(algo, mode, raw, k, req.IV)
		}
		if err != nil {
			return cryptErr("%s", err.Error())
		}
		if enc {
			return okRes(encodeFmt(out), joinNote(note, fmt.Sprintf("密文 %d 字节，%s 编码", len(out), fmtName)))
		}
		return textResNote(out, note)

	case "rc4":
		c, e := rc4.NewCipher(key)
		if e != nil {
			return cryptErr("RC4 初始化失败：%s", e)
		}
		var b []byte
		if enc {
			b = []byte(req.Input)
		} else {
			raw, e := decodeFmt(req.Input)
			if e != nil {
				return cryptErr("密文格式错误：%s", e)
			}
			b = raw
		}
		out = make([]byte, len(b))
		c.XORKeyStream(out, b)
		if enc {
			return okRes(encodeFmt(out), "RC4 加密，密文按 "+fmtName+" 输出")
		}
		return textRes(out)

	case "xor":
		var b []byte
		if enc {
			b = []byte(req.Input)
		} else {
			raw, e := decodeFmt(req.Input)
			if e != nil {
				return cryptErr("密文格式错误：%s", e)
			}
			b = raw
		}
		out = make([]byte, len(b))
		for i := range b {
			out[i] = b[i] ^ key[i%len(key)]
		}
		if enc {
			return okRes(encodeFmt(out), "异或密钥循环使用")
		}
		return textRes(out)
	}
	return cryptErr("不支持的算法：%s", req.Op)
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "；" + b
}

func textResNote(b []byte, note string) CryptoRes {
	if !utf8.Valid(b) {
		return CryptoRes{OK: true, Output: hex.EncodeToString(b), Len: len(b),
			Note: joinNote(note, "结果不是合法 UTF-8，已按 Hex 展示")}
	}
	return CryptoRes{OK: true, Output: string(b), Len: utf8.RuneCountInString(string(b)), Note: note}
}

func aesKey(key []byte) ([]byte, bool) {
	switch len(key) {
	case 16, 24, 32:
		return key, false
	}
	sum := sha256.Sum256(key)
	return sum[:], true
}

func deriveKey(key []byte, n int) []byte {
	if len(key) == n {
		return key
	}
	sum := sha256.Sum256(key)
	out := make([]byte, n)
	copy(out, sum[:])
	return out
}

func ivBytes(iv string, size int) []byte {
	if iv == "" {
		return make([]byte, size)
	}
	if len(iv) == size {
		return []byte(iv)
	}
	sum := sha256.Sum256([]byte(iv))
	out := make([]byte, size)
	copy(out, sum[:])
	return out
}

func pkcs7Pad(b []byte, size int) []byte {
	n := size - len(b)%size
	return append(b, bytes.Repeat([]byte{byte(n)}, n)...)
}

func pkcs7Unpad(b []byte, size int) ([]byte, error) {
	if len(b) == 0 || len(b)%size != 0 {
		return nil, errors.New("密文长度不是分组长度的整数倍，密钥或填充可能不对")
	}
	n := int(b[len(b)-1])
	if n == 0 || n > size || n > len(b) {
		return nil, errors.New("PKCS7 填充无效，密钥或 IV 可能不对")
	}
	return b[:len(b)-n], nil
}

func newBlock(algo string, key []byte) (cipher.Block, error) {
	switch algo {
	case "aes":
		return aes.NewCipher(key)
	case "des":
		return des.NewCipher(key)
	case "3des":
		return des.NewTripleDESCipher(key)
	}
	return nil, fmt.Errorf("不支持的算法 %s", algo)
}

func blockEncrypt(algo, mode string, plain, key []byte, iv string) ([]byte, error) {
	block, err := newBlock(algo, key)
	if err != nil {
		return nil, err
	}
	bs := block.BlockSize()
	switch mode {
	case "cbc":
		out := pkcs7Pad(append([]byte(nil), plain...), bs)
		cipher.NewCBCEncrypter(block, ivBytes(iv, bs)).CryptBlocks(out, out)
		return out, nil
	case "ecb":
		out := pkcs7Pad(append([]byte(nil), plain...), bs)
		for i := 0; i < len(out); i += bs {
			block.Encrypt(out[i:i+bs], out[i:i+bs])
		}
		return out, nil
	case "ctr":
		out := make([]byte, len(plain))
		cipher.NewCTR(block, ivBytes(iv, bs)).XORKeyStream(out, plain)
		return out, nil
	case "gcm":
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		nonce := ivBytes(iv, aead.NonceSize())
		if iv == "" {
			nonce = make([]byte, aead.NonceSize())
			for i := range nonce {
				nonce[i] = byte(i + 1)
			}
		}
		return aead.Seal(nonce, nonce, plain, nil), nil
	}
	return nil, fmt.Errorf("不支持的模式 %s", mode)
}

func blockDecrypt(algo, mode string, data, key []byte, iv string) ([]byte, error) {
	block, err := newBlock(algo, key)
	if err != nil {
		return nil, err
	}
	bs := block.BlockSize()
	switch mode {
	case "cbc":
		if len(data) == 0 || len(data)%bs != 0 {
			return nil, errors.New("密文长度不是分组长度的整数倍")
		}
		out := append([]byte(nil), data...)
		cipher.NewCBCDecrypter(block, ivBytes(iv, bs)).CryptBlocks(out, out)
		return pkcs7Unpad(out, bs)
	case "ecb":
		if len(data) == 0 || len(data)%bs != 0 {
			return nil, errors.New("密文长度不是分组长度的整数倍")
		}
		out := append([]byte(nil), data...)
		for i := 0; i < len(out); i += bs {
			block.Decrypt(out[i:i+bs], out[i:i+bs])
		}
		return pkcs7Unpad(out, bs)
	case "ctr":
		out := make([]byte, len(data))
		cipher.NewCTR(block, ivBytes(iv, bs)).XORKeyStream(out, data)
		return out, nil
	case "gcm":
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		if len(data) < aead.NonceSize() {
			return nil, errors.New("密文太短，缺少 nonce")
		}
		nonce := data[:aead.NonceSize()]
		return aead.Open(nil, nonce, data[aead.NonceSize():], nil)
	}
	return nil, fmt.Errorf("不支持的模式 %s", mode)
}

// ======================= JWT =======================

func jwtDecode(token string) CryptoRes {
	token = strings.TrimSpace(token)
	token = strings.TrimPrefix(token, "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return cryptErr("不是合法的 JWT（应形如 header.payload.signature）")
	}
	dec := func(s string) (string, error) {
		b, err := decodeB64(s, base64.RawURLEncoding)
		if err != nil {
			return "", err
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return string(b), nil
		}
		pretty, _ := json.MarshalIndent(v, "", "  ")
		return string(pretty), nil
	}
	var sb strings.Builder
	head, err := dec(parts[0])
	if err != nil {
		return cryptErr("Header 解码失败：%s", err)
	}
	body, err := dec(parts[1])
	if err != nil {
		return cryptErr("Payload 解码失败：%s", err)
	}
	sb.WriteString("// Header\n" + head + "\n\n// Payload\n" + body)
	if len(parts) > 2 {
		sig, _ := decodeB64(parts[2], base64.RawURLEncoding)
		sb.WriteString("\n\n// Signature（" + strconv.Itoa(len(sig)) + " 字节）\n" + hex.EncodeToString(sig))
	}
	return okRes(sb.String(), "仅解码，不校验签名")
}

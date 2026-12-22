package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseProxyListSample(t *testing.T) {
	text := `延时-------IP----------------归属地---------
544844900 198.51.100.10:1080 示例地区 示例运营商
608361800 198.51.100.11:49158 示例地区 示例运营商
618765700 198.51.100.12:5000 示例地区 示例运营商
626268900 198.51.100.13:9000 示例地区 示例运营商
730187600 198.51.100.14:9001 示例地区 示例运营商
730206700 198.51.100.15:5000 示例地区 示例运营商
770322800 198.51.100.16:2222 示例地区 示例运营商
801414900 198.51.100.17:1080 示例地区 示例运营商
socks5h://user:pass@203.0.113.20:213`
	items, ignored := ParseProxyList(text, "socks5")
	if len(items) != 9 {
		t.Fatalf("want 9 proxies, got %d (ignored=%d)", len(items), ignored)
	}
	if ignored != 1 {
		t.Fatalf("want 1 ignored header line, got %d", ignored)
	}
	first := items[0]
	if first.Host != "198.51.100.10" || first.Port != 1080 || first.Type != "socks5" || first.DelayMs != 545 || first.Label != "示例地区 示例运营商" {
		t.Fatalf("first proxy mismatch: %+v", first)
	}
	last := items[8]
	if last.Type != "socks5" || last.Host != "203.0.113.20" || last.Port != 213 || last.User != "user" || last.Pass != "pass" {
		t.Fatalf("last proxy mismatch: %+v", last)
	}
	if items[1].DelayMs != 608 || items[1].Label != "示例地区 示例运营商" {
		t.Fatalf("second proxy meta mismatch: %+v", items[1])
	}
	// 带协议前缀的默认类型应覆盖
	items2, _ := ParseProxyList("http://1.2.3.4:8080 100ms 美国\n5.6.7.8:3128", "socks4")
	if len(items2) != 2 || items2[0].Type != "http" || items2[0].DelayMs != 100 || items2[0].Label != "美国" || items2[1].Type != "socks4" {
		t.Fatalf("scheme/default type parse mismatch: %+v", items2)
	}
}

func TestPoolRotationAndFailover(t *testing.T) {
	up := NewUpstreamPool()
	up.Mode, up.Every = "rotate", 2
	up.Proxies = []*UpstreamProxy{
		{ID: "a", Type: "http", Host: "1.1.1.1", Port: 1, Enabled: true},
		{ID: "b", Type: "http", Host: "1.1.1.2", Port: 2, Enabled: true},
		{ID: "c", Type: "http", Host: "1.1.1.3", Port: 3, Enabled: true},
	}
	seq := make([]string, 0, 7)
	for i := 0; i < 7; i++ {
		p := up.Next(nil)
		if p == nil {
			t.Fatal("Next returned nil")
		}
		seq = append(seq, p.ID)
	}
	if got := strings.Join(seq, ","); got != "a,a,b,b,c,c,a" {
		t.Fatalf("rotate every=2 sequence got %s", got)
	}
	// fixed 模式固定当前不轮换
	up.Configure("fixed", 0)
	for i := 0; i < 4; i++ {
		p := up.Next(nil)
		if p.ID != "a" {
			t.Fatalf("fixed mode rotated to %s", p.ID)
		}
	}
	// 失败自动切换：选中 a 失败后，带 exclude 重试应切到 b
	up.ReportFail(up.Proxies[0], fmt.Errorf("boom"))
	if p := up.Next(map[string]bool{"a": true}); p == nil || p.ID != "b" {
		t.Fatalf("failover retry should pick b, got %+v", p)
	}
	// 停用后不再被选中
	up.SetEnabled("b", false)
	up.Configure("rotate", 1)
	for i := 0; i < 6; i++ {
		p := up.Next(nil)
		if p == nil || p.ID == "b" {
			t.Fatalf("disabled proxy selected: %+v", p)
		}
	}
	// 批量开关只影响指定类型
	up.Proxies = append(up.Proxies, &UpstreamProxy{ID: "d", Type: "socks5", Host: "1.1.1.4", Port: 4, Enabled: true})
	up.BatchEnable("http", false)
	if up.EnabledCount() != 1 {
		t.Fatalf("batch disable http, enabled=%d", up.EnabledCount())
	}
}

func TestPoolImportPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream_pool.json")
	up := NewUpstreamPool()
	up.Load(path)
	text := "544844900 198.51.100.10:1080 示例地区 示例运营商\nsocks5h://user:pass@203.0.113.20:213\n"
	r := up.ImportText(text, "socks5")
	if r["added"].(int) != 2 {
		t.Fatalf("import added=%v", r["added"])
	}
	r = up.ImportText(text, "socks5")
	if r["updated"].(int) != 0 || r["skipped"].(int) != 2 {
		t.Fatalf("re-import should skip duplicates: %+v", r)
	}
	up.Configure("fixed", 9)
	up.SetEnabled("pbad", false)
	up2 := NewUpstreamPool()
	up2.Load(path)
	if len(up2.Proxies) != 2 || up2.Mode != "fixed" || up2.Every != 9 {
		t.Fatalf("reload mismatch: proxies=%d mode=%s every=%d", len(up2.Proxies), up2.Mode, up2.Every)
	}
	if up2.Proxies[1].User != "user" || up2.Proxies[1].Pass != "pass" || up2.Proxies[1].Type != "socks5" {
		t.Fatalf("reload auth mismatch: %+v", up2.Proxies[1])
	}
}

// ---------------- 测试用本地代理 / 目标服务器 ----------------

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func pipeConns(a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
}

func splitHostPort(t *testing.T, hp string) (string, uint16) {
	t.Helper()
	h, p, err := net.SplitHostPort(hp)
	if err != nil {
		t.Fatal(err)
	}
	var n uint16
	fmt.Sscanf(p, "%d", &n)
	return h, n
}

// startHTTPProxy 启动本地 HTTP 代理（plain 或 TLS 包装），模式：http 代理（支持 CONNECT 与 absolute-form）
func startHTTPProxy(t *testing.T, useTLS bool, auth string) (addr string, cleanup func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if useTLS {
		cert := selfSignedCert(t)
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if auth != "" && req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(auth)) {
					_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"x\"\r\nContent-Length: 0\r\n\r\n")
					return
				}
				if req.Method == "CONNECT" {
					target, err := net.DialTimeout("tcp", req.Host, 3*time.Second)
					if err != nil {
						_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
						return
					}
					_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
					// 若 bufio 已缓冲了后续字节（TLS ClientHello 等），先回写
					if br.Buffered() > 0 {
						_, _ = io.CopyN(target, br, int64(br.Buffered()))
					}
					pipeConns(c, target)
					return
				}
				// 普通代理请求必须是 absolute-form
				if !strings.HasPrefix(req.RequestURI, "http://") {
					_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nContent-Length: 5\r\n\r\nproxy")
					return
				}
				req.Header.Del("Proxy-Authorization")
				up, err := net.DialTimeout("tcp", req.URL.Host, 3*time.Second)
				if err != nil {
					_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
					return
				}
				defer up.Close()
				req.RequestURI = ""
				req.Header.Set("Connection", "close")
				if err := req.Write(up); err != nil {
					return
				}
				resp, err := http.ReadResponse(bufio.NewReader(up), req)
				if err != nil {
					return
				}
				_ = resp.Write(c)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

func startSocks4Proxy(t *testing.T, wantUser string) (addr string, cleanup func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				hdr := make([]byte, 8)
				if _, err := io.ReadFull(br, hdr); err != nil {
					return
				}
				if hdr[0] != 4 || hdr[1] != 1 {
					return
				}
				port := binary.BigEndian.Uint16(hdr[2:4])
				ip := net.IPv4(hdr[4], hdr[5], hdr[6], hdr[7]).String()
				user, _ := br.ReadString(0)
				user = strings.TrimSuffix(user, "\x00")
				targetHost := ip
				if ip == "0.0.0.1" {
					d, _ := br.ReadString(0)
					targetHost = strings.TrimSuffix(d, "\x00")
				}
				if wantUser != "" && user != wantUser {
					_, _ = c.Write([]byte{0, 91, 0, 0, 0, 0, 0, 0})
					return
				}
				target, err := net.DialTimeout("tcp", net.JoinHostPort(targetHost, fmt.Sprintf("%d", port)), 3*time.Second)
				if err != nil {
					_, _ = c.Write([]byte{0, 91, 0, 0, 0, 0, 0, 0})
					return
				}
				_, _ = c.Write([]byte{0, 90, 0, 0, 0, 0, 0, 0})
				if br.Buffered() > 0 {
					_, _ = io.CopyN(target, br, int64(br.Buffered()))
				}
				pipeConns(c, target)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

func startSocks5Proxy(t *testing.T, wantUser, wantPass string) (addr string, cleanup func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				head := make([]byte, 2)
				if _, err := io.ReadFull(br, head); err != nil || head[0] != 5 {
					return
				}
				methods := make([]byte, int(head[1]))
				if _, err := io.ReadFull(br, methods); err != nil {
					return
				}
				if wantUser != "" {
					hasUserPass := false
					for _, m := range methods {
						if m == 2 {
							hasUserPass = true
						}
					}
					if !hasUserPass {
						_, _ = c.Write([]byte{5, 0xff})
						return
					}
					_, _ = c.Write([]byte{5, 2})
					ver := make([]byte, 1)
					if _, err := io.ReadFull(br, ver); err != nil || ver[0] != 1 {
						return
					}
					ul := make([]byte, 1)
					if _, err := io.ReadFull(br, ul); err != nil {
						return
					}
					user := make([]byte, int(ul[0]))
					if _, err := io.ReadFull(br, user); err != nil {
						return
					}
					pl := make([]byte, 1)
					if _, err := io.ReadFull(br, pl); err != nil {
						return
					}
					pass := make([]byte, int(pl[0]))
					if _, err := io.ReadFull(br, pass); err != nil {
						return
					}
					if string(user) != wantUser || string(pass) != wantPass {
						_, _ = c.Write([]byte{1, 1})
						return
					}
					_, _ = c.Write([]byte{1, 0})
				} else {
					_, _ = c.Write([]byte{5, 0})
				}
				req := make([]byte, 4)
				if _, err := io.ReadFull(br, req); err != nil || req[0] != 5 || req[1] != 1 {
					return
				}
				var host string
				switch req[3] {
				case 1:
					b := make([]byte, 4)
					if _, err := io.ReadFull(br, b); err != nil {
						return
					}
					host = net.IP(b).String()
				case 3:
					l := make([]byte, 1)
					if _, err := io.ReadFull(br, l); err != nil {
						return
					}
					b := make([]byte, int(l[0]))
					if _, err := io.ReadFull(br, b); err != nil {
						return
					}
					host = string(b)
				case 4:
					b := make([]byte, 16)
					if _, err := io.ReadFull(br, b); err != nil {
						return
					}
					host = net.IP(b).String()
				default:
					return
				}
				pb := make([]byte, 2)
				if _, err := io.ReadFull(br, pb); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(pb)
				target, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)), 3*time.Second)
				if err != nil {
					_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				if br.Buffered() > 0 {
					_, _ = io.CopyN(target, br, int64(br.Buffered()))
				}
				pipeConns(c, target)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestUpstreamProxyProtocols(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("Proxy-Authorization leaked to target")
		}
		_, _ = io.WriteString(w, "hello-http")
	}))
	defer httpTarget.Close()
	httpsTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello-https")
	}))
	defer httpsTarget.Close()
	httpHost := strings.TrimPrefix(httpTarget.URL, "http://")
	httpsHost := strings.TrimPrefix(httpsTarget.URL, "https://")

	cases := []struct {
		name     string
		upstream string
		scheme   string
		host     string
		body     string
		wantErr  bool
	}{
		{"direct-http", "", "http", httpHost, "hello-http", false},
		{"http-proxy-http", "", "http", httpHost, "hello-http", false}, // upstream 在下面填
		{"http-proxy-https", "", "https", httpsHost, "hello-https", false},
		{"https-proxy-http", "", "http", httpHost, "hello-http", false},
		{"https-proxy-https", "", "https", httpsHost, "hello-https", false},
		{"socks4-http", "", "http", httpHost, "hello-http", false},
		{"socks4-https", "", "https", httpsHost, "hello-https", false},
		{"socks5-http", "", "http", httpHost, "hello-http", false},
		{"socks5-https", "", "https", httpsHost, "hello-https", false},
		{"socks5-auth-http", "", "http", httpHost, "hello-http", false},
		{"socks5-auth-bad", "", "http", httpHost, "", true},
	}
	httpProxyAddr, close1 := startHTTPProxy(t, false, "u:p")
	defer close1()
	httpsProxyAddr, close2 := startHTTPProxy(t, true, "")
	defer close2()
	socks4Addr, close3 := startSocks4Proxy(t, "id1")
	defer close3()
	socks5Addr, close4 := startSocks5Proxy(t, "", "")
	defer close4()
	socks5AuthAddr, close5 := startSocks5Proxy(t, "user", "pass")
	defer close5()

	for i := range cases {
		switch cases[i].name {
		case "http-proxy-http", "http-proxy-https":
			cases[i].upstream = "http://u:p@" + httpProxyAddr
		case "https-proxy-http", "https-proxy-https":
			cases[i].upstream = "https://" + httpsProxyAddr
		case "socks4-http", "socks4-https":
			cases[i].upstream = "socks4://id1@" + socks4Addr
		case "socks5-http", "socks5-https":
			cases[i].upstream = "socks5://" + socks5Addr
		case "socks5-auth-http":
			cases[i].upstream = "socks5h://user:pass@" + socks5AuthAddr
		case "socks5-auth-bad":
			cases[i].upstream = "socks5h://aaa:wrong@" + socks5AuthAddr
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf("GET /abc?x=1 HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", tc.host)
			res := DoRequest([]byte(raw), tc.scheme, 5*time.Second, tc.upstream, "")
			if tc.wantErr {
				if res.OK {
					t.Fatalf("expected error, got status %d", res.Status)
				}
				return
			}
			if !res.OK {
				t.Fatalf("request failed: %s", res.Error)
			}
			if res.Status != 200 || string(res.RespBody) != tc.body {
				t.Fatalf("got status=%d body=%q", res.Status, string(res.RespBody))
			}
		})
	}
}

func TestUpstreamPoolFailoverAndDispatch(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "pool-ok")
	}))
	defer httpTarget.Close()
	targetHost := strings.TrimPrefix(httpTarget.URL, "http://")
	proxyAddr, closeProxy := startHTTPProxy(t, false, "")
	defer closeProxy()
	deadAddr := freeAddr(t)

	oldPool, oldProxy := appPool, appProxy
	defer func() { appPool, appProxy = oldPool, oldProxy }()
	up := NewUpstreamPool()
	up.Load(filepath.Join(t.TempDir(), "pool.json"))
	up.Mode, up.Every = "rotate", 1
	up.Proxies = []*UpstreamProxy{
		{ID: "dead", Type: "http", Host: strings.Split(deadAddr, ":")[0], Port: atoiTest(strings.Split(deadAddr, ":")[1]), Enabled: true},
		{ID: "live", Type: "http", Host: strings.Split(proxyAddr, ":")[0], Port: atoiTest(strings.Split(proxyAddr, ":")[1]), Enabled: true},
	}
	appPool = up
	appProxy = NewProxy(nil, NewStore(10))

	raw := fmt.Sprintf("GET /pool HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", targetHost)
	res := DoRequest([]byte(raw), "http", 6*time.Second, appProxy.EffectiveUpstream(), "")
	if !res.OK || string(res.RespBody) != "pool-ok" {
		t.Fatalf("pool dispatch failed: ok=%v err=%s body=%q", res.OK, res.Error, string(res.RespBody))
	}
	st := up.State()
	if st["enabled"].(int) != 2 {
		t.Fatalf("state enabled=%v", st["enabled"])
	}
	active, _ := st["active"].(map[string]any)
	if active == nil || active["id"] != "live" {
		t.Fatalf("expected live active after failover, got %+v", st["active"])
	}
	// 停用全部后回落直连
	up.BatchEnable("all", false)
	if appProxy.EffectiveUpstream() != "" {
		t.Fatalf("all disabled should direct connect, got %q", appProxy.EffectiveUpstream())
	}
}

func atoiTest(s string) int {
	var n int
	fmt.Sscanf(s, "%d", &n)
	return n
}

func TestPoolVerifyAndPrune(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()
	targetHost := strings.TrimPrefix(target.URL, "http://")

	httpAddr, closeHTTP := startHTTPProxy(t, false, "")
	defer closeHTTP()
	socksAddr, closeSocks := startSocks5Proxy(t, "", "")
	defer closeSocks()
	deadAddr := freeAddr(t)

	path := filepath.Join(t.TempDir(), "pool.json")
	up := NewUpstreamPool()
	up.Load(path)
	hostOf := func(addr string) (string, int) {
		h, p := splitHostPort(t, addr)
		return h, int(p)
	}
	hh, hp := hostOf(httpAddr)
	sh, sp := hostOf(socksAddr)
	dh, dp := hostOf(deadAddr)
	up.Proxies = []*UpstreamProxy{
		{ID: "http-live", Type: "http", Host: hh, Port: hp, Enabled: true},
		{ID: "socks-live", Type: "socks5", Host: sh, Port: sp, Enabled: true},
		{ID: "dead-http", Type: "http", Host: dh, Port: dp, Enabled: true},
		{ID: "dead-s5", Type: "socks5", Host: dh, Port: dp, Enabled: true},
	}
	res := up.verifyAll("all", 2*time.Second, targetHost)
	if res["verified"].(int) != 4 || res["passed"].(int) != 2 || res["failed"].(int) != 2 {
		t.Fatalf("verify result mismatch: %+v", res)
	}
	if res["disabled"].(int) != 2 {
		t.Fatalf("failed proxies should be disabled: %+v", res)
	}
	for _, p := range up.Proxies {
		switch p.ID {
		case "http-live", "socks-live":
			if !p.Enabled || p.Invalid || p.VerifyError != "" {
				t.Fatalf("live proxy marked bad: %+v", p)
			}
		case "dead-http", "dead-s5":
			if p.Enabled || !p.Invalid || p.VerifyError == "" {
				t.Fatalf("dead proxy not disabled/invalid: %+v", p)
			}
		}
	}
	st := up.State()
	if st["invalid"].(int) != 2 || st["enabled"].(int) != 2 {
		t.Fatalf("state invalid/enabled mismatch: invalid=%v enabled=%v", st["invalid"], st["enabled"])
	}

	// 失效标记持久化：重载后仍可一键删除
	up2 := NewUpstreamPool()
	up2.Load(path)
	if !up2.Proxies[2].Invalid || up2.Proxies[2].Enabled {
		t.Fatalf("invalid flag not persisted: %+v", up2.Proxies[2])
	}

	// 按类型删除失效代理：只删 http 的失效项
	if n := up.PruneInvalid("http"); n != 1 {
		t.Fatalf("prune http removed=%d", n)
	}
	if len(up.Proxies) != 3 || up.Proxies[2].ID != "dead-s5" {
		t.Fatalf("prune http left wrong proxies: %+v", up.Proxies)
	}
	if n := up.PruneInvalid("all"); n != 1 {
		t.Fatalf("prune all removed=%d", n)
	}
	if len(up.Proxies) != 2 {
		t.Fatalf("prune all left %d proxies", len(up.Proxies))
	}

	// 再次验证通过的代理会清除失效标记；密码更新也清除失效标记
	up.Proxies[0].Invalid = true
	up.Proxies[0].VerifyError = "old"
	res = up.verifyAll("http", 2*time.Second, targetHost)
	if res["passed"].(int) != 1 || up.Proxies[0].Invalid {
		t.Fatalf("re-verify should clear invalid flag: %+v / %+v", res, up.Proxies[0])
	}
}

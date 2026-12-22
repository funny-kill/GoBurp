package main

import (
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

//go:embed all:web
var webFS embed.FS

// appVersion 会出现在控制台横幅与 MCP 的 serverInfo 里，发版时同步改这里
const appVersion = "1.4.0"

var (
	dataDir  string
	appCA    *CA
	appStore *Store
	appProxy *Proxy
	appPort  int
)

func main() {
	port := flag.Int("port", 8899, "控制台监听端口（被占用会自动顺延）")
	noBrowser := flag.Bool("no-browser", false, "启动后不自动打开浏览器")
	flag.Parse()

	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	dataDir = filepath.Join(home, ".goburp")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	// 日志同时输出到控制台和文件
	if lf, err := os.OpenFile(filepath.Join(dataDir, "goburp.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
		defer lf.Close()
		log.SetOutput(io.MultiWriter(os.Stdout, lf))
	}

	ca, err := LoadOrCreateCA(dataDir)
	if err != nil {
		log.Fatalf("初始化 CA 证书失败: %v", err)
	}
	appCA = ca
	appStore = NewStore(800)
	appPool = NewUpstreamPool()
	appPool.Load(filepath.Join(dataDir, "upstream_pool.json"))
	appProxy = NewProxy(ca, appStore)
	appBreak.Load(filepath.Join(dataDir, "breakpoints.json"))

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("界面资源加载失败: %v", err)
	}
	mux := http.NewServeMux()
	registerAPI(mux)
	// 前端资源随 exe 内嵌，禁用缓存，避免升级后浏览器还跑旧版页面
	mux.Handle("/", noCache(http.FileServer(http.FS(sub))))

	ln, actual, err := listenFree(*port)
	if err != nil {
		log.Fatalf("无法监听端口 %d: %v", *port, err)
	}
	appPort = actual
	url := fmt.Sprintf("http://127.0.0.1:%d/", actual)

	printBanner(url, ca.CertPath)
	if !*noBrowser {
		go openBrowser(url)
	}
	log.Fatal(http.Serve(ln, logRequests(mux)))
}

func printBanner(url, caPath string) {
	fmt.Println()
	fmt.Printf("  ◆  GoBurp v%s —— HTTP 发包 / 抓包工具\n", appVersion)
	fmt.Println("  ────────────────────────────────────────────")
	fmt.Printf("   控制台   %s\n", url)
	fmt.Printf("   MCP      %smcp   （给其他 Agent 调用）\n", url)
	fmt.Printf("   CA 证书  %s\n", caPath)
	fmt.Printf("   数据目录 %s\n", dataDir)
	fmt.Println("  ────────────────────────────────────────────")
	fmt.Println("   浏览器已自动打开；抓包请在 Proxy 页启动代理")
	fmt.Println("   关闭本窗口即退出程序")
	fmt.Println()
}

func listenFree(prefer int) (net.Listener, int, error) {
	var lastErr error
	for i := 0; i < 30; i++ {
		p := prefer + i
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			return ln, p, nil
		}
		lastErr = err
	}
	return nil, 0, lastErr
}

func openBrowser(u string) {
	time.Sleep(350 * time.Millisecond)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if cmd != nil {
		_ = cmd.Start()
	}
}

// logRequests 记录页面资源请求（跳过前端高频轮询接口），便于排查白屏
func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != "/api/state" && p != "/api/intercept" && p != "/api/breakpoints" {
			log.Printf("REQ %s %s", r.Method, p)
		}
		h.ServeHTTP(w, r)
	})
}

// noCache 给内嵌静态资源加上禁缓存头
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		h.ServeHTTP(w, r)
	})
}

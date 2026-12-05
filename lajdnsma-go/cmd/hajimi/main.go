// HAJIMI 服务命令入口。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	_ "time/tzdata"

	"lajdnsma-go/internal/app"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/embedding"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/logging"
)

// 构建期注入（Dockerfile 通过 -ldflags -X 写入）。
var (
	buildBranch  = "unknown"
	buildCommit  = "unknown"
	buildRepo    = "unknown"
	buildVersion = "dev"
)

func main() {
	var (
		version     = flag.Bool("version", false, "输出构建版本后退出")
		healthcheck = flag.Bool("healthcheck", false, "探测本地 /health 后退出（用于容器 HEALTHCHECK）")
		addr        = flag.String("addr", "", "健康检查目标地址，例如 http://127.0.0.1:7860/health")
		port        = flag.String("port", "", "监听端口（默认取 PORT，缺省 7860）")
		vertexOnly  = flag.Bool("vertex-only", false, "启动独立 Vertex API")
	)
	flag.Parse()

	if *version {
		fmt.Println(buildVersion)
		return
	}
	if *healthcheck {
		os.Exit(runHealthcheck(*addr))
	}

	app.ApplyBuildInfo(buildBranch, buildCommit, buildRepo, buildVersion)

	// 测试专用：把上游地址指向本地假服务器。
	// 未设置时使用官方地址。
	applyUpstreamOverrides()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var handler http.Handler
	var description string
	var application *app.App
	if *vertexOnly {
		handler = app.StartStandaloneVertex(ctx)
		description = "独立 Vertex API"
	} else {
		application = app.New()
		application.StartBackground(ctx)
		app.InitVertex(ctx)
		_, pending := application.ProbeKeys(ctx)
		application.StartDeferredKeyCheck(ctx, pending)
		handler = app.BuildHandler(application)
		description = fmt.Sprintf("网关，AI Studio 密钥 %d 个", application.Keys.Len())
	}

	settings := config.Get()
	listenAddr := resolveAddr(*port)
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		logging.Errorf(ctx, fmt.Sprintf("无法监听 %s: %v", listenAddr, err))
		stop()
		shutdownServer(nil, application)
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		// 不设置 ReadTimeout/WriteTimeout：流式响应（SSE）需要长连接。
		IdleTimeout: 120 * time.Second,
		ErrorLog:    nil,
	}

	logging.Infof(ctx, fmt.Sprintf("启动服务：监听 %s（%s，%s）", listenAddr, runtime.Version(), description))
	if !*vertexOnly {
		go openBrowser(ctx, listener.Addr().String(), settings)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-ctx.Done():
	}
	stop()
	shutdownServer(server, application)
	if serveErr != nil {
		logging.Errorf(context.Background(), fmt.Sprintf("服务异常退出: %v", serveErr))
		os.Exit(1)
	}
}

func shutdownServer(server *http.Server, application *app.App) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if server != nil {
		if err := server.Shutdown(shutdownCtx); err != nil {
			logging.Errorf(context.Background(), fmt.Sprintf("关闭 HTTP 服务失败: %v", err))
			_ = server.Close()
		}
	}
	if application != nil {
		if err := application.WaitBackground(shutdownCtx); err != nil {
			logging.Warnf(context.Background(), fmt.Sprintf("等待后台任务退出失败: %v", err))
		}
	}
	app.Shutdown(shutdownCtx)
	logging.Infof(context.Background(), "服务已停止")
}

// resolveAddr 决定监听地址：显式 -port > PORT 环境变量 > 7860。
func resolveAddr(portFlag string) string {
	port := strings.TrimSpace(portFlag)
	if port == "" {
		port = strings.TrimSpace(os.Getenv("PORT"))
	}
	if port == "" {
		port = "7860"
	}
	if strings.HasPrefix(port, ":") || strings.Contains(port, ":") {
		return port
	}
	host := strings.TrimSpace(os.Getenv("HOST"))
	if host == "" {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), port)
}

// localURL 将通配监听地址转换为本地客户端可连接的地址。
func localURL(addr, path string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr + path
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + path
}

// runHealthcheck 实现容器 HEALTHCHECK：GET /health，2xx 即健康。
func runHealthcheck(addr string) int {
	if addr == "" {
		addr = localURL(resolveAddr(""), "/health")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "healthcheck failed: status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

// openBrowser 在带桌面环境的本地运行时打开面板。
func openBrowser(ctx context.Context, listenAddr string, settings *config.Settings) {
	if runtime.GOOS == "linux" && strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		logging.Infof(ctx, "检测到无 GUI 环境 (缺少 DISPLAY 环境变量)，跳过打开浏览器。")
		return
	}
	path := "/"
	if url := strings.TrimSpace(settings.DashboardURL); url != "" {
		// 与 web.go dashboardPath 的 Trim 语义保持一致（两侧斜杠都裁），
		// 否则 DASHBOARD_URL=/dash/ 时路由注册 /dash 而浏览器打开 /dash/。
		path = "/" + strings.Trim(url, "/")
	}
	target := localURL(listenAddr, path)
	candidates := [][]string{{"xdg-open", target}, {"open", target}}
	if runtime.GOOS == "windows" {
		candidates = [][]string{{"rundll32.exe", "url.dll,FileProtocolHandler", target}}
	}
	for _, cmd := range candidates {
		if _, err := exec.LookPath(cmd[0]); err != nil {
			continue
		}
		logging.Infof(ctx, fmt.Sprintf("找到可用浏览器命令: %s。准备打开 URL...", cmd[0]))
		if err := exec.Command(cmd[0], cmd[1:]...).Run(); err != nil {
			logging.Errorf(ctx, fmt.Sprintf("尝试打开浏览器时发生未知错误: %v", err))
			return
		}
		logging.Infof(ctx, fmt.Sprintf("已发送打开浏览器指令: %s", target))
		return
	}
	logging.Warnf(ctx, "系统中未找到可用的浏览器，跳过自动打开。")
}

// applyUpstreamOverrides 读取 GEMINI_BASE_URL / EMBEDDING_BASE_URL（仅测试用途）。
func applyUpstreamOverrides() {
	if v := strings.TrimSpace(os.Getenv("GEMINI_BASE_URL")); v != "" {
		gemini.BaseURL = v
		logging.Default.Log(context.Background(), logging.Warning, "GEMINI_BASE_URL 已设置：上游地址被覆盖（仅用于测试）")
	}
	if v := strings.TrimSpace(os.Getenv("EMBEDDING_BASE_URL")); v != "" {
		embedding.BaseURL = v
		logging.Default.Log(context.Background(), logging.Warning, "EMBEDDING_BASE_URL 已设置：向量接口上游地址被覆盖（仅用于测试）")
	}
}

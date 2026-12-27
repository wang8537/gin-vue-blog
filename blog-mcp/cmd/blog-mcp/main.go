// blog-mcp 是 gin-vue-blog 的 MCP 服务入口：
//
//	blog-mcp                      # stdio，供 DSH / Claude Desktop 等本地客户端拉起
//	blog-mcp -transport http      # Streamable HTTP，默认监听 127.0.0.1:18960
//
// 配置优先级：命令行 > 环境变量（BLOG_MCP_*）> 配置文件（blog-mcp.yml）> 默认值。
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gin-vue-blog/blog-mcp/internal/blogapi"
	"gin-vue-blog/blog-mcp/internal/config"
	"gin-vue-blog/blog-mcp/internal/mcpserver"
	"gin-vue-blog/blog-mcp/internal/oauthserver"
)

// version 可在构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "blog-mcp:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("blog-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		configPath = fs.String("config", "", "配置文件路径（默认依次查找 blog-mcp.yml、blog-mcp.yaml、../blog-mcp.yml）")
		showVer    = fs.Bool("version", false, "打印版本号后退出")
	)
	// 可被命令行覆盖的配置项，最终都映射到 BLOG_MCP_* 环境变量，再交给 config.Load 统一归一化和校验。
	overrides := []struct {
		flag  string
		env   string
		value string
		usage string
	}{
		{"transport", "BLOG_MCP_TRANSPORT", "", "stdio（默认）或 http / streamable-http"},
		{"listen", "BLOG_MCP_LISTEN", "", "HTTP 监听地址（默认 127.0.0.1:18960）"},
		{"endpoint-path", "BLOG_MCP_ENDPOINT_PATH", "", "HTTP 端点路径（默认 /mcp）"},
		{"api-url", "BLOG_MCP_API_URL", "", "gin-vue-blog 后端地址（默认 http://127.0.0.1:8765）"},
		{"token", "BLOG_MCP_TOKEN", "", "后台 JWT，填了就不再自动登录"},
		{"username", "BLOG_MCP_USERNAME", "", "后台账号（与 password 一起用于自动登录）"},
		{"password", "BLOG_MCP_PASSWORD", "", "后台密码"},
		{"mode", "BLOG_MCP_MODE", "", "readwrite（默认）或 readonly（不注册写工具）"},
		{"http-timeout-seconds", "BLOG_MCP_HTTP_TIMEOUT_SECONDS", "", "请求博客后端的超时秒数（默认 30）"},
		{"auth-token", "BLOG_MCP_AUTH_TOKEN", "", "仅 http/token 模式：客户端需携带的固定 Bearer token"},
		{"auth-mode", "BLOG_MCP_AUTH_MODE", "", "HTTP 鉴权方式：auto（默认，有 auth-token 用 token，否则 OAuth）、oauth、token 或 none"},
		{"public-url", "BLOG_MCP_PUBLIC_URL", "", "OAuth 对外访问的基础 URL（反向代理/自定义域名时配置，例如 https://blog-mcp.example.com）"},
		{"log-file", "BLOG_MCP_LOG_FILE", "", "日志文件路径；留空写 stderr"},
		{"admin-token", "BLOG_MCP_ADMIN_TOKEN", "", "工具管理接口 /admin/api/ 的独立 Bearer token；留空不开放管理接口"},
		{"state-file", "BLOG_MCP_STATE_FILE", "", "工具启停状态文件（默认 blog-mcp-state.json）"},
	}
	valuePtrs := make([]*string, len(overrides))
	for i, o := range overrides {
		valuePtrs[i] = fs.String(o.flag, o.value, o.usage)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVer {
		fmt.Fprintln(stdout, version)
		return nil
	}

	// 只把命令行显式设置的项写进环境变量，避免空默认值覆盖配置文件。
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for i, o := range overrides {
		if set[o.flag] {
			if err := os.Setenv(o.env, *valuePtrs[i]); err != nil {
				return fmt.Errorf("应用命令行参数 -%s: %w", o.flag, err)
			}
		}
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	logger, closeLog, err := newLogger(cfg, stderr)
	if err != nil {
		return err
	}
	defer closeLog()

	logger.Info("blog-mcp 启动", "version", version, "transport", cfg.Transport, "mode", cfg.Mode, "api", cfg.APIURL, "state_file", cfg.StateFile)

	authMode := cfg.EffectiveAuthMode()
	var oauthSrv *oauthserver.Server
	opts := mcpserver.Options{Version: version, Logger: logger, StateFile: cfg.StateFile}
	if authMode == "oauth" {
		oauthSrv = oauthserver.New(cfg, logger)
		opts.ClientForGrant = oauthSrv.ClientForGrant
	}
	client := blogapi.New(cfg, logger)
	server, toolManager, err := mcpserver.NewManaged(client, opts)
	if err != nil {
		return err
	}
	logger.Info("鉴权配置已加载", "auth_mode", authMode)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cfg.Transport {
	case config.TransportHTTP:
		return runHTTP(ctx, cfg, server, toolManager, oauthSrv, logger)
	case config.TransportStdio:
		if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("stdio 服务异常退出: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("不支持的传输方式 %q", cfg.Transport)
	}
}

func newLogger(cfg config.Config, stderr io.Writer) (*slog.Logger, func(), error) {
	if cfg.LogFile == "" {
		return slog.New(slog.NewTextHandler(stderr, nil)), func() {}, nil
	}
	f, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("打开日志文件 %s: %w", cfg.LogFile, err)
	}
	return slog.New(slog.NewTextHandler(f, nil)), func() { _ = f.Close() }, nil
}

func runHTTP(ctx context.Context, cfg config.Config, server *mcp.Server, toolManager *mcpserver.ToolManager, oauthSrv *oauthserver.Server, logger *slog.Logger) error {
	endpoint := cfg.EndpointPath
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)

	mux := http.NewServeMux()
	authMode := cfg.EffectiveAuthMode()
	switch authMode {
	case "oauth":
		if oauthSrv == nil {
			return errors.New("OAuth 模式缺少 OAuth 服务实例")
		}
		oauthSrv.Register(mux)
		mux.Handle(endpoint, toolManager.GuardMCP(oauthSrv.RequireAuth(handler)))
	case "token":
		authToken := strings.TrimSpace(cfg.AuthToken)
		if authToken == "" {
			return errors.New("token 鉴权模式缺少 auth-token")
		}
		mux.Handle(endpoint, toolManager.GuardMCP(bearerAuth(authToken, handler)))
	case "none":
		mux.Handle(endpoint, toolManager.GuardMCP(handler))
		if isLoopbackListen(cfg.Listen) {
			logger.Warn("HTTP 端点未启用鉴权（auth-mode=none），本机任意进程都可以直接调用；建议改为 OAuth 或设置 auth-token", "listen", cfg.Listen)
		} else {
			logger.Warn("HTTP 端点未启用鉴权且监听在非回环地址，任何能访问该端口的人都能调用博客后台；请立即启用 OAuth、设置 auth-token 或改为监听 127.0.0.1", "listen", cfg.Listen)
		}
	default:
		return fmt.Errorf("不支持的鉴权方式 %q", authMode)
	}
	if endpoint != "/healthz" {
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
	}
	if cfg.AdminToken != "" {
		adminHandler := toolManager.AdminHandler(mcpserver.AdminOptions{
			Version:        version,
			Mode:           cfg.Mode,
			ClientEndpoint: cfg.ClientEndpoint(),
			AuthMode:       authMode,
			AuthToken:      cfg.AuthToken,
		})
		mux.Handle("/admin/api/", bearerAuth(cfg.AdminToken, adminHandler))
		logger.Info("MCP 工具管理接口已开放", "path", "/admin/api/", "total", toolManager.Status(version, cfg.Mode).Total)
	} else {
		logger.Info("未配置 admin-token，MCP 工具管理接口未开放")
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", cfg.Listen, err)
	}
	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	logger.Info("blog-mcp HTTP 服务已启动", "addr", ln.Addr().String(), "endpoint", endpoint, "auth", authMode, "mode", cfg.Mode)

	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.Serve(ln) }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("HTTP 服务异常退出: %w", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			_ = httpServer.Close()
			return fmt.Errorf("HTTP 服务关闭超时: %w", err)
		}
		<-errCh
		logger.Info("blog-mcp HTTP 服务已关闭")
		return nil
	}
}

func bearerAuth(token string, next http.Handler) http.Handler {
	expected := []byte(token)
	const prefix = "Bearer "
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if len(header) > len(prefix) && strings.EqualFold(header[:len(prefix)], prefix) &&
			subtle.ConstantTimeCompare([]byte(header[len(prefix):]), expected) == 1 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="blog-mcp"`)
		http.Error(w, "unauthorized: missing or invalid bearer token", http.StatusUnauthorized)
	})
}

func isLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

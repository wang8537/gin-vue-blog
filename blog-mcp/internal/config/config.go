// Package config 加载 blog-mcp 的配置: 支持 YAML 文件、环境变量、命令行参数三级覆盖,
// 优先级为 命令行 > 环境变量 > 配置文件 > 默认值。
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Transport 传输方式。stdio 供 DSH / Claude Desktop 等本地客户端拉起;
// http 为 Streamable HTTP 服务, 供远程或多客户端接入。
type Transport string

const (
	TransportStdio Transport = "stdio"
	TransportHTTP  Transport = "http"
)

// Config 是 blog-mcp 的全部配置。字段对应 YAML 里的 kebab-case 键。
type Config struct {
	// Transport: stdio(默认) | http (也接受 streamable-http)
	Transport Transport `yaml:"transport"`
	// Listen 仅 http 使用, 如 "127.0.0.1:18960"
	Listen string `yaml:"listen"`
	// EndpointPath 仅 http 使用, 默认 "/mcp"
	EndpointPath string `yaml:"endpoint-path"`
	// APIURL 博客后端地址, 如 "http://127.0.0.1:8765"
	APIURL string `yaml:"api-url"`
	// Token 可选。填写后不再自动登录; 为空时用下面的账号密码登录 (mode=readwrite 必须能拿到 token)
	Token string `yaml:"token"`
	// Username / Password 博客后台账号, 用于自动登录拿 JWT
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// Mode: readonly | readwrite, 默认 readwrite(写工具需要 token / 账号)
	Mode string `yaml:"mode"`
	// HTTPTimeoutSeconds 请求博客后端的超时秒数, 默认 30
	HTTPTimeoutSeconds int `yaml:"http-timeout-seconds"`
	// AuthToken 可选。仅 http 传输生效: 客户端需带 Authorization: Bearer <值> 才能调用 http 端点。
	// 仅在 auth-mode=token(或 auto 且填了 auth-token) 时启用静态 Bearer 鉴权。
	AuthToken string `yaml:"auth-token"`
	// AuthMode 控制 HTTP 端点的 MCP 层鉴权: auto(默认) | oauth | token | none。
	// auto 时: 填了 auth-token 走静态 Bearer; 否则 HTTP 走 OAuth 授权服务器, stdio 不鉴权。
	AuthMode string `yaml:"auth-mode"`
	// PublicURL 可选: OAuth issuer / 元数据对外地址(例如反向代理后的 https://blog.example.com)。
	// 留空按请求的 scheme 与 Host 推导。
	PublicURL string `yaml:"public-url"`
	// LogFile 可选。设了就把日志写到文件(而不是 stderr), 避免污染 stdio 的 JSON-RPC 流。
	LogFile string `yaml:"log-file"`
	// AdminToken 可选。设置后开放本机/独立 token 保护的 /admin/api/ 工具管理接口；留空不开放。
	AdminToken string `yaml:"admin-token"`
	// StateFile 是工具启停状态 JSON 文件；默认当前目录 blog-mcp-state.json。
	StateFile string `yaml:"state-file"`
}

// Default 返回默认配置。
func Default() Config {
	return Config{
		Transport:          TransportStdio,
		Listen:             "127.0.0.1:18960",
		EndpointPath:       "/mcp",
		APIURL:             "http://127.0.0.1:8765",
		Mode:               "readwrite",
		HTTPTimeoutSeconds: 30,
		AuthMode:           "auto",
		StateFile:          "blog-mcp-state.json",
	}
}

// Load 读取配置。path 为空时依次尝试环境变量 BLOG_MCP_CONFIG、当前目录 blog-mcp.yml、
// 上级目录 ../blog-mcp.yml(适配从仓库根或 mcp 目录启动)。
func Load(path string) (Config, error) {
	cfg := Default()

	if path == "" {
		path = os.Getenv("BLOG_MCP_CONFIG")
	}
	if path == "" {
		for _, cand := range []string{"blog-mcp.yml", "blog-mcp.yaml", "../blog-mcp.yml", "../blog-mcp.yaml"} {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				path = cand
				break
			}
		}
	}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("读取配置文件 %s: %w", path, err)
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("解析配置文件 %s: %w", path, err)
		}
	}

	if err := applyEnv(&cfg); err != nil {
		return cfg, err
	}
	normalize(&cfg)
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) error {
	// 环境变量优先于文件: 空字符串也视为显式覆盖
	for name, dst := range map[string]*string{
		"BLOG_MCP_TRANSPORT":     (*string)(&cfg.Transport),
		"BLOG_MCP_LISTEN":        &cfg.Listen,
		"BLOG_MCP_ENDPOINT_PATH": &cfg.EndpointPath,
		"BLOG_MCP_API_URL":       &cfg.APIURL,
		"BLOG_MCP_TOKEN":         &cfg.Token,
		"BLOG_MCP_USERNAME":      &cfg.Username,
		"BLOG_MCP_PASSWORD":      &cfg.Password,
		"BLOG_MCP_MODE":          &cfg.Mode,
		"BLOG_MCP_AUTH_TOKEN":    &cfg.AuthToken,
		"BLOG_MCP_AUTH_MODE":     &cfg.AuthMode,
		"BLOG_MCP_PUBLIC_URL":    &cfg.PublicURL,
		"BLOG_MCP_LOG_FILE":      &cfg.LogFile,
		"BLOG_MCP_STATE_FILE":    &cfg.StateFile,
	} {
		if v, ok := os.LookupEnv(name); ok {
			*dst = v
		}
	}
	// docker compose 的 .env.secrets 里管理 token 叫 MCP_ADMIN_TOKEN (与 gvb-server 共用),
	// BLOG_MCP_ADMIN_TOKEN 显式设置时优先。
	if v := os.Getenv("BLOG_MCP_ADMIN_TOKEN"); v != "" {
		cfg.AdminToken = v
	} else if v, ok := os.LookupEnv("MCP_ADMIN_TOKEN"); ok {
		cfg.AdminToken = v
	}
	if v, ok := os.LookupEnv("BLOG_MCP_HTTP_TIMEOUT_SECONDS"); ok && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("BLOG_MCP_HTTP_TIMEOUT_SECONDS=%q 不是整数", v)
		}
		cfg.HTTPTimeoutSeconds = n
	}
	return nil
}

func normalize(cfg *Config) {
	cfg.Transport = Transport(strings.ToLower(strings.TrimSpace(string(cfg.Transport))))
	switch cfg.Transport {
	case "streamable-http", "streamable_http":
		cfg.Transport = TransportHTTP
	}
	if cfg.Transport == "" {
		cfg.Transport = TransportStdio
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode == "" {
		cfg.Mode = "readwrite"
	}
	cfg.AuthMode = strings.ToLower(strings.TrimSpace(cfg.AuthMode))
	if cfg.AuthMode == "" {
		cfg.AuthMode = "auto"
	}
	cfg.APIURL = strings.TrimRight(strings.TrimSpace(cfg.APIURL), "/")
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	cfg.AdminToken = strings.TrimSpace(cfg.AdminToken)
	cfg.StateFile = strings.TrimSpace(cfg.StateFile)
	if cfg.EndpointPath == "" {
		cfg.EndpointPath = "/mcp"
	}
	if !strings.HasPrefix(cfg.EndpointPath, "/") {
		cfg.EndpointPath = "/" + cfg.EndpointPath
	}
	if len(cfg.EndpointPath) > 1 {
		cfg.EndpointPath = strings.TrimRight(cfg.EndpointPath, "/")
	}
	cfg.Listen = strings.TrimSpace(cfg.Listen)
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:18960"
	}
	if cfg.HTTPTimeoutSeconds <= 0 {
		cfg.HTTPTimeoutSeconds = 30
	}
}

// Validate 校验关键字段。
func (c Config) Validate() error {
	switch c.Transport {
	case TransportStdio, TransportHTTP:
	default:
		return fmt.Errorf("transport 只能是 stdio 或 http, 当前为 %q", c.Transport)
	}
	if c.Mode != "readonly" && c.Mode != "readwrite" {
		return fmt.Errorf("mode 只能是 readonly 或 readwrite, 当前为 %q", c.Mode)
	}
	if c.APIURL == "" {
		return errors.New("api-url 不能为空, 例如 http://127.0.0.1:8765")
	}
	if !strings.HasPrefix(c.EndpointPath, "/") || strings.ContainsAny(c.EndpointPath, " \t\r\n?#") || path.Clean(c.EndpointPath) != c.EndpointPath {
		return fmt.Errorf("endpoint-path 必须是以 / 开头的规范 URL 路径且不能含查询串或空白, 当前为 %q", c.EndpointPath)
	}
	switch c.AuthMode {
	case "", "auto", "oauth", "token", "none":
	default:
		return fmt.Errorf("auth-mode 只能是 auto、oauth、token 或 none, 当前为 %q", c.AuthMode)
	}
	effective := c.EffectiveAuthMode()
	if c.AuthMode == "oauth" && c.Transport != TransportHTTP {
		return errors.New("auth-mode=oauth 仅支持 transport=http")
	}
	if c.AuthMode == "token" && strings.TrimSpace(c.AuthToken) == "" {
		return errors.New("auth-mode=token 需要配置 auth-token")
	}
	if c.AuthMode == "oauth" && strings.TrimSpace(c.AuthToken) != "" {
		return errors.New("auth-mode=oauth 不能与 auth-token 同时配置（静态 token 只在 auth-mode=token 或 auto 时生效）")
	}
	if c.Transport == TransportHTTP && effective == "oauth" && (c.EndpointPath == "/oauth" || strings.HasPrefix(c.EndpointPath, "/oauth/") || strings.HasPrefix(c.EndpointPath, "/.well-known/")) {
		return fmt.Errorf("endpoint-path 不能占用 OAuth 内置路由 /oauth/... 或 /.well-known/..., 当前为 %q", c.EndpointPath)
	}
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return fmt.Errorf("public-url 必须是不带路径前缀、查询串或 fragment 的 http(s) 根地址（例如 https://blog.example.com），当前为 %q", c.PublicURL)
		}
	}
	if c.AdminToken != "" && strings.ContainsAny(c.AdminToken, " \t\r\n") {
		return errors.New("admin-token 不能包含空白字符")
	}
	// OAuth 模式下博客后台凭据由用户在授权页登录后按 grant 保存, 不要求配置文件里再有静态凭据。
	if effective == "oauth" {
		return nil
	}
	if c.Token == "" && c.Username == "" {
		return errors.New("需要 token 或 username/password 才能登录博客后台（后台读写接口都要鉴权）")
	}
	if c.Username != "" && c.Password == "" && c.Token == "" {
		return errors.New("配置了 username 但没有 password")
	}
	return nil
}

// ReadOnly 报文只读模式。
func (c Config) ReadOnly() bool { return c.Mode == "readonly" }

// EffectiveAuthMode 把 auto 解析成实际生效的 MCP 层鉴权方式: token | oauth | none。
func (c Config) EffectiveAuthMode() string {
	switch c.AuthMode {
	case "oauth", "token", "none":
		return c.AuthMode
	}
	if strings.TrimSpace(c.AuthToken) != "" {
		return "token"
	}
	if c.Transport == TransportHTTP {
		return "oauth"
	}
	return "none"
}

// ClientEndpoint 返回 HTTP MCP 客户端应连接的完整 URL。
// 配置了 public-url 时以它为准; 否则按监听地址生成, 只监听通配地址时展示本机回环地址。
func (c Config) ClientEndpoint() string {
	if c.PublicURL != "" {
		return c.PublicURL + c.EndpointPath
	}
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return c.EndpointPath
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + c.EndpointPath
}

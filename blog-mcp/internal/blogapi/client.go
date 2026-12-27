// Package blogapi 封装对 gin-vue-blog 后端的 HTTP 调用: 统一处理响应包
// {code,message,data}、JWT 自动登录与过期重登。
package blogapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"gin-vue-blog/blog-mcp/internal/config"
)

// APIError 是博客后端返回的业务错误 (HTTP 200 但 code != 0)。
type APIError struct {
	Code    int
	Message string
	Data    string
}

func (e *APIError) Error() string {
	if e.Data != "" && e.Data != e.Message {
		return fmt.Sprintf("博客后端返回错误 code=%d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("博客后端返回错误 code=%d: %s", e.Code, e.Message)
}

// 与 gin-blog-server/internal/global/result.go 保持一致
const (
	CodeTokenNotExist = 1201
	CodeTokenRuntime  = 1202
	CodeTokenWrong    = 1203
	CodeTokenType     = 1204
	CodeTokenRevoked  = 1210
	CodeLoginLocked   = 1005
	CodeLoginFail     = 1004
	CodeUserDisabled  = 1209
	CodePermission    = 1206
	CodeTooMany       = 1211
)

// Client 是对 gin-vue-blog 后台 API 的轻量客户端。
type Client struct {
	cfg    config.Config
	http   *http.Client
	logger *slog.Logger

	mu      sync.Mutex
	loginMu sync.Mutex
	token   string
}

// New 创建客户端。logger 可为 nil。
func New(cfg config.Config, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		cfg:    cfg,
		logger: logger,
		http: &http.Client{
			Timeout: time.Duration(cfg.HTTPTimeoutSeconds) * time.Second,
		},
	}
}

// BaseURL 返回规范化后的后端地址。
func (c *Client) BaseURL() string { return c.cfg.APIURL }

// ReadOnly 表示当前客户端不发送任何写请求。
func (c *Client) ReadOnly() bool { return c.cfg.ReadOnly() }

// do 发送一次请求并解析响应包。
func (c *Client) do(ctx context.Context, method, fullURL string, body []byte, token string) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("请求博客后端超时或被取消: %w", err)
		}
		return nil, fmt.Errorf("无法连接博客后端 %s: %w", c.cfg.APIURL, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("读取博客后端响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 300 {
			snippet = snippet[:300] + "…"
		}
		return nil, fmt.Errorf("博客后端返回 HTTP %d: %s", resp.StatusCode, snippet)
	}

	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析博客后端响应失败: %w; 响应片段: %.200s", err, string(raw))
	}
	if env.Code != 0 {
		apiErr := &APIError{Code: env.Code, Message: env.Message}
		// data 通常是错误描述字符串, 也可能是对象 / nil
		var s string
		if len(env.Data) > 0 && json.Unmarshal(env.Data, &s) == nil {
			apiErr.Data = s
		} else if len(env.Data) > 0 && string(env.Data) != "null" {
			apiErr.Data = string(env.Data)
		}
		return nil, apiErr
	}
	if len(env.Data) == 0 {
		return json.RawMessage("null"), nil
	}
	return env.Data, nil
}

// tokenInvalid 判断业务错误码是否属于「凭据失效」, 这类错误可以重登后重试一次。
func tokenInvalid(code int) bool {
	switch code {
	case CodeTokenNotExist, CodeTokenRuntime, CodeTokenWrong, CodeTokenType, CodeTokenRevoked:
		return true
	}
	return false
}

// Login 用配置的账号密码换取 JWT, 并缓存。
func (c *Client) Login(ctx context.Context) error {
	if c.cfg.Username == "" || c.cfg.Password == "" {
		return errors.New("未配置博客后台账号密码, 无法登录")
	}
	body, _ := json.Marshal(map[string]string{
		"username": c.cfg.Username,
		"password": c.cfg.Password,
	})
	data, err := c.do(ctx, http.MethodPost, c.cfg.APIURL+"/api/login", body, "")
	if err != nil {
		return fmt.Errorf("登录博客后台失败 (username=%s): %w", c.cfg.Username, err)
	}
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &login); err != nil || login.Token == "" {
		return errors.New("登录博客后台失败: 响应里没有 token")
	}
	c.mu.Lock()
	c.token = login.Token
	c.mu.Unlock()
	c.logger.Info("已登录博客后台", "username", c.cfg.Username, "base", c.cfg.APIURL)
	return nil
}

// ensureToken 返回当前可用的 token。只读模式同样需要登录态,
// 因为后台的读取接口也在 JWT 鉴权组里; 只读只表示不注册/不调用写接口。
func (c *Client) ensureToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" {
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()

	if c.cfg.Token != "" {
		c.mu.Lock()
		if c.token == "" {
			c.token = c.cfg.Token
		}
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	// 串行化登录: 并发调用时只登录一次
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.Lock()
	if c.token != "" {
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()
	if err := c.Login(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	t := c.token
	c.mu.Unlock()
	return t, nil
}

// invalidateToken 丢弃缓存 token, 使下一次请求重新登录。
func (c *Client) invalidateToken(bad string) {
	c.mu.Lock()
	if cur := c.token; cur == bad {
		c.token = ""
	}
	c.mu.Unlock()
}

// Health 访问匿名健康检查接口 /api/healthz (非统一响应包)。
// 后端不可达或数据库不可用时返回 OK=false, 不当作调用错误, 方便工具如实汇报。
func (c *Client) Health(ctx context.Context) Health {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.APIURL+"/api/healthz", nil)
	if err != nil {
		return Health{Status: "error", Error: err.Error()}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Health{Status: "unreachable", Error: fmt.Sprintf("无法连接博客后端 %s: %v", c.cfg.APIURL, err)}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var body struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(raw, &body)
	status := strings.TrimSpace(body.Status)
	if status == "" {
		status = strings.TrimSpace(string(raw))
		if len(status) > 200 {
			status = status[:200] + "…"
		}
	}
	if resp.StatusCode == http.StatusOK {
		return Health{OK: true, Status: status}
	}
	return Health{Status: status, Error: fmt.Sprintf("健康检查返回 HTTP %d", resp.StatusCode)}
}

// Health 是 /api/healthz 的结果。
type Health struct {
	OK     bool   `json:"ok"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// Do 调用后台接口。path 形如 "/api/article/list"; query 可为 nil。
// 返回 data 字段的原始 JSON。只读模式下上层不会注册写工具。
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	fullURL := c.cfg.APIURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("序列化请求体失败: %w", err)
		}
		payload = b
	}

	canRelogin := c.cfg.Token == "" && c.cfg.Username != "" && c.cfg.Password != ""

	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.ensureToken(ctx)
		if err != nil {
			return nil, err
		}
		data, err := c.do(ctx, method, fullURL, payload, token)
		if err == nil {
			return data, nil
		}
		var apiErr *APIError
		if attempt == 0 && canRelogin && errors.As(err, &apiErr) && tokenInvalid(apiErr.Code) {
			c.logger.Info("博客 token 失效, 重新登录后重试", "code", apiErr.Code, "path", path)
			c.invalidateToken(token)
			if loginErr := c.Login(ctx); loginErr != nil {
				return nil, loginErr
			}
			continue
		}
		return nil, err
	}
	return nil, errors.New("请求博客后端失败")
}

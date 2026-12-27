package handle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	g "gin-blog/internal/global"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// MCP 代理 blog-mcp 的 /admin/api/ 工具管理接口。
// blog-mcp 的管理接口与 MCP 端点相互独立，使用单独的管理员 token；博客后台自身仍走 JWT + 资源权限。
type MCP struct{}

type mcpAdminSettings struct {
	baseURL string
	token   string
	timeout time.Duration
}

const mcpNoResponseMessage = "无法连接 MCP 工具管理服务"

func loadMCPAdminSettings() (mcpAdminSettings, error) {
	cfg := g.GetConfig().MCP
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.AdminURL), "/")
	token := strings.TrimSpace(cfg.AdminToken)
	if baseURL == "" {
		return mcpAdminSettings{}, userErr("未配置 MCP 管理接口地址（MCP_ADMIN_URL）")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return mcpAdminSettings{}, userErr("MCP 管理接口地址无效，请检查 MCP_ADMIN_URL")
	}
	if token == "" {
		return mcpAdminSettings{}, userErr("未配置 MCP 管理 token（MCP_ADMIN_TOKEN）")
	}
	timeoutSeconds := cfg.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = 5
	}
	return mcpAdminSettings{baseURL: baseURL, token: token, timeout: time.Duration(timeoutSeconds) * time.Second}, nil
}

func (s mcpAdminSettings) do(ctx context.Context, method, path string, body any) (json.RawMessage, int, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: s.timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var upstream struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &upstream)
		message := strings.TrimSpace(upstream.Error)
		if message == "" {
			message = fmt.Sprintf("MCP 工具管理服务返回 HTTP %d", resp.StatusCode)
		}
		return nil, resp.StatusCode, &mcpUpstreamError{status: resp.StatusCode, message: message}
	}
	if !json.Valid(raw) {
		return nil, resp.StatusCode, errors.New("MCP 工具管理服务返回了无效的 JSON")
	}
	return json.RawMessage(raw), resp.StatusCode, nil
}

type mcpUpstreamError struct {
	status  int
	message string
}

func (e *mcpUpstreamError) Error() string { return e.message }

func mcpProxy(c *gin.Context, method, path string, body any) {
	settings, err := loadMCPAdminSettings()
	if err != nil {
		ReturnError(c, g.ErrMCPUnavailable, err)
		return
	}
	raw, status, err := settings.do(c.Request.Context(), method, path, body)
	if err != nil {
		var upstreamErr *mcpUpstreamError
		if errors.As(err, &upstreamErr) {
			slog.Warn("MCP 工具管理接口返回错误", "status", upstreamErr.status, "error", upstreamErr.message, "path", path)
			if upstreamErr.status == http.StatusNotFound {
				ReturnError(c, g.ErrMCPToolNotFound, userErr(upstreamErr.message))
				return
			}
			if upstreamErr.status == http.StatusUnauthorized || upstreamErr.status == http.StatusForbidden {
				ReturnError(c, g.ErrMCPUnavailable, userErr("MCP 管理 token 无效，请检查 MCP_ADMIN_TOKEN 配置"))
				return
			}
			ReturnError(c, g.ErrMCPUnavailable, userErr("MCP 工具管理服务返回错误："+upstreamErr.message))
			return
		}
		slog.Error("请求 MCP 工具管理接口失败", "path", path, "error", err)
		ReturnError(c, g.ErrMCPUnavailable, userErr(mcpNoResponseMessage+"，请确认 blog-mcp 已启动并配置了 admin-token"))
		return
	}
	_ = status
	ReturnSuccess(c, raw)
}

// GetStatus 返回 MCP 服务模式、版本和工具启用数量。
// @Summary 获取 MCP 服务状态
// @Description 代理 blog-mcp 的 /admin/api/status, 返回服务模式/版本/工具启用数量
// @Tags MCP
// @Produce json
// @Success 0 {object} Response[any]
// @Security ApiKeyAuth
// @Router /mcp/status [get]
func (MCP) GetStatus(c *gin.Context) {
	mcpProxy(c, http.MethodGet, "/admin/api/status", nil)
}

// GetTools 返回全部 MCP 工具及启用状态。
// @Summary 获取 MCP 工具列表
// @Description 代理 blog-mcp 的 /admin/api/tools, 返回全部工具及启用状态
// @Tags MCP
// @Produce json
// @Success 0 {object} Response[any]
// @Security ApiKeyAuth
// @Router /mcp/tools [get]
func (MCP) GetTools(c *gin.Context) {
	mcpProxy(c, http.MethodGet, "/admin/api/tools", nil)
}

// UpdateTool 启用或停用一个 MCP 工具，请求体为 {"enabled": bool}。
// @Summary 启用或停用 MCP 工具
// @Description 代理 blog-mcp 的 PUT /admin/api/tools/{name}, 持久化工具启用状态
// @Tags MCP
// @Accept json
// @Produce json
// @Param name path string true "工具名称"
// @Param body body map[string]bool true "启用状态, 形如 {\"enabled\": true}"
// @Success 0 {object} Response[any]
// @Security ApiKeyAuth
// @Router /mcp/tools/{name} [put]
func (MCP) UpdateTool(c *gin.Context) {
	name := strings.TrimSpace(c.Param("name"))
	if name == "" {
		ReturnError(c, g.ErrRequest, userErr("工具名称不能为空"))
		return
	}
	var req struct {
		Enabled *bool `json:"enabled" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		ReturnError(c, g.ErrRequest, userErr("请求体必须是 {\"enabled\": true 或 false}"))
		return
	}
	mcpProxy(c, http.MethodPut, "/admin/api/tools/"+url.PathEscape(name), map[string]bool{"enabled": *req.Enabled})
}

// GetClientConfig 返回可直接复制到 MCP 客户端的连接配置。
// @Summary 获取 MCP 客户端配置
// @Description 代理 blog-mcp 的 /admin/api/client-config, 返回当前端点地址、鉴权方式与可复制的 mcpServers JSON
// @Tags MCP
// @Produce json
// @Success 0 {object} Response[any]
// @Security ApiKeyAuth
// @Router /mcp/client-config [get]
func (MCP) GetClientConfig(c *gin.Context) {
	mcpProxy(c, http.MethodGet, "/admin/api/client-config", nil)
}

// UpdateService 启用或停用 MCP 服务总开关，请求体为 {"enabled": bool}。
// @Summary 启用或停用 MCP 服务
// @Description 代理 blog-mcp 的 PUT /admin/api/service, 持久化 MCP 服务总开关; 停用后 MCP 端点拒绝连接/调用, 管理页仍可重新启用
// @Tags MCP
// @Accept json
// @Produce json
// @Param body body map[string]bool true "启用状态, 形如 {\"enabled\": false}"
// @Success 0 {object} Response[any]
// @Security ApiKeyAuth
// @Router /mcp/service [put]
func (MCP) UpdateService(c *gin.Context) {
	var req struct {
		Enabled *bool `json:"enabled" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		ReturnError(c, g.ErrRequest, userErr("请求体必须是 {\"enabled\": true 或 false}"))
		return
	}
	mcpProxy(c, http.MethodPut, "/admin/api/service", map[string]bool{"enabled": *req.Enabled})
}

package mcpserver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const adminAPIBase = "/admin/api"

type adminHTTPHandler struct {
	manager *ToolManager
	opts    AdminOptions
}

// AdminOptions 是管理接口需要的服务信息与客户端连接信息。
type AdminOptions struct {
	Version        string
	Mode           string
	ClientEndpoint string
	AuthMode       string
	AuthToken      string
}

type adminToolsResponse struct {
	Tools  []ToolInfo `json:"tools"`
	Status ToolStatus `json:"status"`
}

type adminUpdateToolRequest struct {
	Enabled *bool `json:"enabled"`
}

type adminUpdateToolResponse struct {
	Tool   ToolInfo   `json:"tool"`
	Status ToolStatus `json:"status"`
}

type adminUpdateServiceRequest struct {
	Enabled *bool `json:"enabled"`
}

type adminUpdateServiceResponse struct {
	Status ToolStatus `json:"status"`
}

type adminClientConfigResponse struct {
	ServerName string            `json:"serverName"`
	URL        string            `json:"url"`
	AuthMode   string            `json:"authMode"`
	Headers    map[string]string `json:"headers,omitempty"`
	JSON       string            `json:"json"`
}

type mcpServerClientConfig struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// AdminHandler 提供供博客后台调用的工具管理 API（本身不做鉴权，由调用方用独立的管理员 token 保护）。
// GET /admin/api/status、GET /admin/api/tools、PUT /admin/api/tools/{name}、
// PUT /admin/api/service、GET /admin/api/client-config。
func (m *ToolManager) AdminHandler(opts AdminOptions) http.Handler {
	if opts.AuthMode == "" {
		opts.AuthMode = "none"
	}
	return &adminHTTPHandler{manager: m, opts: opts}
}

func (h *adminHTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	switch {
	case r.URL.Path == adminAPIBase+"/status":
		if r.Method != http.MethodGet {
			writeAdminError(w, http.StatusMethodNotAllowed, "仅支持 GET")
			return
		}
		writeAdminJSON(w, http.StatusOK, h.manager.Status(h.opts.Version, h.opts.Mode))
	case r.URL.Path == adminAPIBase+"/tools":
		if r.Method != http.MethodGet {
			writeAdminError(w, http.StatusMethodNotAllowed, "仅支持 GET")
			return
		}
		writeAdminJSON(w, http.StatusOK, adminToolsResponse{
			Tools:  h.manager.List(),
			Status: h.manager.Status(h.opts.Version, h.opts.Mode),
		})
	case r.URL.Path == adminAPIBase+"/service":
		if r.Method != http.MethodPut {
			writeAdminError(w, http.StatusMethodNotAllowed, "仅支持 PUT")
			return
		}
		h.updateService(w, r)
	case r.URL.Path == adminAPIBase+"/client-config":
		if r.Method != http.MethodGet {
			writeAdminError(w, http.StatusMethodNotAllowed, "仅支持 GET")
			return
		}
		writeAdminJSON(w, http.StatusOK, h.clientConfig())
	case strings.HasPrefix(r.URL.Path, adminAPIBase+"/tools/"):
		if r.Method != http.MethodPut {
			writeAdminError(w, http.StatusMethodNotAllowed, "仅支持 PUT")
			return
		}
		name, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, adminAPIBase+"/tools/"))
		if err != nil || name == "" || strings.Contains(name, "/") {
			writeAdminError(w, http.StatusBadRequest, "工具名称无效")
			return
		}
		h.updateTool(w, r, name)
	default:
		writeAdminError(w, http.StatusNotFound, "接口不存在")
	}
}

func (h *adminHTTPHandler) updateTool(w http.ResponseWriter, r *http.Request, name string) {
	var req adminUpdateToolRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeAdminError(w, http.StatusBadRequest, "请求体必须是 JSON，如 {\"enabled\":true}")
		return
	}
	if req.Enabled == nil {
		writeAdminError(w, http.StatusBadRequest, "缺少 enabled 字段")
		return
	}
	tool, err := h.manager.SetEnabled(name, *req.Enabled)
	if errors.Is(err, ErrToolNotFound) {
		writeAdminError(w, http.StatusNotFound, "工具不存在: "+name)
		return
	}
	if err != nil {
		h.manager.logger.Error("保存 MCP 工具状态失败", "tool", name, "error", err)
		writeAdminError(w, http.StatusInternalServerError, "保存工具状态失败，请检查 blog-mcp 的状态文件和运行状态")
		return
	}
	writeAdminJSON(w, http.StatusOK, adminUpdateToolResponse{
		Tool:   tool,
		Status: h.manager.Status(h.opts.Version, h.opts.Mode),
	})
}

func (h *adminHTTPHandler) updateService(w http.ResponseWriter, r *http.Request) {
	var req adminUpdateServiceRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeAdminError(w, http.StatusBadRequest, "请求体必须是 JSON，如 {\"enabled\":true}")
		return
	}
	if req.Enabled == nil {
		writeAdminError(w, http.StatusBadRequest, "缺少 enabled 字段")
		return
	}
	if err := h.manager.SetServiceEnabled(*req.Enabled); err != nil {
		h.manager.logger.Error("保存 MCP 服务启停状态失败", "enabled", *req.Enabled, "error", err)
		writeAdminError(w, http.StatusInternalServerError, "保存服务状态失败，请检查 blog-mcp 的状态文件和运行状态")
		return
	}
	writeAdminJSON(w, http.StatusOK, adminUpdateServiceResponse{
		Status: h.manager.Status(h.opts.Version, h.opts.Mode),
	})
}

// clientConfig 生成可直接粘贴到 MCP 客户端的配置。
// 固定 token 模式下会带出 Authorization 请求头; admin-token 与博客后台凭据不会出现在这里。
func (h *adminHTTPHandler) clientConfig() adminClientConfigResponse {
	server := mcpServerClientConfig{URL: h.opts.ClientEndpoint}
	if h.opts.AuthMode == "token" {
		server.Headers = map[string]string{"Authorization": "Bearer " + h.opts.AuthToken}
	}
	config := struct {
		MCPServers map[string]mcpServerClientConfig `json:"mcpServers"`
	}{
		MCPServers: map[string]mcpServerClientConfig{serverName: server},
	}
	raw, _ := json.MarshalIndent(config, "", "  ")
	return adminClientConfigResponse{
		ServerName: serverName,
		URL:        h.opts.ClientEndpoint,
		AuthMode:   h.opts.AuthMode,
		Headers:    server.Headers,
		JSON:       string(raw),
	}
}

func writeAdminJSON(w http.ResponseWriter, status int, payload any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAdminError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

package mcpserver

import (
	"encoding/json"
	"net/http"
)

// GuardMCP 在 MCP 服务被停用时直接拒绝 MCP 端点的请求, 不进入鉴权与协议处理;
// 停用只影响 MCP 端点, /healthz、OAuth 元数据与 /admin/api/ 管理接口保持可用, 便于在后台重新启用。
func (m *ToolManager) GuardMCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.ServiceEnabled() {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "MCP 服务已停用，请在博客后台的 MAC服务页重新启用"})
	})
}

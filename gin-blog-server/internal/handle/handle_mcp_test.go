package handle

import (
	"encoding/json"
	g "gin-blog/internal/global"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

type mcpBackendCall struct {
	method string
	path   string
	token  string
	body   string
}

type mcpBackendStub struct {
	mu    sync.Mutex
	calls []mcpBackendCall
}

func (b *mcpBackendStub) lastCall() mcpBackendCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[len(b.calls)-1]
}

func (b *mcpBackendStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	b.calls = append(b.calls, mcpBackendCall{method: r.Method, path: r.URL.Path, token: r.Header.Get("Authorization"), body: string(body)})
	b.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer mgmt-secret" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /admin/api/status":
		_, _ = w.Write([]byte(`{"name":"blog-mcp","version":"v-test","mode":"readwrite","readOnly":false,"total":25,"enabled":24,"disabled":1}`))
	case "GET /admin/api/tools":
		_, _ = w.Write([]byte(`{"tools":[{"name":"blog_article_update","title":"更新文章","enabled":false,"group":"write","readOnly":false,"destructive":true,"idempotent":false}],"status":{"total":25,"enabled":24,"disabled":1}}`))
	case "PUT /admin/api/tools/blog_article_update":
		var req struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(body, &req)
		if req.Enabled {
			_, _ = w.Write([]byte(`{"tool":{"name":"blog_article_update","enabled":true,"group":"write"},"status":{"total":25,"enabled":25,"disabled":0}}`))
		} else {
			_, _ = w.Write([]byte(`{"tool":{"name":"blog_article_update","enabled":false,"group":"write"},"status":{"total":25,"enabled":24,"disabled":1}}`))
		}
	case "PUT /admin/api/service":
		var req struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(body, &req)
		if req.Enabled {
			_, _ = w.Write([]byte(`{"status":{"name":"blog-mcp","version":"v-test","total":25,"enabled":25,"disabled":0,"serviceEnabled":true}}`))
		} else {
			_, _ = w.Write([]byte(`{"status":{"name":"blog-mcp","version":"v-test","total":25,"enabled":25,"disabled":0,"serviceEnabled":false}}`))
		}
	case "GET /admin/api/client-config":
		_, _ = w.Write([]byte(`{"serverName":"blog-mcp","url":"http://127.0.0.1:18960/mcp","authMode":"oauth","json":"{\"mcpServers\":{\"blog-mcp\":{\"url\":\"http://127.0.0.1:18960/mcp\"}}}"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"工具不存在: ` + strings.TrimPrefix(r.URL.Path, "/admin/api/tools/") + `"}`))
	}
}

func newMCPProxyTestEnv(t *testing.T, backendURL, token string) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	old := g.Conf.MCP
	g.Conf.MCP.AdminURL = backendURL
	g.Conf.MCP.AdminToken = token
	g.Conf.MCP.TimeoutSeconds = 2
	t.Cleanup(func() { g.Conf.MCP = old })
	api := MCP{}
	group := env.engine.Group("/api/mcp")
	group.GET("/status", api.GetStatus)
	group.GET("/tools", api.GetTools)
	group.PUT("/tools/:name", api.UpdateTool)
	group.GET("/client-config", api.GetClientConfig)
	group.PUT("/service", api.UpdateService)
	return env
}

func TestMCPProxyStatusAndTools(t *testing.T) {
	stub := &mcpBackendStub{}
	backend := httptest.NewServer(stub)
	t.Cleanup(backend.Close)
	env := newMCPProxyTestEnv(t, backend.URL, "mgmt-secret")

	resp := env.do(t, http.MethodGet, "/api/mcp/status", nil)
	assert.Equal(t, g.SUCCESS, resp.Code)
	assert.Equal(t, "v-test", resp.Data.(map[string]any)["version"])
	assert.Equal(t, float64(25), resp.Data.(map[string]any)["total"])
	assert.Equal(t, "Bearer mgmt-secret", stub.lastCall().token)
	assert.Equal(t, "/admin/api/status", stub.lastCall().path)

	resp = env.do(t, http.MethodGet, "/api/mcp/tools", nil)
	assert.Equal(t, g.SUCCESS, resp.Code)
	tools := resp.Data.(map[string]any)["tools"].([]any)
	assert.Len(t, tools, 1)
	assert.Equal(t, "blog_article_update", tools[0].(map[string]any)["name"])
	assert.Equal(t, false, tools[0].(map[string]any)["enabled"])
}

func TestMCPProxyUpdateTool(t *testing.T) {
	stub := &mcpBackendStub{}
	backend := httptest.NewServer(stub)
	t.Cleanup(backend.Close)
	env := newMCPProxyTestEnv(t, backend.URL, "mgmt-secret")

	resp := env.do(t, http.MethodPut, "/api/mcp/tools/blog_article_update", map[string]bool{"enabled": true})
	assert.Equal(t, g.SUCCESS, resp.Code)
	assert.Equal(t, true, resp.Data.(map[string]any)["tool"].(map[string]any)["enabled"])
	assert.Equal(t, float64(25), resp.Data.(map[string]any)["status"].(map[string]any)["enabled"])
	call := stub.lastCall()
	assert.Equal(t, http.MethodPut, call.method)
	assert.Equal(t, "/admin/api/tools/blog_article_update", call.path)
	assert.Equal(t, `{"enabled":true}`, call.body)

	resp = env.do(t, http.MethodPut, "/api/mcp/tools/no_such_tool", map[string]bool{"enabled": false})
	assert.Equal(t, g.ErrMCPToolNotFound.Code(), resp.Code)
	assert.Contains(t, resp.Message, "工具不存在")
}

func TestMCPProxyRejectsInvalidRequest(t *testing.T) {
	env := newMCPProxyTestEnv(t, "http://127.0.0.1:1", "mgmt-secret")
	for _, body := range []any{map[string]any{}, map[string]any{"enabled": "yes"}} {
		resp := env.do(t, http.MethodPut, "/api/mcp/tools/blog_article_update", body)
		assert.Equal(t, g.ErrRequest.Code(), resp.Code)
	}
}

func TestMCPProxyConfigurationErrors(t *testing.T) {
	env := newMCPProxyTestEnv(t, "http://127.0.0.1:1", "")
	resp := env.do(t, http.MethodGet, "/api/mcp/status", nil)
	assert.Equal(t, g.ErrMCPUnavailable.Code(), resp.Code)
	assert.Contains(t, resp.Message, "MCP_ADMIN_TOKEN")

	g.Conf.MCP.AdminURL = ""
	resp = env.do(t, http.MethodGet, "/api/mcp/status", nil)
	assert.Equal(t, g.ErrMCPUnavailable.Code(), resp.Code)
	assert.Contains(t, resp.Message, "MCP_ADMIN_URL")
}

func TestMCPProxyUpstreamErrors(t *testing.T) {
	stub := &mcpBackendStub{}
	backend := httptest.NewServer(stub)
	t.Cleanup(backend.Close)

	env := newMCPProxyTestEnv(t, backend.URL, "wrong-token")
	resp := env.do(t, http.MethodGet, "/api/mcp/status", nil)
	assert.Equal(t, g.ErrMCPUnavailable.Code(), resp.Code)
	assert.Contains(t, resp.Message, "MCP 管理 token 无效")

	g.Conf.MCP.AdminToken = "mgmt-secret"
	backend.Close()
	resp = env.do(t, http.MethodGet, "/api/mcp/status", nil)
	assert.Equal(t, g.ErrMCPUnavailable.Code(), resp.Code)
	assert.Contains(t, resp.Message, "无法连接 MCP 工具管理服务")
}

func TestMCPProxyClientConfig(t *testing.T) {
	stub := &mcpBackendStub{}
	backend := httptest.NewServer(stub)
	t.Cleanup(backend.Close)
	env := newMCPProxyTestEnv(t, backend.URL, "mgmt-secret")

	resp := env.do(t, http.MethodGet, "/api/mcp/client-config", nil)
	assert.Equal(t, g.SUCCESS, resp.Code)
	data := resp.Data.(map[string]any)
	assert.Equal(t, "blog-mcp", data["serverName"])
	assert.Equal(t, "oauth", data["authMode"])
	assert.Contains(t, data["json"], `"mcpServers"`)
	call := stub.lastCall()
	assert.Equal(t, http.MethodGet, call.method)
	assert.Equal(t, "/admin/api/client-config", call.path)
	assert.Equal(t, "Bearer mgmt-secret", call.token)
}

func TestMCPProxyUpdateService(t *testing.T) {
	stub := &mcpBackendStub{}
	backend := httptest.NewServer(stub)
	t.Cleanup(backend.Close)
	env := newMCPProxyTestEnv(t, backend.URL, "mgmt-secret")

	for _, enabled := range []bool{false, true} {
		resp := env.do(t, http.MethodPut, "/api/mcp/service", map[string]bool{"enabled": enabled})
		assert.Equal(t, g.SUCCESS, resp.Code)
		status := resp.Data.(map[string]any)["status"].(map[string]any)
		assert.Equal(t, enabled, status["serviceEnabled"])
		call := stub.lastCall()
		assert.Equal(t, http.MethodPut, call.method)
		assert.Equal(t, "/admin/api/service", call.path)
		if enabled {
			assert.Equal(t, `{"enabled":true}`, call.body)
		} else {
			assert.Equal(t, `{"enabled":false}`, call.body)
		}
	}

	for _, body := range []any{map[string]any{}, map[string]any{"enabled": "yes"}, map[string]any{"enabled": nil}} {
		resp := env.do(t, http.MethodPut, "/api/mcp/service", body)
		assert.Equal(t, g.ErrRequest.Code(), resp.Code)
	}
}

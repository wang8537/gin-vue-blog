package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gin-vue-blog/blog-mcp/internal/blogapi"
	"gin-vue-blog/blog-mcp/internal/config"
)

type managedTestEnv struct {
	session *mcp.ClientSession
	manager *ToolManager
	close   func()
}

func newManagedTestEnv(t *testing.T, mode, stateFile string) *managedTestEnv {
	t.Helper()
	fake := newFakeBackend()
	backend := httptest.NewServer(fake)
	t.Cleanup(backend.Close)

	cfg := config.Default()
	cfg.APIURL = backend.URL
	cfg.Mode = mode
	cfg.Username = "admin"
	cfg.Password = "secret"
	cfg.HTTPTimeoutSeconds = 5

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	api := blogapi.New(cfg, logger)
	server, manager, err := NewManaged(api, Options{Version: "test", Logger: logger, StateFile: stateFile})
	if err != nil {
		t.Fatalf("创建受管理的服务端: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.Run(ctx, serverTransport) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatalf("连接内存 MCP 服务端: %v", err)
	}
	var once sync.Once
	closeEnv := func() {
		once.Do(func() {
			_ = session.Close()
			cancel()
			select {
			case <-serverErr:
			case <-time.After(3 * time.Second):
			}
		})
	}
	t.Cleanup(closeEnv)
	return &managedTestEnv{session: session, manager: manager, close: closeEnv}
}

func listedToolNames(t *testing.T, session *mcp.ClientSession) map[string]bool {
	t.Helper()
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make(map[string]bool, len(res.Tools))
	for _, tool := range res.Tools {
		names[tool.Name] = true
	}
	return names
}

func toolInfoNamed(t *testing.T, manager *ToolManager, name string) ToolInfo {
	t.Helper()
	info, ok := manager.Get(name)
	if !ok {
		t.Fatalf("工具 %s 不存在于管理器", name)
	}
	return info
}

func readDisabledState(t *testing.T, stateFile string) persistedToolState {
	t.Helper()
	data, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("读取状态文件: %v", err)
	}
	var state persistedToolState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("解析状态文件: %v", err)
	}
	return state
}

func TestToolManagerToggleAndPersist(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state", "tools.json")
	env := newManagedTestEnv(t, "readwrite", stateFile)

	if got := len(listedToolNames(t, env.session)); got != 25 {
		t.Fatalf("初始工具数 = %d, 期望 25", got)
	}
	for _, name := range []string{"blog_options", "blog_article_publish"} {
		info := toolInfoNamed(t, env.manager, name)
		if !info.Enabled || (info.Group != "read" && info.Group != "write") {
			t.Fatalf("初始工具信息异常: %+v", info)
		}
	}

	for _, name := range []string{"blog_options", "blog_article_publish"} {
		info, err := env.manager.SetEnabled(name, false)
		if err != nil {
			t.Fatalf("禁用 %s: %v", name, err)
		}
		if info.Enabled {
			t.Fatalf("禁用后 %s 仍显示启用", name)
		}
		if listedToolNames(t, env.session)[name] {
			t.Fatalf("禁用后 tools/list 仍包含 %s", name)
		}
		res, err := env.session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err == nil && !res.IsError {
			t.Fatalf("禁用后仍可调用 %s", name)
		}
	}

	state := readDisabledState(t, stateFile)
	if strings.Join(state.Disabled, ",") != "blog_options,blog_article_publish" {
		t.Fatalf("持久化禁用列表 = %v", state.Disabled)
	}
	status := env.manager.Status("v1", "readwrite")
	if status.Total != 25 || status.Enabled != 23 || status.Disabled != 2 || status.ReadOnly || status.Version != "v1" {
		t.Fatalf("状态汇总异常: %+v", status)
	}
	env.close()

	// 新实例读取同一状态文件后，被禁用的工具不会注册回 MCP 服务。
	restarted := newManagedTestEnv(t, "readwrite", stateFile)
	names := listedToolNames(t, restarted.session)
	if len(names) != 23 || names["blog_options"] || names["blog_article_publish"] {
		t.Fatalf("重启后工具集合未恢复禁用状态: %d 个", len(names))
	}
	if toolInfoNamed(t, restarted.manager, "blog_options").Enabled {
		t.Fatal("重启后 blog_options 应保持禁用")
	}
	info, err := restarted.manager.SetEnabled("blog_article_publish", true)
	if err != nil || !info.Enabled {
		t.Fatalf("重新启用 blog_article_publish: info=%+v err=%v", info, err)
	}
	if !listedToolNames(t, restarted.session)["blog_article_publish"] {
		t.Fatal("重新启用后 tools/list 未包含 blog_article_publish")
	}
	if state := readDisabledState(t, stateFile); len(state.Disabled) != 1 || state.Disabled[0] != "blog_options" {
		t.Fatalf("重新启用后的持久化列表 = %v", state.Disabled)
	}
	if _, err := restarted.manager.SetEnabled("no_such_tool", false); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("未知工具禁用错误 = %v, 期望 ErrToolNotFound", err)
	}
}

func TestToolManagerRejectsCorruptStateFile(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "tools.json")
	if err := os.WriteFile(stateFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Username = "admin"
	cfg.Password = "secret"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, _, err := NewManaged(blogapi.New(cfg, logger), Options{Logger: logger, StateFile: stateFile})
	if err == nil {
		t.Fatal("损坏的状态文件应阻止服务启动")
	}
}

func TestAdminHandlerToolAPI(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "tools.json")
	env := newManagedTestEnv(t, "readwrite", stateFile)
	server := httptest.NewServer(env.manager.AdminHandler(AdminOptions{
		Version: "v2", Mode: "readwrite", ClientEndpoint: "http://127.0.0.1:18960/mcp", AuthMode: "oauth",
	}))
	t.Cleanup(server.Close)
	client := server.Client()

	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s %s Content-Type = %q", method, path, ct)
		}
		var payload map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			t.Fatalf("%s %s 返回非 JSON: %v", method, path, err)
		}
		return resp.StatusCode, payload
	}

	code, status := do(http.MethodGet, "/admin/api/status", "")
	if code != http.StatusOK || status["total"].(float64) != 25 || status["version"] != "v2" {
		t.Fatalf("GET status: code=%d payload=%v", code, status)
	}
	code, payload := do(http.MethodGet, "/admin/api/tools", "")
	if code != http.StatusOK || len(payload["tools"].([]any)) != 25 {
		t.Fatalf("GET tools: code=%d len=%d", code, len(payload["tools"].([]any)))
	}
	code, payload = do(http.MethodPut, "/admin/api/tools/blog_article_update", `{"enabled":false}`)
	if code != http.StatusOK {
		t.Fatalf("PUT disable code=%d payload=%v", code, payload)
	}
	tool := payload["tool"].(map[string]any)
	if tool["name"] != "blog_article_update" || tool["enabled"] != false || tool["group"] != "write" {
		t.Fatalf("PUT disable tool payload=%v", tool)
	}
	if status := payload["status"].(map[string]any); status["enabled"].(float64) != 24 || status["disabled"].(float64) != 1 {
		t.Fatalf("PUT disable status=%v", status)
	}
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPut, "/admin/api/tools/no_such_tool", `{"enabled":false}`, http.StatusNotFound},
		{http.MethodPut, "/admin/api/tools/blog_article_update", `{bad`, http.StatusBadRequest},
		{http.MethodPut, "/admin/api/tools/blog_article_update", `{}`, http.StatusBadRequest},
		{http.MethodGet, "/admin/api/tools/blog_article_update", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "/admin/api/other", "", http.StatusNotFound},
	} {
		if code, payload := do(c.method, c.path, c.body); code != c.want {
			t.Fatalf("%s %s %s: code=%d want=%d payload=%v", c.method, c.path, c.body, code, c.want, payload)
		}
	}
}

func TestToolManagerServiceSwitchAndPersist(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state", "tools.json")
	env := newManagedTestEnv(t, "readwrite", stateFile)
	gate := env.manager.GuardMCP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	request := func() int {
		rec := httptest.NewRecorder()
		gate.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))
		return rec.Code
	}

	if !env.manager.ServiceEnabled() || !env.manager.Status("v1", "readwrite").ServiceEnabled {
		t.Fatal("初始应启用服务")
	}
	if code := request(); code != http.StatusOK {
		t.Fatalf("启用时端点 code = %d", code)
	}
	if err := env.manager.SetServiceEnabled(false); err != nil {
		t.Fatalf("停用服务: %v", err)
	}
	if env.manager.ServiceEnabled() || env.manager.Status("v1", "readwrite").ServiceEnabled {
		t.Fatal("停用后状态仍为启用")
	}
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "MCP 服务已停用") {
		t.Fatalf("停用后端点响应: code=%d body=%s", rec.Code, rec.Body.String())
	}
	state := readDisabledState(t, stateFile)
	if state.ServiceEnabled == nil || *state.ServiceEnabled {
		t.Fatalf("状态文件未保存停用: %+v", state)
	}
	// 停用服务不应改动各工具的启用状态。
	if len(state.Disabled) != 0 || len(listedToolNames(t, env.session)) != 25 {
		t.Fatalf("停用服务改动了工具列表: disabled=%v", state.Disabled)
	}
	env.close()

	restarted := newManagedTestEnv(t, "readwrite", stateFile)
	if restarted.manager.ServiceEnabled() {
		t.Fatal("重启后服务应保持停用")
	}
	if err := restarted.manager.SetServiceEnabled(true); err != nil {
		t.Fatalf("重新启用服务: %v", err)
	}
	if state := readDisabledState(t, stateFile); state.ServiceEnabled == nil || !*state.ServiceEnabled {
		t.Fatalf("重新启用后状态文件未更新: %+v", state)
	}
}

func TestPersistedStateWithoutServiceFieldDefaultsEnabled(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "tools.json")
	if err := os.WriteFile(stateFile, []byte(`{"disabled":["blog_options"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := newManagedTestEnv(t, "readwrite", stateFile)
	defer env.close()
	if !env.manager.ServiceEnabled() {
		t.Fatal("旧状态文件缺少 serviceEnabled 时应视为启用")
	}
	if toolInfoNamed(t, env.manager, "blog_options").Enabled {
		t.Fatal("旧状态文件里的禁用工具未生效")
	}
}

func TestAdminHandlerServiceAndClientConfig(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "tools.json")
	env := newManagedTestEnv(t, "readwrite", stateFile)
	defer env.close()
	doJSON := func(handler http.Handler, method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s 返回非 JSON: %s", method, path, rec.Body.String())
		}
		return rec.Code, payload
	}

	tokenHandler := env.manager.AdminHandler(AdminOptions{
		Version: "v3", Mode: "readwrite", ClientEndpoint: "https://blog.example.com/mcp", AuthMode: "token", AuthToken: "client-secret",
	})
	code, payload := doJSON(tokenHandler, http.MethodGet, "/admin/api/client-config", "")
	if code != http.StatusOK || payload["serverName"] != "blog-mcp" || payload["url"] != "https://blog.example.com/mcp" || payload["authMode"] != "token" {
		t.Fatalf("token client-config: code=%d payload=%v", code, payload)
	}
	jsonText, _ := payload["json"].(string)
	var parsed struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(jsonText), &parsed); err != nil {
		t.Fatalf("配置 JSON 无效: %v", err)
	}
	entry := parsed.MCPServers["blog-mcp"]
	if entry.URL != "https://blog.example.com/mcp" || entry.Headers["Authorization"] != "Bearer client-secret" {
		t.Fatalf("token 配置内容异常: %+v", entry)
	}
	if strings.Contains(jsonText, env.manager.stateFile) || strings.Contains(jsonText, "admin-token") {
		t.Fatalf("配置包含无关内容: %s", jsonText)
	}

	oauthHandler := env.manager.AdminHandler(AdminOptions{
		Version: "v3", Mode: "readwrite", ClientEndpoint: "http://127.0.0.1:18960/mcp", AuthMode: "oauth", AuthToken: "must-not-leak",
	})
	code, payload = doJSON(oauthHandler, http.MethodGet, "/admin/api/client-config", "")
	if code != http.StatusOK || payload["authMode"] != "oauth" || strings.Contains(payload["json"].(string), "must-not-leak") {
		t.Fatalf("oauth client-config 不应带出密钥: code=%d payload=%v", code, payload)
	}
	if strings.Contains(payload["json"].(string), "headers") {
		t.Fatalf("oauth 配置不需要 headers: %v", payload["json"])
	}

	code, payload = doJSON(oauthHandler, http.MethodPut, "/admin/api/service", `{"enabled":false}`)
	if code != http.StatusOK || payload["status"].(map[string]any)["serviceEnabled"] != false {
		t.Fatalf("PUT service disable: code=%d payload=%v", code, payload)
	}
	code, payload = doJSON(oauthHandler, http.MethodPut, "/admin/api/service", `{"enabled":true}`)
	if code != http.StatusOK || payload["status"].(map[string]any)["serviceEnabled"] != true {
		t.Fatalf("PUT service enable: code=%d payload=%v", code, payload)
	}
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPut, "/admin/api/service", `{bad`, http.StatusBadRequest},
		{http.MethodPut, "/admin/api/service", `{}`, http.StatusBadRequest},
		{http.MethodPut, "/admin/api/service", `{"enabled":true,"unknown":1}`, http.StatusBadRequest},
		{http.MethodGet, "/admin/api/service", "", http.StatusMethodNotAllowed},
		{http.MethodPut, "/admin/api/client-config", `{"enabled":true}`, http.StatusMethodNotAllowed},
	} {
		if code, payload := doJSON(oauthHandler, c.method, c.path, c.body); code != c.want {
			t.Fatalf("%s %s %s: code=%d want=%d payload=%v", c.method, c.path, c.body, code, c.want, payload)
		}
	}
}

func TestSetServiceEnabledFailsWhenStateCannotPersist(t *testing.T) {
	dir := t.TempDir()
	// 状态路径指向一个目录，重命名替换会失败。
	stateFile := filepath.Join(dir, "state-dir")
	if err := os.MkdirAll(stateFile, 0o700); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: "test"}, nil)
	manager := newToolManager(server, stateFile, logger)
	if err := manager.SetServiceEnabled(false); err == nil {
		t.Fatal("持久化失败时应返回错误")
	}
	if !manager.ServiceEnabled() {
		t.Fatal("持久化失败后应回滚为启用")
	}
}

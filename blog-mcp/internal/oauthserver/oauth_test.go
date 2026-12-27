package oauthserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gin-vue-blog/blog-mcp/internal/blogapi"
	"gin-vue-blog/blog-mcp/internal/config"
	"gin-vue-blog/blog-mcp/internal/mcpserver"
)

var testBlogUsers = map[string]string{
	"alice": "alice-pass",
	"bob":   "bob-pass",
}

type fakeCall struct {
	Username string
	Method   string
	Path     string
}

type fakeOAuthBackend struct {
	mu     sync.Mutex
	next   int
	tokens map[string]string
	calls  []fakeCall
	server *httptest.Server
}

func newFakeOAuthBackend(t *testing.T) *fakeOAuthBackend {
	t.Helper()
	b := &fakeOAuthBackend{next: 1, tokens: make(map[string]string)}
	b.server = httptest.NewServer(http.HandlerFunc(b.serveHTTP))
	t.Cleanup(b.server.Close)
	return b
}

func writeBackendEnvelope(w http.ResponseWriter, code int, message string, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message, "data": data})
}

func (b *fakeOAuthBackend) authenticate(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return "", false
	}
	token := strings.TrimPrefix(header, prefix)
	b.mu.Lock()
	defer b.mu.Unlock()
	user, ok := b.tokens[token]
	return user, ok
}

func (b *fakeOAuthBackend) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/login":
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeBackendEnvelope(w, 1001, "invalid body", nil)
			return
		}
		b.mu.Lock()
		b.calls = append(b.calls, fakeCall{Username: "login:" + body.Username, Method: r.Method, Path: r.URL.Path})
		b.mu.Unlock()
		if testBlogUsers[body.Username] == "" || testBlogUsers[body.Username] != body.Password {
			writeBackendEnvelope(w, blogapi.CodeLoginFail, "用户名或密码错误", nil)
			return
		}
		b.mu.Lock()
		token := fmt.Sprintf("jwt-%s-%d", body.Username, b.next)
		b.next++
		b.tokens[token] = body.Username
		b.mu.Unlock()
		writeBackendEnvelope(w, 0, "", map[string]string{"token": token})
	case "/api/healthz":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	default:
		user, ok := b.authenticate(r)
		if !ok {
			writeBackendEnvelope(w, blogapi.CodeTokenNotExist, "token 不存在或已过期", nil)
			return
		}
		b.mu.Lock()
		b.calls = append(b.calls, fakeCall{Username: user, Method: r.Method, Path: r.URL.Path})
		b.mu.Unlock()
		switch r.URL.Path {
		case "/api/user/info":
			writeBackendEnvelope(w, 0, "", map[string]any{
				"id":       1,
				"nickname": user,
				"email":    user + "@example.test",
				"avatar":   "",
			})
		case "/api/article/top":
			writeBackendEnvelope(w, 0, "", nil)
		default:
			http.NotFound(w, r)
		}
	}
}

func (b *fakeOAuthBackend) countCalls(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, call := range b.calls {
		if call.Path == path {
			n++
		}
	}
	return n
}

func (b *fakeOAuthBackend) countCallsFor(user, path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, call := range b.calls {
		if call.Username == user && call.Path == path {
			n++
		}
	}
	return n
}

type oauthTestEnv struct {
	baseURL    string
	backend    *fakeOAuthBackend
	oauthSrv   *Server
	cfg        config.Config
	httpClient *http.Client
}

func newOAuthTestEnv(t *testing.T, mutate func(*config.Config)) *oauthTestEnv {
	t.Helper()
	backend := newFakeOAuthBackend(t)
	cfg := config.Default()
	cfg.Transport = config.TransportHTTP
	cfg.Listen = "127.0.0.1:0"
	cfg.APIURL = backend.server.URL
	cfg.Mode = "readwrite"
	cfg.AuthMode = "oauth"
	cfg.HTTPTimeoutSeconds = 5
	if mutate != nil {
		mutate(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("invalid test config: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	oauthSrv := New(cfg, logger)
	api := blogapi.New(cfg, logger)
	mcpSrv := mcpserver.New(api, mcpserver.Options{
		Version:        "oauth-test",
		Logger:         logger,
		ClientForGrant: oauthSrv.ClientForGrant,
	})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil)
	ts := httptest.NewServer(oauthSrv.Handler(mcpHandler))
	t.Cleanup(ts.Close)
	return &oauthTestEnv{
		baseURL:    ts.URL,
		backend:    backend,
		oauthSrv:   oauthSrv,
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}
}

func registerTestClient(t *testing.T, client *http.Client, baseURL, name string, redirectURIs []string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"client_name":                name,
		"redirect_uris":              redirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Post(baseURL+"/oauth/register", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register status = %d, want 201, body=%s", resp.StatusCode, raw)
	}
	var out struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode register response: %v, body=%s", err, raw)
	}
	if out.ClientID == "" {
		t.Fatalf("register response has no client_id: %s", raw)
	}
	return out.ClientID
}

type authFlow struct {
	Verifier    string
	Challenge   string
	State       string
	ClientID    string
	RedirectURI string
}

func newAuthFlow(clientID, redirectURI string) *authFlow {
	verifier := randomString(32)
	return &authFlow{
		Verifier:    verifier,
		Challenge:   pkceTestChallenge(verifier),
		State:       randomString(12),
		ClientID:    clientID,
		RedirectURI: redirectURI,
	}
}

func pkceTestChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (f *authFlow) authorizeURL(baseURL, resource, scope, responseType, method string) string {
	q := url.Values{}
	q.Set("response_type", responseType)
	q.Set("client_id", f.ClientID)
	q.Set("redirect_uri", f.RedirectURI)
	q.Set("state", f.State)
	q.Set("code_challenge", f.Challenge)
	q.Set("code_challenge_method", method)
	if scope != "" {
		q.Set("scope", scope)
	}
	if resource != "" {
		q.Set("resource", resource)
	}
	return baseURL + "/oauth/authorize?" + q.Encode()
}

var requestIDPattern = regexp.MustCompile(`name="request_id" value="([^"]+)"`)

func fetchAuthorizePage(t *testing.T, client *http.Client, authURL string) (requestID, htmlBody string) {
	t.Helper()
	resp, err := client.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authorize GET status = %d, want 200, body=%s", resp.StatusCode, raw)
	}
	m := requestIDPattern.FindSubmatch(raw)
	if len(m) != 2 {
		t.Fatalf("授权页里没有 request_id: %s", raw)
	}
	return string(m[1]), string(raw)
}

func noRedirectClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func submitCredentials(t *testing.T, client *http.Client, baseURL, requestID, username, password string) (status int, location, body string) {
	t.Helper()
	form := url.Values{
		"request_id": {requestID},
		"username":   {username},
		"password":   {password},
	}
	resp, err := client.PostForm(baseURL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(raw)
}

type tokenResult struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	RawBody          string `json:"-"`
}

func tokenRequest(t *testing.T, client *http.Client, baseURL string, form url.Values) (int, tokenResult) {
	t.Helper()
	resp, err := client.PostForm(baseURL+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out tokenResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode token response: %v, status=%d, body=%s", err, resp.StatusCode, raw)
	}
	out.RawBody = string(raw)
	return resp.StatusCode, out
}

func exchangeCodeRequest(baseURL, code, clientID, redirectURI, verifier, resource string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
		"resource":      {resource},
	}
}

func obtainToken(t *testing.T, env *oauthTestEnv, clientID, redirectURI, username, password, scope string) tokenResult {
	t.Helper()
	flow := newAuthFlow(clientID, redirectURI)
	requestID, _ := fetchAuthorizePage(t, env.httpClient, flow.authorizeURL(env.baseURL, env.baseURL+"/mcp", scope, "code", "S256"))
	status, location, body := submitCredentials(t, noRedirectClient(), env.baseURL, requestID, username, password)
	if status != http.StatusFound {
		t.Fatalf("login POST status = %d, want 302, location=%q body=%s", status, location, body)
	}
	loc, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	if q.Get("error") != "" {
		t.Fatalf("authorize redirect returned error: %s", location)
	}
	if q.Get("state") != flow.State {
		t.Fatalf("state = %q, want %q", q.Get("state"), flow.State)
	}
	if q.Get("iss") != env.baseURL {
		t.Fatalf("iss = %q, want %q", q.Get("iss"), env.baseURL)
	}
	code := q.Get("code")
	if code == "" {
		t.Fatalf("authorize redirect has no code: %s", location)
	}
	status, tok := tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, redirectURI, flow.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusOK || tok.Error != "" || tok.AccessToken == "" {
		t.Fatalf("code exchange status=%d result=%+v body=%s", status, tok, tok.RawBody)
	}
	return tok
}

type bearerRoundTripper struct {
	token string
}

func (b bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(clone)
}

func resultText(result *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range result.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

func callMCPTool(t *testing.T, ctx context.Context, env *oauthTestEnv, accessToken, toolName string, args map[string]any) (bool, string) {
	t.Helper()
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "oauthserver-test", Version: "0.1.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             env.baseURL + "/mcp",
		HTTPClient:           &http.Client{Timeout: 15 * time.Second, Transport: bearerRoundTripper{token: accessToken}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	session, err := mcpClient.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connect MCP: %v", err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: toolName, Arguments: args})
	if err != nil {
		t.Fatalf("call MCP tool %s: %v", toolName, err)
	}
	return result.IsError, resultText(result)
}

func callHealthWithToken(t *testing.T, ctx context.Context, env *oauthTestEnv, accessToken string) (loggedIn bool, nickname string, rawText string) {
	t.Helper()
	isErr, text := callMCPTool(t, ctx, env, accessToken, "blog_health", map[string]any{})
	if isErr {
		t.Fatalf("blog_health returned tool error: %s", text)
	}
	var out struct {
		LoggedIn bool `json:"logged_in"`
		User     *struct {
			Nickname string `json:"nickname"`
		} `json:"user"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode health result: %v, text=%s", err, text)
	}
	if out.User != nil {
		nickname = out.User.Nickname
	}
	return out.LoggedIn, nickname, text
}

func sameStringSet(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, w := range want {
		if !containsString(got, w) {
			return false
		}
	}
	return true
}

func TestOAuthDiscoveryAndRegistration(t *testing.T) {
	env := newOAuthTestEnv(t, nil)

	resp, err := env.httpClient.Get(env.baseURL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /mcp without token status = %d, want 401", resp.StatusCode)
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	wantMetadata := env.baseURL + "/.well-known/oauth-protected-resource/mcp"
	if !strings.Contains(challenge, "Bearer") || !strings.Contains(challenge, `resource_metadata="`+wantMetadata+`"`) {
		t.Fatalf("WWW-Authenticate = %q, want Bearer resource_metadata=%q", challenge, wantMetadata)
	}

	var prm protectedResourceMetadata
	resp, err = env.httpClient.Get(wantMetadata)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PRM status = %d body=%s", resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &prm); err != nil {
		t.Fatalf("decode PRM: %v body=%s", err, raw)
	}
	if prm.Resource != env.baseURL+"/mcp" {
		t.Fatalf("PRM resource = %q, want %q", prm.Resource, env.baseURL+"/mcp")
	}
	if !sameStringSet(prm.AuthorizationServers, []string{env.baseURL}) {
		t.Fatalf("PRM authorization_servers = %v", prm.AuthorizationServers)
	}
	if !sameStringSet(prm.ScopesSupported, []string{"blog.read", "blog.write"}) {
		t.Fatalf("PRM scopes = %v", prm.ScopesSupported)
	}
	if !sameStringSet(prm.BearerMethodsSupported, []string{"header"}) {
		t.Fatalf("PRM bearer methods = %v", prm.BearerMethodsSupported)
	}
	for _, rawURL := range []string{
		env.baseURL + "/.well-known/oauth-protected-resource",
		env.baseURL + "/.well-known/oauth-authorization-server/mcp",
		env.baseURL + "/.well-known/oauth-authorization-server",
	} {
		r, err := env.httpClient.Get(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", rawURL, r.StatusCode, body)
		}
	}

	var as authorizationServerMetadata
	resp, err = env.httpClient.Get(env.baseURL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err := json.Unmarshal(raw, &as); err != nil {
		t.Fatalf("decode AS metadata: %v body=%s", err, raw)
	}
	if as.Issuer != env.baseURL {
		t.Fatalf("AS issuer = %q, want %q", as.Issuer, env.baseURL)
	}
	if as.AuthorizationEndpoint != env.baseURL+"/oauth/authorize" || as.TokenEndpoint != env.baseURL+"/oauth/token" || as.RegistrationEndpoint != env.baseURL+"/oauth/register" {
		t.Fatalf("AS endpoints = %+v", as)
	}
	if !as.AuthorizationResponseIssParameterSupported {
		t.Fatal("authorization_response_iss_parameter_supported must be true because redirects include iss")
	}
	if !sameStringSet(as.CodeChallengeMethodsSupported, []string{"S256"}) || !sameStringSet(as.TokenEndpointAuthMethodsSupported, []string{"none"}) {
		t.Fatalf("AS capabilities = %+v", as)
	}
	if !sameStringSet(as.ResponseTypesSupported, []string{"code"}) || !sameStringSet(as.GrantTypesSupported, []string{"authorization_code", "refresh_token"}) {
		t.Fatalf("AS response/grant types = %+v", as)
	}

	redirect := "http://127.0.0.1:4567/callback"
	clientID := registerTestClient(t, env.httpClient, env.baseURL, "DSH 测试客户端", []string{redirect})
	if !strings.HasPrefix(clientID, "bmc_") {
		t.Fatalf("generated client_id = %q, want bmc_ prefix", clientID)
	}

	// 非回环地址上的明文 http 回调地址必须被拒绝。
	resp, err = env.httpClient.Post(env.baseURL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"bad","redirect_uris":["http://evil.example/cb"],"token_endpoint_auth_method":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), `"invalid_redirect_uri"`) {
		t.Fatalf("insecure redirect registration status=%d body=%s", resp.StatusCode, raw)
	}

	// 本实现只支持公共客户端。
	resp, err = env.httpClient.Post(env.baseURL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"confidential","redirect_uris":["https://client.example/cb"],"token_endpoint_auth_method":"client_secret_basic"}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), `"invalid_client_metadata"`) {
		t.Fatalf("confidential registration status=%d body=%s", resp.StatusCode, raw)
	}

	// 授权页必须转义 client_name（DCR 的 client_name 由客户端填写）。
	evilID := registerTestClient(t, env.httpClient, env.baseURL, `<img src=x onerror=alert(1)>`, []string{"https://client.example/cb"})
	evilFlow := newAuthFlow(evilID, "https://client.example/cb")
	_, page := fetchAuthorizePage(t, env.httpClient, evilFlow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	if strings.Contains(page, `<img src=x onerror=alert(1)>`) {
		t.Fatalf("授权页没有转义 client_name: %s", page)
	}
	if !strings.Contains(page, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Fatalf("授权页缺少转义后的 client_name: %s", page)
	}

	// 未知的非回环回调节点不能自动注册。
	unknown := newAuthFlow("bmc_not_registered", "https://client.example/cb")
	resp, err = env.httpClient.Get(unknown.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_client") {
		t.Fatalf("unknown https client status=%d body=%s", resp.StatusCode, raw)
	}
	// 回环回调的未知 client_id 会宽松恢复（DSH 内存注册表在服务重启后丢失）。
	recovered := newAuthFlow("bmc_after_restart", "http://127.0.0.1:4567/callback")
	reqID, _ := fetchAuthorizePage(t, env.httpClient, recovered.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	if reqID == "" {
		t.Fatal("loopback client was not recovered")
	}

	// 另一个只读实例的元数据只能申请 blog.read。
	readOnlyEnv := newOAuthTestEnv(t, func(cfg *config.Config) { cfg.Mode = "readonly" })
	r, err := readOnlyEnv.httpClient.Get(readOnlyEnv.baseURL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	var roPRM protectedResourceMetadata
	if err := json.Unmarshal(body, &roPRM); err != nil {
		t.Fatalf("decode readonly PRM: %v body=%s", err, body)
	}
	if !sameStringSet(roPRM.ScopesSupported, []string{"blog.read"}) {
		t.Fatalf("readonly scopes = %v, want [blog.read]", roPRM.ScopesSupported)
	}
}

func TestOAuthAuthorizationCodeAndRefreshPerGrant(t *testing.T) {
	env := newOAuthTestEnv(t, nil)
	redirectURI := "http://127.0.0.1:4567/callback"
	clientID := registerTestClient(t, env.httpClient, env.baseURL, "DSH 测试客户端", []string{redirectURI})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 授权页登录：密码错误时留在授权页，pending 请求不被消耗；随后正确密码可以完成授权。
	flow := newAuthFlow(clientID, redirectURI)
	requestID, _ := fetchAuthorizePage(t, env.httpClient, flow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read blog.write", "code", "S256"))
	status, location, body := submitCredentials(t, noRedirectClient(), env.baseURL, requestID, "alice", "wrong-password")
	if status != http.StatusOK || location != "" || !strings.Contains(body, "登录失败") {
		t.Fatalf("wrong password: status=%d location=%q body=%s", status, location, body)
	}
	if env.backend.countCalls("/api/login") != 1 {
		t.Fatalf("backend login calls after wrong password = %d, want 1", env.backend.countCalls("/api/login"))
	}
	status, location, body = submitCredentials(t, noRedirectClient(), env.baseURL, requestID, "alice", "alice-pass")
	if status != http.StatusFound || location == "" {
		t.Fatalf("correct password: status=%d location=%q body=%s", status, location, body)
	}
	loc, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if loc.Scheme != "http" || loc.Host != "127.0.0.1:4567" || loc.Path != "/callback" {
		t.Fatalf("redirect target = %s, want registered callback", loc)
	}
	q := loc.Query()
	if q.Get("state") != flow.State || q.Get("iss") != env.baseURL || q.Get("error") != "" {
		t.Fatalf("authorization redirect query = %v", q)
	}
	code := q.Get("code")
	if code == "" {
		t.Fatalf("authorization redirect has no code: %s", location)
	}
	if env.backend.countCalls("/api/login") != 2 {
		t.Fatalf("backend login calls after correct password = %d, want 2", env.backend.countCalls("/api/login"))
	}

	status, aliceTok := tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, redirectURI, flow.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusOK || aliceTok.Error != "" {
		t.Fatalf("exchange code status=%d result=%+v", status, aliceTok)
	}
	if aliceTok.AccessToken == "" || aliceTok.RefreshToken == "" || aliceTok.TokenType != "Bearer" || aliceTok.ExpiresIn != 3600 || aliceTok.Scope != "blog.read blog.write" {
		t.Fatalf("alice token response = %+v", aliceTok)
	}
	// 授权码只能兑换一次。
	status, replay := tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, redirectURI, flow.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusBadRequest || replay.Error != "invalid_grant" {
		t.Fatalf("replayed code status=%d result=%+v", status, replay)
	}
	// 兑换码不能以另一个 client_id 兑换。
	status, replay = tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, "bmc_someone_else", redirectURI, flow.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusBadRequest || replay.Error != "invalid_grant" {
		t.Fatalf("replayed code with wrong client status=%d result=%+v", status, replay)
	}

	// 使用 alice 的 access token 调 MCP：工具拿到的必须是 alice 自己的博客后台客户端。
	loggedIn, nickname, rawText := callHealthWithToken(t, ctx, env, aliceTok.AccessToken)
	if !loggedIn || nickname != "alice" {
		t.Fatalf("alice health = logged_in:%v nickname:%q raw=%s", loggedIn, nickname, rawText)
	}
	if env.backend.countCallsFor("alice", "/api/user/info") != 1 {
		t.Fatalf("alice /api/user/info calls = %d, want 1", env.backend.countCallsFor("alice", "/api/user/info"))
	}

	// bob 拿到单独的 grant；两次调用不能串用同一套后台凭据。
	bobTok := obtainToken(t, env, clientID, redirectURI, "bob", "bob-pass", "blog.read blog.write")
	loggedIn, nickname, rawText = callHealthWithToken(t, ctx, env, bobTok.AccessToken)
	if !loggedIn || nickname != "bob" {
		t.Fatalf("bob health = logged_in:%v nickname:%q raw=%s", loggedIn, nickname, rawText)
	}
	loggedIn, nickname, _ = callHealthWithToken(t, ctx, env, aliceTok.AccessToken)
	if !loggedIn || nickname != "alice" {
		t.Fatalf("alice health after bob = logged_in:%v nickname:%q", loggedIn, nickname)
	}

	// refresh token 轮换：旧 refresh 立即失效，新 refresh 不能被别的 client 使用且不会因此被无辜消耗。
	refreshForm := func(rawRefresh, cid string) url.Values {
		return url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {rawRefresh},
			"client_id":     {cid},
			"resource":      {env.baseURL + "/mcp"},
		}
	}
	status, refreshed := tokenRequest(t, env.httpClient, env.baseURL, refreshForm(aliceTok.RefreshToken, clientID))
	if status != http.StatusOK || refreshed.Error != "" || refreshed.AccessToken == "" || refreshed.RefreshToken == "" {
		t.Fatalf("refresh status=%d result=%+v", status, refreshed)
	}
	if refreshed.AccessToken == aliceTok.AccessToken || refreshed.RefreshToken == aliceTok.RefreshToken {
		t.Fatal("refresh must rotate both access_token and refresh_token")
	}
	if refreshed.TokenType != "Bearer" || refreshed.ExpiresIn != 3600 || refreshed.Scope != "blog.read blog.write" {
		t.Fatalf("refreshed token response = %+v", refreshed)
	}
	status, reused := tokenRequest(t, env.httpClient, env.baseURL, refreshForm(aliceTok.RefreshToken, clientID))
	if status != http.StatusBadRequest || reused.Error != "invalid_grant" {
		t.Fatalf("reused refresh token status=%d result=%+v", status, reused)
	}
	status, wrongClient := tokenRequest(t, env.httpClient, env.baseURL, refreshForm(refreshed.RefreshToken, "bmc_other_client"))
	if status != http.StatusBadRequest || wrongClient.Error != "invalid_grant" {
		t.Fatalf("foreign client refresh status=%d result=%+v", status, wrongClient)
	}
	status, rotated := tokenRequest(t, env.httpClient, env.baseURL, refreshForm(refreshed.RefreshToken, clientID))
	if status != http.StatusOK || rotated.Error != "" || rotated.RefreshToken == refreshed.RefreshToken {
		t.Fatalf("refresh after foreign-client attempt status=%d result=%+v", status, rotated)
	}
	loggedIn, nickname, rawText = callHealthWithToken(t, ctx, env, rotated.AccessToken)
	if !loggedIn || nickname != "alice" {
		t.Fatalf("health with refreshed alice token = logged_in:%v nickname:%q raw=%s", loggedIn, nickname, rawText)
	}

	// 只申请 blog.read 的授权不能调用写工具；工具层按 scope 拒绝且不会向博客后端发出写请求。
	readTok := obtainToken(t, env, clientID, redirectURI, "alice", "alice-pass", "blog.read")
	if readTok.Scope != "blog.read" {
		t.Fatalf("read-only grant scope = %q", readTok.Scope)
	}
	before := env.backend.countCalls("/api/article/top")
	isErr, text := callMCPTool(t, ctx, env, readTok.AccessToken, "blog_article_top", map[string]any{"id": 1, "is_top": true})
	if !isErr || !strings.Contains(text, "blog.write") {
		t.Fatalf("write tool with blog.read scope: isError=%v text=%s", isErr, text)
	}
	if after := env.backend.countCalls("/api/article/top"); after != before {
		t.Fatalf("write request reached backend despite missing scope: before=%d after=%d", before, after)
	}
	// 同一只读 scope 的读工具仍然可用。
	loggedIn, nickname, _ = callHealthWithToken(t, ctx, env, readTok.AccessToken)
	if !loggedIn || nickname != "alice" {
		t.Fatalf("health with read-only scope = logged_in:%v nickname:%q", loggedIn, nickname)
	}
}

func TestOAuthAuthorizeValidationAndOneTimePKCE(t *testing.T) {
	env := newOAuthTestEnv(t, nil)
	redirectURI := "http://127.0.0.1:4567/callback"
	clientID := registerTestClient(t, env.httpClient, env.baseURL, "校验测试", []string{redirectURI})
	client := noRedirectClient()

	checkRedirectError := func(name, authURL, wantError string) {
		t.Helper()
		resp, err := client.Get(authURL)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: status=%d body=%s, want 302", name, resp.StatusCode, body)
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("%s: bad Location: %v", name, err)
		}
		q := loc.Query()
		if q.Get("error") != wantError || q.Get("state") == "" || q.Get("code") != "" || q.Get("iss") != env.baseURL {
			t.Fatalf("%s: redirect query=%v, want error=%s with state and iss", name, q, wantError)
		}
	}

	// 未注册的 redirect_uri 是硬错误，不应重定向。
	f := newAuthFlow(clientID, "http://127.0.0.1:4568/unregistered")
	resp, err := env.httpClient.Get(f.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "redirect_uri") {
		t.Fatalf("unregistered redirect: status=%d body=%s", resp.StatusCode, body)
	}

	baseFlow := newAuthFlow(clientID, redirectURI)
	checkRedirectError("response_type=token", baseFlow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "token", "S256"), "invalid_request")
	checkRedirectError("plain PKCE", baseFlow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "plain"), "invalid_request")
	checkRedirectError("bad scope", baseFlow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "admin", "code", "S256"), "invalid_scope")
	checkRedirectError("bad resource", baseFlow.authorizeURL(env.baseURL, "https://other.example/mcp", "blog.read", "code", "S256"), "invalid_target")

	// PKCE 校验失败的授权码会被一次性消耗，拿正确 verifier 也不能复用。
	flow := newAuthFlow(clientID, redirectURI)
	requestID, _ := fetchAuthorizePage(t, env.httpClient, flow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	status, location, postBody := submitCredentials(t, client, env.baseURL, requestID, "alice", "alice-pass")
	if status != http.StatusFound || location == "" {
		t.Fatalf("login status=%d location=%q body=%s", status, location, postBody)
	}
	loc, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("no code in redirect: %s", location)
	}
	wrongVerifier := strings.Repeat("b", 43)
	status, result := tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, redirectURI, wrongVerifier, env.baseURL+"/mcp"))
	if status != http.StatusBadRequest || result.Error != "invalid_grant" {
		t.Fatalf("wrong verifier status=%d result=%+v", status, result)
	}
	status, result = tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, redirectURI, flow.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusBadRequest || result.Error != "invalid_grant" {
		t.Fatalf("code reuse after PKCE failure status=%d result=%+v", status, result)
	}

	// 错误的 redirect_uri 在令牌端点也应被拒绝并消耗授权码。
	flow2 := newAuthFlow(clientID, redirectURI)
	requestID, _ = fetchAuthorizePage(t, env.httpClient, flow2.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	status, location, _ = submitCredentials(t, client, env.baseURL, requestID, "bob", "bob-pass")
	if status != http.StatusFound {
		t.Fatalf("bob login status=%d", status)
	}
	loc, _ = url.Parse(location)
	code = loc.Query().Get("code")
	status, result = tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, "http://127.0.0.1:4999/callback", flow2.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusBadRequest || result.Error != "invalid_grant" {
		t.Fatalf("token redirect mismatch status=%d result=%+v", status, result)
	}
	status, result = tokenRequest(t, env.httpClient, env.baseURL, exchangeCodeRequest(env.baseURL, code, clientID, redirectURI, flow2.Verifier, env.baseURL+"/mcp"))
	if status != http.StatusBadRequest || result.Error != "invalid_grant" {
		t.Fatalf("code reuse after redirect mismatch status=%d result=%+v", status, result)
	}

	// 不支持的 grant_type 返回标准错误 JSON。
	status, result = tokenRequest(t, env.httpClient, env.baseURL, url.Values{"grant_type": {"client_credentials"}, "client_id": {clientID}})
	if status != http.StatusBadRequest || result.Error != "unsupported_grant_type" {
		t.Fatalf("unsupported grant_type status=%d result=%+v", status, result)
	}
}

func TestOAuthMetadataUsesConfiguredPublicURL(t *testing.T) {
	cfg := config.Default()
	cfg.Transport = config.TransportHTTP
	cfg.APIURL = "http://127.0.0.1:8765"
	cfg.Mode = "readwrite"
	cfg.AuthMode = "oauth"
	cfg.PublicURL = "https://blog.example.com"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("invalid config: %v", err)
	}
	srv := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler(http.NotFoundHandler()))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	var prm protectedResourceMetadata
	if err := json.NewDecoder(resp.Body).Decode(&prm); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if prm.Resource != "https://blog.example.com/mcp" || !sameStringSet(prm.AuthorizationServers, []string{"https://blog.example.com"}) {
		t.Fatalf("public URL PRM = %+v", prm)
	}

	resp, err = http.Get(ts.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	var as authorizationServerMetadata
	if err := json.NewDecoder(resp.Body).Decode(&as); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if as.Issuer != "https://blog.example.com" || as.TokenEndpoint != "https://blog.example.com/oauth/token" {
		t.Fatalf("public URL AS metadata = %+v", as)
	}

	// 受保护端点仍必须真正校验 token，而不是仅依赖元数据。
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /mcp without token status = %d, want 401", resp.StatusCode)
	}
	want := `resource_metadata="https://blog.example.com/.well-known/oauth-protected-resource/mcp"`
	if !strings.Contains(resp.Header.Get("WWW-Authenticate"), want) {
		t.Fatalf("WWW-Authenticate = %q, want %s", resp.Header.Get("WWW-Authenticate"), want)
	}
}

func TestOAuthLoginPageCSPAllowsCallbackOrigin(t *testing.T) {
	env := newOAuthTestEnv(t, nil)
	redirectURI := "http://127.0.0.1:4567/callback"
	clientID := registerTestClient(t, env.httpClient, env.baseURL, "CSP 测试", []string{redirectURI})
	flow := newAuthFlow(clientID, redirectURI)
	resp, err := env.httpClient.Get(flow.authorizeURL(env.baseURL, env.baseURL+"/mcp", "blog.read", "code", "S256"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authorize GET status = %d, want 200", resp.StatusCode)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' http://127.0.0.1:4567;") {
		t.Fatalf("CSP = %q, form-action 必须放行回调源，否则浏览器会拦截授权后的 302 重定向", csp)
	}
	if strings.Contains(csp, "/callback") {
		t.Fatalf("CSP = %q, 不应把回调路径写进 form-action", csp)
	}
}

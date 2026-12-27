package oauthserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

type protectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
	ResourceName           string   `json:"resource_name"`
}

type authorizationServerMetadata struct {
	Issuer                                     string   `json:"issuer"`
	AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
	TokenEndpoint                              string   `json:"token_endpoint"`
	RegistrationEndpoint                       string   `json:"registration_endpoint"`
	ScopesSupported                            []string `json:"scopes_supported"`
	ResponseTypesSupported                     []string `json:"response_types_supported"`
	GrantTypesSupported                        []string `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
	AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
}

type oauthErrorBody struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "json encode failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, oauthErrorBody{Error: code, ErrorDescription: desc})
}

// baseURL 返回本次请求视角下的对外地址。配置了 public-url 时总是使用它(用于反向代理)。
func (s *Server) baseURL(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		return strings.TrimRight(s.cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if xf := firstHeaderValue(r.Header.Get("X-Forwarded-Proto")); xf == "http" || xf == "https" {
		scheme = xf
	}
	return scheme + "://" + r.Host
}

func firstHeaderValue(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.ToLower(strings.TrimSpace(v))
}

func (s *Server) issuer(r *http.Request) string { return s.baseURL(r) }

func (s *Server) resourceURL(r *http.Request) string {
	return s.baseURL(r) + s.cfg.EndpointPath
}

func (s *Server) protectedResourceMetadataURL(r *http.Request) string {
	return s.baseURL(r) + "/.well-known/oauth-protected-resource" + s.cfg.EndpointPath
}

// Handler 返回一个独立的站点 handler: 注册 OAuth 路由, 并把 mcpHandler 挂在端点路径上且要求 Bearer 访问令牌。
// 主要方便测试与复用; cmd/blog-mcp 会自己组装 mux 和 /healthz。
func (s *Server) Handler(mcpHandler http.Handler) http.Handler {
	mux := http.NewServeMux()
	s.Register(mux)
	mux.Handle(s.cfg.EndpointPath, s.RequireAuth(mcpHandler))
	return mux
}

// Register 把 OAuth 发现、注册、授权、令牌端点注册进 mux。MCP 端点本身由调用方注册并用 RequireAuth 包装。
func (s *Server) Register(mux *http.ServeMux) {
	ep := s.cfg.EndpointPath
	seen := map[string]bool{}
	add := func(pattern string, handler http.HandlerFunc) {
		if seen[pattern] {
			return
		}
		seen[pattern] = true
		mux.HandleFunc(pattern, handler)
	}
	for _, p := range []string{
		"/.well-known/oauth-protected-resource" + ep,
		"/.well-known/oauth-protected-resource",
	} {
		add("GET "+p, s.handleProtectedResourceMetadata)
	}
	for _, p := range []string{
		"/.well-known/oauth-authorization-server" + ep,
		"/.well-known/oauth-authorization-server",
	} {
		add("GET "+p, s.handleAuthorizationServerMetadata)
	}
	add("POST /oauth/register", s.handleRegisterClient)
	add("GET /oauth/authorize", s.handleAuthorizeGet)
	add("POST /oauth/authorize", s.handleAuthorizePost)
	add("POST /oauth/token", s.handleToken)
}

func (s *Server) handleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, protectedResourceMetadata{
		Resource:               s.resourceURL(r),
		AuthorizationServers:   []string{s.issuer(r)},
		ScopesSupported:        s.supportedScopes(),
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "gin-vue-blog MCP",
	})
}

func (s *Server) handleAuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	issuer := s.issuer(r)
	writeJSON(w, http.StatusOK, authorizationServerMetadata{
		Issuer:                                     issuer,
		AuthorizationEndpoint:                      issuer + "/oauth/authorize",
		TokenEndpoint:                              issuer + "/oauth/token",
		RegistrationEndpoint:                       issuer + "/oauth/register",
		ScopesSupported:                            s.supportedScopes(),
		ResponseTypesSupported:                     []string{"code"},
		GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported:          []string{"none"},
		CodeChallengeMethodsSupported:              []string{"S256"},
		AuthorizationResponseIssParameterSupported: true,
	})
}

// RequireAuth 校验 Authorization: Bearer <access_token>。
// 未带 token / token 无效时返回 401, 并在 WWW-Authenticate 里给出 PRM 的地址供 DSH 发现授权服务器;
// 校验通过后 SDK 会把 auth.TokenInfo 放进请求上下文, UserID 是 OAuth grant id。
func (s *Server) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opts := &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: s.protectedResourceMetadataURL(r),
			ClockSkew:           15 * time.Second,
		}
		verifier := func(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			now := s.now()
			s.pruneLocked(now)
			entry := s.accessTokens[secretKey(token)]
			if entry == nil || !entry.ExpiresAt.After(now) {
				return nil, fmt.Errorf("%w: invalid or expired access token", auth.ErrInvalidToken)
			}
			return &auth.TokenInfo{
				Scopes:     append([]string(nil), entry.Scopes...),
				Expiration: entry.ExpiresAt,
				UserID:     entry.GrantID,
			}, nil
		}
		auth.RequireBearerToken(verifier, opts)(next).ServeHTTP(w, r)
	})
}

type clientRegistrationRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope"`
}

type clientRegistrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope,omitempty"`
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateRedirectURI 只允许 https 或回环地址上的 http。不注册动态客户端的任意 scheme。
func validateRedirectURI(raw string) error {
	if raw == "" || len(raw) > 2048 {
		return errors.New("redirect_uri 长度必须在 1 到 2048 之间")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("redirect_uri 不是合法 URL: %v", err)
	}
	if !u.IsAbs() || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return errors.New("redirect_uri 必须是带 host 的绝对 URL, 且不能包含 userinfo")
	}
	if u.Fragment != "" {
		return errors.New("redirect_uri 不能包含 fragment")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return errors.New("redirect_uri 必须是 https, 或本机回环地址上的 http (localhost / 127.0.0.1 / [::1])")
}

func isLoopbackRedirect(raw string) bool {
	if validateRedirectURI(raw) != nil {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && isLoopbackHost(u.Hostname())
}

// validClientID 限制可滥用的超长/不可见字符 client_id。
func validClientID(id string) bool {
	if len(id) == 0 || len(id) > 256 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7e {
			return false
		}
	}
	return true
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func (s *Server) handleRegisterClient(w http.ResponseWriter, r *http.Request) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Content-Type 必须是 application/json")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req clientRegistrationRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "请求体不是合法 JSON")
		return
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "请求体包含多余内容")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 5 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris 必须包含 1 到 5 个地址")
		return
	}
	redirects := make([]string, 0, len(req.RedirectURIs))
	seenRedirect := map[string]bool{}
	for _, raw := range req.RedirectURIs {
		if err := validateRedirectURI(raw); err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
		if !seenRedirect[raw] {
			seenRedirect[raw] = true
			redirects = append(redirects, raw)
		}
	}
	if req.TokenEndpointAuthMethod == "" {
		req.TokenEndpointAuthMethod = "none"
	}
	if req.TokenEndpointAuthMethod != "none" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "仅支持公共客户端: token_endpoint_auth_method 必须为 none")
		return
	}
	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	for _, g := range grantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "不支持的 grant_type: "+g)
			return
		}
	}
	if !containsString(grantTypes, "authorization_code") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "grant_types 必须包含 authorization_code")
		return
	}
	responseTypes := req.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	for _, rt := range responseTypes {
		if rt != "code" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "仅支持 response_type=code")
			return
		}
	}
	scopeOut := ""
	if strings.TrimSpace(req.Scope) != "" {
		scopes, ok := s.resolveScopes(req.Scope)
		if !ok {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "scope 包含不支持的权限")
			return
		}
		scopeOut = strings.Join(scopes, " ")
	}
	name := strings.TrimSpace(req.ClientName)
	if len(name) > 256 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "client_name 过长 (最多 256 字节)")
		return
	}
	if name == "" {
		name = "未命名 MCP 客户端"
	}

	now := s.now()
	clientID := "bmc_" + randomString(18)
	client := &registeredClient{
		ID:           clientID,
		Name:         name,
		RedirectURIs: redirects,
		Scope:        scopeOut,
		CreatedAt:    now,
	}
	s.mu.Lock()
	s.pruneLocked(now)
	if len(s.clients) >= maxRegisteredClients {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "动态客户端注册数量已达上限")
		return
	}
	s.clients[clientID] = client
	s.mu.Unlock()
	s.logger.Info("OAuth 动态客户端已注册", "client_id", clientID, "client_name", name, "redirect_uris", len(redirects))

	writeJSON(w, http.StatusCreated, clientRegistrationResponse{
		ClientID:                clientID,
		ClientIDIssuedAt:        now.Unix(),
		ClientName:              name,
		RedirectURIs:            redirects,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: "none",
		Scope:                   scopeOut,
	})
}

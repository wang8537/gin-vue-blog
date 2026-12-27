package oauthserver

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"gin-vue-blog/blog-mcp/internal/blogapi"
)

const loginPageHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>授权连接到 gin-vue-blog MCP</title>
<style>
:root { color-scheme: light; }
* { box-sizing: border-box; }
body { margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center; padding: 24px; background: #f3f5f9; color: #1f2937; font-family: system-ui, -apple-system, "Segoe UI", "Microsoft YaHei", sans-serif; }
.card { width: 100%; max-width: 460px; background: #fff; border-radius: 16px; padding: 32px; box-shadow: 0 12px 40px rgba(15, 23, 42, .10); }
.badge { display: inline-block; font-size: 12px; font-weight: 600; letter-spacing: .04em; color: #6d28d9; background: #f3e8ff; padding: 4px 10px; border-radius: 999px; }
h1 { margin: 14px 0 8px; font-size: 22px; line-height: 1.35; }
.lead { margin: 0 0 18px; color: #4b5563; font-size: 14px; line-height: 1.6; overflow-wrap: anywhere; }
.permissions { background: #f8fafc; border: 1px solid #e5e7eb; border-radius: 10px; padding: 12px 14px; margin-bottom: 18px; font-size: 13px; line-height: 1.6; }
.permissions .label { font-size: 12px; font-weight: 600; color: #6b7280; margin-bottom: 4px; }
.permissions p { margin: 0 0 6px; }
.permissions code { display: inline-block; color: #374151; font-size: 12px; overflow-wrap: anywhere; }
.error { margin-bottom: 16px; padding: 10px 12px; border-radius: 8px; background: #fef2f2; border: 1px solid #fecaca; color: #b91c1c; font-size: 13px; line-height: 1.5; }
label { display: block; margin: 14px 0 6px; font-size: 13px; font-weight: 600; color: #374151; }
input[type=text], input[type=password] { width: 100%; padding: 10px 12px; border: 1px solid #d1d5db; border-radius: 8px; font-size: 15px; outline: none; }
input[type=text]:focus, input[type=password]:focus { border-color: #7c3aed; box-shadow: 0 0 0 3px rgba(124, 58, 237, .15); }
button { width: 100%; margin-top: 22px; padding: 11px 16px; border: 0; border-radius: 8px; background: #6d28d9; color: #fff; font-size: 15px; font-weight: 600; cursor: pointer; }
button:hover { background: #5b21b6; }
.note { margin: 18px 0 0; color: #6b7280; font-size: 12px; line-height: 1.6; }
.callback { margin: 10px 0 0; color: #6b7280; font-size: 12px; line-height: 1.6; overflow-wrap: anywhere; word-break: break-all; }
code { font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
</style>
</head>
<body>
<main class="card">
  <div class="badge">gin-vue-blog MCP</div>
  <h1>授权访问博客后台</h1>
  <p class="lead"><strong>{{.ClientName}}</strong> 请求以你的博客后台账号调用 MCP 工具。</p>
  {{if .Error}}<div class="error" role="alert">{{.Error}}</div>{{end}}
  <div class="permissions">
    <div class="label">申请的权限</div>
    <p>{{.ScopeHelp}}</p>
    <code>{{.Scopes}}</code>
  </div>
  <form method="post" action="/oauth/authorize" autocomplete="off">
    <input type="hidden" name="request_id" value="{{.RequestID}}">
    <label for="username">博客后台用户名</label>
    <input id="username" name="username" type="text" value="{{.Username}}" autocomplete="username" autocapitalize="off" spellcheck="false" required autofocus>
    <label for="password">博客后台密码</label>
    <input id="password" name="password" type="password" autocomplete="current-password" required>
    <button type="submit">登录并授权</button>
  </form>
  <p class="note">账号和密码会提交到本 MCP 服务配置的 gin-vue-blog 后端进行登录校验，仅保存在本服务内存中，用于后台登录态过期后的自动续登；服务重启后需要重新授权。</p>
  <p class="callback">回调地址：<code>{{.RedirectURI}}</code></p>
</main>
</body>
</html>`

var loginTemplate = template.Must(template.New("oauth-login").Parse(loginPageHTML))

type loginView struct {
	RequestID   string
	ClientName  string
	RedirectURI string
	Scopes      string
	ScopeHelp   string
	Username    string
	Error       string
}

type authorizeFailure struct {
	Status      int
	Code        string
	Desc        string
	RedirectURI string
	State       string
}

func (s *Server) handleAuthorizeGet(w http.ResponseWriter, r *http.Request) {
	pending, failure := s.validateAuthorizeRequest(r)
	if failure != nil {
		s.writeAuthorizeFailure(w, r, failure)
		return
	}

	now := s.now()
	pending.ID = randomString(24)
	pending.ExpiresAt = now.Add(s.pendingTTL)

	s.mu.Lock()
	s.pruneLocked(now)
	if len(s.pending) >= maxPendingAuthorizations {
		s.mu.Unlock()
		s.writeAuthorizeFailure(w, r, &authorizeFailure{
			Status: http.StatusServiceUnavailable,
			Code:   "temporarily_unavailable",
			Desc:   "待处理的授权请求过多，请稍后重试。",
		})
		return
	}
	s.pending[pending.ID] = pending
	s.mu.Unlock()

	s.renderLogin(w, http.StatusOK, loginView{
		RequestID:   pending.ID,
		ClientName:  pending.ClientName,
		RedirectURI: pending.RedirectURI,
		Scopes:      strings.Join(pending.Scopes, " "),
		ScopeHelp:   scopeHelp(pending.Scopes),
	})
}

func (s *Server) validateAuthorizeRequest(r *http.Request) (*pendingAuthorization, *authorizeFailure) {
	q := r.URL.Query()
	state := q.Get("state")
	if len(state) > 2048 {
		return nil, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_request", Desc: "state 过长。"}
	}
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	if clientID == "" {
		return nil, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_request", Desc: "缺少 client_id。"}
	}
	if redirectURI == "" {
		return nil, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_request", Desc: "缺少 redirect_uri。"}
	}
	if err := validateRedirectURI(redirectURI); err != nil {
		return nil, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_request", Desc: "redirect_uri 不合法：" + err.Error()}
	}

	s.mu.Lock()
	client := s.clients[clientID]
	if client == nil && validClientID(clientID) && isLoopbackRedirect(redirectURI) {
		now := s.now()
		s.pruneLocked(now)
		client = &registeredClient{
			ID:           clientID,
			Name:         "本机 MCP 客户端",
			RedirectURIs: []string{redirectURI},
			CreatedAt:    now,
		}
		s.clients[clientID] = client
	}
	var clientName string
	var redirectURIs []string
	if client != nil {
		clientName = client.Name
		redirectURIs = append(redirectURIs, client.RedirectURIs...)
	}
	s.mu.Unlock()

	if client == nil {
		return nil, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_client", Desc: "未知的 client_id，且回调地址不是本机回环地址，无法自动接纳。"}
	}
	if !containsString(redirectURIs, redirectURI) {
		return nil, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_request", Desc: "redirect_uri 未在该客户端注册信息中登记。"}
	}

	failRedirect := func(code, desc string) *authorizeFailure {
		return &authorizeFailure{Status: http.StatusFound, Code: code, Desc: desc, RedirectURI: redirectURI, State: state}
	}
	if q.Get("response_type") != "code" {
		return nil, failRedirect("invalid_request", "response_type 必须为 code。")
	}
	challenge := q.Get("code_challenge")
	if q.Get("code_challenge_method") != "S256" || !validPKCEChallenge(challenge) {
		return nil, failRedirect("invalid_request", "必须使用 PKCE，code_challenge_method=S256 且 code_challenge 合法。")
	}
	scopes, ok := s.resolveScopes(q.Get("scope"))
	if !ok {
		return nil, failRedirect("invalid_scope", "scope 包含不支持的权限。")
	}
	resource := q.Get("resource")
	expectedResource := s.resourceURL(r)
	if resource == "" {
		resource = expectedResource
	} else if normalizeResource(resource) != normalizeResource(expectedResource) {
		return nil, failRedirect("invalid_target", "resource 必须为 "+expectedResource+"。")
	}

	return &pendingAuthorization{
		ClientID:            clientID,
		ClientName:          clientName,
		RedirectURI:         redirectURI,
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Scopes:              scopes,
		State:               state,
		Resource:            resource,
	}, nil
}

func (s *Server) handleAuthorizePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.writeAuthorizeFailure(w, r, &authorizeFailure{Status: http.StatusBadRequest, Code: "invalid_request", Desc: "表单内容无法解析或过大。"})
		return
	}
	requestID := r.PostForm.Get("request_id")
	username := strings.TrimSpace(r.PostForm.Get("username"))
	password := r.PostForm.Get("password")
	if requestID == "" {
		http.Error(w, "缺少授权请求标识，请回到客户端重新发起授权。", http.StatusBadRequest)
		return
	}

	now := s.now()
	s.mu.Lock()
	s.pruneLocked(now)
	pending := s.pending[requestID]
	var snapshot pendingAuthorization
	if pending != nil {
		snapshot = *pending
	}
	s.mu.Unlock()
	if pending == nil {
		http.Error(w, "授权请求不存在或已过期，请回到客户端重新发起授权。", http.StatusBadRequest)
		return
	}

	view := loginView{
		RequestID:   snapshot.ID,
		ClientName:  snapshot.ClientName,
		RedirectURI: snapshot.RedirectURI,
		Scopes:      strings.Join(snapshot.Scopes, " "),
		ScopeHelp:   scopeHelp(snapshot.Scopes),
		Username:    username,
	}
	if username == "" || password == "" {
		view.Error = "请输入博客后台用户名和密码。"
		s.renderLogin(w, http.StatusOK, view)
		return
	}

	apiCfg := s.cfg
	apiCfg.Token = ""
	apiCfg.AuthToken = ""
	apiCfg.Username = username
	apiCfg.Password = password
	apiClient := blogapi.New(apiCfg, s.logger)
	if err := apiClient.Login(r.Context()); err != nil {
		s.logger.Warn("OAuth 授权页的博客后台登录失败", "client_id", snapshot.ClientID, "error", err)
		view.Error = "登录失败：" + loginErrorMessage(err)
		s.renderLogin(w, http.StatusOK, view)
		return
	}

	code := randomString(32)
	s.mu.Lock()
	now = s.now()
	current := s.pending[requestID]
	if current == nil || !now.Before(current.ExpiresAt) {
		s.mu.Unlock()
		http.Error(w, "授权请求不存在或已过期，请回到客户端重新发起授权。", http.StatusBadRequest)
		return
	}
	s.pruneLocked(now)
	if len(s.codes) >= maxAuthCodes {
		s.mu.Unlock()
		s.writeAuthorizeFailure(w, r, &authorizeFailure{
			Status: http.StatusServiceUnavailable,
			Code:   "temporarily_unavailable",
			Desc:   "待兑换的授权码过多，请稍后重试。",
		})
		return
	}
	delete(s.pending, requestID)
	s.codes[secretKey(code)] = &authorizationCode{
		ClientID:      snapshot.ClientID,
		RedirectURI:   snapshot.RedirectURI,
		CodeChallenge: snapshot.CodeChallenge,
		Scopes:        snapshot.Scopes,
		Resource:      snapshot.Resource,
		API:           apiClient,
		Username:      username,
		ExpiresAt:     now.Add(s.codeTTL),
	}
	s.mu.Unlock()

	s.logger.Info("OAuth 授权已登录", "client_id", snapshot.ClientID, "username", username)
	params := map[string]string{
		"code":  code,
		"state": snapshot.State,
		"iss":   s.issuer(r),
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, redirectURLWithParams(snapshot.RedirectURI, params), http.StatusFound)
}

func (s *Server) renderLogin(w http.ResponseWriter, status int, view loginView) {
	var buf bytes.Buffer
	if err := loginTemplate.Execute(&buf, view); err != nil {
		s.logger.Error("渲染 OAuth 授权页失败", "error", err)
		http.Error(w, "授权页暂时不可用，请稍后重试。", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", loginPageCSP(view.RedirectURI))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// loginPageCSP 允许表单 POST 之后跟随 302 到客户端的回调源：Chrome 等浏览器会按
// form-action 检查重定向目标，只写 'self' 会让授权码发不出去，页面停在表单上。
func loginPageCSP(redirectURI string) string {
	formAction := "'self'"
	if u, err := url.Parse(redirectURI); err == nil && u.IsAbs() && u.Host != "" {
		formAction += " " + u.Scheme + "://" + u.Host
	}
	return "default-src 'none'; style-src 'unsafe-inline'; form-action " + formAction + "; base-uri 'none'; frame-ancestors 'none'"
}

func (s *Server) writeAuthorizeFailure(w http.ResponseWriter, r *http.Request, f *authorizeFailure) {
	if f.RedirectURI != "" {
		params := map[string]string{
			"error":             f.Code,
			"error_description": f.Desc,
			"state":             f.State,
			"iss":               s.issuer(r),
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, redirectURLWithParams(f.RedirectURI, params), http.StatusFound)
		return
	}
	status := f.Status
	if status == 0 {
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "OAuth 授权请求无效（%s）：%s\n", f.Code, f.Desc)
}

func redirectURLWithParams(raw string, params map[string]string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for k, v := range params {
		if v == "" {
			q.Del(k)
			continue
		}
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func scopeHelp(scopes []string) string {
	parts := make([]string, 0, 2)
	if hasScope(scopes, scopeRead) {
		parts = append(parts, "读取文章、修订版本、分类、标签与专栏")
	}
	if hasScope(scopes, scopeWrite) {
		parts = append(parts, "新增、修改、发布、回收或永久删除文章，以及管理分类和标签")
	}
	if len(parts) == 0 {
		return "无"
	}
	return strings.Join(parts, "；") + "。"
}

func loginErrorMessage(err error) string {
	var apiErr *blogapi.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case blogapi.CodeLoginFail:
			return "用户名或密码错误，请重试。"
		case blogapi.CodeLoginLocked:
			return "登录失败次数过多，账号已被暂时锁定，请稍后再试。"
		case blogapi.CodeUserDisabled:
			return "该博客后台账号已被禁用，请联系管理员。"
		case blogapi.CodeTooMany:
			return "请求过于频繁，请稍后再试。"
		}
		if msg := strings.TrimSpace(apiErr.Message); msg != "" {
			return msg
		}
	}
	return "无法登录博客后台，请确认 gin-vue-blog 服务可访问且账号密码正确。"
}

func validPKCEChallenge(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			continue
		}
		return false
	}
	return true
}

func normalizeResource(v string) string {
	return strings.TrimRight(strings.TrimSpace(v), "/")
}

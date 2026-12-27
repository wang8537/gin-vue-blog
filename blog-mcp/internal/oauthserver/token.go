package oauthserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"mime"
	"net/http"
	"strings"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if ct := r.Header.Get("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/x-www-form-urlencoded" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "令牌请求必须使用 application/x-www-form-urlencoded。")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "令牌请求的表单内容无法解析或过大。")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchangeAuthorizationCode(w, r)
	case "refresh_token":
		s.refreshAccessToken(w, r)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "仅支持 authorization_code 与 refresh_token。")
	}
}

func (s *Server) exchangeAuthorizationCode(w http.ResponseWriter, r *http.Request) {
	code := r.PostForm.Get("code")
	clientID := r.PostForm.Get("client_id")
	redirectURI := r.PostForm.Get("redirect_uri")
	verifier := r.PostForm.Get("code_verifier")
	resource := r.PostForm.Get("resource")
	if code == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "缺少授权码 code。")
		return
	}
	if clientID == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client", "缺少 client_id。")
		return
	}
	if redirectURI == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "缺少 redirect_uri。")
		return
	}
	if verifier == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "缺少 code_verifier。")
		return
	}
	if !validPKCEChallenge(verifier) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code_verifier 格式不合法。")
		return
	}
	sum := sha256.Sum256([]byte(verifier))
	computedChallenge := base64.RawURLEncoding.EncodeToString(sum[:])

	key := secretKey(code)
	now := s.now()
	s.mu.Lock()
	entry := s.codes[key]
	if entry == nil {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "授权码无效、已使用或已过期。")
		return
	}
	delete(s.codes, key)
	if !now.Before(entry.ExpiresAt) || entry.ClientID != clientID || entry.RedirectURI != redirectURI {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "授权码无效、已使用或已过期。")
		return
	}
	if subtle.ConstantTimeCompare([]byte(computedChallenge), []byte(entry.CodeChallenge)) != 1 {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE 校验失败。")
		return
	}
	if resource != "" && normalizeResource(resource) != normalizeResource(entry.Resource) {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource 与授权请求不一致。")
		return
	}
	s.pruneLocked(now)
	g := s.newGrantLocked(entry.ClientID, entry.Scopes, entry.Resource, entry.API, entry.Username, now)
	access, refresh, expiresIn := s.issueTokensLocked(g, now)
	scopes := append([]string(nil), entry.Scopes...)
	s.mu.Unlock()

	writeTokenResponse(w, tokenResponse{
		AccessToken:  access,
		TokenType:    "Bearer",
		ExpiresIn:    expiresIn,
		RefreshToken: refresh,
		Scope:        strings.Join(scopes, " "),
	})
}

func (s *Server) refreshAccessToken(w http.ResponseWriter, r *http.Request) {
	rawRefresh := r.PostForm.Get("refresh_token")
	clientID := r.PostForm.Get("client_id")
	resource := r.PostForm.Get("resource")
	scopeRaw := r.PostForm.Get("scope")
	if rawRefresh == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "缺少 refresh_token。")
		return
	}
	if clientID == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client", "缺少 client_id。")
		return
	}

	key := secretKey(rawRefresh)
	now := s.now()
	s.mu.Lock()
	s.pruneLocked(now)
	entry := s.refreshTokens[key]
	if entry == nil {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token 无效、已轮换或已过期。")
		return
	}
	if entry.ClientID != clientID {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token 不属于该客户端。")
		return
	}
	if resource != "" && normalizeResource(resource) != normalizeResource(entry.Resource) {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource 与授权不一致。")
		return
	}
	scopes := append([]string(nil), entry.Scopes...)
	if scopeRaw != "" {
		requested := parseScopes(scopeRaw)
		if len(requested) > 0 {
			for _, sc := range requested {
				if !hasScope(entry.Scopes, sc) {
					s.mu.Unlock()
					writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "请求的 scope 超出原授权范围。")
					return
				}
			}
			scopes = requested
		}
	}
	g := s.grants[entry.GrantID]
	if g == nil {
		delete(s.refreshTokens, key)
		s.mu.Unlock()
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "授权已失效，请重新授权。")
		return
	}
	delete(s.refreshTokens, key)
	scopedGrant := *g
	scopedGrant.Scopes = scopes
	access, refresh, expiresIn := s.issueTokensLocked(&scopedGrant, now)
	s.mu.Unlock()

	writeTokenResponse(w, tokenResponse{
		AccessToken:  access,
		TokenType:    "Bearer",
		ExpiresIn:    expiresIn,
		RefreshToken: refresh,
		Scope:        strings.Join(scopes, " "),
	})
}

func writeTokenResponse(w http.ResponseWriter, resp tokenResponse) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, resp)
}

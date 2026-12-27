// Package oauthserver 为 blog-mcp 的 Streamable HTTP 端点提供 OAuth 2.1 授权服务器:
// 受保护资源元数据 (RFC 9728)、授权服务器元数据 (RFC 8414)、动态客户端注册 (RFC 7591)、
// 授权码 + PKCE (S256) 与刷新令牌。用户在本服务的授权页登录自己的 gin-vue-blog 后台账号,
// 拿到的是绑定到该用户后台 JWT 的授权, 不会使用配置文件里的静态账号。
package oauthserver

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"gin-vue-blog/blog-mcp/internal/blogapi"
	"gin-vue-blog/blog-mcp/internal/config"
)

const (
	scopeRead  = "blog.read"
	scopeWrite = "blog.write"

	defaultAccessTTL  = time.Hour
	defaultRefreshTTL = 30 * 24 * time.Hour
	defaultCodeTTL    = 5 * time.Minute
	defaultPendingTTL = 10 * time.Minute

	maxPendingAuthorizations = 10000
	maxAuthCodes             = 10000
	maxRegisteredClients     = 5000
)

// Server 同时持有 OAuth 的注册客户端、授权码、令牌与授权 (grant) 状态。
// 状态只保存在进程内存里; 重启后需要重新授权。公网客户端注册也只在内存中,
// 但授权端点会对回环 redirect_uri 的未知 client_id 宽松恢复, 让 DSH 这类本机客户端在服务重启后仍能继续授权。
type Server struct {
	cfg    config.Config
	logger *slog.Logger
	now    func() time.Time

	mu            sync.Mutex
	clients       map[string]*registeredClient
	pending       map[string]*pendingAuthorization
	codes         map[string]*authorizationCode
	grants        map[string]*grant
	accessTokens  map[string]*accessToken
	refreshTokens map[string]*refreshToken

	accessTTL  time.Duration
	refreshTTL time.Duration
	codeTTL    time.Duration
	pendingTTL time.Duration
}

type registeredClient struct {
	ID           string
	Name         string
	RedirectURIs []string
	Scope        string
	CreatedAt    time.Time
}

type pendingAuthorization struct {
	ID                  string
	ClientID            string
	ClientName          string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Scopes              []string
	State               string
	Resource            string
	ExpiresAt           time.Time
}

type authorizationCode struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	Scopes        []string
	Resource      string
	API           *blogapi.Client
	Username      string
	ExpiresAt     time.Time
}

type grant struct {
	ID        string
	ClientID  string
	Scopes    []string
	Resource  string
	API       *blogapi.Client
	Username  string
	CreatedAt time.Time
}

type accessToken struct {
	GrantID   string
	Scopes    []string
	Resource  string
	ExpiresAt time.Time
}

type refreshToken struct {
	GrantID   string
	ClientID  string
	Scopes    []string
	Resource  string
	ExpiresAt time.Time
}

// New 构造 OAuth 授权服务器。cfg 提供博客后端地址、超时、只读模式和可选的 public-url。
func New(cfg config.Config, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		cfg:           cfg,
		logger:        logger,
		now:           time.Now,
		clients:       make(map[string]*registeredClient),
		pending:       make(map[string]*pendingAuthorization),
		codes:         make(map[string]*authorizationCode),
		grants:        make(map[string]*grant),
		accessTokens:  make(map[string]*accessToken),
		refreshTokens: make(map[string]*refreshToken),
		accessTTL:     defaultAccessTTL,
		refreshTTL:    defaultRefreshTTL,
		codeTTL:       defaultCodeTTL,
		pendingTTL:    defaultPendingTTL,
	}
}

// ClientForGrant 返回某个 OAuth 授权用户专属的博客后台客户端; 该客户端持有该用户在授权页登录得到的后台 JWT,
// 并在 JWT 失效时用内存里的该用户账号密码自动重登。授权不存在时返回 nil。
func (s *Server) ClientForGrant(grantID string) *blogapi.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.grants[grantID]
	if g == nil {
		return nil
	}
	return g.API
}

// supportedScopes 返回当前模式允许申请的 scope。只读模式不提供 blog.write。
func (s *Server) supportedScopes() []string {
	if s.cfg.ReadOnly() {
		return []string{scopeRead}
	}
	return []string{scopeRead, scopeWrite}
}

func hasScope(scopes []string, scope string) bool {
	for _, s := range scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// parseScopes 从空格式的 scope 串解析并去重。
func parseScopes(raw string) []string {
	fields := splitSpace(raw)
	return uniqueStrings(fields)
}

func splitSpace(raw string) []string {
	var out []string
	start := -1
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case ' ', '\t', '\r', '\n':
			if start >= 0 {
				out = append(out, raw[start:i])
				start = -1
			}
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		out = append(out, raw[start:])
	}
	return out
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// resolveScopes 校验请求的 scope; 空 scope 默认授予服务器支持的全部 scope。
func (s *Server) resolveScopes(raw string) ([]string, bool) {
	supported := s.supportedScopes()
	requested := parseScopes(raw)
	if len(requested) == 0 {
		return supported, true
	}
	for _, sc := range requested {
		if !hasScope(supported, sc) {
			return nil, false
		}
	}
	return requested, true
}

func randomString(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// secretKey 是 OAuth 不透明凭据在内存表中的索引: 只保存 SHA-256, 不保存明文 token。
func secretKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (s *Server) pruneLocked(now time.Time) {
	for k, v := range s.pending {
		if !v.ExpiresAt.After(now) {
			delete(s.pending, k)
		}
	}
	for k, v := range s.codes {
		if !v.ExpiresAt.After(now) {
			delete(s.codes, k)
		}
	}
	for k, v := range s.accessTokens {
		if !v.ExpiresAt.After(now) {
			delete(s.accessTokens, k)
		}
	}
	for k, v := range s.refreshTokens {
		if !v.ExpiresAt.After(now) {
			delete(s.refreshTokens, k)
		}
	}
	referenced := make(map[string]struct{}, len(s.accessTokens)+len(s.refreshTokens))
	for _, v := range s.accessTokens {
		referenced[v.GrantID] = struct{}{}
	}
	for _, v := range s.refreshTokens {
		referenced[v.GrantID] = struct{}{}
	}
	for id := range s.grants {
		if _, ok := referenced[id]; !ok {
			delete(s.grants, id)
		}
	}
}

// issueTokensLocked 为 grant 生成一对新令牌; 调用方必须持有 s.mu 并已调用 pruneLocked。
func (s *Server) issueTokensLocked(g *grant, now time.Time) (accessRaw, refreshRaw string, expiresIn int) {
	accessRaw = randomString(32)
	refreshRaw = randomString(32)
	s.accessTokens[secretKey(accessRaw)] = &accessToken{
		GrantID:   g.ID,
		Scopes:    append([]string(nil), g.Scopes...),
		Resource:  g.Resource,
		ExpiresAt: now.Add(s.accessTTL),
	}
	s.refreshTokens[secretKey(refreshRaw)] = &refreshToken{
		GrantID:   g.ID,
		ClientID:  g.ClientID,
		Scopes:    append([]string(nil), g.Scopes...),
		Resource:  g.Resource,
		ExpiresAt: now.Add(s.refreshTTL),
	}
	return accessRaw, refreshRaw, int(s.accessTTL / time.Second)
}

func (s *Server) newGrantLocked(clientID string, scopes []string, resource string, api *blogapi.Client, username string, now time.Time) *grant {
	g := &grant{
		ID:        "gnt_" + randomString(24),
		ClientID:  clientID,
		Scopes:    append([]string(nil), scopes...),
		Resource:  resource,
		API:       api,
		Username:  username,
		CreatedAt: now,
	}
	s.grants[g.ID] = g
	return g
}

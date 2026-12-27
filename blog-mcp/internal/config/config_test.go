package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEffectiveAuthMode(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"stdio auto", Config{Transport: TransportStdio, AuthMode: "auto"}, "none"},
		{"http auto defaults to oauth", Config{Transport: TransportHTTP, AuthMode: "auto"}, "oauth"},
		{"http auto with auth token", Config{Transport: TransportHTTP, AuthMode: "auto", AuthToken: "secret"}, "token"},
		{"explicit oauth", Config{Transport: TransportHTTP, AuthMode: "oauth"}, "oauth"},
		{"explicit token", Config{Transport: TransportHTTP, AuthMode: "token", AuthToken: "secret"}, "token"},
		{"explicit none", Config{Transport: TransportHTTP, AuthMode: "none", Token: "jwt"}, "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.EffectiveAuthMode(); got != tt.want {
				t.Fatalf("EffectiveAuthMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidateOAuthRules(t *testing.T) {
	base := func() Config {
		cfg := Default()
		cfg.Transport = TransportHTTP
		cfg.Mode = "readwrite"
		cfg.AuthMode = "oauth"
		return cfg
	}
	t.Run("http oauth needs no static blog credentials", func(t *testing.T) {
		if err := base().Validate(); err != nil {
			t.Fatalf("Validate() = %v", err)
		}
	})
	t.Run("stdio cannot use oauth", func(t *testing.T) {
		cfg := base()
		cfg.Transport = TransportStdio
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "仅支持 transport=http") {
			t.Fatalf("Validate() = %v, want transport=http error", err)
		}
	})
	t.Run("oauth cannot mix with auth token", func(t *testing.T) {
		cfg := base()
		cfg.AuthToken = "secret"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "auth-token") {
			t.Fatalf("Validate() = %v, want auth-token conflict", err)
		}
	})
	t.Run("token mode requires auth token", func(t *testing.T) {
		cfg := base()
		cfg.AuthMode = "token"
		cfg.Token = "jwt"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "auth-token") {
			t.Fatalf("Validate() = %v, want missing auth-token error", err)
		}
	})
	t.Run("endpoint cannot collide with oauth routes", func(t *testing.T) {
		cfg := base()
		cfg.EndpointPath = "/oauth/token"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "oauth") {
			t.Fatalf("Validate() = %v, want oauth route collision error", err)
		}
	})
	t.Run("public url must be absolute http", func(t *testing.T) {
		cfg := base()
		cfg.PublicURL = "ftp://example.com/blog"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "public-url") {
			t.Fatalf("Validate() = %v, want public-url error", err)
		}
		cfg.PublicURL = "https://blog.example.com/prefix"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "public-url") {
			t.Fatalf("Validate() = %v, want public-url path prefix error", err)
		}
		cfg.PublicURL = "https://blog.example.com"
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
	})
}

func TestLoadHTTPDefaultsToOAuthWithoutCredentials(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blog-mcp.yml")
	content := "transport: http\nlisten: 127.0.0.1:0\nmode: readwrite\napi-url: http://127.0.0.1:8765\nendpoint-path: /mcp/\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"BLOG_MCP_TRANSPORT", "BLOG_MCP_LISTEN", "BLOG_MCP_ENDPOINT_PATH", "BLOG_MCP_API_URL",
		"BLOG_MCP_TOKEN", "BLOG_MCP_USERNAME", "BLOG_MCP_PASSWORD", "BLOG_MCP_MODE",
		"BLOG_MCP_AUTH_TOKEN", "BLOG_MCP_AUTH_MODE", "BLOG_MCP_PUBLIC_URL", "BLOG_MCP_LOG_FILE",
		"BLOG_MCP_HTTP_TIMEOUT_SECONDS",
	} {
		if old, ok := os.LookupEnv(name); ok {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
			name, old := name, old
			t.Cleanup(func() { _ = os.Setenv(name, old) })
		}
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if cfg.AuthMode != "auto" || cfg.EffectiveAuthMode() != "oauth" {
		t.Fatalf("auth mode = %q / %q, want auto / oauth", cfg.AuthMode, cfg.EffectiveAuthMode())
	}
	if cfg.EndpointPath != "/mcp" {
		t.Fatalf("endpoint = %q, want /mcp", cfg.EndpointPath)
	}
	if cfg.ReadOnly() {
		t.Fatal("expected readwrite mode")
	}
}

func TestClientEndpoint(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"loopback listen", Config{Listen: "127.0.0.1:18960", EndpointPath: "/mcp"}, "http://127.0.0.1:18960/mcp"},
		{"wildcard ipv4 shows loopback", Config{Listen: "0.0.0.0:19000", EndpointPath: "/mcp"}, "http://127.0.0.1:19000/mcp"},
		{"wildcard ipv6 shows loopback", Config{Listen: "[::]:19000", EndpointPath: "/custom"}, "http://127.0.0.1:19000/custom"},
		{"ipv6 host", Config{Listen: "[::1]:19000", EndpointPath: "/mcp"}, "http://[::1]:19000/mcp"},
		{"hostname", Config{Listen: "localhost:19000", EndpointPath: "/mcp"}, "http://localhost:19000/mcp"},
		{"public url wins", Config{Listen: "127.0.0.1:18960", EndpointPath: "/mcp", PublicURL: "https://mcp.example.com"}, "https://mcp.example.com/mcp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.ClientEndpoint(); got != tt.want {
				t.Fatalf("ClientEndpoint() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAdminTokenEnvAlias(t *testing.T) {
	t.Setenv("BLOG_MCP_ADMIN_TOKEN", "")
	t.Setenv("MCP_ADMIN_TOKEN", "from-secrets")
	cfg := Default()
	if err := applyEnv(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.AdminToken != "from-secrets" {
		t.Fatalf("AdminToken = %q, want alias value", cfg.AdminToken)
	}
	t.Setenv("BLOG_MCP_ADMIN_TOKEN", "explicit")
	if err := applyEnv(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.AdminToken != "explicit" {
		t.Fatalf("AdminToken = %q, want BLOG_MCP_ADMIN_TOKEN to win", cfg.AdminToken)
	}
}

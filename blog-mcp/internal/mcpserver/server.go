// Package mcpserver 把 gin-vue-blog 的后台 HTTP API 包装成 MCP 工具。
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gin-vue-blog/blog-mcp/internal/blogapi"
)

const (
	serverName  = "blog-mcp"
	serverTitle = "gin-vue-blog MCP"
)

// Options 是构造 MCP 服务端的可选参数。
type Options struct {
	// Version 会出现在 initialize 结果里，空值按 dev 处理。
	Version string
	// Logger 用于记录写工具的执行情况，空值使用 slog.Default()。
	Logger *slog.Logger
	// ClientForGrant 仅 HTTP OAuth 模式设置: 按 OAuth grant id 返回该授权用户专属的博客后台客户端。
	ClientForGrant func(grantID string) *blogapi.Client
	// StateFile 是工具启用/禁用状态的持久化文件。留空表示不持久化。
	StateFile string
}

type tools struct {
	api            *blogapi.Client
	logger         *slog.Logger
	clientForGrant func(grantID string) *blogapi.Client
	manager        *ToolManager
}

type apiClientCtxKey struct{}
type oauthScopesCtxKey struct{}

// client 优先取本次 OAuth 请求绑定的博客后台客户端, 否则退回进程级静态客户端(stdio / 静态 token)。
func (t *tools) client(ctx context.Context) *blogapi.Client {
	if c, ok := ctx.Value(apiClientCtxKey{}).(*blogapi.Client); ok && c != nil {
		return c
	}
	return t.api
}

// New 构造一个已注册好工具的 MCP 服务端。
// 只读模式下不会注册任何写工具，而不是注册后再在调用时拒绝。
func New(api *blogapi.Client, opts Options) *mcp.Server {
	opts.StateFile = ""
	server, _, err := newManaged(api, opts)
	if err != nil {
		panic(err)
	}
	return server
}

// NewManaged 构造服务端并返回工具管理器；状态文件里的禁用设置会在注册完成后立即生效。
func NewManaged(api *blogapi.Client, opts Options) (*mcp.Server, *ToolManager, error) {
	return newManaged(api, opts)
}

func newManaged(api *blogapi.Client, opts Options) (*mcp.Server, *ToolManager, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}

	server := mcp.NewServer(&mcp.Implementation{
		Name:        serverName,
		Title:       serverTitle,
		Description: "读写 gin-vue-blog 后台：文章、修订版本、分类、标签、专栏。",
		Version:     opts.Version,
	}, nil)

	t := &tools{api: api, logger: opts.Logger, clientForGrant: opts.ClientForGrant}
	manager := newToolManager(server, opts.StateFile, opts.Logger)
	t.manager = manager
	t.registerReadTools(server)
	if !api.ReadOnly() {
		t.registerWriteTools(server)
	}
	if err := manager.loadState(); err != nil {
		return nil, nil, err
	}
	return server, manager, nil
}

// addTool 把 handler 的结果序列化成 JSON 文本放进 Content。
// Out 固定为 any，由 handler 自己准备 CallToolResult；
// 返回的 error 会被 go-sdk 包装成 IsError=true 的 tool 结果。
func addTool[In any](t *tools, server *mcp.Server, tool *mcp.Tool, handler func(context.Context, In) (any, error)) {
	addToolWithGroup(t, server, tool, "read", handler)
}

func addToolWithGroup[In any](t *tools, server *mcp.Server, tool *mcp.Tool, group string, handler func(context.Context, In) (any, error)) {
	wrapped := func(ctx context.Context, request *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		if t.clientForGrant != nil {
			var grantID string
			var scopes []string
			if request != nil && request.Extra != nil && request.Extra.TokenInfo != nil {
				grantID = request.Extra.TokenInfo.UserID
				scopes = request.Extra.TokenInfo.Scopes
			}
			if grantID == "" {
				return nil, nil, errors.New("未认证的 MCP 请求：缺少 OAuth 访问令牌")
			}
			client := t.clientForGrant(grantID)
			if client == nil {
				return nil, nil, errors.New("OAuth 授权已失效，请在客户端重新连接并授权")
			}
			ctx = context.WithValue(ctx, apiClientCtxKey{}, client)
			ctx = context.WithValue(ctx, oauthScopesCtxKey{}, append([]string(nil), scopes...))
		}
		out, err := handler(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		text, err := json.Marshal(out)
		if err != nil {
			return nil, nil, fmt.Errorf("序列化工具结果失败: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(text)}},
		}, nil, nil
	}
	install := func() { mcp.AddTool(server, tool, wrapped) }
	install()
	if t.manager != nil {
		t.manager.register(tool, group, install)
	}
}

// addWriteTool 在 addTool 的基础上记录写操作的审计日志。
func addWriteTool[In any](t *tools, server *mcp.Server, tool *mcp.Tool, handler func(context.Context, In) (any, error)) {
	addToolWithGroup(t, server, tool, "write", func(ctx context.Context, in In) (any, error) {
		if t.clientForGrant != nil {
			scopes, _ := ctx.Value(oauthScopesCtxKey{}).([]string)
			if !hasScope(scopes, "blog.write") {
				err := errors.New("当前 OAuth 授权只包含 blog.read 权限，无法调用写工具；请在客户端重新授权并授予 blog.write")
				t.logger.Warn("MCP 写工具缺少 blog.write 权限", "tool", tool.Name)
				return nil, err
			}
		}
		out, err := handler(ctx, in)
		if err != nil {
			t.logger.Warn("MCP 写工具执行失败", "tool", tool.Name, "error", err)
			return nil, err
		}
		t.logger.Info("MCP 写工具已执行", "tool", tool.Name)
		return out, nil
	})
}

var readOnlyAnnotations = &mcp.ToolAnnotations{
	ReadOnlyHint:   true,
	IdempotentHint: true,
	OpenWorldHint:  boolPtr(false),
}

// writeAnnotations 用于会修改或删除既有数据的写工具。
var writeAnnotations = &mcp.ToolAnnotations{
	ReadOnlyHint:    false,
	DestructiveHint: boolPtr(true),
	IdempotentHint:  false,
	OpenWorldHint:   boolPtr(false),
}

// additiveAnnotations 用于只新增数据的写工具。
var additiveAnnotations = &mcp.ToolAnnotations{
	ReadOnlyHint:    false,
	DestructiveHint: boolPtr(false),
	IdempotentHint:  false,
	OpenWorldHint:   boolPtr(false),
}

func boolPtr(v bool) *bool { return &v }

func hasScope(scopes []string, want string) bool {
	for _, scope := range scopes {
		if scope == want {
			return true
		}
	}
	return false
}

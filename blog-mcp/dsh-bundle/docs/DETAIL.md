# gin-vue-blog MCP

这个 bundle 通过 DSH 自带的 MCP 客户端（`@deepseek-ai/dsh-mcp-client`）以 **stdio** 方式拉起本地 `blog-mcp` 可执行文件，公开名为 `mcp__blog__*` 的工具。

## 前置条件

1. gin-vue-blog 后端已启动，默认地址 `http://127.0.0.1:8765`（可在 `blog-mcp.yml` 的 `api-url` 修改）。
2. 已构建 `E:/mygit/gin-vue-blog/blog-mcp/bin/blog-mcp.exe`（在 `blog-mcp` 目录执行 `go build -o bin/blog-mcp.exe ./cmd/blog-mcp`）。
3. 已编辑 `E:/mygit/gin-vue-blog/blog-mcp/blog-mcp.yml`，把 `username` / `password`（或 `token`）换成真实的后台凭据。文件里的占位文字只能让服务启动并列出工具，调用需要鉴权的工具时会返回登录失败。
4. `mode: readonly` 时只暴露 9 个只读工具；`mode: readwrite` 时暴露 25 个工具（含写入、删除、修订恢复）。

当前本机安装状态：`@local/blog-mcp 0.1.0` 已在本机 DSH profile 生效，25 个 `mcp__blog__*` 工具已出现，`blog_health` 返回 `backend.ok: true`、`logged_in: false`。原因是 `blog-mcp.yml` 尚未填写真实后台凭据（仍是占位文字）；填入后重连 MCP，再调一次 `blog_health` 确认 `logged_in: true` 即可使用读写工具。

## 常用工具

`blog_health` 检查后端与登录态；`blog_article_list` / `blog_article_get` 查询文章；`blog_article_create` / `blog_article_update` 写作；`blog_options` 查分类、标签、专栏 ID；`blog_revision_list` / `blog_revision_get` / `blog_revision_restore` 处理修订版本。

如果仓库换了位置，请直接修改 `cordis.patch.yml` 里的 `command` / `cwd`。

## Streamable HTTP（0.2.0 起推荐，支持 OAuth）

同一个 `bin/blog-mcp.exe` 也可以用 HTTP 方式运行，DSH 里的 MCP 连接器填 `http://127.0.0.1:18960/mcp`（或反向代理后的地址），不需要 `Authorization` 头，也无需在配置里预填博客账号：

```powershell
$env:BLOG_MCP_USERNAME = $null; $env:BLOG_MCP_PASSWORD = $null  # 可选；OAuth HTTP 模式不读取静态博客凭据
bin\blog-mcp.exe -transport http -listen 127.0.0.1:18960 -mode readwrite -api-url http://127.0.0.1:8765
```

客户端收到 401 的 `WWW-Authenticate: Bearer resource_metadata="..."` 后会自动发现授权服务器、动态注册、打开浏览器授权页；在授权页输入自己的 gin-vue-blog 后台账号密码后，这个 OAuth 授权（grant）的 25 个工具就都以该用户的身份调用博客后端。只读启动（`-mode readonly`）只暴露 9 个只读工具并只允许 `blog.read` scope。授权状态保存在进程内存，重启后需要重新授权；HTTP 模式仍需要能访问 gin-vue-blog 后端 `/api/login` 与后台接口。

授权页和元数据端点的行为、安全边界与限制见仓库 `blog-mcp/README.md` 第 5.1、5.2 节。上面的 0.1.0 stdio bundle 依然可用，但与 HTTP 连接器同时启用会在 DSH 中出现两份同前缀工具，建议按需只启用一个。

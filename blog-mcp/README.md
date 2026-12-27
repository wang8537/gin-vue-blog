# blog-mcp

把 **gin-vue-blog** 后台 HTTP API 包装成 [Model Context Protocol](https://modelcontextprotocol.io/) 服务，让 DSH / Claude Desktop 等 MCP 客户端用自然语言查询、撰写和管理博客文章。

- 独立 Go 模块，位于仓库 `blog-mcp/` 目录，不修改 `gin-blog-server` 与 `gin-blog-front`。
- 同时支持 **stdio**（本地客户端拉起）和 **Streamable HTTP**（远程 / 多客户端）两种传输。
- HTTP 默认启用 **MCP 标准 OAuth 授权**：DSH 等支持 OAuth 的 MCP 客户端会自动发现授权服务器、动态注册、打开浏览器授权页；用户用自己的 gin-vue-blog 后台账号登录，每个 OAuth 授权（grant）绑定到该用户自己的后台登录态，不再共用配置文件里的静态账号。仍可选固定 `auth-token` 或关闭鉴权。
- `readonly` 模式下只注册 9 个只读工具；`readwrite` 模式注册 25 个工具。只读模式下写工具根本不会暴露给模型，而非调用时才拒绝。

## 1. 前置条件与构建

- 已安装 Go 1.25+（本机用 Go 1.27.5 验证）。
- gin-vue-blog 后端已启动，默认 `http://127.0.0.1:8765`。
- 一个能调用博客后台接口的后台账号（或后台签发的 JWT）。**不要用博客前台普通注册用户**，那类账号没有后台文章管理权限。

在 `blog-mcp/` 目录下：

```powershell
go build -trimpath -ldflags "-s -w -X main.version=0.2.0" -o bin/blog-mcp.exe ./cmd/blog-mcp
go test ./...
go vet ./...
```

## 2. 配置

所有配置项见 [`blog-mcp.example.yml`](blog-mcp.example.yml)。可复制为 `blog-mcp.yml` 后填写真实凭据（已存在该文件时不要覆盖）：

```powershell
if (-not (Test-Path blog-mcp.yml)) { Copy-Item blog-mcp.example.yml blog-mcp.yml }
notepad blog-mcp.yml
```

优先级：**命令行参数 > 环境变量 `BLOG_MCP_*` > 配置文件 > 默认值**。

| 配置项（YAML / 命令行 / 环境变量） | 默认值 | 说明 |
| --- | --- | --- |
| `transport` / `-transport` / `BLOG_MCP_TRANSPORT` | `stdio` | `stdio` 或 `http`（也接受 `streamable-http`） |
| `api-url` / `-api-url` / `BLOG_MCP_API_URL` | `http://127.0.0.1:8765` | 博客后端地址，不带结尾斜杠 |
| `token` / `-token` / `BLOG_MCP_TOKEN` | 空 | 已签发的 JWT；填了就不再自动登录。OAuth 模式下不使用静态博客凭据 |
| `username` `password` / `-username` `-password` / `BLOG_MCP_USERNAME` `BLOG_MCP_PASSWORD` | 空 | 非 OAuth 模式下后台账号密码；blog-mcp 自动登录换取 JWT，过期/被撤销会重登一次并重试 |
| `mode` / `-mode` / `BLOG_MCP_MODE` | `readwrite` | `readonly` 只注册读工具；`readwrite` 注册全部 25 个 |
| `http-timeout-seconds` / `-http-timeout-seconds` / `BLOG_MCP_HTTP_TIMEOUT_SECONDS` | `30` | 请求后端的超时秒数 |
| `listen` / `-listen` / `BLOG_MCP_LISTEN` | `127.0.0.1:18960` | 仅 `http`：监听地址 |
| `endpoint-path` / `-endpoint-path` / `BLOG_MCP_ENDPOINT_PATH` | `/mcp` | 仅 `http`：MCP 端点路径 |
| `auth-mode` / `-auth-mode` / `BLOG_MCP_AUTH_MODE` | `auto` | HTTP 端点鉴权：`auto`（有 `auth-token` 用 `token`，否则用 `oauth`）、`oauth`、`token`、`none`；`stdio` 在 auto 下不鉴权 |
| `auth-token` / `-auth-token` / `BLOG_MCP_AUTH_TOKEN` | 空 | 仅 `http` 的 `token` 模式：要求客户端携带固定 `Authorization: Bearer <值>`；`oauth` 模式禁止与它同时配置 |
| `public-url` / `-public-url` / `BLOG_MCP_PUBLIC_URL` | 空 | OAuth 对外基础 URL（反向代理/自定义域名时配置，如 `https://blog.example.com`）；只允许协议+主机根地址，不支持路径前缀；留空按请求 `Host`（及 `X-Forwarded-Proto`）推导 |
| `log-file` / `-log-file` / `BLOG_MCP_LOG_FILE` | 空（stderr） | 写操作审计日志输出文件；stdio 下日志只写 stderr/文件，不污染 JSON-RPC 流 |
| `admin-token` / `-admin-token` / `BLOG_MCP_ADMIN_TOKEN` | 空（不开放管理接口） | 仅 `http`：工具管理接口 `/admin/api/` 的独立 Bearer token，与博客后台 JWT、`auth-token` 无关；不能含空白字符 |
| `state-file` / `-state-file` / `BLOG_MCP_STATE_FILE` | `blog-mcp-state.json` | 工具启停状态文件（记录被禁用的工具名，重启后仍生效）；相对路径按启动时工作目录解析，已加入 `.gitignore` |

也可以完全用命令行参数启动，不必写配置文件（stdio 本地模式需要后台账号或 JWT）：

```powershell
bin\blog-mcp.exe -mode readonly -api-url http://127.0.0.1:8765 -token "<JWT>"
```

HTTP + OAuth 模式不需要在配置文件里预先写入任何博客后台账号：后台凭据由用户在浏览器授权页输入。`auth-mode=oauth` 时即使残留占位账号也不会被工具调用使用（每个 grant 使用自己的登录态）。

`blog-mcp.yml`、`bin/`、`*.log` 均已加入 `.gitignore`；不要提交真实账号、密码或 token。

## 3. 在 DSH 中使用

仓库内提供了 DSH 本地 bundle：[`dsh-bundle/`](dsh-bundle/)。它通过 DSH 内置的 `@deepseek-ai/dsh-mcp-client` 以 stdio 拉起本机二进制：

- bundle 包名 `@local/blog-mcp`，行 ID `blog-mcp`，serverName 固定为 `blog`；
- DSH 中公开的工具名是 `mcp__blog__<rawName>`，例如 `mcp__blog__blog_article_list`；
- bundle 里的 `command` / `cwd` 写的是本机绝对路径 `E:/mygit/gin-vue-blog/blog-mcp/...`。仓库搬到别处或换机器时，需要同步修改 [`dsh-bundle/cordis.patch.yml`](dsh-bundle/cordis.patch.yml) 并重新安装 bundle；或者改用下面的 Streamable HTTP 方式。

安装与验证步骤（由 DSH 的 bundle 安装流程完成）：

1. 先完成第 1、2 步：构建 `bin/blog-mcp.exe`，填好 `blog-mcp.yml` 中真实的后台账号密码或 token。
2. 在 DSH 中安装本地 bundle 目录 `blog-mcp/dsh-bundle`（profile 的插件/bundle 管理）。
3. 在会话工具列表或工具的 MCP 客户端状态里确认出现 `mcp__blog__*` 工具；先调用 `mcp__blog__blog_health`，应返回 `backend.ok: true`、`logged_in: true` 及当前用户。

> 本机（2026-12-26）已完成第 2 步：`@local/blog-mcp 0.1.0` 安装返回 `application: applied`，DSH 会话里出现全部 25 个 `mcp__blog__*` 工具，并已实际调用 `mcp__blog__blog_health` 验证连通（`backend.ok: true`、`mode: readwrite`、`logged_in: false`）。第 3 步的 `logged_in: true` 尚待填入真实凭据后确认。
>
> `blog-mcp.yml` 里的占位账号只能让服务启动并让 DSH 列出工具；调用需要鉴权的工具会返回博客后端 code=1004「用户名或密码错误」。填上真实凭据后即可正常使用。修改配置后如果连接未重载，可重启该会话或通过插件/连接器页面重连 MCP。
>
> 注意：占位账号同样会被提交给博客后端登录，反复调用鉴权工具会触发后端登录限流（code=1005「登录失败次数过多，请稍后再试」）。如果已经触发，请停止用占位账号调用，等待限流窗口结束后改用真实凭据；若短时间无法等待，可以直接在 `blog-mcp.yml` 填后台签发的有效 `token`（有 token 时不再调用登录接口）。
>
> 上面记录的是 **0.1.0 stdio bundle** 的安装验证。0.2.0 新增的是 **HTTP + OAuth** 连接方式（见第 5 节）：在 DSH 中新建一个 Streamable HTTP 连接器，填 `http://127.0.0.1:18960/mcp`（或你反向代理后的地址），不需要手写任何 `Authorization` 头；客户端收到 401 的 `WWW-Authenticate` 后会自动走 OAuth 发现与授权，浏览器打开本服务的授权页后输入自己的后台账号密码即可。一个 DSH 会话里可同时保留原来的 stdio bundle 与新的 HTTP 连接器，二者暴露的工具名前缀都是 `mcp__blog__*`，请按需只启用一个，避免重复。

## 4. 在其它 MCP 客户端中使用（stdio）

客户端配置示例（Claude Desktop 等通用 JSON；路径按本机调整）：

```json
{
  "mcpServers": {
    "blog": {
      "command": "E:/mygit/gin-vue-blog/blog-mcp/bin/blog-mcp.exe",
      "args": ["-config", "E:/mygit/gin-vue-blog/blog-mcp/blog-mcp.yml"]
    }
  }
}
```

也可以不传 `-config`，把客户端进程工作目录设为 `blog-mcp/`，会自动读取该目录的 `blog-mcp.yml`。

## 5. Streamable HTTP 服务

```powershell
# 读写、仅本机、默认 OAuth 鉴权（HTTP 未设置 auth-token 时 auto → oauth）
bin\blog-mcp.exe -transport http -listen 127.0.0.1:18960 -endpoint-path /mcp -mode readwrite

# 可选：只读 OAuth 服务（只签发/允许 blog.read，写工具不注册）
bin\blog-mcp.exe -transport http -listen 127.0.0.1:18960 -mode readonly

# 可选：不使用 OAuth，退回静态 Bearer（适合单用户脚本/旧客户端）
bin\blog-mcp.exe -transport http -listen 127.0.0.1:18960 -auth-mode token -auth-token "<长随机串>"
```

- MCP 端点：`http://127.0.0.1:18960/mcp`
- 进程存活探针（不需要鉴权）：`GET http://127.0.0.1:18960/healthz` → `{"status":"ok"}`；这是 MCP 服务自身的探针，不等同于博客后端健康检查（后者用 `blog_health`）。
- 客户端配置（DSH 的 mcp-client 或通用 Streamable HTTP 客户端）：

```yaml
serverName: blog
transport: streamable-http
url: http://127.0.0.1:18960/mcp
expandTemplates: false
```

### 5.1 OAuth 授权流程（HTTP 默认）

- 不带 token 访问 `/mcp` 返回 `401`，`WWW-Authenticate: Bearer resource_metadata="<base>/.well-known/oauth-protected-resource/mcp"`，客户端据此发现授权服务器。
- 元数据：`GET /.well-known/oauth-protected-resource/mcp`（RFC 9728）与 `GET /.well-known/oauth-authorization-server`（RFC 8414，同时支持带端点的路径变体，以及 PRM 的根路径变体）。
- 动态客户端注册：`POST /oauth/register`（RFC 7591，公共客户端 `token_endpoint_auth_method=none` + PKCE）。回环回调可用 `http://127.0.0.1:<port>/callback` / `http://localhost:<port>/...` / `[::1]`，其它回调必须 https。`client_name` 会转义后显示在授权页。
- 授权：`GET /oauth/authorize` 显示登录页；提交后台用户名/密码后本服务用其调用 gin-vue-blog 的 `/api/login` 校验。登录失败保留授权请求并显示错误；成功则发放一次性授权码并 302 回注册的 `redirect_uri`（带 `code`、`state`、`iss`）。
- 令牌：`POST /oauth/token` 支持 `authorization_code`（必须回传同一 `redirect_uri` + `client_id` + PKCE `S256` `code_verifier`）与 `refresh_token`。access token 有效期 1 小时，refresh token 30 天且每次刷新都轮换（旧 refresh 立即失效）。授权码 5 分钟有效、仅可兑换一次，错误 verifier / client_id / redirect_uri 也会消耗掉它。
- 权限范围：`readwrite` 可申请 `blog.read blog.write`；`readonly` 只支持 `blog.read`。只拿到 `blog.read` 的 access token 调写工具会被 MCP 层以错误拒绝，不会向后端发请求。
- 每个 OAuth grant 的 MCP 工具请求通过 `auth.TokenInfo.UserID` 对应到授权页登录的那位用户专属 `blogapi.Client`（持其后台 JWT；JWT 过期时用该 grant 内存里的账号密码重登一次）。不同用户的 grant 互不串用，配置文件里的静态账号在 OAuth 模式下不参与工具调用。
- 固定 token 模式：设置了 `auth-token` 且 `auth-mode=auto`（或显式 `-auth-mode token`），所有 `/mcp` 请求必须带 `Authorization: Bearer <auth-token>`，不提供 OAuth 元数据；`auth-mode=none` 会禁用鉴权并在日志中警告（只适合仅本机的临时调试）。
- 对外的生产部署应把服务放到带 TLS 的反向代理后面，并配置 `public-url: https://blog.example.com`（根地址；路径前缀暂不支持）。若反向代理终止 TLS，请确认它传递正确的 `Host` 与 `X-Forwarded-Proto`，否则发现的 URL 会对不上。

> 状态说明：OAuth 授权服务器已通过包内 httptest 集成测试（发现、DCR、登录页、错误密码不消耗请求、PKCE、一次性授权码、scope 限制、refresh 轮换、跨 grant 用户隔离、WWW-Authenticate），并用编译出的 `bin/blog-mcp.exe` 真实监听端口做了协议冒烟：PRM/AS 元数据 200、`/mcp` 无令牌 401 且带正确 `WWW-Authenticate`、`POST /oauth/register` 201、授权页渲染登录表单且客户端名称已转义、坏 token 请求 400。**真实 DSH 浏览器走完授权页并用有效 gin-vue-blog 账号登录的端到端验证尚未进行**（目前没有可用的后台凭据，另外本机 DSH 现存安装仍是 0.1.0 stdio bundle）；HTTP 的自动发现/401 行为与前面核对过的 DSH mcp-client OAuth 流程设计一致。

### 5.2 实现限制（请知悉）

- 所有 OAuth 状态（注册客户端、待授权请求、授权码、access/refresh token、grant 及其后台 JWT/凭据）**只保存在进程内存**，重启即失效，需要重新授权。DSH 在内存注册表丢失后的旧 `client_id` 若回调仍是回环地址，本服务会宽松接纳以便重新授权。
- 不实现撤销端点、同意记录、多租户或持久化；多个用户同时使用时，每人各点一次自己的授权页即可（授权页没有 CSRF token，但授权 POST 只接受服务端生成的随机 `request_id`，且 `SameSite` 默认的浏览器行为与本地访问场景下风险有限；如需公网多用户请自行再评估）。
- 授权页登录会把后台密码交给本 MCP 服务并保留在内存中用于后台 JWT 过期重登；日志不会打印密码，但内存转储可读取。若不能接受这一点，请改用固定 `auth-token` 或只读 token（若使用 OAuth 则每次 JWT 过期需重新授权）。
- 账号登录受 gin-vue-blog 后端登录限流约束；不要在授权页反复试错密码。

### 5.3 工具管理接口与后台「MAC服务」页

- gin-vue-blog 后台「设置 → MAC服务」页（`gin-blog-admin/src/views/setting/mcp/index.vue`）由 `gvb-server` 代理到 blog-mcp 的 `/admin/api/`，页面分「接入配置」「工具管理」两块，可查看全部工具并逐个启用/停用；停用的工具不会出现在 `tools/list` 中，也不能被调用，重启 blog-mcp 后仍保持停用（状态记在 `state-file`）。
- blog-mcp 侧需要以 `-transport http` 启动并配置 `admin-token`（或环境变量 `BLOG_MCP_ADMIN_TOKEN`），管理接口才开放；不配置时 `/admin/api/*` 返回 404。接口本身不做 OAuth，只校验 `Authorization: Bearer <admin-token>`：
  - `GET /admin/api/status` → `{name, version, mode, readOnly, total, enabled, disabled, serviceEnabled}`
  - `GET /admin/api/tools` → `{tools: [...], status: {...}}`
  - `PUT /admin/api/tools/{name}`，请求体 `{"enabled": true|false}` → `{tool, status}`
  - `PUT /admin/api/service`，请求体 `{"enabled": true|false}` → `{status}`：MCP 服务总开关
  - `GET /admin/api/client-config` → `{serverName, url, authMode, headers?, json}`：可直接粘贴给 MCP 客户端的配置（`json` 是格式化好的 `mcpServers` 文本）

### 5.4 MCP 服务总开关与客户端配置

- **服务总开关**（后台「MAC服务」页「接入配置」里的「MAC服务」开关，停用前会二次确认）：
  - 停用后 HTTP 端点 `/mcp` 一律返回 `503`（JSON 提示「MCP 服务已停用，请在博客后台的 MAC服务页重新启用」），检查发生在鉴权之前，所以 OAuth 未授权、固定 token、`none` 三种模式的客户端都无法连接或调用任何工具。
  - 停用只关 HTTP 入口：`/healthz`、OAuth 元数据、授权页和管理接口 `/admin/api/*`（后台「MAC服务」页）仍可用，方便在后台重新启用；`stdio` 模式不走 HTTP，因此不受此开关影响。
  - 开关状态与工具启停共用 `state-file`（字段 `serviceEnabled`，缺省视为启用），**重启 blog-mcp 后仍然保持**；状态写入失败时切换会回滚并提示，不会出现界面显示已停用但重启后失效的情况。
  - 与「停用单个工具」的区别：单个工具停用只是从 `tools/list` 隐藏并拒绝调用，其余工具照常；服务停用是整个端点不可用。
- **客户端配置**：管理接口按当前启动参数生成配置（服务名 `blog-mcp`，URL 来自 `public-url` + `endpoint-path`，未配 `public-url` 时用 `listen` 推导：`0.0.0.0`/`::` 会变成 `127.0.0.1`），后台页面展示并提供「一键复制」：

  ```json
  {
    "mcpServers": {
      "blog-mcp": {
        "url": "http://127.0.0.1:18960/mcp",
        "headers": { "Authorization": "Bearer <auth-token>" }
      }
    }
  }
  ```

  - `auth-mode=oauth`（默认）或 `none` 时没有 `headers`，不会在配置里放任何密钥；`oauth` 下客户端读取 `401` 的 `WWW-Authenticate` 后走发现流程，首次连接需要在浏览器用博客后台账号登录授权。
  - `auth-mode=token` 时配置里的 `Authorization: Bearer <auth-token>` **就是明文固定令牌**，只在已登录的后台管理页显示，请勿粘贴到公开场合；泄露后请更换 `auth-token` 重启 blog-mcp。`admin-token` 和后台账号密码永远不会出现在客户端配置里。
  - 需要对外提供时请配置 `public-url`（如 `https://blog.example.com`），生成的配置会自动指向对外地址。
- gin-blog-server 侧配置：`config.yml` / `config.docker.yml` 的 `MCP.admin-url`（默认本机 `http://127.0.0.1:18960`，容器内默认 `http://gvb-mcp:18960`）、`MCP.admin-token`、`MCP.timeout-seconds`（默认 5）；也可用环境变量 `MCP_ADMIN_URL` / `MCP_ADMIN_TOKEN` / `MCP_TIMEOUT_SECONDS` 覆盖。
- 容器部署（推荐）：`blog-mcp/Dockerfile` 构建的 `gvb-mcp` 镜像已经包含在 `deploy/start/docker-compose.yml` 里，随 `deploy/bootstrap.sh` 一起启动，不需要在宿主机上另跑 blog-mcp。compose 给 `gvb-mcp` 传入 `BLOG_MCP_TRANSPORT=http`、`BLOG_MCP_MODE=readwrite`、`BLOG_MCP_AUTH_MODE=oauth`、`BLOG_MCP_STATE_FILE=/data/blog-mcp-state.json` 和 `env_file: .env.secrets`（`MCP_ADMIN_TOKEN` 会作为 `BLOG_MCP_ADMIN_TOKEN` 的别名读取；显式设置 `BLOG_MCP_ADMIN_TOKEN` 时优先）。`gvb-server` 的 `MCP_ADMIN_URL` 默认 `http://gvb-mcp:18960`，两边在同一 compose 网络内通过服务名访问。
- `bootstrap.sh` 还会推导并传入 `BLOG_MCP_PUBLIC_URL`（OAuth issuer / 客户端连接用的对外地址）：优先 `.env` 或 shell 里的 `MCP_PUBLIC_URL`，否则按 `SERVER_NAME` 和 HTTPS / Caddy 端口推断。对外反代：`gvb-web` 的 nginx 模板把 `/mcp`、`/oauth/*`、`/.well-known/oauth-*` 代理到 `gvb-mcp:18960`，Caddy 模式下这些路径由 Caddy 直接反代；工具状态持久化到宿主机 `${DATA_DIRECTORY}/data/mcp/blog-mcp-state.json`。
- 宿主机运行（仅本地开发）：仍可照常在 `blog-mcp/` 下 `go build` 后以 `bin\blog-mcp.exe -transport http -listen 127.0.0.1:18960 -mode readwrite -admin-token "<MCP_ADMIN_TOKEN>"` 启动，并在 `deploy/start/.env` 里把 `MCP_ADMIN_URL` 改成宿主机可达的地址（此时需要让容器访问到它）；compose 默认值已经指向 `gvb-mcp` 容器，不再使用 `host.docker.internal`。
- 状态文件损坏时 blog-mcp 启动会报错中止，而不是静默重置；删除状态文件即恢复全部工具启用。

## 6. 工具一览

原始 MCP 工具名为下表 `blog_*`；DSH 中前缀为 `mcp__blog__`。JSON Schema 由 Go 输入结构生成，所有工具都以单个 JSON 文本块返回结果；业务失败以 MCP `isError` 结果返回错误文本。

### 只读（9 个，readonly 模式同样可用）

| 工具 | 作用 |
| --- | --- |
| `blog_health` | 博客后端可达性、MCP 模式、登录态与当前用户；写前/报错先调用 |
| `blog_article_list` | 分页查文章（不含正文）：page_num、page_size（1-100）、title、category_id、tag_id、type、status、is_delete、series、sort、date_from/date_to；默认 page=1、size=10、只看正常文章 |
| `blog_article_get` | 按 id 取完整文章（正文、分类、标签、专栏、publish_at 等） |
| `blog_revision_list` | 某文章的历史修订列表（元数据，不含正文），参数 article_id |
| `blog_revision_get` | 按修订 id 取完整标题+正文 |
| `blog_category_list` | 分类分页列表（带 article_count），支持 keyword、order_by、order |
| `blog_tag_list` | 标签分页列表（带 article_count），参数同上 |
| `blog_series_list` | 所有专栏名称 |
| `blog_options` | 一次性返回 categories、tags（`{value: ID, label: 名称}`）与 series |

### 写作与文章管理（readwrite 模式额外 12 个）

| 工具 | 作用 / 关键参数 |
| --- | --- |
| `blog_article_create` | 新建文章：title 必填；content、desc、img、type（1 原创/2 转载/3 翻译，默认 1）、status（1 公开/2 私密/3 草稿/4 定时，默认 3）、is_top、original_url、publish_at、series、series_order、category_name、tag_names。分类/标签不存在时自动创建 |
| `blog_article_update` | 局部修改：只传要改的字段（指针字段），服务端读取当前文章合并后整篇保存，不会误清空未传字段；`category_name=""` 移出分类，`tag_names=[]` 清空标签，`img=""` 用站点默认封面；修改会生成修订 |
| `blog_article_publish` | 改发布状态：id、status、可选 publish_at（status=4 时必填，RFC3339 且晚于当前时间；其它状态不要传） |
| `blog_article_top` | 单篇置顶/取消：id、is_top |
| `blog_article_recycle` | 批量软删除进回收站（is_delete=true）或恢复（false）：ids（1-500） |
| `blog_article_purge` | 永久物理删除：ids + 必须 `confirm=true`；会同时删评论、修订、收藏和通知，不可恢复 |
| `blog_article_batch_status` | 批量改私密(2)/草稿(3)；批量公开不允许，用 publish |
| `blog_article_batch_category` | 批量移到分类 category_id（0=未分类，目标须已存在） |
| `blog_article_batch_series` | 批量归入专栏 series（空字符串移出） |
| `blog_article_batch_tags` | 批量加/移标签：ids、tag_ids（1-100，须已存在）、mode=add\|remove |
| `blog_article_publish_now` | 立即把选中的定时文章转公开，不等预约时间：ids；只对 status=4、未删除、正文非空的文章生效，非定时/已删除/空正文会跳过，返回 published/skipped |
| `blog_revision_restore` | 把修订 id 的标题+正文恢复到文章，当前内容会先存一条修订 |

### 分类与标签管理（readwrite 模式额外 4 个）

| 工具 | 作用 |
| --- | --- |
| `blog_category_save` | 新建（id 不传/0）或改名（传 id）：name 不超过 20 字、不重名 |
| `blog_category_delete` | 批量删除 ids（1-500）：分类下存在未删除文章时后端拒绝 |
| `blog_tag_save` | 新建/改名标签 |
| `blog_tag_delete` | 批量删除标签：存在未删除文章时后端拒绝 |

## 7. 设计要点与安全提示

- HTTP 响应包 `{code,message,data}` 统一解析；`code != 0` 转为可读的 `APIError`。遇到 1201/1202/1203/1204/1210（token 无效/过期/撤销）且配置了账号密码时自动重新登录并重试一次，并发调用只登录一次。
- 写请求有审计日志（tool 名 + 成功/失败）；`blog_article_purge` 强制 `confirm=true`，`blog_article_recycle` 为可恢复的软删除。
- 更新采用「读当前文章 → 合并 → 全量保存 → 回读详情」。因为博客后台的保存接口是全量替换：不合并会把未传字段清空，传空值默认值也可能误清字段。`publish_at` 只在 status=4 时发送，其它状态后端会清空它。
- 所有参数在 MCP 侧先校验（正整数 id、批量上限 500、状态/类型枚举、时间 RFC3339 等），再交给后端做业务校验。
- `blog_options` 取分类/标签选项与专栏列表，模型在调用需要 ID 的批量工具前可先查 ID。
- `mode: readonly` 时服务端不注册任何写工具；要在共享环境进一步降低风险，请用后端只读/低权限账号，并优先把 MCP 监听在回环地址。
- HTTP 模式下 `auth-mode` 默认 `auto`：有 `auth-token` 时用静态 Bearer，否则自动启用 OAuth。`oauth` 与 `auth-token` 不能同时配置；`token` 模式缺少 `auth-token` 会启动失败；`none` 会禁用鉴权并记录警告。
- OAuth 授权页、发现/注册/令牌端点的行为与安全边界见第 5.1、5.2 节。
- 不要把 `blog-mcp.yml`、日志或 token 提交到 git。

## 8. 测试与验证

`internal/mcpserver/server_test.go` 用内存传输（go-sdk `NewInMemoryTransports`）和 `httptest` 假后端（支持账号登录、文章读写、修订、分类标签、批量操作）覆盖：两种模式的工具目录（25 / 9）、健康检查与登录、列表筛选参数、新建默认值、局部更新不误清空、发布状态与 publish_at 语义、回收站与批量删除、物理删除确认、修订读取与恢复、分类标签 CRUD、时间规范化等。

`internal/config/config_test.go` 覆盖 auth-mode 自动选择、oauth/token/none 校验、public-url 限制与 HTTP 无静态凭据默认走 OAuth。`internal/oauthserver/oauth_test.go` 使用独立假博客后端 + 真实 go-sdk Streamable HTTP Client 覆盖：PRM/AS 元数据、401 `WWW-Authenticate`、DCR 校验、授权页转义、授权码 PKCE 与一次性、错误密码不消耗授权请求、refresh 轮换与跨客户端拒绝、按 scope 拒绝写工具（且不发后端请求）、两个用户各自 grant 的 `blog_health` 身份隔离、`public-url` 对外地址等。

```powershell
cd blog-mcp
go test ./...
```

本机验证情况：

- 0.1.0 的 `go build`、`go test ./...`、`go vet ./...` 通过，生成过 `bin/blog-mcp.exe`（`-version` 输出 `0.1.0`）。
- stdio 冒烟：实际拉起二进制，`initialize` 返回 `blog-mcp 0.1.0`，`tools/list` 在 readwrite 下为 25 个、`BLOG_MCP_MODE=readonly` 下为 9 个。Streamable HTTP 冒烟：`GET /healthz` 返回 `{"status":"ok"}`；`POST /mcp` 无 Bearer 或错误 Bearer 均 401，正确 Bearer 能完成 MCP 握手并列出 25 个工具；两种传输下的 `blog_health` 都可调用。
- 实际博客后端 `GET http://127.0.0.1:8765/api/healthz` 返回 `{"status":"ok"}`；博客后端匿名/默认账号 `admin/123456` 登录返回 code=1004（说明本机账号密码不是上游默认值）。
- DSH bundle `@local/blog-mcp 0.1.0` 已安装并生效（见第 3 节），也通过 DSH 实际调用 `mcp__blog__blog_health`。
- 因此真实博客后端的读写调用尚未用有效凭据端到端验证；`blog-mcp.yml` 留了占位账号，填入真实后台账号密码或 token 后即可用 `blog_health` 自检，再用 `blog_options`、`blog_article_list` 等读取验证。
- 0.2.0（OAuth）：`go vet ./...`、`go test ./...` 通过（config、mcpserver、oauthserver；未运行 `-race`，本机 CGO 未启用）；`go build -trimpath -ldflags "-s -w -X main.version=0.2.0"` 生成 `bin/blog-mcp.exe`，`-version` 输出 `0.2.0`。
- 0.2.0 真实 HTTP 冒烟（临时实例监听 `127.0.0.1:18961`，OAuth、readwrite，博后端 `http://127.0.0.1:8765/api/healthz` 当时返回 `{"status":"ok"}`）：`/healthz` 200；`/.well-known/oauth-protected-resource` 与 `/.../mcp` 均 200 且返回 `resource=http://127.0.0.1:18961/mcp`、`authorization_servers=[http://127.0.0.1:18961]`、scopes `blog.read blog.write`；`/.well-known/oauth-authorization-server` 200 且声明 endpoints、S256、none 客户端、`authorization_response_iss_parameter_supported=true`；`POST /mcp` 无令牌 401，`WWW-Authenticate: Bearer resource_metadata="http://127.0.0.1:18961/.well-known/oauth-protected-resource/mcp"`；`POST /oauth/register`（client_name `<b>smoke</b>`，redirect_uri `http://127.0.0.1:18961/callback`，scope 含读写）201 并返回 `client_id`；随后 `GET /oauth/authorize` 200 渲染含 `request_id` 与密码框的授权页，`client_name` 已 HTML 转义、页面无原始 `<b>` 注入；错 `code_verifier` 的 token 请求返回 400 `invalid_request`。冒烟后进程已停止，临时日志文件已删除。
- 0.2.0 真实本地 OAuth 端到端（同一临时实例 `127.0.0.1:18961`，OAuth、readwrite，后端 `http://127.0.0.1:8765`）：用 go-sdk 官方 `auth.AuthorizationCodeHandler` 作为 MCP 客户端（动态注册 + PKCE + 回环回调 `127.0.0.1:18962/callback`，同一进程内用脚本向授权页 POST 真实后台账号），完整走通「401 → 发现 PRM/AS → DCR → 授权页 GET → 提交账号密码 POST → 拿到 code → 换 access/refresh token → initialize」；连上后 `tools/list` 返回 25 个工具，`blog_health` 返回 `logged_in: true`、`user: {id: 1, nickname: "admin"}`，`blog_article_list` 与 `blog_options` 均返回 code 0（当前本地测试库为空：total 0）。此流程验证了 OAuth 运行时语义与真实博客后端账号打通；仍**未**在 DSH 客户端里用浏览器手工点一遍授权页，现有 0.1.0 stdio bundle 也保持原状。

## 9. 目录结构

```
blog-mcp/
├─ cmd/blog-mcp/main.go           # 入口：参数/配置、stdio 或 Streamable HTTP、Bearer 鉴权、优雅退出
├─ internal/config/config.go      # YAML + 环境变量 + 默认值 + 校验
├─ internal/blogapi/client.go     # 后端 HTTP 客户端：响应包、APIError、JWT 自动登录/重试
├─ internal/oauthserver/          # OAuth 授权服务器：oauth.go(状态/令牌/grant)、authorize.go(登录页)、endpoints.go(元数据/DCR/鉴权)、token.go(令牌端点)、oauth_test.go
├─ internal/mcpserver/server.go   # MCP server 组装、工具注册辅助、工具注解
├─ internal/mcpserver/toolmanager.go     # 工具启停管理：内存启停 + state-file 持久化
├─ internal/mcpserver/admin_http.go      # /admin/api/ 管理接口（供博客后台代理调用）
├─ internal/mcpserver/tools_article.go   # 健康、文章、修订工具
├─ internal/mcpserver/tools_taxonomy.go  # 分类、标签、专栏、选项工具
├─ internal/mcpserver/server_test.go     # 内存 MCP + 假后端测试
├─ blog-mcp.example.yml           # 配置示例（可提交）
├─ blog-mcp.yml                   # 本机真实配置（已忽略，不要提交）
├─ dsh-bundle/                    # DSH 配置型 bundle（stdio 连接本地 MCP）
└─ bin/blog-mcp.exe               # 构建产物（已忽略）
```

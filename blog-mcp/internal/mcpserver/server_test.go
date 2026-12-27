package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gin-vue-blog/blog-mcp/internal/blogapi"
	"gin-vue-blog/blog-mcp/internal/config"
)

// ---------- 假博客后端 ----------

const fakeToken = "fake-token-123"

type fakeArticle struct {
	ID           int
	Title        string
	Desc         string
	Content      string
	Img          string
	Type         int
	Status       int
	IsTop        bool
	IsDelete     bool
	OriginalURL  string
	PublishAt    *time.Time
	Series       string
	SeriesOrder  int
	CategoryID   int
	CategoryName string
	TagNames     []string
}

type fakeRequest struct {
	Method string
	Path   string
	Query  url.Values
	Body   json.RawMessage
}

type fakeBackend struct {
	mu         sync.Mutex
	token      string
	loginCount int
	reqs       []fakeRequest
	articles   map[int]*fakeArticle
	nextID     int
	nextCatID  int
	nextTagID  int
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		token:     fakeToken,
		articles:  map[int]*fakeArticle{},
		nextID:    101,
		nextCatID: 10,
		nextTagID: 20,
	}
}

func (f *fakeBackend) seed(a *fakeArticle) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.articles[a.ID] = a
}

func (f *fakeBackend) lastRequest(method, path string) fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].Method == method && f.reqs[i].Path == path {
			return f.reqs[i]
		}
	}
	return fakeRequest{}
}

func (f *fakeBackend) countRequests(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

func (f *fakeBackend) detailLocked(a *fakeArticle) map[string]any {
	tags := make([]map[string]any, 0, len(a.TagNames))
	for i, name := range a.TagNames {
		tags = append(tags, map[string]any{"id": i + 1, "name": name})
	}
	var category any
	if a.CategoryName != "" {
		category = map[string]any{"id": a.CategoryID, "name": a.CategoryName}
	}
	return map[string]any{
		"id":              a.ID,
		"title":           a.Title,
		"desc":            a.Desc,
		"content":         a.Content,
		"img":             a.Img,
		"type":            a.Type,
		"status":          a.Status,
		"is_top":          a.IsTop,
		"is_delete":       a.IsDelete,
		"original_url":    a.OriginalURL,
		"publish_at":      a.PublishAt,
		"series":          a.Series,
		"series_order":    a.SeriesOrder,
		"category_id":     a.CategoryID,
		"category":        category,
		"tags":            tags,
		"reading_minutes": 5,
	}
}

func writeOK(w http.ResponseWriter, data any) {
	raw, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(w, `{"code":0,"message":"success","data":%s}`, raw)
}

func writeOKRaw(w http.ResponseWriter, data string) {
	_, _ = fmt.Fprintf(w, `{"code":0,"message":"success","data":%s}`, data)
}

func writeFail(w http.ResponseWriter, code int, msg string) {
	raw, _ := json.Marshal(msg)
	_, _ = fmt.Fprintf(w, `{"code":%d,"message":%s,"data":%s}`, code, raw, raw)
}

func (f *fakeBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs = append(f.reqs, fakeRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: append(json.RawMessage(nil), raw...)})
	f.mu.Unlock()

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/healthz":
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	case r.Method == http.MethodPost && path == "/api/login":
		var in struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		_ = json.Unmarshal(raw, &in)
		if in.Username != "admin" || in.Password != "secret" {
			writeFail(w, 1004, "用户名或密码错误")
			return
		}
		f.mu.Lock()
		f.loginCount++
		f.mu.Unlock()
		writeOK(w, map[string]any{"token": f.token})
		return
	}

	if r.Header.Get("Authorization") != "Bearer "+f.token {
		writeFail(w, 1203, "无效的 token")
		return
	}

	switch {
	case r.Method == http.MethodGet && path == "/api/user/info":
		writeOK(w, map[string]any{
			"id": 1, "email": "admin@example.com", "nickname": "admin", "avatar": "https://a.png",
			"article_like_set": []string{}, "comment_like_set": []string{},
		})
	case r.Method == http.MethodGet && path == "/api/article/list":
		writeOKRaw(w, `{"page_num":1,"page_size":10,"total":0,"page_data":[]}`)
	case r.Method == http.MethodPost && path == "/api/article":
		f.handleSaveArticle(w, raw)
	case r.Method == http.MethodGet && path == "/api/article/revision/list":
		writeOK(w, []map[string]any{{"id": 7, "article_id": 42, "title": "旧版", "nickname": "admin"}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/article/revision/"):
		writeOK(w, map[string]any{"id": 7, "article_id": 42, "title": "旧版", "content": "旧的内容"})
	case r.Method == http.MethodPost && path == "/api/article/revision/restore":
		writeOK(w, map[string]any{"id": 8, "article_id": 42, "title": "旧版"})
	case r.Method == http.MethodGet && path == "/api/article/series/list":
		writeOK(w, []string{"Go 进阶"})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/article/"):
		id := strings.TrimPrefix(path, "/api/article/")
		f.mu.Lock()
		var found *fakeArticle
		for k, a := range f.articles {
			if fmt.Sprint(k) == id {
				cp := *a
				found = &cp
			}
		}
		var detail map[string]any
		if found != nil {
			detail = f.detailLocked(found)
		}
		f.mu.Unlock()
		if found == nil {
			writeFail(w, 6002, "文章不存在或已被删除")
			return
		}
		writeOK(w, detail)
	case r.Method == http.MethodPut && path == "/api/article/top":
		writeOKRaw(w, "null")
	case r.Method == http.MethodPut && path == "/api/article/soft-delete":
		writeOKRaw(w, "1")
	case r.Method == http.MethodDelete && path == "/api/article":
		writeOKRaw(w, "2")
	case r.Method == http.MethodPut && path == "/api/article/batch/status":
		writeOKRaw(w, "1")
	case r.Method == http.MethodPut && path == "/api/article/batch/category":
		writeOKRaw(w, "1")
	case r.Method == http.MethodPut && path == "/api/article/batch/series":
		writeOKRaw(w, "1")
	case r.Method == http.MethodPut && path == "/api/article/batch/tags":
		var in struct {
			Mode string `json:"mode"`
		}
		_ = json.Unmarshal(raw, &in)
		if in.Mode == "add" {
			writeOKRaw(w, "null")
		} else {
			writeOKRaw(w, "1")
		}
	case r.Method == http.MethodPut && path == "/api/article/publish-now":
		writeOK(w, map[string]any{"published": 1, "skipped": 1})
	case r.Method == http.MethodGet && path == "/api/category/list":
		writeOKRaw(w, `{"page_num":1,"page_size":10,"total":0,"page_data":[]}`)
	case r.Method == http.MethodGet && path == "/api/tag/list":
		writeOKRaw(w, `{"page_num":1,"page_size":10,"total":0,"page_data":[]}`)
	case r.Method == http.MethodGet && path == "/api/category/option":
		writeOK(w, []map[string]any{{"value": 1, "label": "Go"}})
	case r.Method == http.MethodGet && path == "/api/tag/option":
		writeOK(w, []map[string]any{{"value": 2, "label": "MCP"}})
	case (r.Method == http.MethodPost || r.Method == http.MethodDelete) && (path == "/api/category" || path == "/api/tag" || path == "/api/category/" || path == "/api/tag/"):
		if r.Method == http.MethodPost {
			var in struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &in)
			writeOK(w, map[string]any{"id": 3, "name": in.Name})
		} else {
			writeOKRaw(w, "1")
		}
	// 兼容：删除分类/标签在真实后端是 DELETE /api/category 与 DELETE /api/tag
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/category/"):
		writeOKRaw(w, "1")
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/tag/"):
		writeOKRaw(w, "1")
	default:
		writeFail(w, 404, "fake backend 未处理: "+r.Method+" "+path)
	}
}

func (f *fakeBackend) handleSaveArticle(w http.ResponseWriter, raw []byte) {
	var in struct {
		ID           int      `json:"id"`
		Title        string   `json:"title"`
		Desc         string   `json:"desc"`
		Content      string   `json:"content"`
		Img          string   `json:"img"`
		Type         int      `json:"type"`
		Status       int      `json:"status"`
		IsTop        bool     `json:"is_top"`
		OriginalURL  string   `json:"original_url"`
		PublishAt    string   `json:"publish_at"`
		Series       string   `json:"series"`
		SeriesOrder  int      `json:"series_order"`
		CategoryName string   `json:"category_name"`
		TagNames     []string `json:"tag_names"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeFail(w, 400, "请求参数格式错误")
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		writeFail(w, 400, "标题不能为空")
		return
	}
	if in.Status != 3 && strings.TrimSpace(in.Content) == "" {
		writeFail(w, 400, "正文不能为空")
		return
	}
	if in.Status < 1 || in.Status > 4 {
		writeFail(w, 400, "status 参数错误")
		return
	}
	if in.Type == 0 {
		in.Type = 1
	}
	var publishAt *time.Time
	if in.Status == 4 {
		if in.PublishAt == "" {
			writeFail(w, 400, "定时发布时间必须晚于当前时间")
			return
		}
		tm, err := time.Parse(time.RFC3339, in.PublishAt)
		if err != nil {
			writeFail(w, 400, "publish_at 格式错误")
			return
		}
		publishAt = &tm
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	var a *fakeArticle
	created := false
	if in.ID == 0 {
		created = true
		a = &fakeArticle{ID: f.nextID}
		f.nextID++
	} else {
		existing, ok := f.articles[in.ID]
		if !ok {
			writeFail(w, 6002, "文章不存在或已被删除")
			return
		}
		cp := *existing
		a = &cp
	}
	a.Title = strings.TrimSpace(in.Title)
	a.Desc = in.Desc
	a.Content = in.Content
	a.Img = in.Img
	a.Type = in.Type
	a.Status = in.Status
	a.IsTop = in.IsTop
	a.OriginalURL = in.OriginalURL
	a.PublishAt = publishAt
	a.Series = strings.TrimSpace(in.Series)
	a.SeriesOrder = in.SeriesOrder
	catName := strings.TrimSpace(in.CategoryName)
	if catName != "" {
		if a.CategoryName != catName {
			a.CategoryID = f.nextCatID
			f.nextCatID++
		}
		a.CategoryName = catName
	} else {
		a.CategoryID = 0
		a.CategoryName = ""
	}
	tags := make([]string, 0, len(in.TagNames))
	seen := map[string]bool{}
	for _, t := range in.TagNames {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		tags = append(tags, t)
	}
	a.TagNames = tags
	f.articles[a.ID] = a
	if !created {
		// 保存后返回 Article 模型（无 tags/category 预加载），这里只保证有 id
		writeOK(w, map[string]any{"id": a.ID, "title": a.Title})
		return
	}
	writeOK(w, map[string]any{"id": a.ID, "title": a.Title})
}

// ---------- 测试环境 ----------

type testEnv struct {
	session *mcp.ClientSession
	fake    *fakeBackend
}

func newTestEnv(t *testing.T, mode string) *testEnv {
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
	server := New(api, Options{Version: "test", Logger: logger})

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
	t.Cleanup(func() {
		_ = session.Close()
		cancel()
		select {
		case <-serverErr:
		case <-time.After(3 * time.Second):
		}
	})
	return &testEnv{session: session, fake: fake}
}

func (e *testEnv) call(t *testing.T, tool string, args map[string]any) (string, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := e.session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s) 协议错误: %v", tool, err)
	}
	return toolResultText(res), res.IsError
}

func toolResultText(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if v, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(v.Text)
		}
	}
	return sb.String()
}

func mustOK(t *testing.T, tool, text string, isErr bool) {
	t.Helper()
	if isErr {
		t.Fatalf("%s 返回 IsError: %s", tool, text)
	}
}

func mustFail(t *testing.T, tool, text string, isErr bool) {
	t.Helper()
	if !isErr {
		t.Fatalf("%s 应该失败，但返回成功: %s", tool, text)
	}
}

func decodeJSON(t *testing.T, text string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), out); err != nil {
		t.Fatalf("解析工具结果 JSON 失败: %v; 原文: %s", err, text)
	}
}

func TestToolCatalogByMode(t *testing.T) {
	readWrite := newTestEnv(t, "readwrite")
	res, err := readWrite.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != 25 {
		names := make([]string, len(res.Tools))
		for i, tl := range res.Tools {
			names[i] = tl.Name
		}
		t.Fatalf("读写模式应注册 25 个工具，实际 %d: %v", len(res.Tools), names)
	}
	byName := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		byName[tl.Name] = tl
		if tl.Description == "" {
			t.Errorf("工具 %s 缺少描述", tl.Name)
		}
	}
	for _, name := range []string{
		"blog_health", "blog_article_list", "blog_article_get", "blog_revision_list", "blog_revision_get",
		"blog_category_list", "blog_tag_list", "blog_series_list", "blog_options",
		"blog_article_create", "blog_article_update", "blog_article_publish", "blog_article_top",
		"blog_article_recycle", "blog_article_purge", "blog_article_batch_status", "blog_article_batch_category",
		"blog_article_batch_series", "blog_article_batch_tags", "blog_article_publish_now", "blog_revision_restore",
		"blog_category_save", "blog_category_delete", "blog_tag_save", "blog_tag_delete",
	} {
		if byName[name] == nil {
			t.Errorf("缺少工具 %s", name)
		}
	}
	for _, name := range []string{"blog_health", "blog_article_list", "blog_article_get", "blog_revision_list", "blog_revision_get", "blog_category_list", "blog_tag_list", "blog_series_list", "blog_options"} {
		if tl := byName[name]; tl != nil && (tl.Annotations == nil || !tl.Annotations.ReadOnlyHint) {
			t.Errorf("读工具 %s 应标记 ReadOnlyHint", name)
		}
	}
	if tl := byName["blog_article_create"]; tl != nil {
		if tl.Annotations == nil || tl.Annotations.ReadOnlyHint {
			t.Errorf("写工具 blog_article_create 不应标记只读")
		}
		if tl.InputSchema == nil {
			t.Errorf("blog_article_create 缺少 InputSchema")
		}
	}

	readOnly := newTestEnv(t, "readonly")
	roRes, err := readOnly.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools(readonly): %v", err)
	}
	if len(roRes.Tools) != 9 {
		t.Fatalf("只读模式应只注册 9 个读工具，实际 %d", len(roRes.Tools))
	}
	for _, tl := range roRes.Tools {
		for _, banned := range []string{"create", "update", "publish", "purge", "delete", "save", "restore", "recycle", "batch", "top"} {
			if strings.Contains(tl.Name, banned) && tl.Name != "blog_article_list" {
				t.Errorf("只读模式暴露了写工具 %s", tl.Name)
			}
		}
	}
	// 只读模式调用写工具：协议层应报 unknown tool（IsError 或 error 都算拒绝）。
	res2, err2 := readOnly.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "blog_article_create", Arguments: map[string]any{"title": "x"}})
	if err2 == nil && (res2 == nil || !res2.IsError) {
		t.Fatalf("只读模式不应能调用写工具: %+v", res2)
	}
	if n := readOnly.fake.countRequests(http.MethodPost, "/api/article"); n != 0 {
		t.Fatalf("只读模式不应发出保存请求，实际 %d 次", n)
	}
}

func TestHealthAndLogin(t *testing.T) {
	e := newTestEnv(t, "readwrite")
	text, isErr := e.call(t, "blog_health", nil)
	mustOK(t, "blog_health", text, isErr)
	var out healthOutput
	decodeJSON(t, text, &out)
	if !out.Backend.OK || out.Mode != "readwrite" {
		t.Fatalf("健康检查结果异常: %s", text)
	}
	if !out.LoggedIn || out.User == nil || out.User.Nickname != "admin" {
		t.Fatalf("应已登录并返回用户信息: %s", text)
	}
	if out.AuthError != "" {
		t.Fatalf("不该有登录错误: %s", out.AuthError)
	}
	// 多次调用只登录一次
	_, _ = e.call(t, "blog_health", nil)
	e.fake.mu.Lock()
	loginCount := e.fake.loginCount
	e.fake.mu.Unlock()
	if loginCount != 1 {
		t.Fatalf("应只自动登录 1 次，实际 %d 次", loginCount)
	}
}

func TestArticleListQuery(t *testing.T) {
	e := newTestEnv(t, "readwrite")

	text, isErr := e.call(t, "blog_article_list", nil)
	mustOK(t, "blog_article_list", text, isErr)
	req := e.fake.lastRequest(http.MethodGet, "/api/article/list")
	if req.Query == nil {
		t.Fatalf("没有捕获到列表请求")
	}
	q := req.Query
	if q.Get("page_num") != "1" || q.Get("page_size") != "10" {
		t.Errorf("默认分页参数应为 1/10，实际 %q", q.Encode())
	}
	if q.Get("is_delete") != "false" {
		t.Errorf("默认应只看正常文章 is_delete=false，实际 %q", q.Get("is_delete"))
	}

	text, isErr = e.call(t, "blog_article_list", map[string]any{
		"page_num": 2, "page_size": 20, "title": " 标题 ", "category_id": 5, "tag_id": 9,
		"type": 1, "status": 3, "is_delete": true, "series": "Go", "sort": "updated",
		"date_from": "2026-01-01", "date_to": "2026-01-31",
	})
	mustOK(t, "blog_article_list", text, isErr)
	q = e.fake.lastRequest(http.MethodGet, "/api/article/list").Query
	want := map[string]string{
		"page_num": "2", "page_size": "20", "title": "标题", "category_id": "5", "tag_id": "9",
		"type": "1", "status": "3", "is_delete": "true", "series": "Go", "sort": "updated",
		"date_from": "2026-01-01", "date_to": "2026-01-31",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("查询参数 %s 应为 %q，实际 %q", k, v, got)
		}
	}
}

func TestArticleCreateDefaults(t *testing.T) {
	e := newTestEnv(t, "readwrite")

	text, isErr := e.call(t, "blog_article_create", map[string]any{"title": "第一篇"})
	mustOK(t, "blog_article_create", text, isErr)
	req := e.fake.lastRequest(http.MethodPost, "/api/article")
	var payload map[string]any
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		t.Fatalf("解析保存请求体失败: %v; %s", err, req.Body)
	}
	if payload["status"].(float64) != 3 {
		t.Errorf("默认状态应为 3 草稿，实际 %v", payload["status"])
	}
	if payload["type"].(float64) != 1 {
		t.Errorf("默认类型应为 1 原创，实际 %v", payload["type"])
	}
	if strings.TrimSpace(payload["title"].(string)) != "第一篇" {
		t.Errorf("标题未按预期传递: %v", payload["title"])
	}
	if _, has := payload["publish_at"]; has {
		t.Errorf("非定时文章不应发送 publish_at: %v", payload["publish_at"])
	}
	if tags, ok := payload["tag_names"].([]any); !ok || len(tags) != 0 {
		t.Errorf("tag_names 应始终是非 null 数组: %v", payload["tag_names"])
	}
	var out map[string]any
	decodeJSON(t, text, &out)
	if out["id"].(float64) != 101 {
		t.Errorf("应返回新建文章详情（id=101），实际: %s", text)
	}
	if out["title"] != "第一篇" || out["status"].(float64) != 3 {
		t.Errorf("返回详情异常: %s", text)
	}

	// status=1 但正文为空：由后端拒绝，工具结果应为 IsError 且带后端提示
	text, isErr = e.call(t, "blog_article_create", map[string]any{"title": "无正文", "status": 1})
	mustFail(t, "blog_article_create", text, isErr)
	if !strings.Contains(text, "正文不能为空") {
		t.Errorf("应透传后端错误文本，实际: %s", text)
	}

	// status=4 缺 publish_at：本地校验直接报错，不发请求
	before := e.fake.countRequests(http.MethodPost, "/api/article")
	text, isErr = e.call(t, "blog_article_create", map[string]any{"title": "定时文章", "status": 4})
	mustFail(t, "blog_article_create", text, isErr)
	if !strings.Contains(text, "publish_at") {
		t.Errorf("应提示需要 publish_at，实际: %s", text)
	}
	if after := e.fake.countRequests(http.MethodPost, "/api/article"); after != before {
		t.Errorf("校验失败时不应请求后端保存")
	}

	// 非定时状态传 publish_at：本地拒绝
	text, isErr = e.call(t, "blog_article_create", map[string]any{"title": "草稿", "publish_at": "2026-12-31T09:00:00+08:00"})
	mustFail(t, "blog_article_create", text, isErr)

	// 定时文章正常创建：publish_at 原样传给后端
	text, isErr = e.call(t, "blog_article_create", map[string]any{
		"title": "定时文章", "content": "正文", "status": 4, "publish_at": "2026-12-31T09:00:00+08:00",
	})
	mustOK(t, "blog_article_create", text, isErr)
	payload = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["publish_at"] != "2026-12-31T09:00:00+08:00" {
		t.Errorf("定时发布时间应透传，实际 %v", payload["publish_at"])
	}
	if payload["status"].(float64) != 4 {
		t.Errorf("status 应为 4，实际 %v", payload["status"])
	}
}

func TestArticleUpdateMergesUntouchedFields(t *testing.T) {
	e := newTestEnv(t, "readwrite")
	e.fake.seed(&fakeArticle{
		ID: 42, Title: "旧标题", Desc: "旧摘要", Content: "旧正文", Img: "https://old.png",
		Type: 2, Status: 2, IsTop: false, OriginalURL: "https://orig.example/1",
		Series: "Go 进阶", SeriesOrder: 3, CategoryID: 11, CategoryName: "后端", TagNames: []string{"Go", "MCP"},
	})

	text, isErr := e.call(t, "blog_article_update", map[string]any{"id": 42, "title": "新标题"})
	mustOK(t, "blog_article_update", text, isErr)
	var payload map[string]any
	if err := json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload); err != nil {
		t.Fatalf("解析保存请求体失败: %v", err)
	}
	want := map[string]any{
		"id": float64(42), "title": "新标题", "desc": "旧摘要", "content": "旧正文", "img": "https://old.png",
		"type": float64(2), "status": float64(2), "is_top": false, "original_url": "https://orig.example/1",
		"series": "Go 进阶", "series_order": float64(3), "category_name": "后端",
	}
	for k, v := range want {
		if fmt.Sprint(payload[k]) != fmt.Sprint(v) {
			t.Errorf("未修改字段 %s 应保持 %v，实际 %v", k, v, payload[k])
		}
	}
	tags, _ := payload["tag_names"].([]any)
	if len(tags) != 2 || tags[0] != "Go" || tags[1] != "MCP" {
		t.Errorf("未传 tag_names 时应保留原标签，实际 %v", payload["tag_names"])
	}
	if _, has := payload["publish_at"]; has {
		t.Errorf("非定时文章不应发送 publish_at: %v", payload["publish_at"])
	}
	var out map[string]any
	decodeJSON(t, text, &out)
	if out["title"] != "新标题" || out["content"] != "旧正文" {
		t.Errorf("应返回更新后的完整详情: %s", text)
	}

	// 显式清空标签 / 取消分类 / 置顶
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 42, "tag_names": []string{}, "category_name": "", "is_top": true})
	mustOK(t, "blog_article_update", text, isErr)
	payload = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["category_name"] != "" {
		t.Errorf("显式传空 category_name 应移出分类，实际 %v", payload["category_name"])
	}
	if tags, ok := payload["tag_names"].([]any); !ok || len(tags) != 0 {
		t.Errorf("显式传空 tag_names 应清空标签，实际 %v", payload["tag_names"])
	}
	if payload["is_top"] != true {
		t.Errorf("is_top 应更新为 true，实际 %v", payload["is_top"])
	}
	out = map[string]any{}
	decodeJSON(t, text, &out)
	if out["is_top"] != true {
		t.Errorf("返回详情 is_top 应为 true: %s", text)
	}

	// 不存在的文章：透传后端 6002 错误
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 999, "title": "x"})
	mustFail(t, "blog_article_update", text, isErr)
	if !strings.Contains(text, "文章不存在或已被删除") {
		t.Errorf("应透传后端文章不存在提示: %s", text)
	}
}

func TestArticleUpdatePublishAtSemantics(t *testing.T) {
	e := newTestEnv(t, "readwrite")
	pub := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	e.fake.seed(&fakeArticle{ID: 43, Title: "定时", Content: "正文", Img: "i", Type: 1, Status: 4, PublishAt: &pub})

	// 只改正文：保留定时状态和发布时间
	text, isErr := e.call(t, "blog_article_update", map[string]any{"id": 43, "content": "新正文"})
	mustOK(t, "blog_article_update", text, isErr)
	var payload map[string]any
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["status"].(float64) != 4 {
		t.Errorf("应保留 status=4，实际 %v", payload["status"])
	}
	if payload["publish_at"] != "2026-12-31T01:00:00Z" {
		t.Errorf("应保留原 publish_at（RFC3339），实际 %v", payload["publish_at"])
	}

	// 改成草稿：publish_at 应被清除（不发送）
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 43, "status": 3})
	mustOK(t, "blog_article_update", text, isErr)
	payload = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["status"].(float64) != 3 {
		t.Errorf("status 应改写为 3，实际 %v", payload["status"])
	}
	if _, has := payload["publish_at"]; has {
		t.Errorf("改回草稿时不应发送 publish_at: %v", payload["publish_at"])
	}

	// 再改定时但没有 publish_at：本地报错
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 43, "status": 4})
	mustFail(t, "blog_article_update", text, isErr)

	// 非定时状态显式传 publish_at：本地报错
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 43, "publish_at": "2026-12-31T09:00:00+08:00"})
	mustFail(t, "blog_article_update", text, isErr)
	if !strings.Contains(text, "仅在 status=4") {
		t.Errorf("应提示 publish_at 仅定时可用，实际: %s", text)
	}

	// 格式错误
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 43, "status": 4, "publish_at": "2026-12-31 09:00:00"})
	mustFail(t, "blog_article_update", text, isErr)
	if !strings.Contains(text, "RFC3339") {
		t.Errorf("应提示 RFC3339 格式，实际: %s", text)
	}

	// 正确设置定时
	text, isErr = e.call(t, "blog_article_update", map[string]any{"id": 43, "status": 4, "publish_at": "2026-12-31T09:00:00+08:00"})
	mustOK(t, "blog_article_update", text, isErr)
	payload = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["publish_at"] != "2026-12-31T09:00:00+08:00" || payload["status"].(float64) != 4 {
		t.Errorf("定时设置异常: status=%v publish_at=%v", payload["status"], payload["publish_at"])
	}
}

func TestArticlePublishTool(t *testing.T) {
	e := newTestEnv(t, "readwrite")
	e.fake.seed(&fakeArticle{ID: 44, Title: "草稿", Content: "正文", Img: "i", Type: 1, Status: 3})

	text, isErr := e.call(t, "blog_article_publish", map[string]any{"id": 44, "status": 1})
	mustOK(t, "blog_article_publish", text, isErr)
	var payload map[string]any
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["status"].(float64) != 1 || payload["title"] != "草稿" || payload["content"] != "正文" {
		t.Errorf("发布会改变状态且保留其他字段，实际: %v", payload)
	}

	text, isErr = e.call(t, "blog_article_publish", map[string]any{"id": 44, "status": 4, "publish_at": "2026-12-30T08:00:00+08:00"})
	mustOK(t, "blog_article_publish", text, isErr)
	payload = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article").Body, &payload)
	if payload["status"].(float64) != 4 || payload["publish_at"] != "2026-12-30T08:00:00+08:00" {
		t.Errorf("定时发布参数异常: %v", payload)
	}

	// status 非法
	text, isErr = e.call(t, "blog_article_publish", map[string]any{"id": 44, "status": 9})
	mustFail(t, "blog_article_publish", text, isErr)
	// 公开状态携带 publish_at 会被拒绝
	text, isErr = e.call(t, "blog_article_publish", map[string]any{"id": 44, "status": 1, "publish_at": "2026-12-30T08:00:00+08:00"})
	mustFail(t, "blog_article_publish", text, isErr)
	// 不存在的文章
	text, isErr = e.call(t, "blog_article_publish", map[string]any{"id": 404, "status": 2})
	mustFail(t, "blog_article_publish", text, isErr)
}

func TestBatchDeleteAndValidation(t *testing.T) {
	e := newTestEnv(t, "readwrite")

	// 物理删除必须 confirm=true，未确认时不能请求后端
	text, isErr := e.call(t, "blog_article_purge", map[string]any{"ids": []int{1, 2}})
	mustFail(t, "blog_article_purge", text, isErr)
	if n := e.fake.countRequests(http.MethodDelete, "/api/article"); n != 0 {
		t.Fatalf("未确认时不应请求物理删除，实际 %d 次", n)
	}
	text, isErr = e.call(t, "blog_article_purge", map[string]any{"ids": []int{1, 2}, "confirm": true})
	mustOK(t, "blog_article_purge", text, isErr)
	req := e.fake.lastRequest(http.MethodDelete, "/api/article")
	var ids []int
	if err := json.Unmarshal(req.Body, &ids); err != nil || len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Errorf("DELETE /api/article 请求体应为 ids 数组，实际 %s", req.Body)
	}
	var out map[string]any
	decodeJSON(t, text, &out)
	if out["affected"].(float64) != 2 {
		t.Errorf("应返回 affected=2，实际: %s", text)
	}

	// 批量状态只允许 2/3
	text, isErr = e.call(t, "blog_article_batch_status", map[string]any{"ids": []int{1}, "status": 1})
	mustFail(t, "blog_article_batch_status", text, isErr)
	text, isErr = e.call(t, "blog_article_batch_status", map[string]any{"ids": []int{1}, "status": 2})
	mustOK(t, "blog_article_batch_status", text, isErr)
	var body map[string]any
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPut, "/api/article/batch/status").Body, &body)
	if body["status"].(float64) != 2 {
		t.Errorf("batch status 请求体异常: %s", body)
	}

	// 批量分类：0 合法（未分类），负数拒绝
	text, isErr = e.call(t, "blog_article_batch_category", map[string]any{"ids": []int{1}, "category_id": 0})
	mustOK(t, "blog_article_batch_category", text, isErr)
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPut, "/api/article/batch/category").Body, &body)
	if body["category_id"].(float64) != 0 {
		t.Errorf("category_id=0 应透传，实际 %v", body["category_id"])
	}
	text, isErr = e.call(t, "blog_article_batch_category", map[string]any{"ids": []int{1}, "category_id": -1})
	mustFail(t, "blog_article_batch_category", text, isErr)

	// 批量专栏：空串表示移出
	text, isErr = e.call(t, "blog_article_batch_series", map[string]any{"ids": []int{1}, "series": ""})
	mustOK(t, "blog_article_batch_series", text, isErr)
	body = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPut, "/api/article/batch/series").Body, &body)
	if v, has := body["series"]; !has || v != "" {
		t.Errorf("空专栏名应显式传出空字符串: %v", body)
	}

	// 批量标签
	text, isErr = e.call(t, "blog_article_batch_tags", map[string]any{"ids": []int{1}, "tag_ids": []int{2}, "mode": "replace"})
	mustFail(t, "blog_article_batch_tags", text, isErr)
	text, isErr = e.call(t, "blog_article_batch_tags", map[string]any{"ids": []int{1}, "tag_ids": []int{}, "mode": "add"})
	mustFail(t, "blog_article_batch_tags", text, isErr)
	text, isErr = e.call(t, "blog_article_batch_tags", map[string]any{"ids": []int{1}, "tag_ids": []int{2, 3}, "mode": "add"})
	mustOK(t, "blog_article_batch_tags", text, isErr)
	out = map[string]any{}
	decodeJSON(t, text, &out)
	if out["ok"] != true || out["mode"] != "add" {
		t.Errorf("add 结果异常: %s", text)
	}
	text, isErr = e.call(t, "blog_article_batch_tags", map[string]any{"ids": []int{1}, "tag_ids": []int{2}, "mode": "remove"})
	mustOK(t, "blog_article_batch_tags", text, isErr)
	out = map[string]any{}
	decodeJSON(t, text, &out)
	if out["affected"].(float64) != 1 {
		t.Errorf("remove 应返回 affected=1: %s", text)
	}

	// 空 ids / 非法 id / 超上限
	text, isErr = e.call(t, "blog_article_batch_series", map[string]any{"ids": []int{}, "series": "x"})
	mustFail(t, "blog_article_batch_series", text, isErr)
	text, isErr = e.call(t, "blog_article_batch_series", map[string]any{"ids": []int{0}, "series": "x"})
	mustFail(t, "blog_article_batch_series", text, isErr)
	many := make([]int, 501)
	for i := range many {
		many[i] = i + 1
	}
	text, isErr = e.call(t, "blog_article_batch_series", map[string]any{"ids": many, "series": "x"})
	mustFail(t, "blog_article_batch_series", text, isErr)
	if !strings.Contains(text, "500") {
		t.Errorf("超上限应提示 500: %s", text)
	}

	// 回收站 / 恢复
	text, isErr = e.call(t, "blog_article_recycle", map[string]any{"ids": []int{1, 2}, "is_delete": true})
	mustOK(t, "blog_article_recycle", text, isErr)
	body = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPut, "/api/article/soft-delete").Body, &body)
	if body["is_delete"] != true {
		t.Errorf("软删除请求体异常: %s", body)
	}

	// 置顶 / 取消置顶
	text, isErr = e.call(t, "blog_article_top", map[string]any{"id": 42, "is_top": true})
	mustOK(t, "blog_article_top", text, isErr)
	body = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPut, "/api/article/top").Body, &body)
	if body["id"].(float64) != 42 || body["is_top"] != true {
		t.Errorf("置顶请求体异常: %s", body)
	}

	// 立即发布定时文章：透传 published/skipped
	text, isErr = e.call(t, "blog_article_publish_now", map[string]any{"ids": []int{1}})
	mustOK(t, "blog_article_publish_now", text, isErr)
	out = map[string]any{}
	decodeJSON(t, text, &out)
	if out["published"].(float64) != 1 || out["skipped"].(float64) != 1 {
		t.Errorf("publish-now 结果异常: %s", text)
	}
}

func TestRevisionTools(t *testing.T) {
	e := newTestEnv(t, "readwrite")

	text, isErr := e.call(t, "blog_revision_list", map[string]any{"article_id": 42})
	mustOK(t, "blog_revision_list", text, isErr)
	q := e.fake.lastRequest(http.MethodGet, "/api/article/revision/list").Query
	if q.Get("article_id") != "42" {
		t.Errorf("修订列表应传 article_id=42，实际 %v", q)
	}
	if !strings.Contains(text, `"title":"旧版"`) {
		t.Errorf("修订列表结果异常: %s", text)
	}

	text, isErr = e.call(t, "blog_revision_get", map[string]any{"id": 7})
	mustOK(t, "blog_revision_get", text, isErr)
	if !strings.Contains(text, "旧的内容") {
		t.Errorf("修订详情节应包含正文: %s", text)
	}

	text, isErr = e.call(t, "blog_revision_restore", map[string]any{"id": 7})
	mustOK(t, "blog_revision_restore", text, isErr)
	var body map[string]any
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/article/revision/restore").Body, &body)
	if body["id"].(float64) != 7 {
		t.Errorf("恢复请求体异常: %s", body)
	}

	text, isErr = e.call(t, "blog_revision_get", map[string]any{"id": 0})
	mustFail(t, "blog_revision_get", text, isErr)
}

func TestTaxonomyTools(t *testing.T) {
	e := newTestEnv(t, "readwrite")

	text, isErr := e.call(t, "blog_options", nil)
	mustOK(t, "blog_options", text, isErr)
	var opts struct {
		Categories json.RawMessage `json:"categories"`
		Tags       json.RawMessage `json:"tags"`
		Series     json.RawMessage `json:"series"`
	}
	decodeJSON(t, text, &opts)
	if !strings.Contains(string(opts.Categories), `"label":"Go"`) || !strings.Contains(string(opts.Tags), `"label":"MCP"`) {
		t.Errorf("options 内容异常: %s", text)
	}
	if !strings.Contains(string(opts.Series), "Go 进阶") {
		t.Errorf("options 应包含专栏列表: %s", text)
	}

	text, isErr = e.call(t, "blog_category_list", map[string]any{"page_num": 2, "page_size": 5, "keyword": "Go", "order_by": "article_count", "order": "desc"})
	mustOK(t, "blog_category_list", text, isErr)
	q := e.fake.lastRequest(http.MethodGet, "/api/category/list").Query
	if q.Get("page_num") != "2" || q.Get("page_size") != "5" || q.Get("keyword") != "Go" || q.Get("order_by") != "article_count" || q.Get("order") != "desc" {
		t.Errorf("分类列表查询参数异常: %v", q)
	}

	text, isErr = e.call(t, "blog_tag_list", nil)
	mustOK(t, "blog_tag_list", text, isErr)
	q = e.fake.lastRequest(http.MethodGet, "/api/tag/list").Query
	if q.Get("page_num") != "1" || q.Get("page_size") != "10" {
		t.Errorf("标签列表默认分页异常: %v", q)
	}

	text, isErr = e.call(t, "blog_category_save", map[string]any{"name": "Go"})
	mustOK(t, "blog_category_save", text, isErr)
	var body map[string]any
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/category").Body, &body)
	if body["name"] != "Go" {
		t.Errorf("分类保存请求体异常: %s", body)
	}
	text, isErr = e.call(t, "blog_category_save", map[string]any{"id": 3, "name": "Golang"})
	mustOK(t, "blog_category_save", text, isErr)
	body = map[string]any{}
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodPost, "/api/category").Body, &body)
	if body["id"].(float64) != 3 || body["name"] != "Golang" {
		t.Errorf("分类改名请求体异常: %s", body)
	}
	text, isErr = e.call(t, "blog_category_save", map[string]any{"name": "  "})
	mustFail(t, "blog_category_save", text, isErr)

	text, isErr = e.call(t, "blog_category_delete", map[string]any{"ids": []int{1, 2}})
	mustOK(t, "blog_category_delete", text, isErr)
	var ids []int
	_ = json.Unmarshal(e.fake.lastRequest(http.MethodDelete, "/api/category").Body, &ids)
	if len(ids) != 2 {
		t.Errorf("分类删除请求体应为 ids 数组，实际 %s", e.fake.lastRequest(http.MethodDelete, "/api/category").Body)
	}

	text, isErr = e.call(t, "blog_tag_save", map[string]any{"name": "MCP"})
	mustOK(t, "blog_tag_save", text, isErr)
	text, isErr = e.call(t, "blog_tag_delete", map[string]any{"ids": []int{9}})
	mustOK(t, "blog_tag_delete", text, isErr)

	text, isErr = e.call(t, "blog_series_list", nil)
	mustOK(t, "blog_series_list", text, isErr)
	if !strings.Contains(text, "Go 进阶") {
		t.Errorf("series list 结果异常: %s", text)
	}
}

func TestTimestampNormalization(t *testing.T) {
	got, err := formatPublishAt("2026-12-31T09:00:00+08:00")
	if err != nil || got != "2026-12-31T09:00:00+08:00" {
		t.Fatalf("formatPublishAt 正常值异常: %q %v", got, err)
	}
	if _, err := formatPublishAt("2026-12-31 09:00:00"); err == nil {
		t.Fatalf("非 RFC3339 时间应被拒绝")
	}
}

var _ = bytes.MinRead

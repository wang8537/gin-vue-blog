package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gin-vue-blog/blog-mcp/internal/blogapi"
)

const maxBatchIDs = 500

// ---------- 通用校验与辅助 ----------

func requireID(name string, id int) error {
	if id <= 0 {
		return fmt.Errorf("%s 必须是正整数", name)
	}
	return nil
}

func validateIDs(field string, ids []int) error {
	if len(ids) == 0 {
		return fmt.Errorf("%s 不能为空", field)
	}
	if len(ids) > maxBatchIDs {
		return fmt.Errorf("%s 一次最多 %d 个", field, maxBatchIDs)
	}
	for _, id := range ids {
		if id <= 0 {
			return fmt.Errorf("%s 中包含非正整数 id: %d", field, id)
		}
	}
	return nil
}

func validateStatus(status int) error {
	switch status {
	case 1, 2, 3, 4:
		return nil
	default:
		return fmt.Errorf("status 必须是 1（公开）、2（私密）、3（草稿）或 4（定时发布），收到 %d", status)
	}
}

func validateType(typ int) error {
	switch typ {
	case 1, 2, 3:
		return nil
	default:
		return fmt.Errorf("type 必须是 1（原创）、2（转载）或 3（翻译），收到 %d", typ)
	}
}

// formatPublishAt 校验并规范化定时发布时间。
func formatPublishAt(raw string) (string, error) {
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("publish_at 必须是 RFC3339 时间（例如 2026-12-31T09:00:00+08:00）")
	}
	return parsed.Format(time.RFC3339), nil
}

func parseCount(raw json.RawMessage) (int64, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, nil
	}
	var rows int64
	if err := json.Unmarshal(raw, &rows); err != nil {
		return 0, fmt.Errorf("解析后端返回的影响行数失败: %w", err)
	}
	return rows, nil
}

// ---------- 后端文章结构（用于更新时的读-改-写合并） ----------

type articleSnapshot struct {
	Title       string     `json:"title"`
	Desc        string     `json:"desc"`
	Content     string     `json:"content"`
	Img         string     `json:"img"`
	Type        int        `json:"type"`
	Status      int        `json:"status"`
	IsTop       bool       `json:"is_top"`
	OriginalURL string     `json:"original_url"`
	PublishAt   *time.Time `json:"publish_at"`
	Series      string     `json:"series"`
	SeriesOrder int        `json:"series_order"`
	Category    *struct {
		Name string `json:"name"`
	} `json:"category"`
	Tags []struct {
		Name string `json:"name"`
	} `json:"tags"`
}

// articlePayload 是 POST /api/article（新增或整体更新）的请求体。
type articlePayload struct {
	ID           int      `json:"id,omitempty"`
	Title        string   `json:"title"`
	Desc         string   `json:"desc"`
	Content      string   `json:"content"`
	Img          string   `json:"img"`
	Type         int      `json:"type"`
	Status       int      `json:"status"`
	IsTop        bool     `json:"is_top"`
	OriginalURL  string   `json:"original_url"`
	PublishAt    string   `json:"publish_at,omitempty"`
	Series       string   `json:"series"`
	SeriesOrder  int      `json:"series_order"`
	CategoryName string   `json:"category_name"`
	TagNames     []string `json:"tag_names"`
}

// articleDetail 读取文章详情（含正文、分类、标签）。
func (t *tools) articleDetail(ctx context.Context, id int) (json.RawMessage, error) {
	return t.client(ctx).Do(ctx, http.MethodGet, "/api/article/"+strconv.Itoa(id), nil, nil)
}

// articlePayload 读取现有文章并转换成完整保存请求，供更新时合并未修改字段。
// 后台保存接口是全量替换，所以每个字段都要带上当前值。
func (t *tools) articlePayload(ctx context.Context, id int) (*articlePayload, error) {
	raw, err := t.articleDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	var cur articleSnapshot
	if err := json.Unmarshal(raw, &cur); err != nil {
		return nil, fmt.Errorf("解析文章 %d 详情失败: %w", id, err)
	}
	p := &articlePayload{
		ID:          id,
		Title:       cur.Title,
		Desc:        cur.Desc,
		Content:     cur.Content,
		Img:         cur.Img,
		Type:        cur.Type,
		Status:      cur.Status,
		IsTop:       cur.IsTop,
		OriginalURL: cur.OriginalURL,
		Series:      cur.Series,
		SeriesOrder: cur.SeriesOrder,
		TagNames:    make([]string, 0, len(cur.Tags)),
	}
	if cur.PublishAt != nil {
		p.PublishAt = cur.PublishAt.Format(time.RFC3339)
	}
	if cur.Category != nil {
		p.CategoryName = cur.Category.Name
	}
	for _, tag := range cur.Tags {
		p.TagNames = append(p.TagNames, tag.Name)
	}
	return p, nil
}

// applyStatusTarget 设置目标状态并校验 publish_at 与该状态是否匹配。
// publishAt 为 nil 表示保留 p 中已有的定时时间（改成定时发布时必须已有）。
func applyStatusTarget(p *articlePayload, status int, publishAt *string) error {
	if err := validateStatus(status); err != nil {
		return err
	}
	p.Status = status
	if publishAt != nil {
		p.PublishAt = *publishAt
	}
	if status == 4 {
		if strings.TrimSpace(p.PublishAt) == "" {
			return fmt.Errorf("status=4（定时发布）必须提供 publish_at（RFC3339，例如 2026-12-31T09:00:00+08:00）")
		}
		formatted, err := formatPublishAt(p.PublishAt)
		if err != nil {
			return err
		}
		p.PublishAt = formatted
		return nil
	}
	if publishAt != nil && strings.TrimSpace(*publishAt) != "" {
		return fmt.Errorf("publish_at 仅在 status=4（定时发布）时有效，设为其他状态时请不要传 publish_at")
	}
	// 非定时状态后台会清空 publish_at，这里不再发送。
	p.PublishAt = ""
	return nil
}

// saveArticle 保存完整请求并重新读取详情返回。
func (t *tools) saveArticle(ctx context.Context, id int, p *articlePayload) (any, error) {
	if _, err := t.client(ctx).Do(ctx, http.MethodPost, "/api/article", nil, p); err != nil {
		return nil, err
	}
	return t.articleDetail(ctx, id)
}

// ---------- 读取类工具 ----------

type healthInput struct{}

type healthUser struct {
	ID       int    `json:"id"`
	Nickname string `json:"nickname"`
	Email    string `json:"email"`
	Avatar   string `json:"avatar"`
	Intro    string `json:"intro,omitempty"`
	Website  string `json:"website,omitempty"`
}

type healthOutput struct {
	APIURL    string         `json:"api_url"`
	Mode      string         `json:"mode"`
	Backend   blogapi.Health `json:"backend"`
	LoggedIn  bool           `json:"logged_in"`
	User      *healthUser    `json:"user,omitempty"`
	AuthError string         `json:"auth_error,omitempty"`
}

func (t *tools) health(ctx context.Context, _ healthInput) (any, error) {
	backend := t.client(ctx).Health(ctx)
	mode := "readwrite"
	if t.client(ctx).ReadOnly() {
		mode = "readonly"
	}
	out := healthOutput{
		APIURL:  t.client(ctx).BaseURL(),
		Mode:    mode,
		Backend: backend,
	}
	if !backend.OK {
		return out, nil
	}
	raw, err := t.client(ctx).Do(ctx, http.MethodGet, "/api/user/info", nil, nil)
	if err != nil {
		out.AuthError = err.Error()
		return out, nil
	}
	var user healthUser
	if err := json.Unmarshal(raw, &user); err != nil {
		out.AuthError = "解析当前用户信息失败: " + err.Error()
		return out, nil
	}
	out.LoggedIn = true
	out.User = &user
	return out, nil
}

type articleListInput struct {
	PageNum    int    `json:"page_num,omitempty" jsonschema:"页码（从 1 开始），默认 1"`
	PageSize   int    `json:"page_size,omitempty" jsonschema:"每页条数（1-100），默认 10"`
	Title      string `json:"title,omitempty" jsonschema:"标题关键字（模糊匹配）"`
	CategoryID int    `json:"category_id,omitempty" jsonschema:"分类 ID，可先用 blog_options 查询"`
	TagID      int    `json:"tag_id,omitempty" jsonschema:"标签 ID，可先用 blog_options 查询"`
	Type       int    `json:"type,omitempty" jsonschema:"文章类型：1 原创、2 转载、3 翻译"`
	Status     int    `json:"status,omitempty" jsonschema:"文章状态：1 公开、2 私密、3 草稿、4 定时发布"`
	IsDelete   *bool  `json:"is_delete,omitempty" jsonschema:"是否查看回收站：false（默认）只看正常文章，true 只看回收站文章"`
	Series     string `json:"series,omitempty" jsonschema:"专栏名称"`
	Sort       string `json:"sort,omitempty" jsonschema:"排序方式：created 最新创建、updated 最近更新、publish 定时发布时间最早、favorite 收藏最多；不传按置顶+最新"`
	DateFrom   string `json:"date_from,omitempty" jsonschema:"按创建日期筛选的起始日期 YYYY-MM-DD"`
	DateTo     string `json:"date_to,omitempty" jsonschema:"按创建日期筛选的截止日期 YYYY-MM-DD"`
}

func (t *tools) articleList(ctx context.Context, in articleListInput) (any, error) {
	q := url.Values{}
	pageNum, pageSize := in.PageNum, in.PageSize
	if pageNum <= 0 {
		pageNum = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	q.Set("page_num", strconv.Itoa(pageNum))
	q.Set("page_size", strconv.Itoa(pageSize))
	if title := strings.TrimSpace(in.Title); title != "" {
		q.Set("title", title)
	}
	if in.CategoryID > 0 {
		q.Set("category_id", strconv.Itoa(in.CategoryID))
	}
	if in.TagID > 0 {
		q.Set("tag_id", strconv.Itoa(in.TagID))
	}
	if in.Type > 0 {
		q.Set("type", strconv.Itoa(in.Type))
	}
	if in.Status > 0 {
		q.Set("status", strconv.Itoa(in.Status))
	}
	isDelete := false
	if in.IsDelete != nil {
		isDelete = *in.IsDelete
	}
	q.Set("is_delete", strconv.FormatBool(isDelete))
	if series := strings.TrimSpace(in.Series); series != "" {
		q.Set("series", series)
	}
	if sort := strings.TrimSpace(in.Sort); sort != "" {
		q.Set("sort", sort)
	}
	if from := strings.TrimSpace(in.DateFrom); from != "" {
		q.Set("date_from", from)
	}
	if to := strings.TrimSpace(in.DateTo); to != "" {
		q.Set("date_to", to)
	}
	return t.client(ctx).Do(ctx, http.MethodGet, "/api/article/list", q, nil)
}

type articleGetInput struct {
	ID int `json:"id" jsonschema:"文章 ID"`
}

func (t *tools) articleGet(ctx context.Context, in articleGetInput) (any, error) {
	if err := requireID("id", in.ID); err != nil {
		return nil, err
	}
	return t.articleDetail(ctx, in.ID)
}

type revisionListInput struct {
	ArticleID int `json:"article_id" jsonschema:"文章 ID"`
}

func (t *tools) revisionList(ctx context.Context, in revisionListInput) (any, error) {
	if err := requireID("article_id", in.ArticleID); err != nil {
		return nil, err
	}
	q := url.Values{"article_id": {strconv.Itoa(in.ArticleID)}}
	return t.client(ctx).Do(ctx, http.MethodGet, "/api/article/revision/list", q, nil)
}

type revisionGetInput struct {
	ID int `json:"id" jsonschema:"修订版本 ID（列表返回的 id，不是文章 ID）"`
}

func (t *tools) revisionGet(ctx context.Context, in revisionGetInput) (any, error) {
	if err := requireID("id", in.ID); err != nil {
		return nil, err
	}
	return t.client(ctx).Do(ctx, http.MethodGet, "/api/article/revision/"+strconv.Itoa(in.ID), nil, nil)
}

// ---------- 写入类工具 ----------

type articleCreateInput struct {
	Title        string   `json:"title" jsonschema:"文章标题（必填，不超过 100 字）"`
	Content      string   `json:"content,omitempty" jsonschema:"Markdown 正文；草稿可为空，公开/私密/定时必须非空"`
	Desc         string   `json:"desc,omitempty" jsonschema:"摘要/简介"`
	Img          string   `json:"img,omitempty" jsonschema:"封面图 URL；不传或空字符串使用站点默认封面"`
	Type         int      `json:"type,omitempty" jsonschema:"文章类型：1 原创（默认）、2 转载、3 翻译"`
	Status       int      `json:"status,omitempty" jsonschema:"初始状态：3 草稿（默认）、1 公开、2 私密、4 定时发布"`
	IsTop        bool     `json:"is_top,omitempty" jsonschema:"是否置顶"`
	OriginalURL  string   `json:"original_url,omitempty" jsonschema:"原文链接（转载或翻译时填写）"`
	PublishAt    string   `json:"publish_at,omitempty" jsonschema:"定时发布时间（RFC3339，例如 2026-12-31T09:00:00+08:00）；仅 status=4 时使用且必须晚于当前时间"`
	Series       string   `json:"series,omitempty" jsonschema:"所属专栏名称（不超过 50 字）；留空表示不属于专栏"`
	SeriesOrder  int      `json:"series_order,omitempty" jsonschema:"在专栏内的顺序，从 0 开始"`
	CategoryName string   `json:"category_name,omitempty" jsonschema:"分类名称（不超过 20 字），不存在时自动创建；草稿/私密可留空"`
	TagNames     []string `json:"tag_names,omitempty" jsonschema:"标签名称列表（每个不超过 20 字），不存在的标签会自动创建"`
}

func (t *tools) articleCreate(ctx context.Context, in articleCreateInput) (any, error) {
	if strings.TrimSpace(in.Title) == "" {
		return nil, fmt.Errorf("title 不能为空")
	}
	status := in.Status
	if status == 0 {
		status = 3
	}
	if err := validateStatus(status); err != nil {
		return nil, err
	}
	typ := in.Type
	if typ == 0 {
		typ = 1
	}
	if err := validateType(typ); err != nil {
		return nil, err
	}
	p := &articlePayload{
		Title:        in.Title,
		Desc:         in.Desc,
		Content:      in.Content,
		Img:          in.Img,
		Type:         typ,
		Status:       status,
		IsTop:        in.IsTop,
		OriginalURL:  in.OriginalURL,
		Series:       in.Series,
		SeriesOrder:  in.SeriesOrder,
		CategoryName: in.CategoryName,
		TagNames:     append([]string{}, in.TagNames...),
	}
	var publishAt *string
	if strings.TrimSpace(in.PublishAt) != "" {
		publishAt = &in.PublishAt
	}
	if err := applyStatusTarget(p, status, publishAt); err != nil {
		return nil, err
	}
	raw, err := t.client(ctx).Do(ctx, http.MethodPost, "/api/article", nil, p)
	if err != nil {
		return nil, err
	}
	var saved struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil || saved.ID <= 0 {
		return raw, nil
	}
	return t.articleDetail(ctx, saved.ID)
}

type articleUpdateInput struct {
	ID           int       `json:"id" jsonschema:"要修改的文章 ID（必填）"`
	Title        *string   `json:"title,omitempty" jsonschema:"新标题（不超过 100 字）；不传保持不变"`
	Content      *string   `json:"content,omitempty" jsonschema:"新的 Markdown 正文；不传保持不变"`
	Desc         *string   `json:"desc,omitempty" jsonschema:"新摘要；不传保持不变"`
	Img          *string   `json:"img,omitempty" jsonschema:"新封面图 URL；传空字符串使用站点默认封面；不传保持不变"`
	Type         *int      `json:"type,omitempty" jsonschema:"文章类型：1 原创、2 转载、3 翻译；不传保持不变"`
	Status       *int      `json:"status,omitempty" jsonschema:"文章状态：1 公开、2 私密、3 草稿、4 定时发布；不传保持不变"`
	IsTop        *bool     `json:"is_top,omitempty" jsonschema:"是否置顶；不传保持不变"`
	OriginalURL  *string   `json:"original_url,omitempty" jsonschema:"原文链接；不传保持不变"`
	PublishAt    *string   `json:"publish_at,omitempty" jsonschema:"定时发布时间（RFC3339）；status 为 4 时必填；传空字符串清除；不传保持不变"`
	Series       *string   `json:"series,omitempty" jsonschema:"专栏名称（不超过 50 字）；传空字符串移出专栏；不传保持不变"`
	SeriesOrder  *int      `json:"series_order,omitempty" jsonschema:"专栏内顺序，从 0 开始；不传保持不变"`
	CategoryName *string   `json:"category_name,omitempty" jsonschema:"分类名称（不超过 20 字，不存在自动创建）；传空字符串移出分类（未分类）；不传保持不变"`
	TagNames     *[]string `json:"tag_names,omitempty" jsonschema:"标签名称列表，全量替换；传空数组清空标签；不传保持不变"`
}

func (t *tools) articleUpdate(ctx context.Context, in articleUpdateInput) (any, error) {
	if err := requireID("id", in.ID); err != nil {
		return nil, err
	}
	p, err := t.articlePayload(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Title != nil {
		p.Title = *in.Title
	}
	if strings.TrimSpace(p.Title) == "" {
		return nil, fmt.Errorf("title 不能为空")
	}
	if in.Content != nil {
		p.Content = *in.Content
	}
	if in.Desc != nil {
		p.Desc = *in.Desc
	}
	if in.Img != nil {
		p.Img = *in.Img
	}
	if in.Type != nil {
		p.Type = *in.Type
	}
	if in.Status != nil {
		p.Status = *in.Status
	}
	if in.IsTop != nil {
		p.IsTop = *in.IsTop
	}
	if in.OriginalURL != nil {
		p.OriginalURL = *in.OriginalURL
	}
	if in.Series != nil {
		p.Series = *in.Series
	}
	if in.SeriesOrder != nil {
		p.SeriesOrder = *in.SeriesOrder
	}
	if in.CategoryName != nil {
		p.CategoryName = *in.CategoryName
	}
	if in.TagNames != nil {
		p.TagNames = append([]string{}, (*in.TagNames)...)
	}
	if in.PublishAt != nil {
		p.PublishAt = *in.PublishAt
	}
	if err := validateType(p.Type); err != nil {
		return nil, err
	}
	if err := applyStatusTarget(p, p.Status, in.PublishAt); err != nil {
		return nil, err
	}
	return t.saveArticle(ctx, in.ID, p)
}

type articlePublishInput struct {
	ID        int    `json:"id" jsonschema:"文章 ID（必填）"`
	Status    int    `json:"status" jsonschema:"目标状态：1 公开、2 私密、3 草稿、4 定时发布"`
	PublishAt string `json:"publish_at,omitempty" jsonschema:"定时发布时间（RFC3339，且必须晚于当前时间）；仅 status=4 时必填，其他状态不要传"`
}

func (t *tools) articlePublish(ctx context.Context, in articlePublishInput) (any, error) {
	if err := requireID("id", in.ID); err != nil {
		return nil, err
	}
	if err := validateStatus(in.Status); err != nil {
		return nil, err
	}
	p, err := t.articlePayload(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	var publishAt *string
	if strings.TrimSpace(in.PublishAt) != "" {
		publishAt = &in.PublishAt
	}
	if err := applyStatusTarget(p, in.Status, publishAt); err != nil {
		return nil, err
	}
	return t.saveArticle(ctx, in.ID, p)
}

type articleTopInput struct {
	ID    int  `json:"id" jsonschema:"文章 ID"`
	IsTop bool `json:"is_top" jsonschema:"true 置顶，false 取消置顶"`
}

func (t *tools) articleTop(ctx context.Context, in articleTopInput) (any, error) {
	if err := requireID("id", in.ID); err != nil {
		return nil, err
	}
	body := map[string]any{"id": in.ID, "is_top": in.IsTop}
	if _, err := t.client(ctx).Do(ctx, http.MethodPut, "/api/article/top", nil, body); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "id": in.ID, "is_top": in.IsTop}, nil
}

type articleRecycleInput struct {
	IDs      []int `json:"ids" jsonschema:"文章 ID 列表（1-500 个）"`
	IsDelete bool  `json:"is_delete" jsonschema:"true 移入回收站（软删除），false 从回收站恢复"`
}

func (t *tools) articleRecycle(ctx context.Context, in articleRecycleInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	body := map[string]any{"ids": in.IDs, "is_delete": in.IsDelete}
	raw, err := t.client(ctx).Do(ctx, http.MethodPut, "/api/article/soft-delete", nil, body)
	if err != nil {
		return nil, err
	}
	rows, err := parseCount(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected": rows, "is_delete": in.IsDelete}, nil
}

type articlePurgeInput struct {
	IDs     []int `json:"ids" jsonschema:"要永久删除的文章 ID 列表（1-500 个）"`
	Confirm bool  `json:"confirm" jsonschema:"必须为 true 才会执行。物理删除不可恢复，会同时删除评论、修订、收藏和通知"`
}

func (t *tools) articlePurge(ctx context.Context, in articlePurgeInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	if !in.Confirm {
		return nil, fmt.Errorf("物理删除不可恢复，确认要删除请把 confirm 设为 true；只想隐藏文章请用 blog_article_recycle")
	}
	raw, err := t.client(ctx).Do(ctx, http.MethodDelete, "/api/article", nil, in.IDs)
	if err != nil {
		return nil, err
	}
	rows, err := parseCount(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected": rows}, nil
}

type articleBatchStatusInput struct {
	IDs    []int `json:"ids" jsonschema:"文章 ID 列表（1-500 个）"`
	Status int   `json:"status" jsonschema:"目标状态：2 私密 或 3 草稿（批量接口不能直接公开；公开请用 blog_article_publish 或 blog_article_update）"`
}

func (t *tools) articleBatchStatus(ctx context.Context, in articleBatchStatusInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	if in.Status != 2 && in.Status != 3 {
		return nil, fmt.Errorf("批量修改状态只支持 2（私密）或 3（草稿）；公开请用 blog_article_publish 逐篇发布")
	}
	body := map[string]any{"ids": in.IDs, "status": in.Status}
	raw, err := t.client(ctx).Do(ctx, http.MethodPut, "/api/article/batch/status", nil, body)
	if err != nil {
		return nil, err
	}
	rows, err := parseCount(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected": rows}, nil
}

type articleBatchCategoryInput struct {
	IDs        []int `json:"ids" jsonschema:"文章 ID 列表（1-500 个）"`
	CategoryID int   `json:"category_id" jsonschema:"目标分类 ID；0 表示移到未分类；可先用 blog_options 查询分类 ID"`
}

func (t *tools) articleBatchCategory(ctx context.Context, in articleBatchCategoryInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	if in.CategoryID < 0 {
		return nil, fmt.Errorf("category_id 不能为负数；0 表示未分类")
	}
	body := map[string]any{"ids": in.IDs, "category_id": in.CategoryID}
	raw, err := t.client(ctx).Do(ctx, http.MethodPut, "/api/article/batch/category", nil, body)
	if err != nil {
		return nil, err
	}
	rows, err := parseCount(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected": rows}, nil
}

type articleBatchSeriesInput struct {
	IDs    []int  `json:"ids" jsonschema:"文章 ID 列表（1-500 个）"`
	Series string `json:"series" jsonschema:"目标专栏名称（不超过 50 字）；传空字符串把文章移出专栏"`
}

func (t *tools) articleBatchSeries(ctx context.Context, in articleBatchSeriesInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	body := map[string]any{"ids": in.IDs, "series": in.Series}
	raw, err := t.client(ctx).Do(ctx, http.MethodPut, "/api/article/batch/series", nil, body)
	if err != nil {
		return nil, err
	}
	rows, err := parseCount(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected": rows}, nil
}

type articleBatchTagsInput struct {
	IDs    []int  `json:"ids" jsonschema:"文章 ID 列表（1-500 个）"`
	TagIDs []int  `json:"tag_ids" jsonschema:"标签 ID 列表（1-100 个），可先用 blog_options 查询标签 ID"`
	Mode   string `json:"mode" jsonschema:"add 给这些文章追加这些标签；remove 从这些文章上移除这些标签"`
}

func (t *tools) articleBatchTags(ctx context.Context, in articleBatchTagsInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	if len(in.TagIDs) == 0 {
		return nil, fmt.Errorf("tag_ids 不能为空，可先用 blog_options 查询标签 ID")
	}
	if len(in.TagIDs) > 100 {
		return nil, fmt.Errorf("tag_ids 一次最多 100 个")
	}
	for _, id := range in.TagIDs {
		if id <= 0 {
			return nil, fmt.Errorf("tag_ids 中包含非正整数 id: %d", id)
		}
	}
	if in.Mode != "add" && in.Mode != "remove" {
		return nil, fmt.Errorf("mode 只能是 add 或 remove")
	}
	body := map[string]any{"ids": in.IDs, "tag_ids": in.TagIDs, "mode": in.Mode}
	raw, err := t.client(ctx).Do(ctx, http.MethodPut, "/api/article/batch/tags", nil, body)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true, "mode": in.Mode}
	if in.Mode == "remove" {
		rows, err := parseCount(raw)
		if err != nil {
			return nil, err
		}
		out["affected"] = rows
	}
	return out, nil
}

type articlePublishNowInput struct {
	IDs []int `json:"ids" jsonschema:"定时文章 ID 列表（1-500 个）；只对 status=4 且未删除、正文非空的文章生效，其余跳过"`
}

func (t *tools) articlePublishNow(ctx context.Context, in articlePublishNowInput) (any, error) {
	if err := validateIDs("ids", in.IDs); err != nil {
		return nil, err
	}
	body := map[string]any{"ids": in.IDs}
	return t.client(ctx).Do(ctx, http.MethodPut, "/api/article/publish-now", nil, body)
}

type revisionRestoreInput struct {
	ID int `json:"id" jsonschema:"要恢复的修订版本 ID（不是文章 ID）；会把该版本的标题和正文写回文章，当前内容会先存为一条修订"`
}

func (t *tools) revisionRestore(ctx context.Context, in revisionRestoreInput) (any, error) {
	if err := requireID("id", in.ID); err != nil {
		return nil, err
	}
	body := map[string]any{"id": in.ID}
	return t.client(ctx).Do(ctx, http.MethodPost, "/api/article/revision/restore", nil, body)
}

// ---------- 工具注册 ----------

func (t *tools) registerReadTools(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{
		Name:        "blog_health",
		Description: "检查博客后端是否可达、当前 MCP 是只读还是读写模式，以及登录态是否有效（返回当前登录用户）。写操作前或报错时先调用它确认环境。",
		Annotations: readOnlyAnnotations,
	}, t.health)

	addTool(t, s, &mcp.Tool{
		Name:        "blog_article_list",
		Description: "分页查询文章列表（不含正文，可用 blog_article_get 取正文）。支持按标题关键字、分类、标签、专栏、类型、状态、创建日期筛选与排序；默认只返回正常文章，传 is_delete=true 查看回收站。",
		Annotations: readOnlyAnnotations,
	}, t.articleList)

	addTool(t, s, &mcp.Tool{
		Name:        "blog_article_get",
		Description: "按 ID 获取单篇文章详情，包含 Markdown 正文、分类、标签、专栏、定时发布时间等全部字段。",
		Annotations: readOnlyAnnotations,
	}, t.articleGet)

	addTool(t, s, &mcp.Tool{
		Name:        "blog_revision_list",
		Description: "列出某篇文章的历史修订版本（仅元数据，不含正文），用于找回被覆盖的内容。",
		Annotations: readOnlyAnnotations,
	}, t.revisionList)

	addTool(t, s, &mcp.Tool{
		Name:        "blog_revision_get",
		Description: "获取某个历史修订版本的完整内容（标题+正文），确认无误后可用 blog_revision_restore 恢复。",
		Annotations: readOnlyAnnotations,
	}, t.revisionGet)

	t.registerReadTaxonomyTools(s)
}

func (t *tools) registerWriteTools(s *mcp.Server) {
	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_create",
		Description: "新建文章。默认保存为草稿（status=3），可先存草稿再发布；传 status=1 直接公开，status=4 需同时给 publish_at。category_name / tag_names 不存在时会自动创建对应分类/标签。返回创建后的文章详情。",
		Annotations: additiveAnnotations,
	}, t.articleCreate)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_update",
		Description: "局部修改文章：只传需要改的字段，未传字段保持原值（服务端会先读取当前文章再合并保存，不会误清空正文/分类/标签）。传 category_name=\"\" 移出分类，tag_names=[] 清空标签，img=\"\" 使用站点默认封面。修改会生成修订记录。返回更新后的文章详情。",
		Annotations: writeAnnotations,
	}, t.articleUpdate)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_publish",
		Description: "修改单篇文章的发布状态：1 公开、2 私密、3 草稿、4 定时发布（必须同时给未来的 publish_at）。其他字段保持不变。公开需要正文非空。返回更新后的文章详情。",
		Annotations: writeAnnotations,
	}, t.articlePublish)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_top",
		Description: "设置或取消单篇文章的置顶（is_top）。",
		Annotations: writeAnnotations,
	}, t.articleTop)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_recycle",
		Description: "把文章移入回收站（is_delete=true，软删除，可恢复）或从回收站恢复（is_delete=false）。批量操作，返回受影响文章数。",
		Annotations: writeAnnotations,
	}, t.articleRecycle)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_purge",
		Description: "永久删除文章（物理删除，不可恢复；会同时删除评论、修订、收藏和通知）。必须显式传 confirm=true；只是想隐藏/恢复文章请用 blog_article_recycle。",
		Annotations: writeAnnotations,
	}, t.articlePurge)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_batch_status",
		Description: "批量修改文章状态，仅支持 2 私密或 3 草稿；批量设为公开不被允许，请用 blog_article_publish。返回受影响文章数。",
		Annotations: writeAnnotations,
	}, t.articleBatchStatus)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_batch_category",
		Description: "批量把文章移到指定分类（category_id=0 表示未分类；目标分类必须已存在，可先用 blog_options 查询）。返回受影响文章数。",
		Annotations: writeAnnotations,
	}, t.articleBatchCategory)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_batch_series",
		Description: "批量把文章归入某个专栏（series 为专栏名，不存在会新建；传空字符串移出专栏）。返回受影响文章数。",
		Annotations: writeAnnotations,
	}, t.articleBatchSeries)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_batch_tags",
		Description: "批量为文章追加（mode=add）或移除（mode=remove）标签，标签必须已存在（可先用 blog_options 查询标签 ID）。add 为幂等追加，remove 返回受影响文章数。",
		Annotations: writeAnnotations,
	}, t.articleBatchTags)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_article_publish_now",
		Description: "立即发布定时文章（仅 status=4 且未删除、正文非空的文章生效，其余会跳过），返回 published 和 skipped 数量。",
		Annotations: writeAnnotations,
	}, t.articlePublishNow)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_revision_restore",
		Description: "把一个历史修订版本的标题和正文恢复到文章上；恢复前当前内容会先存为一条修订，仍可再找回。会生成新的修订记录。",
		Annotations: writeAnnotations,
	}, t.revisionRestore)

	t.registerWriteTaxonomyTools(s)
}

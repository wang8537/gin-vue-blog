package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------- 输入类型 ----------

type taxonomyListInput struct {
	PageNum  int    `json:"page_num,omitempty" jsonschema:"页码（从 1 开始），默认 1"`
	PageSize int    `json:"page_size,omitempty" jsonschema:"每页条数（1-100），默认 10"`
	Keyword  string `json:"keyword,omitempty" jsonschema:"名称关键字（模糊匹配）"`
	OrderBy  string `json:"order_by,omitempty" jsonschema:"排序字段：name 名称、article_count 文章数、created_at 创建时间、updated_at 更新时间"`
	Order    string `json:"order,omitempty" jsonschema:"排序方向：asc 升序（默认）或 desc 降序"`
}

type categorySaveInput struct {
	ID   int    `json:"id,omitempty" jsonschema:"0 或不传表示新建分类；传已有分类 ID 表示修改名称"`
	Name string `json:"name" jsonschema:"分类名称（不超过 20 字，不能与已有分类重名）"`
}

type tagSaveInput struct {
	ID   int    `json:"id,omitempty" jsonschema:"0 或不传表示新建标签；传已有标签 ID 表示修改名称"`
	Name string `json:"name" jsonschema:"标签名称（不超过 20 字，不能与已有标签重名）"`
}

type taxonomySaveInput struct {
	ID   int
	Name string
}

type categoryDeleteInput struct {
	IDs []int `json:"ids" jsonschema:"要删除的分类 ID 列表（1-500 个）；分类下存在未删除的文章时后端会拒绝删除"`
}

type tagDeleteInput struct {
	IDs []int `json:"ids" jsonschema:"要删除的标签 ID 列表（1-500 个）；标签下存在未删除的文章时后端会拒绝删除"`
}

type taxonomyDeleteInput struct {
	IDs []int
}

type seriesListInput struct{}

type optionsInput struct{}

type optionsOutput struct {
	Categories json.RawMessage `json:"categories"`
	Tags       json.RawMessage `json:"tags"`
	Series     json.RawMessage `json:"series"`
}

// ---------- 处理器 ----------

func (t *tools) taxonomyList(path string) func(context.Context, taxonomyListInput) (any, error) {
	return func(ctx context.Context, in taxonomyListInput) (any, error) {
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
		if keyword := strings.TrimSpace(in.Keyword); keyword != "" {
			q.Set("keyword", keyword)
		}
		if orderBy := strings.TrimSpace(in.OrderBy); orderBy != "" {
			q.Set("order_by", orderBy)
		}
		if order := strings.TrimSpace(in.Order); order != "" {
			q.Set("order", order)
		}
		return t.client(ctx).Do(ctx, http.MethodGet, path, q, nil)
	}
}

func (t *tools) taxonomySave(path, kind string) func(context.Context, taxonomySaveInput) (any, error) {
	return func(ctx context.Context, in taxonomySaveInput) (any, error) {
		if strings.TrimSpace(in.Name) == "" {
			return nil, fmt.Errorf("%s名称不能为空", kind)
		}
		if in.ID < 0 {
			return nil, fmt.Errorf("id 不能为负数；0 表示新建")
		}
		body := map[string]any{"id": in.ID, "name": in.Name}
		return t.client(ctx).Do(ctx, http.MethodPost, path, nil, body)
	}
}

func (t *tools) categorySave(ctx context.Context, in categorySaveInput) (any, error) {
	return t.taxonomySave("/api/category", "分类")(ctx, taxonomySaveInput{ID: in.ID, Name: in.Name})
}

func (t *tools) tagSave(ctx context.Context, in tagSaveInput) (any, error) {
	return t.taxonomySave("/api/tag", "标签")(ctx, taxonomySaveInput{ID: in.ID, Name: in.Name})
}

func (t *tools) taxonomyDelete(path, kind string) func(context.Context, taxonomyDeleteInput) (any, error) {
	return func(ctx context.Context, in taxonomyDeleteInput) (any, error) {
		if err := validateIDs("ids", in.IDs); err != nil {
			return nil, err
		}
		raw, err := t.client(ctx).Do(ctx, http.MethodDelete, path, nil, in.IDs)
		if err != nil {
			return nil, err
		}
		rows, err := parseCount(raw)
		if err != nil {
			return nil, err
		}
		return map[string]any{"affected": rows}, nil
	}
}

func (t *tools) categoryDelete(ctx context.Context, in categoryDeleteInput) (any, error) {
	return t.taxonomyDelete("/api/category", "分类")(ctx, taxonomyDeleteInput{IDs: in.IDs})
}

func (t *tools) tagDelete(ctx context.Context, in tagDeleteInput) (any, error) {
	return t.taxonomyDelete("/api/tag", "标签")(ctx, taxonomyDeleteInput{IDs: in.IDs})
}

func (t *tools) seriesList(ctx context.Context, _ seriesListInput) (any, error) {
	return t.client(ctx).Do(ctx, http.MethodGet, "/api/article/series/list", nil, nil)
}

func (t *tools) options(ctx context.Context, _ optionsInput) (any, error) {
	categories, err := t.client(ctx).Do(ctx, http.MethodGet, "/api/category/option", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("读取分类选项失败: %w", err)
	}
	tags, err := t.client(ctx).Do(ctx, http.MethodGet, "/api/tag/option", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("读取标签选项失败: %w", err)
	}
	series, err := t.client(ctx).Do(ctx, http.MethodGet, "/api/article/series/list", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("读取专栏列表失败: %w", err)
	}
	return &optionsOutput{Categories: categories, Tags: tags, Series: series}, nil
}

// ---------- 工具注册 ----------

func (t *tools) registerReadTaxonomyTools(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{
		Name:        "blog_category_list",
		Description: "分页查询分类列表，每个分类带 article_count（分类下的文章数量）。支持 keyword 关键字和 name/article_count/created_at/updated_at 排序。",
		Annotations: readOnlyAnnotations,
	}, t.taxonomyList("/api/category/list"))

	addTool(t, s, &mcp.Tool{
		Name:        "blog_tag_list",
		Description: "分页查询标签列表，每个标签带 article_count（标签下的文章数量）。支持 keyword 关键字和 name/article_count/created_at/updated_at 排序。",
		Annotations: readOnlyAnnotations,
	}, t.taxonomyList("/api/tag/list"))

	addTool(t, s, &mcp.Tool{
		Name:        "blog_series_list",
		Description: "列出所有专栏名称（来自文章 series 字段去重，包含草稿/私密文章里的专栏）。",
		Annotations: readOnlyAnnotations,
	}, t.seriesList)

	addTool(t, s, &mcp.Tool{
		Name:        "blog_options",
		Description: "一次性获取分类、标签和专栏的选项列表。categories/tags 每项是 {value: ID, label: 名称}；在调用需要 category_id、tag_id 或专栏名的工具前先用它查 ID。",
		Annotations: readOnlyAnnotations,
	}, t.options)
}

func (t *tools) registerWriteTaxonomyTools(s *mcp.Server) {
	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_category_save",
		Description: "新建分类（不传 id 或 id=0）或给已有分类改名（传 id）。名称不超过 20 字且不能重名。返回保存后的分类。",
		Annotations: writeAnnotations,
	}, t.categorySave)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_category_delete",
		Description: "批量删除分类（分类下存在未删除文章时后端会拒绝）。返回受影响分类数。",
		Annotations: writeAnnotations,
	}, t.categoryDelete)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_tag_save",
		Description: "新建标签（不传 id 或 id=0）或给已有标签改名（传 id）。名称不超过 20 字且不能重名。返回保存后的标签。",
		Annotations: writeAnnotations,
	}, t.tagSave)

	addWriteTool(t, s, &mcp.Tool{
		Name:        "blog_tag_delete",
		Description: "批量删除标签（标签下存在未删除文章时后端会拒绝）。返回受影响标签数。",
		Annotations: writeAnnotations,
	}, t.tagDelete)
}

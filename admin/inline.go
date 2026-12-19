package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Lawyer-ray/godjango/orm"
)

// Inline 描述父模型表单页上的一个关联子表区块（Django InlineAdmin 的最小等价物）：
// 展示、新增、删除直接按「子表名 + 外键列」操作，不要求额外注册子表模型。
type Inline struct {
	// Table 是子表表名，同时作为 URL 里的 inline key。
	Table string
	// FKColumn 是子表指向父表主键的外键列。
	FKColumn string
	// DisplayFields 是子行列表展示的列；为空时回退到 Fields。
	DisplayFields []string
	// Fields 是新增行表单的列，同时是允许写入的列白名单。
	Fields []string
	// Permission 非空时，操作该 inline 还需拥有该权限（父表 change 权限仍会校验）。
	Permission string
	// PKColumn 是子表主键列；为空时默认 "id"（删除按钮按它定位子行）。
	PKColumn string
}

// pkColumn 返回子表主键列名（未配置时默认 id）。
func (in Inline) pkColumn() string {
	if in.PKColumn != "" {
		return in.PKColumn
	}
	return "id"
}

// displayFields 返回子行列表展示的列（未配置 DisplayFields 时回退到 Fields）。
func (in Inline) displayFields() []string {
	if len(in.DisplayFields) > 0 {
		return in.DisplayFields
	}
	return in.Fields
}

// inlinePage 是表单页上一个 inline 区块的渲染数据。
type inlinePage struct {
	Key       string
	Table     string
	Columns   []string
	Rows      []inlineRow
	Fields    []inlineField
	NewAction string
	CSRFToken string
}

// inlineRow 是 inline 子表的一行：Cells 与 inlinePage.Columns 对齐（首列是子表主键）。
type inlineRow struct {
	Cells     []string
	DeleteURL string
}

// inlineField 是新增子行表单的一个输入项。
type inlineField struct {
	Name  string
	Label string
}

// findInline 按 URL key（子表表名）找已配置的 inline。
func findInline(inlines []Inline, key string) (Inline, bool) {
	for _, in := range inlines {
		if in.Table == key {
			return in, true
		}
	}
	return Inline{}, false
}

// quoteColumns 把列名列表转成逗号分隔的带引号标识符列表。
func quoteColumns(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = orm.QuoteIdent(c)
	}
	return strings.Join(out, ", ")
}

// placeholders 生成 "$1, $2, ..." 占位符列表。
func placeholders(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("$%d", i+1)
	}
	return strings.Join(out, ", ")
}

// formatInlineValue 把 pgx 扫描到的值转成页面文本（NULL 显示为空串）。
func formatInlineValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// buildInlinePages 查询所有 inline 子行并组装成表单页渲染数据。
func buildInlinePages(ctx context.Context, e orm.Execer, inlines []Inline, base, parentPK, csrf string) ([]inlinePage, error) {
	parentURL := url.PathEscape(parentPK)
	pages := make([]inlinePage, 0, len(inlines))
	for _, in := range inlines {
		pkCol := in.pkColumn()
		cols := append([]string{pkCol}, in.displayFields()...)
		sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s = $1 ORDER BY %s",
			quoteColumns(cols), orm.QuoteIdent(in.Table), orm.QuoteIdent(in.FKColumn), orm.QuoteIdent(pkCol))
		rows, err := e.Query(ctx, sql, parentPK)
		if err != nil {
			return nil, err
		}
		rowVals, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) {
			return row.Values()
		})
		if err != nil {
			return nil, err
		}
		inlineURL := base + parentURL + "/inline/" + url.PathEscape(in.Table)
		page := inlinePage{
			Key:       in.Table,
			Table:     in.Table,
			Columns:   cols,
			NewAction: inlineURL + "/new/",
			CSRFToken: csrf,
		}
		for _, name := range in.Fields {
			page.Fields = append(page.Fields, inlineField{Name: name, Label: name})
		}
		for _, vals := range rowVals {
			cells := make([]string, len(vals))
			for i, v := range vals {
				cells[i] = formatInlineValue(v)
			}
			page.Rows = append(page.Rows, inlineRow{
				Cells:     cells,
				DeleteURL: inlineURL + "/delete/" + url.PathEscape(cells[0]) + "/",
			})
		}
		pages = append(pages, page)
	}
	return pages, nil
}

// insertInlineRow 按 Inline.Fields 白名单插入一条子行；值按字符串参数化传给 PG 转型。
func insertInlineRow(ctx context.Context, e orm.Execer, in Inline, parentPK string, form url.Values) error {
	allowed := make(map[string]struct{}, len(in.Fields))
	for _, name := range in.Fields {
		allowed[name] = struct{}{}
	}
	for key := range form {
		if key == "_csrf" {
			continue
		}
		if _, ok := allowed[key]; !ok {
			return &ValidationError{Messages: []string{"非法的 inline 字段: " + key}}
		}
	}
	cols := make([]string, 0, len(in.Fields)+1)
	cols = append(cols, in.FKColumn)
	args := make([]any, 0, len(in.Fields)+1)
	args = append(args, parentPK)
	for _, name := range in.Fields {
		cols = append(cols, name)
		args = append(args, form.Get(name))
	}
	sql := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		orm.QuoteIdent(in.Table), quoteColumns(cols), placeholders(len(cols)))
	if _, err := e.Exec(ctx, sql, args...); err != nil {
		return err
	}
	return nil
}

// deleteInlineRow 同时按父外键与子表主键删除一条子行（防越权删别的父记录的child）。
func deleteInlineRow(ctx context.Context, e orm.Execer, in Inline, parentPK, childPK string) error {
	sql := fmt.Sprintf("DELETE FROM %s WHERE %s = $1 AND %s = $2",
		orm.QuoteIdent(in.Table), orm.QuoteIdent(in.FKColumn), orm.QuoteIdent(in.pkColumn()))
	if _, err := e.Exec(ctx, sql, parentPK, childPK); err != nil {
		return err
	}
	return nil
}

// checkInlineAuth 校验登录、父表 change 权限与 Inline.Permission（非空时）。
func (s *Site) checkInlineAuth(w http.ResponseWriter, r *http.Request, res resource, in Inline) bool {
	if !s.checkAuth(w, r, res, "change") {
		return false
	}
	if s.auth == nil || in.Permission == "" {
		return true
	}
	uid, _ := s.auth.CurrentUser(r)
	if !s.auth.HasPermission(uid, in.Permission) {
		http.Error(w, "无权限: "+in.Permission, http.StatusForbidden)
		return false
	}
	return true
}

// serveInlineNew 处理 POST /admin/<table>/<pk>/inline/<inlineKey>/new/：新增一条子行后 303 回父编辑页。
func (s *Site) serveInlineNew(w http.ResponseWriter, r *http.Request, table string, res resource, base, parentPK, key string) {
	in, ok := findInline(res.options().Inlines, key)
	if !ok {
		http.Error(w, "未配置的 inline: "+key, http.StatusNotFound)
		return
	}
	if !s.checkInlineAuth(w, r, res, in) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	if !s.verifyCSRF(w, r, table) {
		return
	}
	if _, err := res.values(r.Context(), parentPK); err != nil {
		s.handleError(w, r, res, base, parentPK, err)
		return
	}
	if err := insertInlineRow(r.Context(), s.db.Pool, in, parentPK, r.PostForm); err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			http.Error(w, ve.Error(), http.StatusBadRequest)
			return
		}
		s.handleError(w, r, res, base, parentPK, err)
		return
	}
	http.Redirect(w, r, base+url.PathEscape(parentPK)+"/change/", http.StatusSeeOther)
}

// serveInlineDelete 处理 POST /admin/<table>/<pk>/inline/<inlineKey>/delete/<childPK>/：
// 删除一条子行后 303 回父编辑页。
func (s *Site) serveInlineDelete(w http.ResponseWriter, r *http.Request, table string, res resource, base, parentPK, key, childPK string) {
	in, ok := findInline(res.options().Inlines, key)
	if !ok {
		http.Error(w, "未配置的 inline: "+key, http.StatusNotFound)
		return
	}
	if !s.checkInlineAuth(w, r, res, in) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	if !s.verifyCSRF(w, r, table) {
		return
	}
	if _, err := res.values(r.Context(), parentPK); err != nil {
		s.handleError(w, r, res, base, parentPK, err)
		return
	}
	if err := deleteInlineRow(r.Context(), s.db.Pool, in, parentPK, childPK); err != nil {
		s.handleError(w, r, res, base, parentPK, err)
		return
	}
	http.Redirect(w, r, base+url.PathEscape(parentPK)+"/change/", http.StatusSeeOther)
}

package admin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"

	"github.com/Lawyer-ray/godjango/orm"
)

// ValidationError 表示表单校验或写入失败：路由层以 400 渲染页面并回显错误。
type ValidationError struct {
	// Messages 是面向用户的错误说明。
	Messages []string
}

// Error 汇总所有错误信息。
func (e *ValidationError) Error() string { return strings.Join(e.Messages, "; ") }

// listParams 是列表页的查询参数（对应 URL 上的 q / page / sort / 筛选列）。
type listParams struct {
	Q       string
	Page    int
	Sort    string
	Filters map[string]string // 列名 → 等值筛选值（保留兼容）
	// Conditions 是非等值筛选条件（多个条件按 AND 组合）。
	Conditions []filterCondition
}

// listRow 是列表页的一行：主键（用于生成编辑/删除链接）与各展示列文本。
// PKURL 是 URL 转义后的主键（拼进 href/action 用，防主键含 `/`、`?`、`#` 时链接错拆）。
type listRow struct {
	PK    string
	PKURL string
	Cells []string
}

// listResult 是列表页查询结果。
type listResult struct {
	Columns []string // 展示列名
	Rows    []listRow
	Total   int64
	Page    int
	Pages   int
	PerPage int
}

// resource 是类型擦除后的模型后台操作集合，Site 通过它把请求交给具体模型。
type resource interface {
	meta() *orm.Meta
	options() Options
	list(ctx context.Context, p listParams) (*listResult, error)
	// values 返回某条记录的字段文本（列名→文本）；pk 为空表示新建表单的初始值。
	values(ctx context.Context, pk string) (map[string]string, error)
	create(ctx context.Context, vals map[string]string) (string, error)
	update(ctx context.Context, pk string, vals map[string]string) error
	delete(ctx context.Context, pk string) error
	// actions 返回列表页批量操作下拉框的选项（含内置 delete_selected）。
	actions() []actionInfo
	// runAction 执行批量操作，返回受影响条数；未知操作名返回 errUnknownAction。
	runAction(ctx context.Context, name string, pks []string) (int, error)
}

// errUnknownAction 表示批量操作名不在已注册列表里。
var errUnknownAction = errors.New("admin: 未知的批量操作")

// BulkAction 是一个批量操作：Name 是表单值，Label 是下拉框文案，
// Run 接收选中的主键文本。自己写 Run 时可按主键解析类型。
type BulkAction struct {
	Name  string
	Label string
	Run   func(ctx context.Context, db *orm.DB, pks []string) error
}

// ModelAdmin 是单个模型的反射后台实现；Register 返回它以便继续定制。
type ModelAdmin[T any] struct {
	site *Site
	opts Options
	info *orm.Meta
}

// meta 返回模型元数据（实现 resource）。
func (a *ModelAdmin[T]) meta() *orm.Meta { return a.info }

// options 返回注册配置（实现 resource）。
func (a *ModelAdmin[T]) options() Options { return a.opts }

// list 执行列表查询：筛选（ListFilter 等值）→ 搜索（SearchFields ILIKE OR）→ 排序 → 分页。
func (a *ModelAdmin[T]) list(ctx context.Context, p listParams) (*listResult, error) {
	qs := orm.NewQuerySet[T](a.site.db)

	// 筛选：只有 ListFilter 声明的字段参与过滤；等值（Filters）与后缀条件（Conditions）按 AND 组合。
	for _, name := range a.opts.ListFilter {
		f := a.info.LookupField(name)
		if f == nil {
			continue
		}
		next, err := a.applyFilter(qs, f, filterOpEqual, p.Filters[f.Column])
		if err != nil {
			return nil, err
		}
		qs = next
		for _, cond := range p.Conditions {
			if cond.Column != f.Column {
				continue
			}
			next, err = a.applyFilter(qs, f, cond.Op, cond.Value)
			if err != nil {
				return nil, err
			}
			qs = next
		}
	}

	// 搜索：SearchFields 上的一组 ILIKE %q% 条件用 OR 合并成单个 Q。
	if q := strings.TrimSpace(p.Q); q != "" && len(a.opts.SearchFields) > 0 {
		conds := make([]orm.Q, 0, len(a.opts.SearchFields))
		for _, name := range a.opts.SearchFields {
			f := a.info.LookupField(name)
			if f == nil {
				continue
			}
			conds = append(conds, orm.New(f.Column, "ILIKE", "%"+q+"%"))
		}
		if len(conds) > 0 {
			qs = qs.Filter(orm.Or(conds...))
		}
	}

	total, err := qs.Count(ctx)
	if err != nil {
		return nil, err
	}

	// 排序：?sort=col 升序、?sort=-col 降序；非法字段回退到主键升序保证分页稳定。
	// 追加主键作为次序（tiebreaker）：否则按非唯一列（如 status）翻页时，
	// 同值行的相对顺序不确定，可能重复/漏行。
	desc := strings.HasPrefix(p.Sort, "-")
	sortName := strings.TrimPrefix(p.Sort, "-")
	if f := a.info.LookupField(sortName); sortName != "" && f != nil {
		order := f.Column
		if desc {
			order = "-" + order
		}
		if f.Column != a.info.PK.Column {
			qs = qs.OrderBy(order, a.info.PK.Column)
		} else {
			qs = qs.OrderBy(order)
		}
	} else {
		qs = qs.OrderBy(a.info.PK.Column)
	}

	perPage := a.opts.PerPage
	pages := int((total + int64(perPage) - 1) / int64(perPage))
	if pages < 1 {
		pages = 1
	}
	page := p.Page
	if page < 1 {
		page = 1
	}
	if page > pages {
		page = pages
	}

	items, err := qs.Offset((page - 1) * perPage).Limit(perPage).All(ctx)
	if err != nil {
		return nil, err
	}

	res := &listResult{Total: total, Page: page, Pages: pages, PerPage: perPage}
	display := a.opts.ListDisplay
	if len(display) == 0 {
		for _, f := range a.info.Fields {
			display = append(display, f.Column)
		}
	}
	fields := make([]*orm.Field, 0, len(display))
	for _, name := range display {
		f := a.info.LookupField(name)
		if f == nil || f.Column == a.info.PK.Column {
			continue
		}
		fields = append(fields, f)
		res.Columns = append(res.Columns, f.Column)
	}
	// 主键列始终展示（放在最前），它同时是行编辑/删除链接的依据。
	res.Columns = append([]string{a.info.PK.Column}, res.Columns...)

	rv := reflect.ValueOf(items)
	for i := 0; i < rv.Len(); i++ {
		item := rv.Index(i)
		pkText := formatDisplay(a.info.PK, item.FieldByName(a.info.PK.GoName))
		row := listRow{PK: pkText, PKURL: url.PathEscape(pkText)}
		for _, f := range fields {
			row.Cells = append(row.Cells, formatDisplay(f, item.FieldByName(f.GoName)))
		}
		res.Rows = append(res.Rows, row)
	}
	return res, nil
}

// recordValues 把一条记录反射成「列名→文本」。
func (a *ModelAdmin[T]) recordValues(item *T) map[string]string {
	rv := reflect.ValueOf(item).Elem()
	out := make(map[string]string, len(a.info.Fields))
	for _, f := range a.info.Fields {
		out[f.Column] = formatDisplay(f, rv.FieldByName(f.GoName))
	}
	return out
}

// byPK 按主键文本取一条记录；主键解析失败或查不到都按 orm.ErrNotFound 返回（→ 404）。
func (a *ModelAdmin[T]) byPK(ctx context.Context, pk string) (*T, error) {
	key, err := parseInputValue(a.info.PK, pk)
	if err != nil {
		return nil, orm.ErrNotFound
	}
	item, err := orm.GetByPK[T](ctx, a.site.db, key)
	if err != nil {
		if errors.Is(err, orm.ErrNotFound) {
			return nil, orm.ErrNotFound
		}
		return nil, err
	}
	return item, nil
}

// values 返回记录字段文本（实现 resource）。
func (a *ModelAdmin[T]) values(ctx context.Context, pk string) (map[string]string, error) {
	if pk == "" {
		return map[string]string{}, nil
	}
	item, err := a.byPK(ctx, pk)
	if err != nil {
		return nil, err
	}
	return a.recordValues(item), nil
}

// applyValues 把表单文本写进模型值，返回逐字段的校验错误。
func (a *ModelAdmin[T]) applyValues(rv reflect.Value, vals map[string]string, forUpdate bool) []string {
	var msgs []string
	for _, f := range a.info.Fields {
		if !editableField(f, forUpdate) {
			continue
		}
		raw, has := vals[f.Column]
		// checkbox 未勾选时浏览器不提交该字段，此时按 false 处理；其他类型缺字段则保持原值。
		if !has && f.Type.Kind() != reflect.Bool {
			continue
		}
		if err := setFormValue(f, rv.FieldByName(f.GoName), raw); err != nil {
			msgs = append(msgs, err.Error())
		}
	}
	return msgs
}

// create 用表单值插入一条新记录，返回其主键文本（实现 resource）。
func (a *ModelAdmin[T]) create(ctx context.Context, vals map[string]string) (string, error) {
	var item T
	rv := reflect.ValueOf(&item).Elem()
	if msgs := a.applyValues(rv, vals, false); len(msgs) > 0 {
		return "", &ValidationError{Messages: msgs}
	}
	if err := orm.Create(ctx, a.site.db, &item); err != nil {
		return "", &ValidationError{Messages: []string{err.Error()}}
	}
	return formatDisplay(a.info.PK, rv.FieldByName(a.info.PK.GoName)), nil
}

// update 按主键更新一条记录（实现 resource）。
func (a *ModelAdmin[T]) update(ctx context.Context, pk string, vals map[string]string) error {
	item, err := a.byPK(ctx, pk)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(item).Elem()
	if msgs := a.applyValues(rv, vals, true); len(msgs) > 0 {
		return &ValidationError{Messages: msgs}
	}
	if err := orm.Save(ctx, a.site.db, item); err != nil {
		if errors.Is(err, orm.ErrNotFound) {
			return orm.ErrNotFound
		}
		return &ValidationError{Messages: []string{err.Error()}}
	}
	return nil
}

// delete 按主键删除一条记录（实现 resource）。
func (a *ModelAdmin[T]) delete(ctx context.Context, pk string) error {
	key, err := parseInputValue(a.info.PK, pk)
	if err != nil {
		return orm.ErrNotFound
	}
	ok, err := orm.DeleteByPK[T](ctx, a.site.db, key)
	if err != nil {
		return err
	}
	if !ok {
		return orm.ErrNotFound
	}
	return nil
}

// AddAction 注册一个类型安全的批量操作：fn 收到选中的模型实例。
// 例：admin 管理页调 a.AddAction("publish", "发布所选", func(ctx, db, items) error { ... })
func (a *ModelAdmin[T]) AddAction(name, label string, fn func(ctx context.Context, db *orm.DB, items []T) error) {
	a.opts.Actions = append(a.opts.Actions, BulkAction{
		Name:  name,
		Label: label,
		Run: func(ctx context.Context, db *orm.DB, pks []string) error {
			items := make([]T, 0, len(pks))
			for _, pk := range pks {
				key, err := parseInputValue(a.info.PK, pk)
				if err != nil {
					return fmt.Errorf("主键 %q 非法: %w", pk, err)
				}
				item, err := orm.GetByPK[T](ctx, db, key)
				if err != nil {
					if errors.Is(err, orm.ErrNotFound) {
						continue
					}
					return err
				}
				items = append(items, *item)
			}
			return fn(ctx, db, items)
		},
	})
}

// actions 返回批量操作下拉框选项（已注册的 + 内置 delete_selected）。
func (a *ModelAdmin[T]) actions() []actionInfo {
	out := make([]actionInfo, 0, len(a.opts.Actions)+1)
	for _, act := range a.opts.Actions {
		label := act.Label
		if label == "" {
			label = act.Name
		}
		out = append(out, actionInfo{Name: act.Name, Label: label})
	}
	out = append(out, actionInfo{Name: "delete_selected", Label: "删除所选"})
	return out
}

// runAction 执行批量操作，返回受影响条数。
func (a *ModelAdmin[T]) runAction(ctx context.Context, name string, pks []string) (int, error) {
	if name == "delete_selected" {
		var n int
		for _, pk := range pks {
			key, err := parseInputValue(a.info.PK, pk)
			if err != nil {
				continue
			}
			ok, err := orm.DeleteByPK[T](ctx, a.site.db, key)
			if err != nil {
				return n, err
			}
			if ok {
				n++
			}
		}
		return n, nil
	}
	for _, act := range a.opts.Actions {
		if act.Name == name {
			if act.Run == nil {
				return 0, fmt.Errorf("批量操作 %q 没有实现 Run", name)
			}
			if err := act.Run(ctx, a.site.db, pks); err != nil {
				return 0, err
			}
			return len(pks), nil
		}
	}
	return 0, fmt.Errorf("%w: %q", errUnknownAction, name)
}

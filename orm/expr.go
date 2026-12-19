package orm

import (
	"context"
	"fmt"
	"strings"
)

// Expr 是一段可嵌入 SQL 的表达式（Django F() 的等价物）。
// 既可用于 Update 的 SET 值，也可用于 Filter 条件的右侧。
//
// 用法：
//
//	orm.NewQuerySet[Post](db).Filter(orm.New("views", ">", orm.F("likes")))
//	orm.NewQuerySet[Post](db).Filter(...).Update(map[string]any{"views": orm.F("views").Add(1)})
//
// 注意：Expr 里的列引用在编译时按模型元数据解析为带表别名的列（t."col"），
// 不拼接外部字符串——避免注入面。
type Expr struct {
	render func(rc *renderCtx, args *[]any) (string, error)
}

// SQL 表别名：顶层查询固定用 "t"，子查询内层固定用 "sub"（避免与外层同名列歧义）。
const (
	mainAlias = "t"
	subAlias  = "sub"
)

// renderCtx 是表达式与条件编译时的上下文：当前模型的元数据、它在 SQL 里的表别名，
// 以及外层上下文（子查询内渲染 OuterRef 时用，顶层为 nil）。
//
// 之所以要显式传上下文而不是只传 *Meta：子查询里的列必须带内层别名 "sub"，
// 而 OuterRef 要解析外层模型的列——只靠 *Meta 两者都表达不了。
type renderCtx struct {
	meta  *Meta
	alias string
	outer *renderCtx
}

// rootCtx 返回顶层（非子查询）的渲染上下文，表别名固定为 "t"。
func rootCtx(m *Meta) *renderCtx { return &renderCtx{meta: m, alias: mainAlias} }

// sub 返回子查询内层的渲染上下文：内层表别名固定为 "sub"，当前上下文挂到 outer。
func (rc *renderCtx) sub(m *Meta) *renderCtx {
	return &renderCtx{meta: m, alias: subAlias, outer: rc}
}

// F 引用模型的一列（Django F()）。
func F(field string) Expr {
	return Expr{render: func(rc *renderCtx, _ *[]any) (string, error) {
		f := rc.meta.LookupField(field)
		if f == nil {
			return "", fmt.Errorf("orm: 表达式引用了未知字段 %q（表 %s）", field, rc.meta.Table)
		}
		return aliasCol(rc.alias, f.Column), nil
	}}
}

// RawExpr 直接嵌入一段 SQL 片段（带参数占位符，如 RawExpr("COALESCE($1, 0)", 5)）。
// 调用方负责保证 SQL 片段可信（不能来自用户输入）。
func RawExpr(sql string, args ...any) Expr {
	return Expr{render: func(_ *renderCtx, out *[]any) (string, error) {
		rendered := sql
		if len(args) > 0 {
			// 把调用方给的 $1..$n 重编号到当前 args 的偏移。
			base := len(*out)
			for i, a := range args {
				*out = append(*out, a)
				rendered = strings.ReplaceAll(rendered, fmt.Sprintf("$%d", i+1), fmt.Sprintf("$%d", base+i+1))
			}
		}
		return rendered, nil
	}}
}

// renderExpr 把 Expr 编译成 SQL 与参数；把普通值也当作表达式值处理（占一个占位符）。
func renderExpr(v any, rc *renderCtx, args *[]any) (string, error) {
	if ex, ok := v.(Expr); ok {
		if ex.render == nil {
			return "", fmt.Errorf("orm: 空 Expr（请用 orm.F 或 orm.RawExpr 构造）")
		}
		return ex.render(rc, args)
	}
	*args = append(*args, v)
	return fmt.Sprintf("$%d", len(*args)), nil
}

// arith 构造二元算术表达式（+ - * /）。
func (e Expr) arith(op string, other any) Expr {
	return Expr{render: func(rc *renderCtx, args *[]any) (string, error) {
		if e.render == nil {
			return "", fmt.Errorf("orm: 空 Expr")
		}
		left, err := e.render(rc, args)
		if err != nil {
			return "", err
		}
		right, err := renderExpr(other, rc, args)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(%s %s %s)", left, op, right), nil
	}}
}

// Add 返回 left + other 的表达式（other 可以是普通值或另一个 Expr）。
func (e Expr) Add(other any) Expr { return e.arith("+", other) }

// Sub 返回 left - other。
func (e Expr) Sub(other any) Expr { return e.arith("-", other) }

// Mul 返回 left * other。
func (e Expr) Mul(other any) Expr { return e.arith("*", other) }

// Div 返回 left / other。
func (e Expr) Div(other any) Expr { return e.arith("/", other) }

// Update 对满足条件的行做批量 UPDATE（Django QuerySet.update 的等价物）。
// vals 的 key 是字段名（Go 名或列名），value 可以是普通值或 Expr（如 F("views").Add(1)）。
// 返回受影响行数。
func (q *QuerySet[T]) Update(ctx context.Context, vals map[string]any) (int64, error) {
	if q.err != nil {
		return 0, q.err
	}
	if len(vals) == 0 {
		return 0, fmt.Errorf("orm: Update 的 vals 不能为空")
	}
	var args []any
	sets := make([]string, 0, len(vals))
	for name, raw := range vals {
		f := q.meta.LookupField(name)
		if f == nil {
			return 0, fmt.Errorf("orm: Update 的未知字段 %q（表 %s）", name, q.meta.Table)
		}
		if f.PK {
			return 0, fmt.Errorf("orm: Update 不能改主键 %s", f.Column)
		}
		rhs, err := renderExpr(raw, rootCtx(q.meta), &args)
		if err != nil {
			return 0, err
		}
		sets = append(sets, fmt.Sprintf("%s = %s", quoteIdent(f.Column), rhs))
	}
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return 0, err
	}
	sql := fmt.Sprintf("UPDATE %s AS %s SET %s%s",
		quoteIdent(q.meta.Table), quoteIdent("t"), strings.Join(sets, ", "), where)
	tag, err := q.writeExecer(ctx).Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("orm: Update 失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

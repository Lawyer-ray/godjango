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
	render func(m *Meta, args *[]any) (string, error)
}

// F 引用模型的一列（Django F()）。
func F(field string) Expr {
	return Expr{render: func(m *Meta, _ *[]any) (string, error) {
		f := m.LookupField(field)
		if f == nil {
			return "", fmt.Errorf("orm: 表达式引用了未知字段 %q（表 %s）", field, m.Table)
		}
		return aliasCol("t", f.Column), nil
	}}
}

// RawExpr 直接嵌入一段 SQL 片段（带参数占位符，如 RawExpr("COALESCE($1, 0)", 5)）。
// 调用方负责保证 SQL 片段可信（不能来自用户输入）。
func RawExpr(sql string, args ...any) Expr {
	return Expr{render: func(_ *Meta, out *[]any) (string, error) {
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
func renderExpr(v any, m *Meta, args *[]any) (string, error) {
	if ex, ok := v.(Expr); ok {
		if ex.render == nil {
			return "", fmt.Errorf("orm: 空 Expr（请用 orm.F 或 orm.RawExpr 构造）")
		}
		return ex.render(m, args)
	}
	*args = append(*args, v)
	return fmt.Sprintf("$%d", len(*args)), nil
}

// arith 构造二元算术表达式（+ - * /）。
func (e Expr) arith(op string, other any) Expr {
	return Expr{render: func(m *Meta, args *[]any) (string, error) {
		if e.render == nil {
			return "", fmt.Errorf("orm: 空 Expr")
		}
		left, err := e.render(m, args)
		if err != nil {
			return "", err
		}
		right, err := renderExpr(other, m, args)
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
		rhs, err := renderExpr(raw, q.meta, &args)
		if err != nil {
			return 0, err
		}
		sets = append(sets, fmt.Sprintf("%s = %s", quoteIdent(f.Column), rhs))
	}
	where, err := q.whereClause(&args)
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

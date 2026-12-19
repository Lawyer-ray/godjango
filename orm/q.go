package orm

import (
	"fmt"
	"strings"
)

type qKind int

const (
	qLeaf qKind = iota
	qAnd
	qOr
	qNot
)

// Q 是可组合的查询条件树，等价于 Django 的 Q 对象：
//
//	orm.New("title", "=", "x").Or(orm.New("views", ">", 10))
//
// 支持比较运算符 = != <> > >= < <=，集合运算 IN / NOT IN，
// 模糊匹配 LIKE / ILIKE，空值判断 IS NULL / IS NOT NULL，JSONB 包含 CONTAINS（@>）。
type Q struct {
	kind  qKind
	field string
	op    string
	value any
	items []Q
}

// New 构造一个叶子条件。field 可用 Go 字段名或列名；op 大小写不敏感。
func New(field, op string, value any) Q {
	return Q{kind: qLeaf, field: field, op: normalizeOp(op), value: value}
}

// And 把当前条件与其它条件以 AND 连接。
func (q Q) And(others ...Q) Q {
	return Q{kind: qAnd, items: append([]Q{q}, others...)}
}

// Or 把当前条件与其它条件以 OR 连接。
func (q Q) Or(others ...Q) Q {
	return Q{kind: qOr, items: append([]Q{q}, others...)}
}

// Not 对当前条件取反。
func (q Q) Not() Q {
	return Q{kind: qNot, items: []Q{q}}
}

// And 把多个条件以 AND 连接（空列表返回零值 Q，编译时忽略）。
func And(qs ...Q) Q {
	if len(qs) == 1 {
		return qs[0]
	}
	return Q{kind: qAnd, items: append([]Q(nil), qs...)}
}

// Or 把多个条件以 OR 连接。
func Or(qs ...Q) Q {
	if len(qs) == 1 {
		return qs[0]
	}
	return Q{kind: qOr, items: append([]Q(nil), qs...)}
}

// Not 对条件取反。
func Not(q Q) Q { return Q{kind: qNot, items: []Q{q}} }

func normalizeOp(op string) string {
	op = strings.ToUpper(strings.TrimSpace(op))
	switch op {
	case "==", "EQ":
		return "="
	case "!=", "<>", "NE":
		return "<>"
	case "GT":
		return ">"
	case "GTE":
		return ">="
	case "LT":
		return "<"
	case "LTE":
		return "<="
	case "IN", "NOT IN", "LIKE", "ILIKE", "IS NULL", "IS NOT NULL", "CONTAINS":
		return op
	}
	return op
}

// compileQ 把条件树编译成带占位符的 SQL 片段，并登记参数。
// rc 决定列名按哪个模型的元数据解析、带哪个表别名（顶层 "t"，子查询内层 "sub"）。
func compileQ(q Q, rc *renderCtx, args *[]any) (string, error) {
	switch q.kind {
	case qAnd:
		if len(q.items) == 0 {
			return "TRUE", nil
		}
		parts := make([]string, 0, len(q.items))
		for _, item := range q.items {
			s, err := compileQ(item, rc, args)
			if err != nil {
				return "", err
			}
			parts = append(parts, "("+s+")")
		}
		return strings.Join(parts, " AND "), nil
	case qOr:
		if len(q.items) == 0 {
			return "TRUE", nil
		}
		parts := make([]string, 0, len(q.items))
		for _, item := range q.items {
			s, err := compileQ(item, rc, args)
			if err != nil {
				return "", err
			}
			parts = append(parts, "("+s+")")
		}
		return strings.Join(parts, " OR "), nil
	case qNot:
		if len(q.items) == 0 {
			return "TRUE", nil
		}
		s, err := compileQ(q.items[0], rc, args)
		if err != nil {
			return "", err
		}
		return "NOT (" + s + ")", nil
	case qLeaf:
		return compileLeaf(q, rc, args)
	}
	return "", fmt.Errorf("orm: 未知条件类型 %d", q.kind)
}

func compileLeaf(q Q, rc *renderCtx, args *[]any) (string, error) {
	f := rc.meta.LookupField(q.field)
	if f == nil {
		return "", fmt.Errorf("orm: 未知字段 %q（表 %s）", q.field, rc.meta.Table)
	}
	col := aliasCol(rc.alias, f.Column)
	op := normalizeOp(q.op)

	// nil 值的等值判断转成 IS NULL，与 Django 一致。
	if q.value == nil {
		switch op {
		case "=":
			return col + " IS NULL", nil
		case "<>":
			return col + " IS NOT NULL", nil
		case "IS NULL":
			return col + " IS NULL", nil
		case "IS NOT NULL":
			return col + " IS NOT NULL", nil
		}
	}
	switch op {
	case "IS NULL":
		return col + " IS NULL", nil
	case "IS NOT NULL":
		return col + " IS NOT NULL", nil
	case "=", "<>", ">", ">=", "<", "<=":
		// 右侧可以是普通值（占位符）或 Expr（如 orm.F("likes")、orm.F("views").Add(1)）。
		if ex, isExpr := q.value.(Expr); isExpr {
			rhs, err := ex.render(rc, args)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s %s %s", col, op, rhs), nil
		}
		*args = append(*args, q.value)
		return fmt.Sprintf("%s %s $%d", col, op, len(*args)), nil
	case "IN", "NOT IN":
		vals := sliceValues(q.value)
		if len(vals) == 0 {
			if op == "IN" {
				return "FALSE", nil
			}
			return "TRUE", nil
		}
		phs := make([]string, 0, len(vals))
		for _, v := range vals {
			*args = append(*args, v)
			phs = append(phs, fmt.Sprintf("$%d", len(*args)))
		}
		return fmt.Sprintf("%s %s (%s)", col, op, strings.Join(phs, ", ")), nil
	case "LIKE", "ILIKE":
		*args = append(*args, q.value)
		return fmt.Sprintf("%s %s $%d", col, op, len(*args)), nil
	case "CONTAINS":
		*args = append(*args, q.value)
		return fmt.Sprintf("%s @> $%d::jsonb", col, len(*args)), nil
	}
	return "", fmt.Errorf("orm: 不支持的运算符 %q", q.op)
}

// sliceValues 把任意 slice/array 转成 []any；非切片返回单元素切片。
func sliceValues(v any) []any {
	switch s := v.(type) {
	case []any:
		return s
	case []string:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out
	case []int64:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out
	case []int:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out
	}
	return []any{v}
}

func aliasCol(alias, col string) string {
	return quoteIdent(alias) + "." + quoteIdent(col)
}

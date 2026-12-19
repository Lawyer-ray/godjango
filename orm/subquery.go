package orm

import (
	"fmt"
	"strings"
)

// Subquery 把一个 QuerySet 编译成标量子查询（Django Subquery 的等价物）：
//
//	Subquery(qs) → (SELECT "sub"."<列>" FROM <表> AS "sub" WHERE ... ORDER BY ... LIMIT ...)
//
// 内层投影默认取内层模型的主键列；若内层用 Only 指定了唯一一个字段，则投影该字段。
// 内层表固定用独立别名 "sub"（顶层查询用 "t"），参数占位符从外层已用参数之后继续编号，
// 因此可以直接放在 Filter 条件右侧、Update 的 SET 值或 AnnotateExpr 里。
//
// 内层条件里用 OuterRef("外层列名") 引用外层查询的列。
//
//	// 有已通过评论的 posts
//	sub := orm.NewQuerySet[Comment](db).
//	    Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
//	    Filter(orm.New("approved", "=", true)).
//	    OrderBy("-id").Limit(1).Only("post_id")
//	posts, err := orm.NewQuerySet[Post](db).
//	    Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
//
// 限制：子查询只支持一层（别名固定为 "sub"），因此不支持 SelectRelated/SelectForUpdate/Defer。
func Subquery[T any](qs *QuerySet[T]) Expr {
	return Expr{render: func(rc *renderCtx, args *[]any) (string, error) {
		if qs == nil {
			return "", fmt.Errorf("orm: Subquery 的 QuerySet 不能为 nil")
		}
		col, err := qs.subqueryColumn()
		if err != nil {
			return "", err
		}
		body, err := qs.subqueryBody(rc, args)
		if err != nil {
			return "", err
		}
		return "(SELECT " + aliasCol(subAlias, col.Column) + body + ")", nil
	}}
}

// CountExpr 把 QuerySet 编译成计数子查询（Django Count + Subquery 的常用组合）：
//
//	q := orm.NewQuerySet[Comment](db).Filter(orm.New("post_id", "=", orm.OuterRef("id")))
//	rows, err := orm.NewQuerySet[Post](db).AnnotateExpr("comment_count", q.CountExpr()).Values(ctx)
//
// 与 Count 一致：内层的 ORDER BY / LIMIT / OFFSET 被忽略（计数不受它们影响）。
func (q *QuerySet[T]) CountExpr() Expr {
	return Expr{render: func(rc *renderCtx, args *[]any) (string, error) {
		if q.err != nil {
			return "", q.err
		}
		sub := rc.sub(q.meta)
		where, err := q.whereClause(sub, args)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(SELECT COUNT(*) FROM %s AS %s%s)",
			quoteIdent(q.meta.Table), quoteIdent(subAlias), where), nil
	}}
}

// OuterRef 引用外层查询的一列（Django OuterRef 的等价物）。
// 它只在 Subquery/CountExpr 内部有意义，渲染为外层表的列（"t"."col"）；
// 脱离子查询渲染会报错。
func OuterRef(field string) Expr {
	return Expr{render: func(rc *renderCtx, _ *[]any) (string, error) {
		if rc.outer == nil {
			return "", fmt.Errorf("orm: OuterRef(%q) 只能用在 Subquery 内", field)
		}
		f := rc.outer.meta.LookupField(field)
		if f == nil {
			return "", fmt.Errorf("orm: OuterRef 引用了未知字段 %q（外层表 %s）", field, rc.outer.meta.Table)
		}
		return aliasCol(rc.outer.alias, f.Column), nil
	}}
}

// subqueryColumn 决定标量子查询投影的列：默认主键；Only 指定唯一字段时用该字段。
func (q *QuerySet[T]) subqueryColumn() (*Field, error) {
	if q.err != nil {
		return nil, q.err
	}
	if q.forUpd {
		return nil, fmt.Errorf("orm: 子查询内不支持 SelectForUpdate")
	}
	if len(q.related) > 0 {
		return nil, fmt.Errorf("orm: 子查询内不支持 SelectRelated")
	}
	if len(q.deferCols) > 0 {
		return nil, fmt.Errorf("orm: 子查询内不支持 Defer")
	}
	if len(q.only) > 1 {
		return nil, fmt.Errorf("orm: 标量子查询只能投影一列，Only 给了 %d 个字段", len(q.only))
	}
	if len(q.only) == 1 {
		f := q.meta.LookupField(q.only[0])
		if f == nil {
			return nil, fmt.Errorf("orm: Only 字段 %q 不存在（表 %s）", q.only[0], q.meta.Table)
		}
		return f, nil
	}
	return q.meta.PK, nil
}

// subqueryBody 生成子查询的 FROM 之后部分（表别名 "sub"），并把内层参数追加到 args。
func (q *QuerySet[T]) subqueryBody(rc *renderCtx, args *[]any) (string, error) {
	sub := rc.sub(q.meta)
	where, err := q.whereClause(sub, args)
	if err != nil {
		return "", err
	}
	order, err := q.orderClause(subAlias)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, " FROM %s AS %s%s%s", quoteIdent(q.meta.Table), quoteIdent(subAlias), where, order)
	if q.limit > 0 {
		fmt.Fprintf(&b, " LIMIT %d", q.limit)
	}
	if q.offset > 0 {
		fmt.Fprintf(&b, " OFFSET %d", q.offset)
	}
	return b.String(), nil
}

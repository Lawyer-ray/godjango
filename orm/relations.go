package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
)

// annotation 是一条注解表达式（SELECT 额外列）。
// expr 统一用 Expr 表达：Annotate 把原始 SQL 包成 RawExpr，AnnotateExpr 直接用 Expr。
type annotation struct {
	alias string
	expr  Expr
}

// joinedRel 描述一个 SelectRelated 关联。
type joinedRel struct {
	dstFieldName string
	isPtr        bool
	fkField      *Field
	relMeta      *Meta
	alias        string // 关联表 SQL 别名，如 r0
}

// SelectRelated 让查询用 LEFT JOIN 一并取出外键关联对象，
// 结果回填到 T 上的关联字段（如 `Author *User \`db:"-"\“）。
// 关联字段必须是 struct 或 *struct；外键字段通过 fk= 标签的 FKTable 匹配，
// 或按 <关联字段名>ID 命名约定匹配。
func (q *QuerySet[T]) SelectRelated(fieldNames ...string) *QuerySet[T] {
	c := q.Clone()
	c.related = append(c.related, fieldNames...)
	return c
}

// resolveRelations 解析 SelectRelated 的字段列表为可 JOIN 的关联描述。
func (q *QuerySet[T]) resolveRelations() ([]joinedRel, error) {
	if len(q.related) == 0 {
		return nil, nil
	}
	out := make([]joinedRel, 0, len(q.related))
	for i, name := range q.related {
		sf, ok := q.meta.Type.FieldByName(name)
		if !ok {
			return nil, fmt.Errorf("orm: 模型 %s 没有关联字段 %q", q.meta.Type.Name(), name)
		}
		ft := sf.Type
		isPtr := false
		if ft.Kind() == reflect.Ptr {
			isPtr = true
			ft = ft.Elem()
		}
		if ft.Kind() != reflect.Struct {
			return nil, fmt.Errorf("orm: 关联字段 %q 必须是 struct 或 *struct，实际为 %s", name, sf.Type)
		}
		rm, err := MetaOfType(ft)
		if err != nil {
			return nil, err
		}
		// 外键字段的确定顺序很关键：当同一张表有多个外键（如 AuthorID / EditorID
		// 都指向 users）时，先按「<关联字段名>ID」精确匹配，再回退到 FKTable，
		// 否则 SelectRelated("Author") 可能静默拿到 EditorID 的数据。
		var fk *Field
		if f := q.meta.FieldByGoName(name + "ID"); f != nil && f.Kind == KindFK {
			fk = f
		}
		if fk == nil {
			for _, f := range q.meta.Fields {
				if f.Kind == KindFK && f.FKTable == rm.Table {
					fk = f
					break
				}
			}
		}
		if fk == nil {
			return nil, fmt.Errorf("orm: 无法为关联 %q 找到指向表 %s 的外键字段", name, rm.Table)
		}
		out = append(out, joinedRel{
			dstFieldName: name,
			isPtr:        isPtr,
			fkField:      fk,
			relMeta:      rm,
			alias:        fmt.Sprintf("r%d", i),
		})
	}
	return out, nil
}

// joinedSelectSQL 生成带 JOIN 的 SELECT 语句。
// 模型的 q.err 已由 allJoined 先行检查，这里不再重复。
func (q *QuerySet[T]) joinedSelectSQL(rels []joinedRel) (string, []any, error) {
	var args []any
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return "", nil, err
	}
	order, err := q.orderClause(mainAlias)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	mainCols := make([]string, len(q.meta.Fields))
	for i, f := range q.meta.Fields {
		mainCols[i] = aliasCol("t", f.Column)
	}
	fmt.Fprintf(&b, "SELECT %s", strings.Join(mainCols, ", "))
	for _, rel := range rels {
		for _, f := range rel.relMeta.Fields {
			fmt.Fprintf(&b, ", %s", aliasCol(rel.alias, f.Column))
		}
	}
	fmt.Fprintf(&b, " FROM %s AS %s", quoteIdent(q.meta.Table), quoteIdent("t"))
	for _, rel := range rels {
		targetCol := rel.fkField.FKColumn
		if targetCol == "" {
			targetCol = rel.relMeta.PK.Column
		}
		fmt.Fprintf(&b, " LEFT JOIN %s AS %s ON %s = %s",
			quoteIdent(rel.relMeta.Table), quoteIdent(rel.alias),
			aliasCol("t", rel.fkField.Column), aliasCol(rel.alias, targetCol))
	}
	b.WriteString(where)
	b.WriteString(order)
	if q.limit > 0 {
		fmt.Fprintf(&b, " LIMIT %d", q.limit)
	}
	if q.offset > 0 {
		fmt.Fprintf(&b, " OFFSET %d", q.offset)
	}
	if q.forUpd {
		b.WriteString(" FOR UPDATE")
	}
	return b.String(), args, nil
}

// scanJoinedRow 扫描一行「主表 + 关联表」并回填到 T。
func scanJoinedRow[T any](rows pgx.Rows, m *Meta, rels []joinedRel, dst *T) error {
	elem := reflect.ValueOf(dst).Elem()
	dests := make([]any, 0, len(m.Fields))
	for _, f := range m.Fields {
		if f.Nullable {
			dests = append(dests, reflect.New(reflect.PtrTo(f.Type)).Interface())
		} else {
			dests = append(dests, reflect.New(f.Type).Interface())
		}
	}
	relDests := make([][]any, len(rels))
	for i, rel := range rels {
		rd := make([]any, len(rel.relMeta.Fields))
		for j, f := range rel.relMeta.Fields {
			rd[j] = reflect.New(reflect.PtrTo(f.Type)).Interface()
		}
		relDests[i] = rd
		dests = append(dests, rd...)
	}
	if err := rows.Scan(dests...); err != nil {
		return err
	}
	// 回填主表字段
	for i, f := range m.Fields {
		fv := elem.FieldByName(f.GoName)
		if f.Nullable {
			p := reflect.ValueOf(dests[i]).Elem()
			if p.IsNil() {
				fv.Set(reflect.Zero(f.Type))
				continue
			}
			fv.Set(p.Elem())
			continue
		}
		fv.Set(reflect.ValueOf(dests[i]).Elem())
	}
	// 回填关联字段
	for i, rel := range rels {
		rd := relDests[i]
		// 用主键是否为 NULL 判断关联是否命中
		pkIdx := -1
		for j, f := range rel.relMeta.Fields {
			if f.PK {
				pkIdx = j
				break
			}
		}
		hit := true
		if pkIdx >= 0 {
			pkPtr := reflect.ValueOf(rd[pkIdx]).Elem()
			hit = !pkPtr.IsNil()
		}
		fv := elem.FieldByName(rel.dstFieldName)
		if !hit {
			fv.Set(reflect.Zero(fv.Type()))
			continue
		}
		rv := reflect.New(rel.relMeta.Type).Elem()
		for j, f := range rel.relMeta.Fields {
			ptr := reflect.ValueOf(rd[j]).Elem()
			if ptr.IsNil() {
				rv.FieldByName(f.GoName).Set(reflect.Zero(f.Type))
				continue
			}
			rv.FieldByName(f.GoName).Set(ptr.Elem())
		}
		if rel.isPtr {
			ptr := reflect.New(rel.relMeta.Type)
			ptr.Elem().Set(rv)
			fv.Set(ptr)
		} else {
			fv.Set(rv)
		}
	}
	return nil
}

// Annotate 追加一个注解表达式（SELECT 额外列），结果通过 Values 读取。
// expr 是原始 SQL 聚合/窗口表达式，如 COUNT(t."id")。
func (q *QuerySet[T]) Annotate(alias, expr string) *QuerySet[T] {
	c := q.Clone()
	c.annots = append(c.annots, annotation{alias: alias, expr: RawExpr(expr)})
	return c
}

// AnnotateExpr 与 Annotate 相同，但接收 Expr（如 orm.Subquery/orm.CountExpr/orm.Case），
// 表达式里的参数会按编译顺序追加到查询参数里（占位符自动对齐）。
//
// 用法：
//
//	orm.NewQuerySet[Post](db).
//	    AnnotateExpr("comment_count", orm.NewQuerySet[Comment](db).
//	        Filter(orm.New("post_id", "=", orm.OuterRef("id"))).CountExpr()).
//	    Values(ctx)
func (q *QuerySet[T]) AnnotateExpr(alias string, expr Expr) *QuerySet[T] {
	c := q.Clone()
	c.annots = append(c.annots, annotation{alias: alias, expr: expr})
	return c
}

// GroupBy 设置 GROUP BY 字段（配合 Annotate 聚合）。不设且存在注解时自动按主键分组。
func (q *QuerySet[T]) GroupBy(fields ...string) *QuerySet[T] {
	c := q.Clone()
	c.groupBy = append(c.groupBy, fields...)
	return c
}

// Values 执行查询并返回「列名 → 值」的行映射（包含模型列与注解列）。
func (q *QuerySet[T]) Values(ctx context.Context) ([]map[string]any, error) {
	if q.err != nil {
		return nil, q.err
	}
	var args []any
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return nil, err
	}
	order, err := q.orderClause(mainAlias)
	if err != nil {
		return nil, err
	}
	cols := make([]string, 0, len(q.meta.Fields)+len(q.annots))
	names := make([]string, 0, len(q.meta.Fields)+len(q.annots))
	// groupCols 是 GROUP BY 用到的列（带表别名）；显式 GroupBy 时就地解析一次，
	// 避免下游再查一遍元数据。
	var groupCols []string
	if len(q.groupBy) > 0 {
		// 显式分组：Django 语义下只投影分组列，不选全部模型列。
		for _, g := range q.groupBy {
			f := q.meta.LookupField(g)
			if f == nil {
				return nil, fmt.Errorf("orm: GroupBy 字段 %q 不存在", g)
			}
			cols = append(cols, aliasCol("t", f.Column))
			names = append(names, f.Column)
			groupCols = append(groupCols, aliasCol("t", f.Column))
		}
	} else {
		for _, f := range q.meta.Fields {
			cols = append(cols, aliasCol("t", f.Column))
			names = append(names, f.Column)
		}
	}
	for _, a := range q.annots {
		// 注解在 WHERE 之后编译：占位符编号从 WHERE 已用的参数之后继续，
		// 与 args 的追加顺序一致（占位符在 SQL 文本里的先后无关）。
		rendered, err := renderExpr(a.expr, rootCtx(q.meta), &args)
		if err != nil {
			return nil, err
		}
		cols = append(cols, rendered+" AS "+quoteIdent(a.alias))
		names = append(names, a.alias)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT %s FROM %s AS %s", strings.Join(cols, ", "), quoteIdent(q.meta.Table), quoteIdent("t"))
	b.WriteString(where)
	if len(q.annots) > 0 || len(q.groupBy) > 0 {
		if len(groupCols) == 0 && q.meta.PK != nil {
			groupCols = []string{aliasCol("t", q.meta.PK.Column)} // 自动按主键分组（Django annotate 语义）
		}
		if len(groupCols) > 0 {
			b.WriteString(" GROUP BY " + strings.Join(groupCols, ", "))
		}
	}
	b.WriteString(order)
	if q.limit > 0 {
		fmt.Fprintf(&b, " LIMIT %d", q.limit)
	}
	if q.offset > 0 {
		fmt.Fprintf(&b, " OFFSET %d", q.offset)
	}
	rows, err := q.execer(ctx).Query(ctx, b.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("orm: Values 查询失败: %w", err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := make(map[string]any, len(names))
		for i, name := range names {
			if i < len(vals) {
				row[name] = vals[i]
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// PrefetchRelated 批量加载外键关联并回填到 T 的关联字段（Django prefetch_related 的等价物）。
// fkField 是 T 上的外键字段 Go 名（如 "AuthorID"），dstField 是关联字段 Go 名（如 "Author"）。
// e 可传 db.Pool 或事务 tx；dstField 可接收 *R 或 R 类型字段。
func PrefetchRelated[T any, R any](ctx context.Context, e Execer, items []T, fkField, dstField string) error {
	mT := MetaOf[T]()
	mR := MetaOf[R]()
	fk := mT.FieldByGoName(fkField)
	if fk == nil || fk.Kind != KindFK {
		return fmt.Errorf("orm: %s 不是外键字段", fkField)
	}
	sf, ok := mT.Type.FieldByName(dstField)
	if !ok {
		return fmt.Errorf("orm: 模型 %s 没有关联字段 %q", mT.Type.Name(), dstField)
	}
	if len(items) == 0 {
		return nil
	}
	rv := reflect.ValueOf(items)
	ids := make([]any, 0, rv.Len())
	seen := map[any]bool{}
	for i := 0; i < rv.Len(); i++ {
		v := rv.Index(i).FieldByName(fkField).Interface()
		if reflect.ValueOf(v).IsZero() {
			continue
		}
		if !seen[v] {
			seen[v] = true
			ids = append(ids, v)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	phs := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		phs = append(phs, fmt.Sprintf("$%d", len(args)))
	}
	// 关联目标列：优先用外键标签声明的 fk=table.col 的目标列，
	// 没声明时退回被关联表的主键（不能总用主键——fk=users.code 这类指向非主键列时会对错列）。
	targetField := mR.PK
	if fk.FKColumn != "" {
		if f := mR.FieldByColumn(fk.FKColumn); f != nil {
			targetField = f
		}
	}
	sql := fmt.Sprintf("SELECT %s FROM %s AS t WHERE t.%s IN (%s)",
		selectColumns(mR), quoteIdent(mR.Table), quoteIdent(targetField.Column), strings.Join(phs, ", "))
	rows, err := e.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("orm: prefetch 查询失败: %w", err)
	}
	defer rows.Close()
	recs, err := scanRows[R](rows, mR)
	if err != nil {
		return err
	}
	byPK := make(map[any]*R, len(recs))
	for i := range recs {
		key := reflect.ValueOf(&recs[i]).Elem().FieldByName(targetField.GoName).Interface()
		byPK[key] = &recs[i]
	}
	for i := 0; i < rv.Len(); i++ {
		item := rv.Index(i)
		fkv := item.FieldByName(fkField).Interface()
		if reflect.ValueOf(fkv).IsZero() {
			continue
		}
		rel, ok := byPK[fkv]
		if !ok {
			continue
		}
		fv := item.FieldByName(dstField)
		if sf.Type.Kind() == reflect.Ptr {
			fv.Set(reflect.ValueOf(rel))
		} else {
			fv.Set(reflect.ValueOf(*rel))
		}
	}
	return nil
}

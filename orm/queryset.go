package orm

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// QuerySet 是惰性的、不可变的查询构造器（对齐 Django QuerySet 语义）。
// 每次 Filter/OrderBy/Limit 都返回克隆，原对象不受影响。
type QuerySet[T any] struct {
	db        *DB
	meta      *Meta
	table     string
	conds     []Q
	orders    []string
	limit     int
	offset    int
	forUpd    bool
	err       error
	exec      Execer // 若在事务内，用它替代 db.Pool
	related   []string
	annots    []annotation
	groupBy   []string
	only      []string // Only：只取这些列（+主键）
	deferCols []string // Defer：除这些列之外都取（+主键）
}

// NewQuerySet 构造一个针对模型 T 的 QuerySet。
func NewQuerySet[T any](db *DB) *QuerySet[T] {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return &QuerySet[T]{db: db, err: err}
	}
	db.Register(m)
	return &QuerySet[T]{db: db, meta: m, table: m.Table}
}

// WithExec 返回绑定了指定 Execer（通常是事务 tx）的克隆；用于在事务中执行查询。
func (q *QuerySet[T]) WithExec(e Execer) *QuerySet[T] {
	c := q.Clone()
	c.exec = e
	return c
}

// Clone 深拷贝一份。
func (q *QuerySet[T]) Clone() *QuerySet[T] {
	c := *q
	c.conds = append([]Q(nil), q.conds...)
	c.orders = append([]string(nil), q.orders...)
	c.related = append([]string(nil), q.related...)
	c.annots = append([]annotation(nil), q.annots...)
	c.groupBy = append([]string(nil), q.groupBy...)
	c.only = append([]string(nil), q.only...)
	c.deferCols = append([]string(nil), q.deferCols...)
	return &c
}

// Only 只取列出的列（及主键）——对应 Django 的 .only()，避免宽表/大 JSON 列的传输。
// 未取出的字段会保持 Go 零值（Django 是延迟加载，Go 里不支持回查）。
func (q *QuerySet[T]) Only(fields ...string) *QuerySet[T] {
	c := q.Clone()
	c.only = append(c.only, fields...)
	return c
}

// Defer 取除列出列之外的所有列（主键始终保留）——对应 Django 的 .defer()。
func (q *QuerySet[T]) Defer(fields ...string) *QuerySet[T] {
	c := q.Clone()
	c.deferCols = append(c.deferCols, fields...)
	return c
}

// selectedFields 根据 Only/Defer 算出本次查询实际要取的列（按模型字段顺序）。
// 主键总是包含在内（没有主键无法回写/关联）。
func (q *QuerySet[T]) selectedFields() ([]*Field, error) {
	if len(q.only) == 0 && len(q.deferCols) == 0 {
		return q.meta.Fields, nil
	}
	if len(q.only) > 0 && len(q.deferCols) > 0 {
		return nil, fmt.Errorf("orm: Only 与 Defer 不能同时使用")
	}
	pick := make(map[string]bool, len(q.meta.Fields))
	if len(q.only) > 0 {
		pick[q.meta.PK.Column] = true
		for _, name := range q.only {
			f := q.meta.LookupField(name)
			if f == nil {
				return nil, fmt.Errorf("orm: Only 字段 %q 不存在", name)
			}
			pick[f.Column] = true
		}
	} else {
		skip := make(map[string]bool, len(q.deferCols))
		for _, name := range q.deferCols {
			f := q.meta.LookupField(name)
			if f == nil {
				return nil, fmt.Errorf("orm: Defer 字段 %q 不存在", name)
			}
			skip[f.Column] = true
		}
		for _, f := range q.meta.Fields {
			if !skip[f.Column] || f.Column == q.meta.PK.Column {
				pick[f.Column] = true
			}
		}
	}
	out := make([]*Field, 0, len(pick))
	for _, f := range q.meta.Fields {
		if pick[f.Column] {
			out = append(out, f)
		}
	}
	return out, nil
}

// Filter 追加 AND 条件（支持传入 Q 或 field/op/value 三元组以 New 生成）。
func (q *QuerySet[T]) Filter(cond Q) *QuerySet[T] {
	c := q.Clone()
	c.conds = append(c.conds, cond)
	return c
}

// Exclude 追加一个取反条件。
func (q *QuerySet[T]) Exclude(cond Q) *QuerySet[T] {
	c := q.Clone()
	c.conds = append(c.conds, cond.Not())
	return c
}

// OrderBy 追加排序；前缀 "-" 表示降序，字段可用 Go 名或列名。
func (q *QuerySet[T]) OrderBy(fields ...string) *QuerySet[T] {
	c := q.Clone()
	for _, f := range fields {
		c.orders = append(c.orders, f)
	}
	return c
}

// Limit 设置行数上限。
func (q *QuerySet[T]) Limit(n int) *QuerySet[T] {
	c := q.Clone()
	c.limit = n
	return c
}

// Offset 设置起始偏移。
func (q *QuerySet[T]) Offset(n int) *QuerySet[T] {
	c := q.Clone()
	c.offset = n
	return c
}

// SelectForUpdate 让本次查询在事务内加行锁。
func (q *QuerySet[T]) SelectForUpdate() *QuerySet[T] {
	c := q.Clone()
	c.forUpd = true
	return c
}

// whereClause 编译全部条件，返回 SQL 片段与参数。
// rc 是渲染上下文：顶层传 rootCtx(q.meta)，子查询内传内层上下文。
func (q *QuerySet[T]) whereClause(rc *renderCtx, args *[]any) (string, error) {
	if len(q.conds) == 0 {
		return "", nil
	}
	parts := make([]string, 0, len(q.conds))
	for _, cond := range q.conds {
		s, err := compileQ(cond, rc, args)
		if err != nil {
			return "", err
		}
		parts = append(parts, "("+s+")")
	}
	return " WHERE " + strings.Join(parts, " AND "), nil
}

// orderClause 编译 ORDER BY；alias 是当前查询在 SQL 里的表别名（顶层 "t"、子查询 "sub"）。
func (q *QuerySet[T]) orderClause(alias string) (string, error) {
	if len(q.orders) == 0 {
		return "", nil
	}
	parts := make([]string, 0, len(q.orders))
	for _, o := range q.orders {
		desc := strings.HasPrefix(o, "-")
		name := strings.TrimPrefix(o, "-")
		f := q.meta.LookupField(name)
		if f == nil {
			return "", fmt.Errorf("orm: 排序字段 %q 不存在（表 %s）", name, q.meta.Table)
		}
		dir := "ASC"
		if desc {
			dir = "DESC"
		}
		parts = append(parts, aliasCol(alias, f.Column)+" "+dir)
	}
	return " ORDER BY " + strings.Join(parts, ", "), nil
}

// selectSQL 拼出完整 SELECT 语句、参数与本次实际投影的列。
func (q *QuerySet[T]) selectSQL() (string, []any, []*Field, error) {
	if q.err != nil {
		return "", nil, nil, q.err
	}
	var args []any
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return "", nil, nil, err
	}
	order, err := q.orderClause(mainAlias)
	if err != nil {
		return "", nil, nil, err
	}
	fields, err := q.selectedFields()
	if err != nil {
		return "", nil, nil, err
	}
	colSQL := make([]string, len(fields))
	for i, f := range fields {
		colSQL[i] = quoteIdent(f.Column)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT %s FROM %s AS %s", strings.Join(colSQL, ", "), quoteIdent(q.meta.Table), quoteIdent("t"))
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
	return b.String(), args, fields, nil
}

// execer 返回只读查询应使用的 Execer：显式绑定（WithExec）> ctx 里的事务 > 读池 > 主池。
func (q *QuerySet[T]) execer(ctx context.Context) Execer {
	if q.exec != nil {
		return q.exec
	}
	return q.db.readExecer(ctx)
}

// writeExecer 返回写操作（Update）应使用的 Execer：显式绑定 > ctx 里的事务 > 主池。
func (q *QuerySet[T]) writeExecer(ctx context.Context) Execer {
	if q.exec != nil {
		return q.exec
	}
	return q.db.writeExecer(ctx)
}

// All 执行查询并返回全部结果。
func (q *QuerySet[T]) All(ctx context.Context) ([]T, error) {
	if len(q.related) > 0 {
		return q.allJoined(ctx)
	}
	sql, args, fields, err := q.selectSQL()
	if err != nil {
		return nil, err
	}
	rows, err := q.execer(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("orm: 查询失败: %w", err)
	}
	defer rows.Close()
	if len(fields) == len(q.meta.Fields) {
		return scanRows[T](rows, q.meta)
	}
	return scanRowsFields[T](rows, fields)
}

// allJoined 执行带关联 JOIN 的查询并回填关联字段。
func (q *QuerySet[T]) allJoined(ctx context.Context) ([]T, error) {
	if q.err != nil {
		return nil, q.err
	}
	rels, err := q.resolveRelations()
	if err != nil {
		return nil, err
	}
	sql, args, err := q.joinedSelectSQL(rels)
	if err != nil {
		return nil, err
	}
	rows, err := q.execer(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("orm: 关联查询失败: %w", err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var item T
		if err := scanJoinedRow[T](rows, q.meta, rels, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// First 返回第一条（按当前排序，默认主键升序）。
func (q *QuerySet[T]) First(ctx context.Context) (*T, error) {
	c := q
	if len(c.orders) == 0 && c.meta.PK != nil {
		c = c.OrderBy(c.meta.PK.Column)
	}
	c = c.Limit(1)
	items, err := c.All(ctx)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	return &items[0], nil
}

// Count 返回满足条件的行数（忽略 limit/offset/order）。
func (q *QuerySet[T]) Count(ctx context.Context) (int64, error) {
	if q.err != nil {
		return 0, q.err
	}
	var args []any
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return 0, err
	}
	sql := fmt.Sprintf("SELECT COUNT(*) FROM %s AS %s%s", quoteIdent(q.meta.Table), quoteIdent("t"), where)
	var n int64
	if err := q.execer(ctx).QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("orm: Count 失败: %w", err)
	}
	return n, nil
}

// Exists 判断是否存在满足条件的行。
//
// 用 SELECT 1 ... LIMIT 1 而不是 Count()（Count 明确忽略 limit，会全表 COUNT）。
func (q *QuerySet[T]) Exists(ctx context.Context) (bool, error) {
	if q.err != nil {
		return false, q.err
	}
	var args []any
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return false, err
	}
	sql := fmt.Sprintf("SELECT 1 FROM %s AS %s%s LIMIT 1", quoteIdent(q.meta.Table), quoteIdent("t"), where)
	var one int
	err = q.execer(ctx).QueryRow(ctx, sql, args...).Scan(&one)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("orm: Exists 失败: %w", err)
	}
	return true, nil
}

// Get 返回唯一一行；0 行返回 ErrNotFound，多行返回 ErrMultipleObjects。
//
// 注意：即使调用方设了 Limit(1)，Get 也会吃掉 limit 取全量再判多行——
// 否则 .Limit(1).Get() 对多行数据会静默返回第一行，与 Get 的语义矛盾。
func (q *QuerySet[T]) Get(ctx context.Context) (*T, error) {
	c := q.Clone()
	c.limit = 0
	items, err := c.All(ctx)
	if err != nil {
		return nil, err
	}
	switch len(items) {
	case 0:
		return nil, ErrNotFound
	case 1:
		return &items[0], nil
	default:
		return nil, ErrMultipleObjects
	}
}

// Aggregate 计算聚合表达式，如 {"total": "SUM(amount)", "n": "COUNT(*)"}。
// 结果列按 key 顺序用 Scan 到 *AggregateResult。
func (q *QuerySet[T]) Aggregate(ctx context.Context, exprs map[string]string) (*AggregateResult, error) {
	if q.err != nil {
		return nil, q.err
	}
	var args []any
	where, err := q.whereClause(rootCtx(q.meta), &args)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(exprs))
	parts := make([]string, 0, len(exprs))
	for k, expr := range exprs {
		keys = append(keys, k)
		parts = append(parts, expr+" AS "+quoteIdent(k))
	}
	sql := fmt.Sprintf("SELECT %s FROM %s AS %s%s", strings.Join(parts, ", "), quoteIdent(q.meta.Table), quoteIdent("t"), where)
	res := &AggregateResult{values: map[string]any{}}
	row := q.execer(ctx).QueryRow(ctx, sql, args...)
	dests := make([]any, len(keys))
	for i := range keys {
		dests[i] = new(any)
	}
	if err := row.Scan(dests...); err != nil {
		if err == pgx.ErrNoRows {
			return res, nil
		}
		return nil, fmt.Errorf("orm: Aggregate 失败: %w", err)
	}
	for i, k := range keys {
		res.values[k] = *dests[i].(*any)
	}
	return res, nil
}

// AggregateResult 保存聚合查询结果。
type AggregateResult struct {
	values map[string]any
}

// Get 取聚合值。
func (r *AggregateResult) Get(key string) any { return r.values[key] }

// Int64 取整数值。
//
// 注意 pgx 的类型：COUNT(*) 返回 int64，而 SUM(bigint)/SUM(int) 返回
// pgtype.Numeric（不是 int64），所以必须显式处理 pgtype 家族，
// 不能只断言 Int64Value() (int64, error)——pgtype.Numeric 的签名是
// Int64Value() (pgtype.Int8, error)，与前者不兼容。
func (r *AggregateResult) Int64(key string) int64 {
	v, ok := r.values[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case pgtype.Numeric:
		if !n.Valid {
			return 0
		}
		// pgtype.Numeric.Int64Value() 返回 pgtype.Int8（不是 int64）
		if iv, err := n.Int64Value(); err == nil && iv.Valid {
			return iv.Int64
		}
		if f, err := n.Float64Value(); err == nil && f.Valid {
			return int64(f.Float64)
		}
	case pgtype.Int8:
		if n.Valid {
			return n.Int64
		}
	case pgtype.Int4:
		if n.Valid {
			return int64(n.Int32)
		}
	case pgtype.Float8:
		if n.Valid {
			return int64(n.Float64)
		}
	}
	return 0
}

// Float64 取浮点值。
func (r *AggregateResult) Float64(key string) float64 {
	v, ok := r.values[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int32:
		return float64(n)
	case pgtype.Numeric:
		if !n.Valid {
			return 0
		}
		if f, err := n.Float64Value(); err == nil && f.Valid {
			return f.Float64
		}
	case pgtype.Float8:
		if n.Valid {
			return n.Float64
		}
	case pgtype.Int8:
		if n.Valid {
			return float64(n.Int64)
		}
	}
	return 0
}

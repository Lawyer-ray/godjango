package orm

import (
	"context"
	"fmt"
	"reflect"
)

// EnsureM2MTable 幂等创建多对多中间表（through 表）及其反向索引：
//
//	CREATE TABLE IF NOT EXISTS <table> (
//	    <ownerCol> bigint NOT NULL,
//	    <targetCol> bigint NOT NULL,
//	    PRIMARY KEY (<ownerCol>, <targetCol>)
//	)
//	CREATE INDEX IF NOT EXISTS <table>_<targetCol>_idx ON <table> (<targetCol>)
//
// 反向索引让「按 target 反查 owner」不必全表扫。表名/列名都会用双引号转义，
// 调用方需保证它们可信（不来自用户输入）。e 可传 db.Pool 或事务 tx。
func EnsureM2MTable(ctx context.Context, e Execer, table, ownerCol, targetCol string) error {
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		%s bigint NOT NULL,
		%s bigint NOT NULL,
		PRIMARY KEY (%s, %s)
	)`, quoteIdent(table), quoteIdent(ownerCol), quoteIdent(targetCol), quoteIdent(ownerCol), quoteIdent(targetCol))
	if _, err := e.Exec(ctx, ddl); err != nil {
		return fmt.Errorf("orm: 创建多对多表 %s 失败: %w", table, err)
	}
	idx := fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s (%s)`,
		quoteIdent(table+"_"+targetCol+"_idx"), quoteIdent(table), quoteIdent(targetCol))
	if _, err := e.Exec(ctx, idx); err != nil {
		return fmt.Errorf("orm: 创建多对多反向索引 %s 失败: %w", table, err)
	}
	return nil
}

// ManyToMany 是多对多关联的绑定与查询助手（Django ManyToManyField 的等价物）。
// T 是 owner（持有方）模型，R 是 target（被关联方）模型：两者只需元数据——
// owner 的存在性按 T 的主键校验，target 的读取与校验按 R 的主键。
//
// 中间表由 EnsureM2MTable 建好（或调用方自建，两列必须是 bigint）。中间表不带外键，
// 所以 Add/Set 在写入前显式校验 owner 与 target 是否存在，未知 ID 直接报错。
//
// 用法：
//
//	m2m := orm.NewManyToMany[Author, Tag](db, "gj_authors_tags", "author_id", "tag_id")
//	if err := orm.EnsureM2MTable(ctx, db.Pool, "gj_authors_tags", "author_id", "tag_id"); err != nil { ... }
//	err := m2m.Add(ctx, author.ID, tag1.ID, tag2.ID)
//	tags, err := m2m.All(ctx, author.ID)
type ManyToMany[T any, R any] struct {
	db         *DB
	table      string
	ownerCol   string
	targetCol  string
	ownerMeta  *Meta
	targetMeta *Meta
	err        error
}

// NewManyToMany 构造多对多助手。table 是中间表名，ownerCol/targetCol 是中间表的两列
// （都按 bigint 处理）。T、R 的模型类型决定 owner/target 的表与主键列。
//
// 构造期的校验错误（空表名/列名、非 struct 模型）会记在返回值里，
// 之后调用任一方法都会先返回这个错误——与 QuerySet 的 q.err 语义一致。
func NewManyToMany[T any, R any](db *DB, table, ownerCol, targetCol string) *ManyToMany[T, R] {
	m := &ManyToMany[T, R]{db: db, table: table, ownerCol: ownerCol, targetCol: targetCol}
	if table == "" || ownerCol == "" || targetCol == "" {
		m.err = fmt.Errorf("orm: NewManyToMany 的 table/ownerCol/targetCol 都不能为空")
		return m
	}
	ownerMeta, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		m.err = err
		return m
	}
	targetMeta, err := MetaOfType(reflect.TypeOf((*R)(nil)).Elem())
	if err != nil {
		m.err = err
		return m
	}
	m.ownerMeta, m.targetMeta = ownerMeta, targetMeta
	db.Register(ownerMeta)
	db.Register(targetMeta)
	return m
}

// Add 把 targetIDs 关联到 ownerID（幂等：已存在的关联被忽略）。
// 先校验 owner 与每个 target 在各自表里存在，未知 ID 报错且不写入任何关联。
func (m *ManyToMany[T, R]) Add(ctx context.Context, ownerID any, targetIDs ...any) error {
	if m.err != nil {
		return m.err
	}
	owner, targets, err := m.parseIDs(ownerID, targetIDs)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	e := m.db.writeExecer(ctx)
	if err := m.ensureExist(ctx, e, m.ownerMeta, []int64{owner}); err != nil {
		return err
	}
	if err := m.ensureExist(ctx, e, m.targetMeta, targets); err != nil {
		return err
	}
	if _, err := e.Exec(ctx, m.insertSQL(), owner, targets); err != nil {
		return fmt.Errorf("orm: 多对多表 %s 插入失败: %w", m.table, err)
	}
	return nil
}

// Remove 解除 ownerID 与 targetIDs 的关联；本来就不存在的关联或 ID 静默忽略
// （删除不需要校验存在性）。targetIDs 为空时是空操作。
func (m *ManyToMany[T, R]) Remove(ctx context.Context, ownerID any, targetIDs ...any) error {
	if m.err != nil {
		return m.err
	}
	owner, targets, err := m.parseIDs(ownerID, targetIDs)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	sql := fmt.Sprintf(`DELETE FROM %s WHERE %s = $1 AND %s = ANY($2::bigint[])`,
		quoteIdent(m.table), quoteIdent(m.ownerCol), quoteIdent(m.targetCol))
	if _, err := m.db.writeExecer(ctx).Exec(ctx, sql, owner, targets); err != nil {
		return fmt.Errorf("orm: 多对多表 %s 删除失败: %w", m.table, err)
	}
	return nil
}

// Set 用 targetIDs 整体替换 ownerID 的关联（Django .set() 的等价物）：
// 事务内先校验（未知 ID 时旧关联保持不变），再删旧、再插新。
// targetIDs 为空表示清空该 owner 的全部关联。
func (m *ManyToMany[T, R]) Set(ctx context.Context, ownerID any, targetIDs ...any) error {
	if m.err != nil {
		return m.err
	}
	owner, targets, err := m.parseIDs(ownerID, targetIDs)
	if err != nil {
		return err
	}
	return m.db.Transaction(ctx, func(tx Execer) error {
		if err := m.ensureExist(ctx, tx, m.ownerMeta, []int64{owner}); err != nil {
			return err
		}
		if len(targets) > 0 {
			if err := m.ensureExist(ctx, tx, m.targetMeta, targets); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s = $1`,
			quoteIdent(m.table), quoteIdent(m.ownerCol)), owner); err != nil {
			return fmt.Errorf("orm: 多对多表 %s 清空旧关联失败: %w", m.table, err)
		}
		if len(targets) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, m.insertSQL(), owner, targets); err != nil {
			return fmt.Errorf("orm: 多对多表 %s 插入失败: %w", m.table, err)
		}
		return nil
	})
}

// All 返回 ownerID 关联的全部 target 模型对象（按 target 主键升序）。
// 用一条 through 表的 IN 子查询取回，不做 N+1。
func (m *ManyToMany[T, R]) All(ctx context.Context, ownerID any) ([]R, error) {
	if m.err != nil {
		return nil, m.err
	}
	owner, err := m.ownerID(ownerID)
	if err != nil {
		return nil, err
	}
	sql := fmt.Sprintf(`SELECT %s FROM %s AS %s WHERE %s IN (SELECT %s FROM %s WHERE %s = $1) ORDER BY %s`,
		selectColumns(m.targetMeta), quoteIdent(m.targetMeta.Table), quoteIdent(mainAlias),
		aliasCol(mainAlias, m.targetMeta.PK.Column),
		quoteIdent(m.targetCol), quoteIdent(m.table), quoteIdent(m.ownerCol),
		aliasCol(mainAlias, m.targetMeta.PK.Column))
	rows, err := m.db.readExecer(ctx).Query(ctx, sql, owner)
	if err != nil {
		return nil, fmt.Errorf("orm: 多对多查询 %s 失败: %w", m.targetMeta.Table, err)
	}
	defer rows.Close()
	return scanRows[R](rows, m.targetMeta)
}

// IDs 返回 ownerID 关联的 target 主键值（按升序）。返回 []any 便于直接塞进 Filter/New。
func (m *ManyToMany[T, R]) IDs(ctx context.Context, ownerID any) ([]any, error) {
	if m.err != nil {
		return nil, m.err
	}
	owner, err := m.ownerID(ownerID)
	if err != nil {
		return nil, err
	}
	sql := fmt.Sprintf(`SELECT %s FROM %s WHERE %s = $1 ORDER BY %s`,
		quoteIdent(m.targetCol), quoteIdent(m.table), quoteIdent(m.ownerCol), quoteIdent(m.targetCol))
	rows, err := m.db.readExecer(ctx).Query(ctx, sql, owner)
	if err != nil {
		return nil, fmt.Errorf("orm: 多对多查询 %s 失败: %w", m.table, err)
	}
	defer rows.Close()
	var out []any
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("orm: 多对多扫描 %s 失败: %w", m.table, err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Count 返回 ownerID 关联的 target 个数。
func (m *ManyToMany[T, R]) Count(ctx context.Context, ownerID any) (int64, error) {
	if m.err != nil {
		return 0, m.err
	}
	owner, err := m.ownerID(ownerID)
	if err != nil {
		return 0, err
	}
	var n int64
	sql := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s = $1`, quoteIdent(m.table), quoteIdent(m.ownerCol))
	if err := m.db.readExecer(ctx).QueryRow(ctx, sql, owner).Scan(&n); err != nil {
		return 0, fmt.Errorf("orm: 多对多计数 %s 失败: %w", m.table, err)
	}
	return n, nil
}

// ownerID 把调用方给的 owner ID 转成 bigint（中间表的 owner 列是 bigint）。
func (m *ManyToMany[T, R]) ownerID(v any) (int64, error) {
	n, err := toInt64(v)
	if err != nil {
		return 0, fmt.Errorf("orm: 多对多 ownerID 非法: %w", err)
	}
	return n, nil
}

// parseIDs 解析 ownerID 与 targetIDs（中间表两列都是 bigint）。
func (m *ManyToMany[T, R]) parseIDs(ownerID any, targetIDs []any) (int64, []int64, error) {
	owner, err := m.ownerID(ownerID)
	if err != nil {
		return 0, nil, err
	}
	targets := make([]int64, 0, len(targetIDs))
	for _, id := range targetIDs {
		n, err := toInt64(id)
		if err != nil {
			return 0, nil, fmt.Errorf("orm: 多对多 targetID 非法: %w", err)
		}
		targets = append(targets, n)
	}
	return owner, targets, nil
}

// ensureExist 校验 ids 在 meta 表的主键列里都存在（有缺失就报错）。
// 用一次 COUNT(*) 而不是逐行扫描：既避免 N 次往返，也省掉一堆扫描错误分支。
func (m *ManyToMany[T, R]) ensureExist(ctx context.Context, e Execer, meta *Meta, ids []int64) error {
	want := int64(len(distinctInt64(ids)))
	var got int64
	sql := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s = ANY($1::bigint[])`,
		quoteIdent(meta.Table), quoteIdent(meta.PK.Column))
	if err := e.QueryRow(ctx, sql, ids).Scan(&got); err != nil {
		return fmt.Errorf("orm: 多对多校验 %s 存在性失败: %w", meta.Table, err)
	}
	if got != want {
		return fmt.Errorf("orm: 多对多引用了 %s 里不存在的 ID（给了 %d 个，命中 %d 个）", meta.Table, want, got)
	}
	return nil
}

// insertSQL 生成幂等插入语句：ON CONFLICT DO NOTHING 让重复关联被忽略（中间表主键是两列联合主键）。
func (m *ManyToMany[T, R]) insertSQL() string {
	return fmt.Sprintf(`INSERT INTO %s (%s, %s) SELECT $1, unnest($2::bigint[]) ON CONFLICT DO NOTHING`,
		quoteIdent(m.table), quoteIdent(m.ownerCol), quoteIdent(m.targetCol))
}

// toInt64 把调用方给的 ID 转成 int64（中间表两列都是 bigint）。支持 int/int32/int64。
func toInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case int:
		return int64(n), nil
	case int32:
		return int64(n), nil
	}
	return 0, fmt.Errorf("ID 必须是整数，收到 %T", v)
}

// distinctInt64 去重：存在性校验按去重后的个数与 COUNT(*) 比。
func distinctInt64(ids []int64) []int64 {
	out := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

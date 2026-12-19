package migrations

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
)

// Column 是迁移比较用的一列：目标（或真实）PG 类型 + 约束 + 默认值。
type Column struct {
	Name     string
	Type     string
	Nullable bool
	Unique   bool
	PK       bool
	Auto     bool
	Default  string
	// FKTable/FKColumn 是外键指向的表与列；FKTable 为空表示非外键列。
	FKTable  string
	FKColumn string
	// IndexName 是单列普通索引名（非唯一、非主键）；空表示无索引。
	// 默认命名为 <table>_<col>_idx；与 DB 读回的名字不同时会生成 DROP+CREATE（索引重命名）。
	IndexName string
	// AutoNowAdd/AutoNow 表示该列由 DB 触发器维护时间（对应 orm tag auto_now_add / auto_now）。
	// 触发器名 gj_autonow_<table>_<col>_trg，函数 gj_autonow_set()（见 diff.go）。
	AutoNowAdd bool
	AutoNow    bool
}

// Table 是一张表的列集合，键为列名。
type Table struct {
	Name    string
	Columns map[string]Column
}

// Snapshot 是某一时刻的表结构快照，键为表名。
type Snapshot struct {
	Tables map[string]Table
}

// timeType 用于识别 time.Time 字段（PG 侧是 timestamptz）。
var timeType = reflect.TypeOf(time.Time{})

// SnapshotFromModels 把 ORM 模型元数据映射成目标 PG 类型的快照。
// 类型映射：KindJSON→jsonb，KindFK→bigint，int/int64→bigint（Auto 且 PK→bigserial），
// string→text，float64→double precision，bool→boolean，time.Time→timestamptz。
func SnapshotFromModels(models []*orm.Meta) *Snapshot {
	snap := &Snapshot{Tables: make(map[string]Table, len(models))}
	for _, m := range models {
		tbl := Table{Name: m.Table, Columns: make(map[string]Column, len(m.Fields))}
		for _, f := range m.Fields {
			col := Column{
				Name: f.Column,
				Type: pgTypeOf(f),
				// 主键隐含 NOT NULL
				Nullable: f.Nullable && !f.PK,
				Unique:   f.Unique,
				PK:       f.PK,
				Auto:     f.Auto,
				Default:  f.Default,
				// DB 触发器维护的时间列
				AutoNowAdd: f.AutoNowAdd,
				AutoNow:    f.AutoNow,
			}
			if f.Kind == orm.KindFK {
				col.FKTable = f.FKTable
				col.FKColumn = f.FKColumn
			}
			if f.Index {
				col.IndexName = indexName(tbl.Name, f.Column)
			}
			tbl.Columns[f.Column] = col
		}
		snap.Tables[m.Table] = tbl
	}
	return snap
}

// pgTypeOf 把单个字段映射成 PG 类型名；无法识别的标量回退为 text。
func pgTypeOf(f *orm.Field) string {
	switch f.Kind {
	case orm.KindJSON:
		return "jsonb"
	case orm.KindFK:
		return "bigint"
	}
	if f.Type == timeType {
		return "timestamptz"
	}
	switch f.Type.Kind() {
	case reflect.Int, reflect.Int32, reflect.Int64:
		if f.Auto && f.PK {
			return "bigserial"
		}
		return "bigint"
	case reflect.String:
		return "text"
	case reflect.Float32, reflect.Float64:
		return "double precision"
	case reflect.Bool:
		return "boolean"
	}
	return "text"
}

// SnapshotFromDB 从 PostgreSQL information_schema 读真实表结构。
// 记录表 gj_migrations 自身被排除在外。
// 读到的类型名统一走 canonicalType，因此 timestamp with time zone 会变成 timestamptz。
func SnapshotFromDB(ctx context.Context, e orm.Execer) (*Snapshot, error) {
	snap := &Snapshot{Tables: map[string]Table{}}

	rows, err := e.Query(ctx, `
		SELECT table_name, column_name, data_type, is_nullable, COALESCE(column_default, '')
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name <> $1
		ORDER BY table_name, ordinal_position`, MigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取列信息失败: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var tblName, colName, dataType, isNullable, colDefault string
		if err := rows.Scan(&tblName, &colName, &dataType, &isNullable, &colDefault); err != nil {
			return nil, fmt.Errorf("migrations: 扫描列信息失败: %w", err)
		}
		tbl, ok := snap.Tables[tblName]
		if !ok {
			tbl = Table{Name: tblName, Columns: map[string]Column{}}
		}
		tbl.Columns[colName] = Column{
			Name:     colName,
			Type:     canonicalType(dataType),
			Nullable: isNullable == "YES",
			// 序列默认值说明这一列是自增列
			Auto:    strings.Contains(colDefault, "nextval("),
			Default: colDefault,
		}
		snap.Tables[tblName] = tbl
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrations: 读取列信息失败: %w", err)
	}

	pkCols, err := constraintColumns(ctx, e, "PRIMARY KEY")
	if err != nil {
		return nil, err
	}
	uniqueCols, err := constraintColumns(ctx, e, "UNIQUE")
	if err != nil {
		return nil, err
	}
	// CREATE UNIQUE INDEX 建的唯一索引不会出现在 table_constraints 里（jobs 就是这么建的），
	// 必须单独从 pg_indexes 读，否则会把已存在的唯一约束误判成缺失。
	indexUniqueCols, err := uniqueIndexColumns(ctx, e)
	if err != nil {
		return nil, err
	}
	for tblName, cols := range indexUniqueCols {
		if uniqueCols[tblName] == nil {
			uniqueCols[tblName] = map[string]bool{}
		}
		for col := range cols {
			uniqueCols[tblName][col] = true
		}
	}

	for tblName, cols := range pkCols {
		tbl, ok := snap.Tables[tblName]
		if !ok {
			continue
		}
		for colName := range cols {
			col, ok := tbl.Columns[colName]
			if !ok {
				continue
			}
			col.PK = true
			col.Nullable = false
			tbl.Columns[colName] = col
		}
		snap.Tables[tblName] = tbl
	}
	for tblName, cols := range uniqueCols {
		tbl, ok := snap.Tables[tblName]
		if !ok {
			continue
		}
		for colName := range cols {
			col, ok := tbl.Columns[colName]
			if !ok {
				continue
			}
			col.Unique = true
			tbl.Columns[colName] = col
		}
		snap.Tables[tblName] = tbl
	}

	// 外键：从 information_schema 读出指向的表/列。
	fks, err := foreignKeys(ctx, e)
	if err != nil {
		return nil, err
	}
	for _, fk := range fks {
		tbl, ok := snap.Tables[fk.table]
		if !ok {
			continue
		}
		col, ok := tbl.Columns[fk.column]
		if !ok {
			continue
		}
		col.FKTable = fk.refTable
		col.FKColumn = fk.refColumn
		tbl.Columns[fk.column] = col
		snap.Tables[fk.table] = tbl
	}

	// 单独的单列普通索引（非唯一、非主键、非约束携带的）。
	idxs, err := plainIndexNames(ctx, e)
	if err != nil {
		return nil, err
	}
	for _, x := range idxs {
		tbl, ok := snap.Tables[x.table]
		if !ok {
			continue
		}
		col, ok := tbl.Columns[x.column]
		if !ok {
			continue
		}
		col.IndexName = x.name
		tbl.Columns[x.column] = col
		snap.Tables[x.table] = tbl
	}

	// auto_now / auto_now_add 的 DB 触发器（gj_autonow_*）。
	autoCols, err := autoNowTriggers(ctx, e)
	if err != nil {
		return nil, err
	}
	for tblName, cols := range autoCols {
		tbl, ok := snap.Tables[tblName]
		if !ok {
			continue
		}
		for colName, tgtype := range cols {
			col, ok := tbl.Columns[colName]
			if !ok {
				continue
			}
			if tgtype&16 != 0 {
				col.AutoNow = true // BEFORE INSERT OR UPDATE
			} else {
				col.AutoNowAdd = true // BEFORE INSERT
			}
			tbl.Columns[colName] = col
		}
		snap.Tables[tblName] = tbl
	}
	return snap, nil
}

// autoNowTriggers 读 gj_autonow_* 触发器覆盖的列：table -> column -> tgtype。
// tgargs 是 NUL 分隔的触发器参数（第一个就是列名）；tgtype bit4(16)=UPDATE。
func autoNowTriggers(ctx context.Context, e orm.Execer) (map[string]map[string]int, error) {
	rows, err := e.Query(ctx, `
		SELECT c.relname, encode(t.tgargs, 'escape'), t.tgtype
		FROM pg_trigger t
		JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE NOT t.tgisinternal AND n.nspname = current_schema()
		  AND t.tgname LIKE 'gj_autonow_%'`)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取 auto_now 触发器失败: %w", err)
	}
	defer rows.Close()

	out := map[string]map[string]int{}
	for rows.Next() {
		var tbl, args string
		var tgtype int
		if err := rows.Scan(&tbl, &args, &tgtype); err != nil {
			return nil, fmt.Errorf("migrations: 扫描 auto_now 触发器失败: %w", err)
		}
		col := strings.SplitN(args, `\000`, 2)[0]
		if col == "" {
			continue
		}
		if out[tbl] == nil {
			out[tbl] = map[string]int{}
		}
		out[tbl][col] = tgtype
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrations: 读取 auto_now 触发器失败: %w", err)
	}
	return out, nil
}

// fkRef 是一条外键信息。
type fkRef struct {
	table, column, refTable, refColumn string
}

// foreignKeys 读取本 schema 下的 FOREIGN KEY 约束（列 → 被引用表.列）。
func foreignKeys(ctx context.Context, e orm.Execer) ([]fkRef, error) {
	rows, err := e.Query(ctx, `
		SELECT tc.table_name, kcu.column_name, ccu.table_name, ccu.column_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
		  ON kcu.constraint_name = tc.constraint_name
		 AND kcu.constraint_schema = tc.constraint_schema
		JOIN information_schema.constraint_column_usage ccu
		  ON ccu.constraint_name = tc.constraint_name
		 AND ccu.constraint_schema = tc.constraint_schema
		WHERE tc.constraint_type = 'FOREIGN KEY'
		  AND tc.table_schema = current_schema()
		  AND tc.table_name <> $1`, MigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取外键失败: %w", err)
	}
	defer rows.Close()
	var out []fkRef
	for rows.Next() {
		var r fkRef
		if err := rows.Scan(&r.table, &r.column, &r.refTable, &r.refColumn); err != nil {
			return nil, fmt.Errorf("migrations: 扫描外键失败: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// plainIndexRef 是一条单列普通索引信息。
type plainIndexRef struct{ table, column, name string }

// plainIndexNames 读单列非唯一非主键普通索引（不含约束携带的索引）。
func plainIndexNames(ctx context.Context, e orm.Execer) ([]plainIndexRef, error) {
	rows, err := e.Query(ctx, `
		SELECT c.relname, a.attname, ic.relname
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE n.nspname = current_schema()
		  AND NOT i.indisprimary AND NOT i.indisunique
		  AND i.indpred IS NULL
		  AND array_length(i.indkey, 1) = 1
		  AND c.relname <> $1
		  AND NOT EXISTS (SELECT 1 FROM pg_constraint con WHERE con.conindid = i.indexrelid)`, MigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取索引失败: %w", err)
	}
	defer rows.Close()
	var out []plainIndexRef
	for rows.Next() {
		var r plainIndexRef
		if err := rows.Scan(&r.table, &r.column, &r.name); err != nil {
			return nil, fmt.Errorf("migrations: 扫描索引失败: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// uniqueIndexColumns 读「单列全表唯一索引」覆盖的列（含 CREATE UNIQUE INDEX 建的）。
//
// 判定条件：indisunique 且非主键索引、单列（array_length(indkey)=1）、非部分索引
// （indpred IS NULL，部分唯一索引只对子集生效，不等价于全表 UNIQUE 约束）。
// 主键自带的唯一索引必须排除：主键快照已由 PK 字段表达，否则会把 id 误标成 Unique。
func uniqueIndexColumns(ctx context.Context, e orm.Execer) (map[string]map[string]bool, error) {
	rows, err := e.Query(ctx, `
		SELECT c.relname, a.attname
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indisunique AND NOT i.indisprimary
		  AND i.indpred IS NULL
		  AND array_length(i.indkey, 1) = 1
		  AND n.nspname = current_schema()
		  AND c.relname <> $1`, MigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取唯一索引失败: %w", err)
	}
	defer rows.Close()

	out := map[string]map[string]bool{}
	for rows.Next() {
		var tblName, colName string
		if err := rows.Scan(&tblName, &colName); err != nil {
			return nil, fmt.Errorf("migrations: 扫描唯一索引失败: %w", err)
		}
		if out[tblName] == nil {
			out[tblName] = map[string]bool{}
		}
		out[tblName][colName] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrations: 读取唯一索引失败: %w", err)
	}
	return out, nil
}

// constraintColumns 读取某类表约束（PRIMARY KEY / UNIQUE）覆盖的列：表名 -> 列名集合。
func constraintColumns(ctx context.Context, e orm.Execer, constraintType string) (map[string]map[string]bool, error) {
	rows, err := e.Query(ctx, `
		SELECT tc.table_name, kcu.column_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
		  ON kcu.constraint_name = tc.constraint_name
		 AND kcu.constraint_schema = tc.constraint_schema
		 AND kcu.table_name = tc.table_name
		WHERE tc.constraint_type = $1
		  AND tc.table_schema = current_schema()
		  AND tc.table_name <> $2`, constraintType, MigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取 %s 约束失败: %w", constraintType, err)
	}
	defer rows.Close()

	out := map[string]map[string]bool{}
	for rows.Next() {
		var tblName, colName string
		if err := rows.Scan(&tblName, &colName); err != nil {
			return nil, fmt.Errorf("migrations: 扫描 %s 约束失败: %w", constraintType, err)
		}
		if out[tblName] == nil {
			out[tblName] = map[string]bool{}
		}
		out[tblName][colName] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrations: 读取 %s 约束失败: %w", constraintType, err)
	}
	return out, nil
}

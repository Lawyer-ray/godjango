package migrations

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"godjango/orm"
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
			tbl.Columns[f.Column] = Column{
				Name: f.Column,
				Type: pgTypeOf(f),
				// 主键隐含 NOT NULL
				Nullable: f.Nullable && !f.PK,
				Unique:   f.Unique,
				PK:       f.PK,
				Auto:     f.Auto,
				Default:  f.Default,
			}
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
	return snap, nil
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

package migrations

import (
	"fmt"
	"sort"
	"strings"

	"godjango/orm"
)

// Op 是一对可逆的 SQL 操作：Up 用于正向应用，Down 用于回退；
// 两个字段各是一条完整 SQL 语句。
type Op struct {
	Up   string `json:"up"`
	Down string `json:"down"`
}

// Diff 比较两个快照，得出把 from 变成 to 所需的操作序列。
// 覆盖：新建表 / 删表 / 加列 / 删列 / 改列（类型、NOT NULL、UNIQUE）。
// 输出顺序稳定：表名升序，表内列名升序；主键列排在建表语句的第一位。
func Diff(from, to *Snapshot) []Op {
	if from == nil {
		from = &Snapshot{Tables: map[string]Table{}}
	}
	if to == nil {
		to = &Snapshot{Tables: map[string]Table{}}
	}

	ops := []Op{}
	for _, tblName := range sortedTableNames(from.Tables, to.Tables) {
		fromTbl, inFrom := from.Tables[tblName]
		toTbl, inTo := to.Tables[tblName]
		switch {
		case !inFrom && inTo:
			// 新建表
			ops = append(ops, Op{Up: createTableSQL(toTbl), Down: dropTableSQL(tblName)})
		case inFrom && !inTo:
			// 删表：Down 用旧快照把表重建回来
			ops = append(ops, Op{Up: dropTableSQL(tblName), Down: createTableSQL(fromTbl)})
		case inFrom && inTo:
			ops = append(ops, diffTable(fromTbl, toTbl)...)
		}
	}
	return ops
}

// diffTable 比较同一张表的列集合。
func diffTable(from, to Table) []Op {
	ops := []Op{}
	qt := orm.QuoteIdent(to.Name)
	for _, colName := range sortedColumnNames(from.Columns, to.Columns) {
		fromCol, inFrom := from.Columns[colName]
		toCol, inTo := to.Columns[colName]
		qc := orm.QuoteIdent(colName)
		switch {
		case !inFrom && inTo:
			// 加列
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", qt, columnDDL(toCol)),
				Down: fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", qt, qc),
			})
		case inFrom && !inTo:
			// 删列：Down 用旧快照把列加回来
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", qt, qc),
				Down: fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", qt, columnDDL(fromCol)),
			})
		default:
			ops = append(ops, diffColumn(to.Name, fromCol, toCol)...)
		}
	}
	return ops
}

// diffColumn 比较同一列，按 主键 → 类型 → NOT NULL → UNIQUE → 默认值 的顺序输出 Op。
//
// Auto（serial/bigserial 自增位）目前不单独比较：模型快照的 Auto 位对应 bigserial 类型，
// DB 快照里是 bigint + nextval 默认值，两边靠 canonicalType 折叠为同一类型，
// 改 Auto 位（serial↔bigint 切换）属于 DESIGN §9 记录的已知缺口。
func diffColumn(tblName string, from, to Column) []Op {
	ops := []Op{}
	qt := orm.QuoteIdent(tblName)
	qc := orm.QuoteIdent(to.Name)

	// 主键变更：PG 默认约束名 <table>_pkey（与建表时的 PRIMARY KEY 命名一致）。
	if from.PK != to.PK {
		pkName := orm.QuoteIdent(tblName + "_pkey")
		if to.PK {
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s)", qt, qc),
				Down: fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", qt, pkName),
			})
		} else {
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", qt, pkName),
				Down: fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s)", qt, qc),
			})
		}
	}

	if canonicalType(from.Type) != canonicalType(to.Type) {
		ops = append(ops, Op{
			Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s", qt, qc, to.Type),
			Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s", qt, qc, from.Type),
		})
	}
	if from.Nullable != to.Nullable {
		if to.Nullable {
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL", qt, qc),
				Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL", qt, qc),
			})
		} else {
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL", qt, qc),
				Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL", qt, qc),
			})
		}
	}
	if from.Unique != to.Unique {
		constraint := orm.QuoteIdent(uniqueConstraintName(tblName, to.Name))
		if to.Unique {
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s)", qt, constraint, qc),
				Down: fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", qt, constraint),
			})
		} else {
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", qt, constraint),
				Down: fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s)", qt, constraint, qc),
			})
		}
	}
	// 默认值变更：自增列（Auto）的 DEFAULT 是序列 nextval，由序列管理，不参与比较。
	if !from.Auto && !to.Auto {
		fd, td := normalizeDefault(from.Default), normalizeDefault(to.Default)
		if fd != td {
			if td == "" {
				ops = append(ops, Op{
					Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT", qt, qc),
					Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s", qt, qc, to.Default),
				})
			} else {
				ops = append(ops, Op{
					Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s", qt, qc, to.Default),
					Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT", qt, qc),
				})
			}
		}
	}
	return ops
}

// normalizeDefault 把默认值文本归一化以便比较：
// PG 的 information_schema 把 `DEFAULT 0` 读成 "0"、`DEFAULT 'draft'` 读成 "'draft'::text"，
// 而模型快照里写的是 "draft"；两边归一化后才能判大小。
func normalizeDefault(d string) string {
	s := strings.TrimSpace(d)
	if i := strings.Index(s, "::"); i >= 0 {
		s = strings.TrimSpace(s[:i]) // 去掉 ::text 这类类型转换
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		s = s[1 : len(s)-1]
	}
	return s
}

// createTableSQL 生成建表语句：主键列在前，其余按列名升序。
func createTableSQL(t Table) string {
	names := make([]string, 0, len(t.Columns))
	pk := ""
	for name, col := range t.Columns {
		if col.PK {
			pk = name
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if pk != "" {
		names = append([]string{pk}, names...)
	}
	defs := make([]string, 0, len(names))
	for _, name := range names {
		defs = append(defs, columnDDL(t.Columns[name]))
	}
	return fmt.Sprintf("CREATE TABLE %s (\n  %s\n)", orm.QuoteIdent(t.Name), strings.Join(defs, ",\n  "))
}

// dropTableSQL 生成删表语句。
func dropTableSQL(name string) string {
	return fmt.Sprintf("DROP TABLE %s", orm.QuoteIdent(name))
}

// columnDDL 生成一列的定义（列名 + 类型 + 约束 + 默认值），用于建表与加列。
func columnDDL(c Column) string {
	var b strings.Builder
	b.WriteString(orm.QuoteIdent(c.Name))
	b.WriteString(" ")
	b.WriteString(c.Type)
	switch {
	case c.PK:
		// 列级主键约束本身隐含 NOT NULL
		b.WriteString(" PRIMARY KEY")
	case !c.Nullable:
		b.WriteString(" NOT NULL")
	}
	if c.Unique && !c.PK {
		b.WriteString(" UNIQUE")
	}
	// 自增列由序列产生默认值，不再叠加显式 DEFAULT
	if c.Default != "" && !c.Auto {
		b.WriteString(" DEFAULT ")
		b.WriteString(c.Default)
	}
	return b.String()
}

// uniqueConstraintName 返回 PostgreSQL 给单列 UNIQUE 约束的默认命名，
// 这样建表时的内联 UNIQUE 与后续 ADD/DROP CONSTRAINT 用的是同一个名字。
func uniqueConstraintName(table, column string) string {
	return table + "_" + column + "_key"
}

// canonicalType 只收敛「真正等价」的类型别名，保留整型宽度与长度/精度修饰。
//
// 为什么不能宽泛折叠：此前把 int2/int4/int8/serial 全折成 bigint、把
// varchar(n)/char(n)/text 全折成 text 并丢弃 (n)，导致 DB 列从 integer 改到
// bigint、varchar(50) 改到 text、numeric(10,2) 改到 numeric(18,2) 都不会产出 Op——
// 真实变更被静默漏掉。
//
// 仍然等价、必须收敛的：bigserial/serial8 → bigint（模型快照的 Auto 列写 bigserial，
// DB 快照读回的是 bigint + nextval 默认值，不收敛会误报改类型）；
// bool→boolean、float8→double precision、timestamp with time zone→timestamptz
// 这类 PG 内部别名。
func canonicalType(t string) string {
	s := strings.ToLower(strings.TrimSpace(t))
	name, suffix := s, ""
	if i := strings.IndexByte(s, '('); i >= 0 {
		name = strings.TrimSpace(s[:i])
		suffix = strings.TrimSpace(s[i:]) // 长度/精度原样保留，如 (50) / (10,2)
	}
	switch name {
	case "bigserial", "serial8", "int8":
		return "bigint"
	case "integer", "int4", "int":
		return "integer" + suffix
	case "smallint", "int2", "smallserial", "serial2":
		return "smallint" + suffix
	case "serial", "serial4":
		return "integer" + suffix
	case "character varying", "varchar":
		if suffix == "" {
			return "text" // 无长度修饰的 varchar 在 PG 里等价于 text
		}
		return "varchar" + suffix
	case "character", "char":
		if suffix == "" {
			return "char(1)" // PG 的 char 无长度修饰时默认 char(1)
		}
		return "char" + suffix
	case "double precision", "float8":
		return "double precision" + suffix
	case "real", "float4":
		return "real" + suffix
	case "time with time zone":
		return "timetz" + suffix
	case "time without time zone":
		return "time" + suffix
	case "bool":
		return "boolean" + suffix
	case "timestamp with time zone":
		return "timestamptz" + suffix
	case "timestamp without time zone":
		return "timestamp" + suffix
	case "numeric", "decimal":
		return "numeric" + suffix
	}
	return name + suffix
}

// sortedTableNames 返回两个快照里出现过的所有表名（升序、去重）。
func sortedTableNames(a, b map[string]Table) []string {
	seen := map[string]bool{}
	names := []string{}
	for name := range a {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for name := range b {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// sortedColumnNames 返回两张表里出现过的所有列名（升序、去重）。
func sortedColumnNames(a, b map[string]Column) []string {
	seen := map[string]bool{}
	names := []string{}
	for name := range a {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for name := range b {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

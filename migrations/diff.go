package migrations

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Lawyer-ray/godjango/orm"
)

// Op 是一对可逆的操作：Up/Down 是 SQL 语句，RunUp/RunDown 是通过
// RegisterPython 注册的数据迁移（RunPython 等价）函数名。
//
// 同一个 Op 的 up 侧（Up 与 RunUp）只能声明其一，down 侧（Down 与 RunDown）
// 也只能声明其一；同时声明视为非法迁移，Migrate / Rollback 会报错。
// 某一侧两个字段都为空表示该侧无操作：正向跳过执行，回退也跳过（仍删除记录）。
type Op struct {
	Up      string `json:"up"`
	Down    string `json:"down"`
	RunUp   string `json:"run_up,omitempty"`
	RunDown string `json:"run_down,omitempty"`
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
	// 外键在全部表/列变更之后统一处理：ADD CONSTRAINT ... REFERENCES 要求
	// 被引用表已存在，所以不能让它在 CREATE TABLE 同一轮里发。
	ops = append(ops, diffForeignKeys(from, to)...)
	return ops
}

// diffForeignKeys 比较两个快照的外键。只在被引用表也出现在对应快照里时才发 Op：
// 模型快照常带 fk= 标签但并未把被引用表纳入本次迁移（如只迁移一张表），
// 此时不能凭空发 DROP CONSTRAINT，否则幂等性被破坏。
func diffForeignKeys(from, to *Snapshot) []Op {
	ops := []Op{}
	for _, tblName := range sortedTableNames(from.Tables, to.Tables) {
		fromTbl := from.Tables[tblName]
		toTbl := to.Tables[tblName]
		for _, colName := range sortedColumnNames(fromTbl.Columns, toTbl.Columns) {
			fromCol, inFrom := fromTbl.Columns[colName]
			toCol, inTo := toTbl.Columns[colName]
			if !inFrom || !inTo {
				continue // 加列列仅在 ADD COLUMN 时表达，不做 FK 比较
			}
			if fromCol.FKTable == toCol.FKTable && fromCol.FKColumn == toCol.FKColumn {
				continue
			}
			qt := orm.QuoteIdent(tblName)
			qc := orm.QuoteIdent(colName)
			fkName := orm.QuoteIdent(fkConstraintName(tblName, colName))
			// 删旧 FK：只有旧快照里被引用表也存在时才代表“库里真的有这个约束”。
			if fromCol.FKTable != "" {
				if _, ok := from.Tables[fromCol.FKTable]; ok {
					ops = append(ops, Op{
						Up:   fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", qt, fkName),
						Down: fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)", qt, fkName, qc, orm.QuoteIdent(fromCol.FKTable), orm.QuoteIdent(fromCol.FKColumn)),
					})
				}
			}
			// 加新 FK：目标快照里被引用表存在才加（否则会指向一张不存在的表）。
			if toCol.FKTable != "" {
				if _, ok := to.Tables[toCol.FKTable]; ok {
					ops = append(ops, Op{
						Up:   fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)", qt, fkName, qc, orm.QuoteIdent(toCol.FKTable), orm.QuoteIdent(toCol.FKColumn)),
						Down: fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", qt, fkName),
					})
				}
			}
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
			// 加列（带 auto_now 时顺带建触发器；不带则纯 ADD COLUMN）
			up := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", qt, columnDDL(toCol))
			down := fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", qt, qc)
			if toCol.AutoNowAdd || toCol.AutoNow {
				up += ";\n" + autoNowFuncSQL + ";\n" + createAutoNowTriggerSQL(to.Name, colName, toCol.AutoNow)
				down = dropAutoNowTriggerSQL(to.Name, colName) + ";\n" + down
			}
			ops = append(ops, Op{Up: up, Down: down})
		case inFrom && !inTo:
			// 删列：Down 用旧快照把列加回来（带 auto_now 时补触发器）
			up := fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", qt, qc)
			down := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", qt, columnDDL(fromCol))
			if fromCol.AutoNowAdd || fromCol.AutoNow {
				up = dropAutoNowTriggerSQL(to.Name, colName) + ";\n" + up
				down += ";\n" + autoNowFuncSQL + ";\n" + createAutoNowTriggerSQL(to.Name, colName, fromCol.AutoNow)
			}
			ops = append(ops, Op{Up: up, Down: down})
		default:
			ops = append(ops, diffColumn(to.Name, fromCol, toCol)...)
			ops = append(ops, diffAutoNow(to.Name, colName, fromCol, toCol)...)
		}
	}
	return ops
}

// diffColumn 比较同一列，按 主键 → 类型 → NOT NULL → UNIQUE → 索引 → Auto → 默认值 的顺序输出 Op。
// 外键比较在 Diff 层的 diffForeignKeys 做（需要看整个快照判断被引用表是否存在）。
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
	// 普通索引变更：名字不同也要重建（索引重命名 = DROP + CREATE）。
	if from.IndexName != to.IndexName {
		if from.IndexName != "" {
			oldIdx := orm.QuoteIdent(from.IndexName)
			ops = append(ops, Op{
				Up:   fmt.Sprintf("DROP INDEX %s", oldIdx),
				Down: fmt.Sprintf("CREATE INDEX %s ON %s (%s)", oldIdx, qt, qc),
			})
		}
		if to.IndexName != "" {
			newIdx := orm.QuoteIdent(to.IndexName)
			ops = append(ops, Op{
				Up:   fmt.Sprintf("CREATE INDEX %s ON %s (%s)", newIdx, qt, qc),
				Down: fmt.Sprintf("DROP INDEX %s", newIdx),
			})
		}
	}
	// Auto 位变更（serial ↔ bigint）：模型快照的 Auto 列写 bigserial，DB 快照里是 bigint + nextval，
	// 两边 canonicalType 折叠为同一类型，所以靠 Auto 位单独比较。
	if from.Auto != to.Auto && canonicalType(from.Type) == canonicalType(to.Type) {
		if to.Auto {
			// bigint → bigserial：改列类型为 bigserial（PG 会自动建序列 + 默认值）。
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE bigserial", qt, qc),
				Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE bigint", qt, qc),
			})
		} else {
			// bigserial → bigint：删除序列默认值（序列对象留给运维手动 DROP，不莽删）。
			ops = append(ops, Op{
				Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT", qt, qc),
				Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT nextval('%s_%s_seq')", qt, qc, tblName, to.Name),
			})
		}
	}
	// 默认值变更：自增列（Auto）的 DEFAULT 是序列 nextval，由序列管理，不参与比较。
	if !from.Auto && !to.Auto {
		fd, td := normalizeDefault(from.Default), normalizeDefault(to.Default)
		if fd != td {
			if td == "" {
				// 回退必须恢复旧默认值（to.Default 在这个分支里是空的，写出来会是非法 SQL）。
				ops = append(ops, Op{
					Up:   fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT", qt, qc),
					Down: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s", qt, qc, from.Default),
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
	sql := fmt.Sprintf("CREATE TABLE %s (\n  %s\n)", orm.QuoteIdent(t.Name), strings.Join(defs, ",\n  "))
	// 带 auto_now 列的表：建表后追加触发器（同一条 Op 里多条语句，pgx 支持多语句 Exec）。
	for _, stmt := range autoNowTriggerStatements(t) {
		sql += ";\n" + stmt
	}
	return sql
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

// indexName 返回单列普通索引的默认命名（与建表时 CREATE INDEX 的命名一致）。
func indexName(table, column string) string {
	return table + "_" + column + "_idx"
}

// fkConstraintName 返回外键约束的默认命名（建表/加列时用的名字）。
func fkConstraintName(table, column string) string {
	return table + "_" + column + "_fkey"
}

// autoNowFuncSQL 是所有 auto_now 触发器共享的时间函数（幂等创建）。
// TG_ARGV[0] 传列名，jsonb_populate_record 只改那一列，其余列原样保留。
const autoNowFuncSQL = `CREATE OR REPLACE FUNCTION gj_autonow_set() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW := jsonb_populate_record(NEW, jsonb_build_object(TG_ARGV[0], to_jsonb(now())));
  RETURN NEW;
END $$`

// autoNowTriggerName 返回 auto_now 触发器的命名。
func autoNowTriggerName(table, column string) string {
	return "gj_autonow_" + table + "_" + column + "_trg"
}

// createAutoNowTriggerSQL 生成创建触发器的 SQL；alsoUpdate=true 对应 auto_now
// （INSERT OR UPDATE），false 对应 auto_now_add（仅 INSERT）。
func createAutoNowTriggerSQL(table, column string, alsoUpdate bool) string {
	events := "BEFORE INSERT"
	if alsoUpdate {
		events = "BEFORE INSERT OR UPDATE"
	}
	lit := strings.ReplaceAll(column, "'", "''")
	return fmt.Sprintf("CREATE TRIGGER %s %s ON %s FOR EACH ROW EXECUTE FUNCTION gj_autonow_set('%s')",
		orm.QuoteIdent(autoNowTriggerName(table, column)), events, orm.QuoteIdent(table), lit)
}

// dropAutoNowTriggerSQL 生成删除触发器的 SQL（IF EXISTS 保证幂等）。
func dropAutoNowTriggerSQL(table, column string) string {
	return fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s",
		orm.QuoteIdent(autoNowTriggerName(table, column)), orm.QuoteIdent(table))
}

// autoNowTriggerStatements 返回一张表所有 auto_now 列的「创建触发器」语句（按列名排序，稳定输出）。
// 若无 auto_now 列返回 nil。
func autoNowTriggerStatements(t Table) []string {
	names := make([]string, 0)
	for name, c := range t.Columns {
		if c.AutoNowAdd || c.AutoNow {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil
	}
	out := []string{autoNowFuncSQL}
	for _, name := range names {
		out = append(out, createAutoNowTriggerSQL(t.Name, name, t.Columns[name].AutoNow))
	}
	return out
}

// diffAutoNow 比较一个列的 auto_now/auto_now_add 标记，返回触发器增删的 Op。
// 两列标记都相同时返回 nil。
func diffAutoNow(tblName, colName string, from, to Column) []Op {
	if from.AutoNow == to.AutoNow && from.AutoNowAdd == to.AutoNowAdd {
		return nil
	}
	oldOn := from.AutoNow || from.AutoNowAdd
	newOn := to.AutoNow || to.AutoNowAdd
	if !oldOn && newOn {
		return []Op{{
			Up:   autoNowFuncSQL + ";\n" + createAutoNowTriggerSQL(tblName, colName, to.AutoNow),
			Down: dropAutoNowTriggerSQL(tblName, colName),
		}}
	}
	if oldOn && !newOn {
		return []Op{{
			Up:   dropAutoNowTriggerSQL(tblName, colName),
			Down: autoNowFuncSQL + ";\n" + createAutoNowTriggerSQL(tblName, colName, from.AutoNow),
		}}
	}
	// auto_now_add <-> auto_now：重建触发器（事件集变了）
	return []Op{{
		Up:   dropAutoNowTriggerSQL(tblName, colName) + ";\n" + createAutoNowTriggerSQL(tblName, colName, to.AutoNow),
		Down: dropAutoNowTriggerSQL(tblName, colName) + ";\n" + createAutoNowTriggerSQL(tblName, colName, from.AutoNow),
	}}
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

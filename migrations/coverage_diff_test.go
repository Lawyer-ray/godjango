package migrations

import (
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// gjMigIndexed 是带索引标签与无类型映射标量的模型：
// 覆盖 SnapshotFromModels 的索引命名分支与 pgTypeOf 的 text 回退。
type gjMigIndexed struct {
	ID    int64  `db:"pk;auto"`
	Code  string `db:"index"`
	Hits  uint
	Score uint64
}

func (gjMigIndexed) TableName() string { return "gj_mig_indexed" }

// TestSnapshotFromModelsIndexNameAndUnmappedKind 覆盖 indexName 命名与 pgTypeOf 的 text 回退：
// 只有被映射的标量类型才有对应的 PG 类型，其余（如 uint/uint64）统一回退为 text。
func TestSnapshotFromModelsIndexNameAndUnmappedKind(t *testing.T) {
	snap := SnapshotFromModels([]*orm.Meta{orm.MetaOf[gjMigIndexed]()})
	tbl, ok := snap.Tables["gj_mig_indexed"]
	if !ok {
		t.Fatalf("快照缺少表 gj_mig_indexed，实际有 %v", snap.Tables)
	}
	if got := tbl.Columns["code"].IndexName; got != "gj_mig_indexed_code_idx" {
		t.Errorf("code 列索引名 = %q，期望 gj_mig_indexed_code_idx", got)
	}
	if got := tbl.Columns["id"].IndexName; got != "" {
		t.Errorf("无 index 标签的列不应有索引名，实际 %q", got)
	}
	for _, col := range []string{"hits", "score"} {
		if got := tbl.Columns[col].Type; got != "text" {
			t.Errorf("列 %s 类型 = %q，期望 text（未映射的 Go 类型回退）", col, got)
		}
	}
	if tbl.Columns["hits"].IndexName != "" {
		t.Errorf("hits 列不应有索引名: %+v", tbl.Columns["hits"])
	}
}

// TestDiffAddColumnWithAutoNow 覆盖「加列且新列带 auto_now / auto_now_add」：
// Up 要顺带建触发器，Down 要先把触发器删掉再删列。
func TestDiffAddColumnWithAutoNow(t *testing.T) {
	cases := []struct {
		name       string
		autoNowAdd bool
		autoNow    bool
		wantEvents string
	}{
		{name: "auto_now_add", autoNowAdd: true, wantEvents: "BEFORE INSERT ON"},
		{name: "auto_now", autoNow: true, wantEvents: "BEFORE INSERT OR UPDATE ON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			from := &Snapshot{Tables: map[string]Table{
				"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
					"id": {Name: "id", Type: "bigint", PK: true},
				}},
			}}
			to := &Snapshot{Tables: map[string]Table{
				"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
					"id":      {Name: "id", Type: "bigint", PK: true},
					"touched": {Name: "touched", Type: "timestamptz", Nullable: true, AutoNowAdd: tc.autoNowAdd, AutoNow: tc.autoNow},
				}},
			}}
			ops := Diff(from, to)
			if len(ops) != 1 {
				t.Fatalf("加带 auto_now 的列应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
			}
			op := ops[0]
			if !strings.Contains(op.Up, "ADD COLUMN \"touched\" timestamptz") ||
				!strings.Contains(op.Up, "CREATE TRIGGER \"gj_autonow_gj_mig_t_touched_trg\" "+tc.wantEvents) {
				t.Errorf("Up 应同时加列并建 %s 触发器:\n%s", tc.wantEvents, op.Up)
			}
			if !strings.HasPrefix(op.Down, "DROP TRIGGER IF EXISTS \"gj_autonow_gj_mig_t_touched_trg\" ON \"gj_mig_t\"") ||
				!strings.Contains(op.Down, "DROP COLUMN \"touched\"") {
				t.Errorf("Down 应先删触发器再删列:\n%s", op.Down)
			}
			if !strings.Contains(op.Down, "DROP TRIGGER IF EXISTS") {
				t.Errorf("Down 缺少删触发器语句:\n%s", op.Down)
			}
		})
	}
}

// TestDiffDropColumnWithAutoNow 覆盖「删列且旧列带 auto_now」：
// Up 要先删触发器，Down 要重建列 + 触发器。
func TestDiffDropColumnWithAutoNow(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":      {Name: "id", Type: "bigint", PK: true},
			"touched": {Name: "touched", Type: "timestamptz", Nullable: true, AutoNow: true},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id": {Name: "id", Type: "bigint", PK: true},
		}},
	}}
	ops := Diff(from, to)
	if len(ops) != 1 {
		t.Fatalf("删带 auto_now 的列应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	op := ops[0]
	if !strings.HasPrefix(op.Up, "DROP TRIGGER IF EXISTS \"gj_autonow_gj_mig_t_touched_trg\" ON \"gj_mig_t\"") ||
		!strings.Contains(op.Up, "DROP COLUMN \"touched\"") {
		t.Errorf("Up 应先删触发器再删列:\n%s", op.Up)
	}
	if !strings.Contains(op.Down, "ADD COLUMN \"touched\" timestamptz") ||
		!strings.Contains(op.Down, "CREATE TRIGGER \"gj_autonow_gj_mig_t_touched_trg\" BEFORE INSERT OR UPDATE ON") {
		t.Errorf("Down 应重建列与触发器:\n%s", op.Down)
	}
}

// TestDiffAddPrimaryKey 覆盖「非主键列 → 主键列」的 ADD PRIMARY KEY 方向。
func TestDiffAddPrimaryKey(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id": {Name: "id", Type: "bigint"},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id": {Name: "id", Type: "bigint", PK: true},
		}},
	}}
	ops := Diff(from, to)
	// PK 隐含 NOT NULL，Nullable 由 false→false 不变，所以这里只有 PK 与默认值之外的一个 Op。
	if len(ops) != 1 {
		t.Fatalf("加主键应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	wantUp := `ALTER TABLE "gj_mig_t" ADD PRIMARY KEY ("id")`
	wantDown := `ALTER TABLE "gj_mig_t" DROP CONSTRAINT "gj_mig_t_pkey"`
	if ops[0].Up != wantUp || ops[0].Down != wantDown {
		t.Errorf("加主键 Op 不符：\n得到: %+v\n期望: {Up:%q Down:%q}", ops[0], wantUp, wantDown)
	}
}

// TestDiffDropDefaultValue 覆盖「有默认值 → 无默认值」方向的 Op。
func TestDiffDropDefaultValue(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint", PK: true},
			"state": {Name: "state", Type: "text", Default: "'draft'::text"},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint", PK: true},
			"state": {Name: "state", Type: "text"},
		}},
	}}
	ops := Diff(from, to)
	if len(ops) != 1 {
		t.Fatalf("删默认值应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	wantUp := `ALTER TABLE "gj_mig_t" ALTER COLUMN "state" DROP DEFAULT`
	if ops[0].Up != wantUp {
		t.Errorf("Up = %q，期望 %q", ops[0].Up, wantUp)
	}
	if !strings.Contains(ops[0].Down, `SET DEFAULT 'draft'::text`) {
		t.Errorf("Down 应恢复旧默认值: %q", ops[0].Down)
	}
}

// TestCanonicalTypeAliases 逐条覆盖 canonicalType 的别名归并规则：
// 等价的 PG 别名必须收敛成同一个字符串，长度/精度修饰必须保留。
func TestCanonicalTypeAliases(t *testing.T) {
	cases := map[string]string{
		"":                            "",
		"bigserial":                   "bigint",
		"serial8":                     "bigint",
		"int8":                        "bigint",
		"integer":                     "integer",
		"int4":                        "integer",
		"int":                         "integer",
		"smallint":                    "smallint",
		"int2":                        "smallint",
		"smallserial":                 "smallint",
		"serial2":                     "smallint",
		"serial":                      "integer",
		"serial4":                     "integer",
		"character varying":           "text",
		"varchar":                     "text",
		"varchar(50)":                 "varchar(50)",
		"character varying(50)":       "varchar(50)",
		"character":                   "char(1)",
		"char":                        "char(1)",
		"char(3)":                     "char(3)",
		"character(3)":                "char(3)",
		"double precision":            "double precision",
		"float8":                      "double precision",
		"real":                        "real",
		"float4":                      "real",
		"time with time zone":         "timetz",
		"time without time zone":      "time",
		"bool":                        "boolean",
		"boolean":                     "boolean",
		"timestamp with time zone":    "timestamptz",
		"timestamp without time zone": "timestamp",
		"numeric":                     "numeric",
		"decimal":                     "numeric",
		"numeric(10,2)":               "numeric(10,2)",
		"decimal(18, 2)":              "numeric(18, 2)",
		"  BIGSERIAL  ":               "bigint",
		"jsonb":                       "jsonb",
		"text":                        "text",
		"timestamptz(6)":              "timestamptz(6)",
		"interval day to second":      "interval day to second",
	}
	for in, want := range cases {
		if got := canonicalType(in); got != want {
			t.Errorf("canonicalType(%q) = %q，期望 %q", in, got, want)
		}
	}
}

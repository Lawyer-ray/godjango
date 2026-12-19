package migrations

import (
	"strings"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
)

// gjMigSample 是纯单元测试用的模型，覆盖所有被映射的字段类型。
type gjMigSample struct {
	ID        int64   `db:"pk;auto"`
	Title     string  `db:"unique"`
	Score     float64 `db:"null"`
	Enabled   bool
	Payload   map[string]any `db:"json;null"`
	AuthorID  int64          `db:"fk=gj_mig_authors.id;null"`
	CreatedAt time.Time      `db:"null"`
}

func (gjMigSample) TableName() string { return "gj_mig_samples" }

func TestSnapshotFromModelsMapsPGTypes(t *testing.T) {
	snap := SnapshotFromModels([]*orm.Meta{orm.MetaOf[gjMigSample]()})
	tbl, ok := snap.Tables["gj_mig_samples"]
	if !ok {
		t.Fatalf("快照缺少表 gj_mig_samples，实际有 %v", snap.Tables)
	}

	wantTypes := map[string]string{
		"id":         "bigserial",
		"title":      "text",
		"score":      "double precision",
		"enabled":    "boolean",
		"payload":    "jsonb",
		"author_id":  "bigint",
		"created_at": "timestamptz",
	}
	for col, want := range wantTypes {
		got, ok := tbl.Columns[col]
		if !ok {
			t.Fatalf("快照缺少列 %s", col)
		}
		if got.Type != want {
			t.Errorf("列 %s 类型 = %q，期望 %q", col, got.Type, want)
		}
	}

	if c := tbl.Columns["id"]; !c.PK || !c.Auto || c.Nullable {
		t.Errorf("id 列应为 PK+Auto 且非空：%+v", c)
	}
	if c := tbl.Columns["title"]; !c.Unique || c.Nullable {
		t.Errorf("title 列应为 UNIQUE 且 NOT NULL：%+v", c)
	}
	if c := tbl.Columns["score"]; !c.Nullable || c.Unique || c.PK {
		t.Errorf("score 列应为可空普通列：%+v", c)
	}
}

func TestDiffCreatesAndDropsTable(t *testing.T) {
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigserial", PK: true, Auto: true},
			"name":  {Name: "name", Type: "text", Unique: true},
			"note":  {Name: "note", Type: "text", Nullable: true},
			"score": {Name: "score", Type: "bigint", Nullable: true, Default: "0"},
		}},
	}}

	ops := Diff(nil, to)
	if len(ops) != 1 {
		t.Fatalf("新建表应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	wantUp := "CREATE TABLE \"gj_mig_t\" (\n" +
		"  \"id\" bigserial PRIMARY KEY,\n" +
		"  \"name\" text NOT NULL UNIQUE,\n" +
		"  \"note\" text,\n" +
		"  \"score\" bigint DEFAULT 0\n" +
		")"
	if ops[0].Up != wantUp {
		t.Errorf("建表 SQL 不符：\n得到:\n%s\n期望:\n%s", ops[0].Up, wantUp)
	}
	if ops[0].Down != `DROP TABLE "gj_mig_t"` {
		t.Errorf("建表回退 SQL = %q", ops[0].Down)
	}

	// 反向 diff 应是删表，回退则重建。
	ops = Diff(to, nil)
	if len(ops) != 1 {
		t.Fatalf("删表应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	if ops[0].Up != `DROP TABLE "gj_mig_t"` {
		t.Errorf("删表 SQL = %q", ops[0].Up)
	}
	if ops[0].Down != wantUp {
		t.Errorf("删表回退应为建表 SQL，实际:\n%s", ops[0].Down)
	}
}

func TestDiffColumnsAddDropAlter(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":   {Name: "id", Type: "bigserial", PK: true},
			"name": {Name: "name", Type: "text"},
			"age":  {Name: "age", Type: "bigint", Nullable: true},
			"gone": {Name: "gone", Type: "text", Nullable: true},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint", PK: true},
			"name":  {Name: "name", Type: "text", Nullable: true, Unique: true},
			"age":   {Name: "age", Type: "bigint"},
			"added": {Name: "added", Type: "text", Nullable: true},
		}},
	}}

	ops := Diff(from, to)
	want := []Op{
		{
			Up:   `ALTER TABLE "gj_mig_t" ADD COLUMN "added" text`,
			Down: `ALTER TABLE "gj_mig_t" DROP COLUMN "added"`,
		},
		{
			Up:   `ALTER TABLE "gj_mig_t" ALTER COLUMN "age" SET NOT NULL`,
			Down: `ALTER TABLE "gj_mig_t" ALTER COLUMN "age" DROP NOT NULL`,
		},
		{
			Up:   `ALTER TABLE "gj_mig_t" DROP COLUMN "gone"`,
			Down: `ALTER TABLE "gj_mig_t" ADD COLUMN "gone" text`,
		},
		{
			Up:   `ALTER TABLE "gj_mig_t" ALTER COLUMN "name" DROP NOT NULL`,
			Down: `ALTER TABLE "gj_mig_t" ALTER COLUMN "name" SET NOT NULL`,
		},
		{
			Up:   `ALTER TABLE "gj_mig_t" ADD CONSTRAINT "gj_mig_t_name_key" UNIQUE ("name")`,
			Down: `ALTER TABLE "gj_mig_t" DROP CONSTRAINT "gj_mig_t_name_key"`,
		},
	}
	if len(ops) != len(want) {
		t.Fatalf("Op 数量 = %d，期望 %d: %+v", len(ops), len(want), ops)
	}
	for i := range want {
		if ops[i] != want[i] {
			t.Errorf("第 %d 个 Op 不符：\n得到: %+v\n期望: %+v", i, ops[i], want[i])
		}
	}
}

func TestDiffIgnoresEquivalentTypeAliases(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":   {Name: "id", Type: "bigserial", PK: true},
			"name": {Name: "name", Type: "character varying"},
			"note": {Name: "note", Type: "timestamp with time zone", Nullable: true},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":   {Name: "id", Type: "bigint", PK: true},
			"name": {Name: "name", Type: "text"},
			"note": {Name: "note", Type: "timestamptz", Nullable: true},
		}},
	}}

	if ops := Diff(from, to); len(ops) != 0 {
		t.Fatalf("等价类型不应产生 Op，实际: %+v", ops)
	}
}

// TestDiffDetectsRealTypeChanges 验证 canonicalType 不再把真实变更误判成无变更：
// integer→bigint、varchar(50)→text、numeric(10,2)→numeric(18,2) 都要产生 Op。
func TestDiffDetectsRealTypeChanges(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint", PK: true},
			"age":   {Name: "age", Type: "integer"},
			"name":  {Name: "name", Type: "varchar(50)"},
			"money": {Name: "money", Type: "numeric(10,2)"},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint", PK: true},
			"age":   {Name: "age", Type: "bigint"},
			"name":  {Name: "name", Type: "text"},
			"money": {Name: "money", Type: "numeric(18,2)"},
		}},
	}}
	ops := Diff(from, to)
	if len(ops) != 3 {
		t.Fatalf("三处真实类型变更应产出 3 个 Op，实际 %d: %+v", len(ops), ops)
	}
	for _, op := range ops {
		if !strings.Contains(op.Up, "ALTER COLUMN") || !strings.Contains(op.Up, " TYPE ") {
			t.Errorf("Op 应为改类型语句: %+v", op)
		}
	}
}

// TestDiffPKAndDefaultChanges 验证主键与默认值变更也能生成可逆 Op。
func TestDiffPKAndDefaultChanges(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint", PK: true},
			"state": {Name: "state", Type: "text", Default: "draft"},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":    {Name: "id", Type: "bigint"},
			"state": {Name: "state", Type: "text", Default: "published"},
		}},
	}}
	ops := Diff(from, to)
	var dropPK, setDefault bool
	for _, op := range ops {
		if strings.Contains(op.Up, "DROP CONSTRAINT") && strings.Contains(op.Up, "_pkey") {
			dropPK = true
			if !strings.Contains(op.Down, "ADD PRIMARY KEY") {
				t.Errorf("主键回退 Op 应可逆: %+v", op)
			}
		}
		if strings.Contains(op.Up, "SET DEFAULT published") && strings.Contains(op.Down, "DROP DEFAULT") {
			setDefault = true
		}
	}
	if !dropPK {
		t.Errorf("应产出主键删除 Op: %+v", ops)
	}
	if !setDefault {
		t.Errorf("应产出默认值变更 Op: %+v", ops)
	}
}

// TestDiffUniqueDropDirection 验证 UNIQUE 删除方向的 Up/Down 成对。
func TestDiffUniqueDropDirection(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":   {Name: "id", Type: "bigint", PK: true},
			"code": {Name: "code", Type: "text", Unique: true},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id":   {Name: "id", Type: "bigint", PK: true},
			"code": {Name: "code", Type: "text"},
		}},
	}}
	ops := Diff(from, to)
	if len(ops) != 1 {
		t.Fatalf("应产出 1 个 Op，实际 %+v", ops)
	}
	if !strings.Contains(ops[0].Up, "DROP CONSTRAINT") || !strings.Contains(ops[0].Down, "ADD CONSTRAINT") {
		t.Errorf("UNIQUE 删除方向不对: %+v", ops[0])
	}
}

// TestNormalizeDefault 验证默认值归一化（PG 的 ::text 与引号剥离）。
func TestNormalizeDefault(t *testing.T) {
	cases := map[string]string{
		"":                  "",
		"0":                 "0",
		"'draft'::text":     "draft",
		"draft":             "draft",
		"'published'::text": "published",
	}
	for in, want := range cases {
		if got := normalizeDefault(in); got != want {
			t.Errorf("normalizeDefault(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDiffForeignKey 验证外键变更：从无到有、从有到无、换目标表。
func TestDiffForeignKey(t *testing.T) {
	makeSnap := func(fkTable, fkCol string) *Snapshot {
		return &Snapshot{Tables: map[string]Table{
			"gj_mig_owners": {Name: "gj_mig_owners", Columns: map[string]Column{
				"id": {Name: "id", Type: "bigint", PK: true},
			}},
			"gj_mig_items": {Name: "gj_mig_items", Columns: map[string]Column{
				"id":       {Name: "id", Type: "bigint", PK: true},
				"owner_id": {Name: "owner_id", Type: "bigint", Nullable: true, FKTable: fkTable, FKColumn: fkCol},
			}},
		}}
	}
	// 无 FK → 有 FK
	ops := Diff(makeSnap("", ""), makeSnap("gj_mig_owners", "id"))
	if len(ops) != 1 {
		t.Fatalf("加外键应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	if !strings.Contains(ops[0].Up, "ADD CONSTRAINT") || !strings.Contains(ops[0].Up, "FOREIGN KEY") ||
		!strings.Contains(ops[0].Up, "REFERENCES \"gj_mig_owners\"") {
		t.Errorf("加外键 SQL 不对: %s", ops[0].Up)
	}
	if !strings.Contains(ops[0].Down, "DROP CONSTRAINT") {
		t.Errorf("加外键的回退应为 DROP CONSTRAINT: %s", ops[0].Down)
	}
	// 有 FK → 无 FK
	ops = Diff(makeSnap("gj_mig_owners", "id"), makeSnap("", ""))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "DROP CONSTRAINT") {
		t.Errorf("删外键应产出 DROP CONSTRAINT: %+v", ops)
	}
	// FK 换目标表
	ops = Diff(makeSnap("gj_mig_owners", "id"), makeSnap("gj_mig_other", "id"))
	if len(ops) != 2 { // 先 DROP 旧约束，再 ADD 新约束（但 gj_mig_other 不在快照里 → 只有 DROP）
		if len(ops) != 1 {
			t.Fatalf("换目标表应产出 1-2 个 Op，实际 %d: %+v", len(ops), ops)
		}
	}
	// 幂等：同一快照 diff 应为空
	if ops := Diff(makeSnap("gj_mig_owners", "id"), makeSnap("gj_mig_owners", "id")); len(ops) != 0 {
		t.Errorf("相同外键不应产生 Op: %+v", ops)
	}
}

// TestDiffFKOnlyWhenReferencedTablePresent 验证：外键引用表不在快照中时不发 Op
// （模型快照带 fk= 标签但没把被引用表纳入本次迁移时，Diff 必须无差异）。
func TestDiffFKOnlyWhenReferencedTablePresent(t *testing.T) {
	noOwners := &Snapshot{Tables: map[string]Table{
		"gj_mig_items": {Name: "gj_mig_items", Columns: map[string]Column{
			"id":       {Name: "id", Type: "bigint", PK: true},
			"owner_id": {Name: "owner_id", Type: "bigint", Nullable: true, FKTable: "gj_mig_owners", FKColumn: "id"},
		}},
	}}
	if ops := Diff(noOwners, noOwners); len(ops) != 0 {
		t.Errorf("被引用表不在快照中时不应发 FK Op: %+v", ops)
	}
	// 加列时不做 FK 比较（列本身就会 ADD COLUMN）
	empty := &Snapshot{Tables: map[string]Table{
		"gj_mig_items": {Name: "gj_mig_items", Columns: map[string]Column{
			"id": {Name: "id", Type: "bigint", PK: true},
		}},
	}}
	if ops := Diff(empty, noOwners); len(ops) != 1 || !strings.Contains(ops[0].Up, "ADD COLUMN") {
		t.Errorf("加带 FK 标签的列应只发 ADD COLUMN: %+v", ops)
	}
}

// TestDiffIndex 验证普通索引的创建/删除/改名（DROP+CREATE）。
func TestDiffIndex(t *testing.T) {
	base := func(idxName string) *Snapshot {
		return &Snapshot{Tables: map[string]Table{
			"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
				"id":   {Name: "id", Type: "bigint", PK: true},
				"code": {Name: "code", Type: "text", IndexName: idxName},
			}},
		}}
	}
	// 无索引 → 有索引
	ops := Diff(base(""), base("gj_mig_t_code_idx"))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "CREATE INDEX") {
		t.Fatalf("加索引应产出 CREATE INDEX: %+v", ops)
	}
	if !strings.Contains(ops[0].Down, "DROP INDEX") {
		t.Errorf("加索引的回退应为 DROP INDEX: %s", ops[0].Down)
	}
	// 有索引 → 无索引
	ops = Diff(base("gj_mig_t_code_idx"), base(""))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "DROP INDEX") {
		t.Fatalf("删索引应产出 DROP INDEX: %+v", ops)
	}
	// 索引改名：DROP 旧 + CREATE 新
	ops = Diff(base("gj_mig_t_code_idx"), base("gj_mig_t_code_new_idx"))
	if len(ops) != 2 {
		t.Fatalf("索引改名应产出 2 个 Op（DROP+CREATE），实际 %d: %+v", len(ops), ops)
	}
	if !strings.Contains(ops[0].Up, "DROP INDEX") || !strings.Contains(ops[1].Up, "CREATE INDEX") {
		t.Errorf("索引改名的 Op 顺序不对: %+v", ops)
	}
	// 幂等
	if ops := Diff(base("gj_mig_t_code_idx"), base("gj_mig_t_code_idx")); len(ops) != 0 {
		t.Errorf("同名索引不应产生 Op: %+v", ops)
	}
}

// TestDiffAutoBit 验证 Auto 位变更（serial ↔ bigint）生成 Op。
func TestDiffAutoBit(t *testing.T) {
	from := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id": {Name: "id", Type: "bigint", PK: true, Auto: false},
		}},
	}}
	to := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id": {Name: "id", Type: "bigint", PK: true, Auto: true},
		}},
	}}
	ops := Diff(from, to)
	if len(ops) != 1 {
		t.Fatalf("Auto 位变更应产出 1 个 Op，实际 %d: %+v", len(ops), ops)
	}
	if !strings.Contains(ops[0].Up, "TYPE bigserial") {
		t.Errorf("bigint→bigserial 的 SQL 不对: %s", ops[0].Up)
	}
	// 反向
	ops = Diff(to, from)
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "DROP DEFAULT") {
		t.Errorf("bigserial→bigint 应 DROP DEFAULT: %+v", ops)
	}
	// 类型不同时只走类型变更分支，不叠加 Auto 位 Op（canonicalType 也不同）
	mixed := &Snapshot{Tables: map[string]Table{
		"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
			"id": {Name: "id", Type: "smallint", PK: true, Auto: true},
		}},
	}}
	ops = Diff(from, mixed)
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "TYPE smallint") {
		t.Errorf("类型变更 + Auto 位同变时只应出 1 个 TYPE Op: %+v", ops)
	}
}

// TestDiffAutoNowTriggers 验证 auto_now / auto_now_add 生成触发器 DDL 的 diff 与幂等。
func TestDiffAutoNowTriggers(t *testing.T) {
	base := func(autoNowAdd, autoNow bool) *Snapshot {
		return &Snapshot{Tables: map[string]Table{
			"gj_mig_t": {Name: "gj_mig_t", Columns: map[string]Column{
				"id":      {Name: "id", Type: "bigint", PK: true},
				"updated": {Name: "updated", Type: "timestamptz", Nullable: true, AutoNow: autoNow, AutoNowAdd: autoNowAdd},
			}},
		}}
	}
	// 无 → auto_now_add：应产出建触发器 Op
	ops := Diff(base(false, false), base(true, false))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "CREATE TRIGGER") || !strings.Contains(ops[0].Up, "BEFORE INSERT ON") {
		t.Fatalf("加 auto_now_add 应产出 INSERT 触发器: %+v", ops)
	}
	// 无 → auto_now：BEFORE INSERT OR UPDATE
	ops = Diff(base(false, false), base(false, true))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "BEFORE INSERT OR UPDATE") {
		t.Fatalf("加 auto_now 应产出 INSERT OR UPDATE 触发器: %+v", ops)
	}
	// 有 → 无：DROP TRIGGER
	ops = Diff(base(false, true), base(false, false))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "DROP TRIGGER") {
		t.Fatalf("删 auto_now 应 DROP TRIGGER: %+v", ops)
	}
	// 幂等：相同不应产出 Op
	if ops := Diff(base(false, true), base(false, true)); len(ops) != 0 {
		t.Errorf("相同 auto_now 不应产出 Op: %+v", ops)
	}
	// 新建表带 auto_now：CREATE TABLE 的 SQL 里应包含触发器语句
	full := Diff(nil, base(false, true))
	if len(full) != 1 || !strings.Contains(full[0].Up, "CREATE TRIGGER") ||
		!strings.Contains(full[0].Up, "CREATE TABLE") {
		t.Errorf("新建带 auto_now 的表应同时建触发器: %+v", full)
	}
	// auto_now_add ↔ auto_now：重建触发器
	ops = Diff(base(true, false), base(false, true))
	if len(ops) != 1 || !strings.Contains(ops[0].Up, "DROP TRIGGER") || !strings.Contains(ops[0].Up, "CREATE TRIGGER") {
		t.Errorf("auto_now_add↔auto_now 应重建触发器: %+v", ops)
	}
}

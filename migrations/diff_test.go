package migrations

import (
	"testing"
	"time"

	"godjango/orm"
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

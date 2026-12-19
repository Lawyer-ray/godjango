package migrations

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// testDSN 返回本包测试专用库连接串：优先环境变量 GODJANGO_TEST_MIGRATIONS_DSN，
// 默认连本机 Unix socket 的 godjango_test_migrations（peer 认证），不触碰其他数据库。
func testDSN() string {
	return testutil.DSN("GODJANGO_TEST_MIGRATIONS_DSN",
		"postgres:///godjango_test_migrations?host=/var/run/postgresql")
}

// gjMigWidget 是迁移流程测试的初始模型。
type gjMigWidget struct {
	ID        int64   `db:"pk;auto"`
	Name      string  `db:"unique"`
	Price     float64 `db:"null"`
	Active    bool
	Meta      map[string]any `db:"json;null"`
	OwnerID   int64          `db:"fk=gj_mig_owners.id;null"`
	CreatedAt time.Time      `db:"null"`
}

func (gjMigWidget) TableName() string { return "gj_mig_widgets" }

// gjMigWidgetV2 是“加一列 + 改字段类型”之后的同名模型。
type gjMigWidgetV2 struct {
	ID        int64  `db:"pk;auto"`
	Name      string `db:"unique"`
	Price     int64  `db:"null"`
	Active    bool
	Note      string         `db:"null"`
	Meta      map[string]any `db:"json;null"`
	OwnerID   int64          `db:"fk=gj_mig_owners.id;null"`
	CreatedAt time.Time      `db:"null"`
}

func (gjMigWidgetV2) TableName() string { return "gj_mig_widgets" }

// openTestDB 连接测试专用库。
func openTestDB(t *testing.T) *orm.DB {
	t.Helper()
	dsn := testDSN()
	db, err := orm.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("连接测试库 %s 失败: %v", dsn, err)
	}
	t.Cleanup(db.Close)
	return db
}

// resetTestDB 清掉本包创建的所有表（含记录表），保证快照比较不受残留影响。
func resetTestDB(t *testing.T, db *orm.DB) {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Pool.Query(ctx,
		`SELECT tablename FROM pg_tables WHERE schemaname = current_schema() AND tablename LIKE 'gj_mig\_%'`)
	if err != nil {
		t.Fatalf("列出测试表失败: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("扫描测试表名失败: %v", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("列出测试表失败: %v", err)
	}
	tables = append(tables, "gj_mig_widgets", MigrationsTable)
	for _, name := range tables {
		if _, err := db.Pool.Exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", orm.QuoteIdent(name))); err != nil {
			t.Fatalf("清理表 %s 失败: %v", name, err)
		}
	}
}

// mustSnapshotFromDB 读取当前库快照。
func mustSnapshotFromDB(t *testing.T, db *orm.DB) *Snapshot {
	t.Helper()
	snap, err := SnapshotFromDB(context.Background(), db.Pool)
	if err != nil {
		t.Fatalf("读取数据库快照失败: %v", err)
	}
	return snap
}

func TestMigrateIsIdempotentAndRollbackRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()

	snapV1 := SnapshotFromModels([]*orm.Meta{orm.MetaOf[gjMigWidget]()})

	// 空库 → 写出并应用初始迁移。
	path, err := WriteMigration(dir, "init", Diff(&Snapshot{}, snapV1))
	if err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	if base := filepath.Base(path); base != "0001_init.json" {
		t.Fatalf("初始迁移文件名 = %q，期望 0001_init.json", base)
	}
	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	if len(applied) != 1 || applied[0] != "0001_init.json" {
		t.Fatalf("首次 Migrate applied = %v，期望 [0001_init.json]", applied)
	}

	// 再次 Migrate：已应用则跳过，applied 为空。
	applied, err = Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("第二次 Migrate 失败: %v", err)
	}
	if len(applied) != 0 {
		t.Fatalf("幂等 Migrate 应返回空 applied，实际 %v", applied)
	}

	// SnapshotFromDB 读回真实列类型，且与模型快照一致（不含记录表）。
	dbSnap := mustSnapshotFromDB(t, db)
	if _, ok := dbSnap.Tables[MigrationsTable]; ok {
		t.Fatalf("数据库快照不应包含记录表 %s", MigrationsTable)
	}
	tbl, ok := dbSnap.Tables["gj_mig_widgets"]
	if !ok {
		t.Fatalf("数据库快照缺少 gj_mig_widgets，实际表: %v", dbSnap.Tables)
	}
	wantTypes := map[string]string{
		"id":         "bigint",
		"name":       "text",
		"price":      "double precision",
		"active":     "boolean",
		"meta":       "jsonb",
		"owner_id":   "bigint",
		"created_at": "timestamptz",
	}
	for col, want := range wantTypes {
		got, ok := tbl.Columns[col]
		if !ok {
			t.Fatalf("数据库快照缺少列 %s", col)
		}
		if got.Type != want {
			t.Errorf("数据库列 %s 类型 = %q，期望 %q", col, got.Type, want)
		}
	}
	if c := tbl.Columns["id"]; !c.PK || !c.Auto {
		t.Errorf("id 列应读回 PK+Auto：%+v", c)
	}
	if c := tbl.Columns["name"]; !c.Unique || c.Nullable {
		t.Errorf("name 列应读回 UNIQUE 且 NOT NULL：%+v", c)
	}
	if c := tbl.Columns["price"]; !c.Nullable {
		t.Errorf("price 列应读回可空：%+v", c)
	}
	if ops := Diff(snapV1, dbSnap); len(ops) != 0 {
		t.Fatalf("模型快照与数据库快照应无差异，实际: %+v", ops)
	}

	// 给模型加一列（note）并改字段类型（price float64 → int64）。
	snapV2 := SnapshotFromModels([]*orm.Meta{orm.MetaOf[gjMigWidgetV2]()})
	ops := Diff(snapV1, snapV2)
	if len(ops) != 2 {
		t.Fatalf("加列 + 改类型应产出 2 个 Op，实际 %d: %+v", len(ops), ops)
	}
	path, err = WriteMigration(dir, "add_note", ops)
	if err != nil {
		t.Fatalf("写第二份迁移失败: %v", err)
	}
	if base := filepath.Base(path); base != "0002_add_note.json" {
		t.Fatalf("第二份迁移文件名 = %q，期望 0002_add_note.json", base)
	}
	applied, err = Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("应用第二份迁移失败: %v", err)
	}
	if len(applied) != 1 || applied[0] != "0002_add_note.json" {
		t.Fatalf("第二次 Migrate applied = %v，期望 [0002_add_note.json]", applied)
	}
	dbSnap = mustSnapshotFromDB(t, db)
	tbl = dbSnap.Tables["gj_mig_widgets"]
	if got := tbl.Columns["note"].Type; got != "text" {
		t.Errorf("note 列类型 = %q，期望 text", got)
	}
	if got := tbl.Columns["price"].Type; got != "bigint" {
		t.Errorf("price 列类型 = %q，期望 bigint", got)
	}
	if ops := Diff(snapV2, dbSnap); len(ops) != 0 {
		t.Fatalf("迁移后模型快照与数据库快照应无差异，实际: %+v", ops)
	}

	// Rollback 回退第二份迁移。
	rolledBack, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	if len(rolledBack) != 1 || rolledBack[0] != "0002_add_note.json" {
		t.Fatalf("Rollback 结果 = %v，期望 [0002_add_note.json]", rolledBack)
	}
	dbSnap = mustSnapshotFromDB(t, db)
	tbl = dbSnap.Tables["gj_mig_widgets"]
	if _, ok := tbl.Columns["note"]; ok {
		t.Errorf("回退后 note 列应已删除，实际仍在: %+v", tbl.Columns["note"])
	}
	if got := tbl.Columns["price"].Type; got != "double precision" {
		t.Errorf("回退后 price 列类型 = %q，期望 double precision", got)
	}
	if ops := Diff(snapV1, dbSnap); len(ops) != 0 {
		t.Fatalf("回退后应回到初始结构，差异: %+v", ops)
	}

	// 再 Migrate：刚才回退的迁移重新生效。
	applied, err = Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("回退后重新 Migrate 失败: %v", err)
	}
	if len(applied) != 1 || applied[0] != "0002_add_note.json" {
		t.Fatalf("重新 Migrate applied = %v，期望 [0002_add_note.json]", applied)
	}
	dbSnap = mustSnapshotFromDB(t, db)
	tbl = dbSnap.Tables["gj_mig_widgets"]
	if got := tbl.Columns["note"].Type; got != "text" {
		t.Errorf("重新应用后 note 列类型 = %q，期望 text", got)
	}
	if got := tbl.Columns["price"].Type; got != "bigint" {
		t.Errorf("重新应用后 price 列类型 = %q，期望 bigint", got)
	}

	// 回退全部迁移：两份都倒序回退，表被删掉。
	rolledBack, err = Rollback(ctx, db, dir, 10)
	if err != nil {
		t.Fatalf("回退全部失败: %v", err)
	}
	if len(rolledBack) != 2 || rolledBack[0] != "0002_add_note.json" || rolledBack[1] != "0001_init.json" {
		t.Fatalf("回退全部结果 = %v，期望倒序 [0002_add_note.json 0001_init.json]", rolledBack)
	}
	dbSnap = mustSnapshotFromDB(t, db)
	if _, ok := dbSnap.Tables["gj_mig_widgets"]; ok {
		t.Fatalf("回退全部后 gj_mig_widgets 应已被删除")
	}
}

func TestMigrateAndRollbackOnEmptyState(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()

	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("空目录 Migrate 失败: %v", err)
	}
	if len(applied) != 0 {
		t.Fatalf("空目录 Migrate 应返回空 applied，实际 %v", applied)
	}

	rolledBack, err := Rollback(ctx, db, dir, 3)
	if err != nil {
		t.Fatalf("无已应用迁移时 Rollback 失败: %v", err)
	}
	if len(rolledBack) != 0 {
		t.Fatalf("无已应用迁移时 Rollback 应返回空，实际 %v", rolledBack)
	}

	rolledBack, err = Rollback(ctx, db, dir, 0)
	if err != nil || rolledBack != nil {
		t.Fatalf("steps=0 应直接返回 (nil, nil)，实际 (%v, %v)", rolledBack, err)
	}
}

func TestWriteMigrationRejectsBadName(t *testing.T) {
	dir := t.TempDir()
	if _, err := WriteMigration(dir, "bad/name", nil); err == nil {
		t.Fatal("含路径分隔符的迁移名应被拒绝")
	}
	if _, err := WriteMigration(dir, "", nil); err == nil {
		t.Fatal("空迁移名应被拒绝")
	}
}

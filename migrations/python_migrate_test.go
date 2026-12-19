package migrations

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// TestMigrateAndRollbackDataMigration 在真实 PG 上走完整数据迁移流程：
// SQL 建表 → RunPython 写数据 → Rollback 用 RunDown 清理 → 再应用 → 全部回退删表。
func TestMigrateAndRollbackDataMigration(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	if _, err := WriteMigration(dir, "create_notes", []Op{{
		Up:   `CREATE TABLE gj_mig_notes (id bigint PRIMARY KEY, body text NOT NULL)`,
		Down: `DROP TABLE gj_mig_notes`,
	}}); err != nil {
		t.Fatalf("写建表迁移失败: %v", err)
	}

	var seedCalls, clearCalls int
	mustRegisterPython(t, "gj_mig_py_seed_notes", func(ctx context.Context, tx orm.Execer) error {
		seedCalls++
		_, err := tx.Exec(ctx, `INSERT INTO gj_mig_notes (id, body) VALUES (1, 'a'), (2, 'b')`)
		return err
	})
	mustRegisterPython(t, "gj_mig_py_clear_notes", func(ctx context.Context, tx orm.Execer) error {
		clearCalls++
		_, err := tx.Exec(ctx, `DELETE FROM gj_mig_notes`)
		return err
	})

	path, err := WriteDataMigration(dir, "seed_notes", "gj_mig_py_seed_notes", "gj_mig_py_clear_notes")
	if err != nil {
		t.Fatalf("写数据迁移失败: %v", err)
	}
	if base := filepath.Base(path); base != "0002_seed_notes.json" {
		t.Fatalf("数据迁移文件名 = %q，期望 0002_seed_notes.json", base)
	}

	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	if len(applied) != 2 || applied[0] != "0001_create_notes.json" || applied[1] != "0002_seed_notes.json" {
		t.Fatalf("applied = %v，期望 [0001_create_notes.json 0002_seed_notes.json]", applied)
	}
	if seedCalls != 1 {
		t.Errorf("RunUp 应被调用 1 次，实际 %d", seedCalls)
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gj_mig_notes`).Scan(&n); err != nil {
		t.Fatalf("统计数据行数失败: %v", err)
	}
	if n != 2 {
		t.Errorf("RunUp 后 gj_mig_notes 行数 = %d，期望 2（函数确实跑在迁移事务内）", n)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if !recorded["0002_seed_notes.json"] {
		t.Errorf("数据迁移应用后应有记录，实际 %v", recorded)
	}

	// Rollback 一份：RunDown 清空数据，表保留，记录被删。
	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	if len(rolled) != 1 || rolled[0] != "0002_seed_notes.json" {
		t.Fatalf("rolled = %v，期望 [0002_seed_notes.json]", rolled)
	}
	if clearCalls != 1 {
		t.Errorf("RunDown 应被调用 1 次，实际 %d", clearCalls)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gj_mig_notes`).Scan(&n); err != nil {
		t.Fatalf("回退后统计数据行数失败: %v", err)
	}
	if n != 0 {
		t.Errorf("RunDown 后 gj_mig_notes 行数 = %d，期望 0", n)
	}
	recorded, err = appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["0002_seed_notes.json"] || !recorded["0001_create_notes.json"] {
		t.Errorf("回退后应只删掉数据迁移记录，实际 %v", recorded)
	}

	// 再 Migrate：数据迁移重新执行；随后全部回退，表也删掉。
	if applied, err = Migrate(ctx, db, dir); err != nil || len(applied) != 1 || applied[0] != "0002_seed_notes.json" {
		t.Fatalf("重新 Migrate = (%v, %v)，期望 [0002_seed_notes.json]", applied, err)
	}
	if seedCalls != 2 {
		t.Errorf("重新应用后 RunUp 累计调用 = %d，期望 2", seedCalls)
	}
	rolled, err = Rollback(ctx, db, dir, 5)
	if err != nil {
		t.Fatalf("全部回退失败: %v", err)
	}
	if len(rolled) != 2 || rolled[0] != "0002_seed_notes.json" || rolled[1] != "0001_create_notes.json" {
		t.Fatalf("全部回退顺序 = %v，期望 [0002_seed_notes.json 0001_create_notes.json]", rolled)
	}
	snap := mustSnapshotFromDB(t, db)
	if _, ok := snap.Tables["gj_mig_notes"]; ok {
		t.Error("全部回退后 gj_mig_notes 应已删除")
	}
}

// TestRunPythonErrorRollsBackMigrationTransaction 函数返回错误时整份迁移回滚：
// 同事务里已做的 DDL 一起撤销，记录表不留记录。
func TestRunPythonErrorRollsBackMigrationTransaction(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	boom := errors.New("种子数据爆炸")
	var inserted bool
	mustRegisterPython(t, "gj_mig_py_boom", func(ctx context.Context, tx orm.Execer) error {
		if _, err := tx.Exec(ctx, `INSERT INTO gj_mig_ledger (id) VALUES (1)`); err != nil {
			return err
		}
		inserted = true
		return boom
	})

	ops := []Op{
		{Up: `CREATE TABLE gj_mig_ledger (id bigint PRIMARY KEY)`, Down: `DROP TABLE gj_mig_ledger`},
		{RunUp: "gj_mig_py_boom"},
	}
	if _, err := WriteMigration(dir, "ledger", ops); err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	applied, err := Migrate(ctx, db, dir)
	if err == nil || !errors.Is(err, boom) ||
		!strings.Contains(err.Error(), `执行数据迁移函数 "gj_mig_py_boom" 失败`) ||
		!strings.Contains(err.Error(), "0001_ledger.json") {
		t.Fatalf("应报数据迁移函数失败并带函数名与迁移名，得到 applied=%v err=%v", applied, err)
	}
	if len(applied) != 0 {
		t.Errorf("失败的迁移不应出现在 applied 里，实际 %v", applied)
	}
	if !inserted {
		t.Fatal("函数应已执行到插入语句")
	}
	// 整个事务回滚：前面建的表不存在，记录表也没有这条记录。
	snap := mustSnapshotFromDB(t, db)
	if _, ok := snap.Tables["gj_mig_ledger"]; ok {
		t.Error("迁移失败后同事务里建的 gj_mig_ledger 应随事务回滚")
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["0001_ledger.json"] {
		t.Errorf("失败的迁移不应留 gj_migrations 记录，实际 %v", recorded)
	}
}

// TestRollbackRunDownErrorRollsBackTransaction RunDown 返回错误时回退事务整体撤销：
// 已删的数据恢复、记录保留。同时覆盖「Up 是 SQL、RunDown 是数据迁移函数」的组合。
func TestRollbackRunDownErrorRollsBackTransaction(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	boom := errors.New("回退数据迁移爆炸")
	mustRegisterPython(t, "gj_mig_py_clear_boom", func(ctx context.Context, tx orm.Execer) error {
		if _, err := tx.Exec(ctx, `DELETE FROM gj_mig_ledger`); err != nil {
			return err
		}
		return boom
	})
	ops := []Op{{
		Up:      `CREATE TABLE gj_mig_ledger (id bigint PRIMARY KEY)`,
		RunDown: "gj_mig_py_clear_boom",
	}}
	if _, err := WriteMigration(dir, "ledger", ops); err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	if _, err := Migrate(ctx, db, dir); err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gj_mig_ledger (id) VALUES (7)`); err != nil {
		t.Fatalf("插入数据失败: %v", err)
	}

	rolled, err := Rollback(ctx, db, dir, 1)
	if err == nil || !errors.Is(err, boom) ||
		!strings.Contains(err.Error(), `执行数据迁移函数 "gj_mig_py_clear_boom" 失败`) {
		t.Fatalf("应报 RunDown 函数失败，得到 rolled=%v err=%v", rolled, err)
	}
	if len(rolled) != 0 {
		t.Errorf("失败的回退不应出现在 rolled 里，实际 %v", rolled)
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gj_mig_ledger`).Scan(&n); err != nil {
		t.Fatalf("统计数据行数失败: %v", err)
	}
	if n != 1 {
		t.Errorf("RunDown 失败后已删的数据应随事务回滚（行数 %d，期望 1）", n)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if !recorded["0001_ledger.json"] {
		t.Errorf("回退失败时应保留已应用记录，实际 %v", recorded)
	}
}

// TestRunPythonUnregisteredFunction 覆盖 run_up / run_down 引用未注册函数名：
// 正向与回退都返回明确错误，且不留记录、不删记录。
func TestRunPythonUnregisteredFunction(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	if _, err := WriteDataMigration(dir, "ghost", "gj_mig_py_never_registered", "gj_mig_py_never_registered_down"); err != nil {
		t.Fatalf("写数据迁移失败: %v", err)
	}
	applied, err := Migrate(ctx, db, dir)
	if err == nil || !strings.Contains(err.Error(), "未注册") ||
		!strings.Contains(err.Error(), "gj_mig_py_never_registered") ||
		!strings.Contains(err.Error(), "0001_ghost.json") {
		t.Fatalf("未注册函数应报错并带上函数名与迁移名，得到 applied=%v err=%v", applied, err)
	}
	if len(applied) != 0 {
		t.Errorf("失败的迁移不应出现在 applied 里，实际 %v", applied)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["0001_ghost.json"] {
		t.Errorf("未注册函数的迁移不应留记录，实际 %v", recorded)
	}

	// 回退时 run_down 未注册：报错并保留记录。
	mustRecordApplied(t, db, "0001_ghost.json")
	rolled, err := Rollback(ctx, db, dir, 1)
	if err == nil || !strings.Contains(err.Error(), "未注册") ||
		!strings.Contains(err.Error(), "gj_mig_py_never_registered_down") {
		t.Fatalf("RunDown 未注册应报错，得到 rolled=%v err=%v", rolled, err)
	}
	if len(rolled) != 0 {
		t.Errorf("失败的回退不应出现在 rolled 里，实际 %v", rolled)
	}
	recorded, err = appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if !recorded["0001_ghost.json"] {
		t.Errorf("回退失败时应保留已应用记录，实际 %v", recorded)
	}
}

// TestDataMigrationEmptyRunUpSkipsButRollbackRunsDown 覆盖「RunUp 为空但有 RunDown」：
// 正向跳过执行但仍记为已应用，回退时照常调用 RunDown。
func TestDataMigrationEmptyRunUpSkipsButRollbackRunsDown(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	var downCalls int
	mustRegisterPython(t, "gj_mig_py_down_only", func(context.Context, orm.Execer) error {
		downCalls++
		return nil
	})
	if _, err := WriteDataMigration(dir, "down_only", "", "gj_mig_py_down_only"); err != nil {
		t.Fatalf("写数据迁移失败: %v", err)
	}
	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("RunUp 为空的数据迁移不应失败: %v", err)
	}
	if len(applied) != 1 || applied[0] != "0001_down_only.json" {
		t.Fatalf("applied = %v，期望 [0001_down_only.json]", applied)
	}
	if downCalls != 0 {
		t.Errorf("RunUp 为空时不应调用任何函数，RunDown 调用次数 = %d", downCalls)
	}
	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	if len(rolled) != 1 || rolled[0] != "0001_down_only.json" {
		t.Fatalf("rolled = %v，期望 [0001_down_only.json]", rolled)
	}
	if downCalls != 1 {
		t.Errorf("回退应调用 RunDown 1 次，实际 %d", downCalls)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if len(recorded) != 0 {
		t.Errorf("回退后记录应为空，实际 %v", recorded)
	}
}

// TestDataMigrationIrreversibleRunDownSkipped 覆盖「RunDown 为空（不可逆）」：
// 与 down SQL 为空一致，回退跳过该操作但仍删除记录（文档化语义）。
func TestDataMigrationIrreversibleRunDownSkipped(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	mustRegisterPython(t, "gj_mig_py_noop", func(context.Context, orm.Execer) error { return nil })
	if _, err := WriteDataMigration(dir, "irreversible", "gj_mig_py_noop", ""); err != nil {
		t.Fatalf("写数据迁移失败: %v", err)
	}
	if _, err := Migrate(ctx, db, dir); err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("不可逆迁移的 Rollback 应跳过 down 侧而不是报错: %v", err)
	}
	if len(rolled) != 1 || rolled[0] != "0001_irreversible.json" {
		t.Fatalf("rolled = %v，期望 [0001_irreversible.json]", rolled)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["0001_irreversible.json"] {
		t.Errorf("跳过后仍应删除已应用记录，实际 %v", recorded)
	}
}

// TestOpDeclaringSQLAndPythonOnSameSideRejected 覆盖同一个 Op 在 up 侧（或 down 侧）
// 同时声明 SQL 与数据迁移函数：视为非法声明，Migrate / Rollback 明确报错。
func TestOpDeclaringSQLAndPythonOnSameSideRejected(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })

	t.Run("up 与 run_up 同时出现", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		mustWriteFile(t, dir, "0001_conflict.json",
			`{"name":"conflict","ops":[{"up":"SELECT 1","run_up":"gj_mig_py_unused"}]}`)
		applied, err := Migrate(ctx, db, dir)
		if err == nil || !strings.Contains(err.Error(), "同时声明了 up 与 run_up") ||
			!strings.Contains(err.Error(), "0001_conflict.json") {
			t.Fatalf("同时声明 up 与 run_up 应报错，得到 applied=%v err=%v", applied, err)
		}
		if len(applied) != 0 {
			t.Errorf("非法声明的迁移不应被应用，实际 %v", applied)
		}
		recorded, err := appliedMigrations(ctx, db.Pool)
		if err != nil {
			t.Fatalf("读已应用记录失败: %v", err)
		}
		if len(recorded) != 0 {
			t.Errorf("非法声明的迁移不应留记录，实际 %v", recorded)
		}
	})

	t.Run("down 与 run_down 同时出现", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		mustWriteFile(t, dir, "0001_conflict.json",
			`{"name":"conflict","ops":[{"up":"SELECT 1","down":"SELECT 1","run_down":"gj_mig_py_unused"}]}`)
		mustRecordApplied(t, db, "0001_conflict.json")
		rolled, err := Rollback(ctx, db, dir, 1)
		if err == nil || !strings.Contains(err.Error(), "同时声明了 down 与 run_down") ||
			!strings.Contains(err.Error(), "0001_conflict.json") {
			t.Fatalf("同时声明 down 与 run_down 应报错，得到 rolled=%v err=%v", rolled, err)
		}
		if len(rolled) != 0 {
			t.Errorf("非法声明的迁移不应被回退，实际 %v", rolled)
		}
		recorded, err := appliedMigrations(ctx, db.Pool)
		if err != nil {
			t.Fatalf("读已应用记录失败: %v", err)
		}
		if !recorded["0001_conflict.json"] {
			t.Errorf("回退失败时应保留已应用记录，实际 %v", recorded)
		}
	})
}

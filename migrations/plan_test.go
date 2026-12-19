package migrations

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestPlanIsReadOnlyAndIdempotent 覆盖 Plan 的只读与幂等：不建记录表、不执行迁移、
// 重复调用结果一致；全部应用后返回非 nil 空切片。
func TestPlanIsReadOnlyAndIdempotent(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	if _, err := WriteMigration(dir, "a", []Op{{Up: `CREATE TABLE gj_mig_plan_a (id bigint)`, Down: `DROP TABLE gj_mig_plan_a`}}); err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	if _, err := WriteMigration(dir, "b", []Op{{Up: `CREATE TABLE gj_mig_plan_b (id bigint)`, Down: `DROP TABLE gj_mig_plan_b`}}); err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	want := []string{"0001_a.json", "0002_b.json"}

	for i := 0; i < 2; i++ {
		got, err := Plan(ctx, db, dir)
		if err != nil {
			t.Fatalf("第 %d 次 Plan 失败: %v", i+1, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("第 %d 次 Plan = %v，期望 %v", i+1, got, want)
		}
	}

	// 只读：记录表没被建出来，迁移 SQL 也没执行。
	var tableAbsent bool
	if err := db.Pool.QueryRow(ctx, `SELECT to_regclass('gj_migrations') IS NULL`).Scan(&tableAbsent); err != nil {
		t.Fatalf("检查记录表是否存在失败: %v", err)
	}
	if !tableAbsent {
		t.Error("Plan 不应创建 gj_migrations 记录表")
	}
	snap := mustSnapshotFromDB(t, db)
	if _, ok := snap.Tables["gj_mig_plan_a"]; ok {
		t.Error("Plan 不应执行任何迁移 SQL")
	}

	// 全部应用后 Plan 返回非 nil 空切片。
	if _, err := Migrate(ctx, db, dir); err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	got, err := Plan(ctx, db, dir)
	if err != nil {
		t.Fatalf("迁移全部应用后 Plan 失败: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("全部应用后 Plan = %#v，期望非 nil 空切片", got)
	}
}

// TestPlanPropagatesErrors 覆盖 Plan 的错误传播：目录不存在、迁移文件损坏、读记录表失败。
func TestPlanPropagatesErrors(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })

	t.Run("目录不存在", func(t *testing.T) {
		if _, err := Plan(ctx, db, filepath.Join(t.TempDir(), "nope")); err == nil ||
			!strings.Contains(err.Error(), "migrations: 读取迁移目录") {
			t.Errorf("目录不存在时 Plan 应报读取目录失败，得到 %v", err)
		}
	})

	t.Run("迁移文件损坏", func(t *testing.T) {
		dir := t.TempDir()
		mustWriteFile(t, dir, "0001_broken.json", `{"name":"broken","ops":[`)
		if _, err := Plan(ctx, db, dir); err == nil ||
			!strings.Contains(err.Error(), "migrations: 解析迁移文件 0001_broken.json 失败") {
			t.Errorf("迁移文件损坏时 Plan 应报解析失败，得到 %v", err)
		}
	})

	t.Run("读记录表失败", func(t *testing.T) {
		resetTestDB(t, db)
		// 记录表换成「读到第二行就报错」的视图：错误码不是 42P01，必须原样上报。
		if _, err := db.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION gj_mig_plan_boom(i int) RETURNS text LANGUAGE plpgsql AS $$
BEGIN
  IF i > 1 THEN RAISE EXCEPTION 'gj_mig_plan_boom'; END IF;
  RETURN '0001_x.json';
END $$`); err != nil {
			t.Fatalf("建造错函数失败: %v", err)
		}
		t.Cleanup(func() {
			db.Pool.Exec(context.Background(), `DROP VIEW IF EXISTS gj_migrations CASCADE`)
			db.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS gj_mig_plan_boom(int)`)
		})
		if _, err := db.Pool.Exec(ctx,
			`CREATE VIEW gj_migrations AS SELECT gj_mig_plan_boom(i) AS name FROM generate_series(1,3) i`); err != nil {
			t.Fatalf("建视图失败: %v", err)
		}
		if _, err := Plan(ctx, db, t.TempDir()); err == nil ||
			!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") ||
			!strings.Contains(err.Error(), "gj_mig_plan_boom") {
			t.Errorf("读记录表失败时 Plan 应原样上报，得到 %v", err)
		}
	})
}

// TestAppliedMigrationsIfTable 用假 Execer 覆盖只读读取记录表的各类结果：
// 42P01（表不存在）视为空集合；其他数据库错误与非 PgError 错误原样上报；正常路径返回集合。
func TestAppliedMigrationsIfTable(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")

	// 记录表不存在（42P01）→ 视为空集合，不报错。
	got, err := appliedMigrationsIfTable(ctx, &gjMigFakeExecer{replies: []gjMigQueryReply{{
		match: matchAppliedSelect, queryErr: &pgconn.PgError{Code: "42P01"},
	}}})
	if err != nil {
		t.Fatalf("记录表不存在时不应报错: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("记录表不存在时应返回空集合，实际 %#v", got)
	}

	// 其他数据库错误原样上报。
	otherErr := &pgconn.PgError{Code: "42501", Message: "permission denied"}
	if _, err := appliedMigrationsIfTable(ctx, &gjMigFakeExecer{replies: []gjMigQueryReply{{
		match: matchAppliedSelect, queryErr: otherErr,
	}}}); err == nil || !errors.Is(err, otherErr) ||
		!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") {
		t.Errorf("非 42P01 的 PgError 应原样上报，得到 %v", err)
	}

	// 非 PgError 的错误同样原样上报。
	if _, err := appliedMigrationsIfTable(ctx, &gjMigFakeExecer{replies: []gjMigQueryReply{{
		match: matchAppliedSelect, queryErr: boom,
	}}}); err == nil || !errors.Is(err, boom) {
		t.Errorf("非 PgError 错误应原样上报，得到 %v", err)
	}

	// 正常路径：返回记录表里的集合。
	got, err = appliedMigrationsIfTable(ctx, &gjMigFakeExecer{replies: []gjMigQueryReply{{
		match: matchAppliedSelect, rows: [][]any{{"0001_a.json"}, {"0002_b.json"}},
	}}})
	if err != nil {
		t.Fatalf("正常路径不应报错: %v", err)
	}
	if len(got) != 2 || !got["0001_a.json"] || !got["0002_b.json"] {
		t.Errorf("已应用集合 = %v，期望两条记录", got)
	}
}

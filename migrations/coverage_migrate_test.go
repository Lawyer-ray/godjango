package migrations

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// matchAppliedSelect 是记录表查询在 SQL 里的可识别子串。
const matchAppliedSelect = "SELECT name FROM"

// requireNonRoot 跳过依赖文件权限的用例：root 会绕过权限检查，chmod 造不出 EACCES。
func requireNonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root 会绕过文件权限检查，无法用 chmod 制造 EACCES")
	}
}

// mustWriteFile 在 dir 下写一个文件（用于造损坏/非 JSON 的迁移文件）。
func mustWriteFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写文件 %s 失败: %v", path, err)
	}
	return path
}

// mustRecordApplied 直接往记录表里插一条已应用记录。
func mustRecordApplied(t *testing.T, db *orm.DB, name string) {
	t.Helper()
	if err := ensureMigrationsTable(context.Background(), db.Pool); err != nil {
		t.Fatalf("创建记录表失败: %v", err)
	}
	if _, err := db.Pool.Exec(context.Background(),
		`INSERT INTO "gj_migrations" (name) VALUES ($1)`, name); err != nil {
		t.Fatalf("写入已应用记录 %s 失败: %v", name, err)
	}
}

// TestEnsureMigrationsTableError 覆盖建记录表失败时的错误包装。
func TestEnsureMigrationsTableError(t *testing.T) {
	boom := errors.New("boom")
	e := &gjMigFakeExecer{execErr: boom}
	err := ensureMigrationsTable(context.Background(), e)
	if err == nil {
		t.Fatal("Exec 失败时应返回错误")
	}
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "migrations: 创建记录表 gj_migrations 失败") {
		t.Errorf("错误 = %v，期望包装原始错误并说明是建记录表失败", err)
	}
	if len(e.execSQL) != 1 || !strings.Contains(e.execSQL[0], `"gj_migrations"`) {
		t.Errorf("应只执行一次建表 SQL，实际: %v", e.execSQL)
	}
}

// TestWriteMigrationFilesystemErrors 覆盖写迁移文件时的三种文件系统错误：
// 建目录失败、扫目录失败（目录不可读）、写文件失败（目录不可写）。
func TestWriteMigrationFilesystemErrors(t *testing.T) {
	t.Run("建目录失败", func(t *testing.T) {
		base := t.TempDir()
		file := mustWriteFile(t, base, "afile", "x")
		// 目录的父级是普通文件 -> MkdirAll 失败
		if _, err := WriteMigration(filepath.Join(file, "sub"), "init", nil); err == nil ||
			!strings.Contains(err.Error(), "migrations: 创建目录") {
			t.Errorf("父级是普通文件时应报建目录失败，得到 %v", err)
		}
	})

	t.Run("扫目录失败", func(t *testing.T) {
		requireNonRoot(t)
		dir := filepath.Join(t.TempDir(), "unreadable")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatalf("chmod 失败: %v", err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o755) })
		if _, err := WriteMigration(dir, "init", nil); err == nil ||
			!strings.Contains(err.Error(), "migrations: 读取迁移目录") {
			t.Errorf("目录不可读时应报读取目录失败，得到 %v", err)
		}
	})

	t.Run("写文件失败", func(t *testing.T) {
		requireNonRoot(t)
		dir := filepath.Join(t.TempDir(), "readonly")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatalf("chmod 失败: %v", err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o755) })
		if _, err := WriteMigration(dir, "init", nil); err == nil ||
			!strings.Contains(err.Error(), "migrations: 写入迁移文件") {
			t.Errorf("目录不可写时应报写入失败，得到 %v", err)
		}
	})
}

// TestListMigrationFilesFiltersNonJSON 覆盖目录里混入子目录与非 .json 文件时的过滤。
func TestListMigrationFilesFiltersNonJSON(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, dir, "0002_b.json", `{"name":"b","ops":[]}`)
	mustWriteFile(t, dir, "0001_a.json", `{"name":"a","ops":[]}`)
	mustWriteFile(t, dir, "notes.txt", "忽略我")
	if err := os.Mkdir(filepath.Join(dir, "0003_dir.json"), 0o755); err != nil {
		t.Fatalf("建子目录失败: %v", err)
	}
	names, err := listMigrationFiles(dir)
	if err != nil {
		t.Fatalf("listMigrationFiles 失败: %v", err)
	}
	if len(names) != 2 || names[0] != "0001_a.json" || names[1] != "0002_b.json" {
		t.Errorf("迁移文件列表 = %v，期望 [0001_a.json 0002_b.json]（按文件名升序、过滤子目录与非 json）", names)
	}

	if _, err := listMigrationFiles(filepath.Join(dir, "nope")); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取迁移目录") {
		t.Errorf("目录不存在时应报读取目录失败，得到 %v", err)
	}
}

// TestMigrateMissingDir 覆盖迁移目录不存在时 Migrate 的错误。
func TestMigrateMissingDir(t *testing.T) {
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := filepath.Join(t.TempDir(), "nope")
	applied, err := Migrate(context.Background(), db, dir)
	if err == nil || !strings.Contains(err.Error(), "migrations: 读取迁移目录") {
		t.Fatalf("目录不存在时 Migrate 应报读取目录失败，得到 applied=%v err=%v", applied, err)
	}
	if applied != nil {
		t.Errorf("失败时 applied 应为 nil，实际 %v", applied)
	}
}

// TestMigrateAndRollbackWithBrokenSchema 用一个 search_path 指向不存在 schema 的连接池，
// 让 CREATE TABLE 报「no schema has been selected to create in」，
// 覆盖 Migrate / Rollback 第一步建记录表失败的分支。
func TestMigrateAndRollbackWithBrokenSchema(t *testing.T) {
	ctx := context.Background()
	sep := "&"
	if !strings.Contains(testDSN(), "?") {
		sep = "?"
	}
	dsn := testDSN() + sep + "options=-c%20search_path%3Dgj_mig_no_such_schema"
	db, err := orm.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	defer db.Close()

	if _, err := Migrate(ctx, db, t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "migrations: 创建记录表 gj_migrations 失败") {
		t.Errorf("Migrate 应因建记录表失败而报错，得到 %v", err)
	}
	if _, err := Rollback(ctx, db, t.TempDir(), 1); err == nil ||
		!strings.Contains(err.Error(), "migrations: 创建记录表 gj_migrations 失败") {
		t.Errorf("Rollback 应因建记录表失败而报错，得到 %v", err)
	}
}

// TestMigratePicksUpRecordTableErrors 用「已存在但结构不对的 gj_migrations 表」触发读记录表的错误：
// 缺 name 列 -> SELECT 失败；name 列是 point 类型 -> 扫描失败。
func TestMigratePicksUpRecordTableErrors(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	// 缺 name 列：CREATE TABLE IF NOT EXISTS 会跳过已存在的同名人造表，SELECT name 报错。
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE gj_migrations (other text)`); err != nil {
		t.Fatalf("造冲突记录表失败: %v", err)
	}
	if _, err := Migrate(ctx, db, dir); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") {
		t.Errorf("缺 name 列时 Migrate 应报读取失败，得到 %v", err)
	}
	if _, err := Rollback(ctx, db, dir, 1); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") {
		t.Errorf("缺 name 列时 Rollback 应报读取失败，得到 %v", err)
	}

	// name 列类型无法扫描成 string：SELECT 成功但 Scan 失败。
	resetTestDB(t, db)
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE gj_migrations (name point)`); err != nil {
		t.Fatalf("造 point 记录表失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gj_migrations (name) VALUES (point(1,2))`); err != nil {
		t.Fatalf("插入点记录失败: %v", err)
	}
	if _, err := Migrate(ctx, db, dir); err == nil ||
		!strings.Contains(err.Error(), "migrations: 扫描已应用迁移失败") {
		t.Errorf("name 列类型不匹配时 Migrate 应报扫描失败，得到 %v", err)
	}
	if _, err := Rollback(ctx, db, dir, 1); err == nil ||
		!strings.Contains(err.Error(), "migrations: 扫描已应用迁移失败") {
		t.Errorf("name 列类型不匹配时 Rollback 应报扫描失败，得到 %v", err)
	}
}

// TestAppliedReadInterrupted 用「查询结果流到一半就报错的视图」触发 rows.Err()：
// Migrate（经 appliedMigrations）与 Rollback 都必须把它报成读取失败。
func TestAppliedReadInterrupted(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })

	if _, err := db.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION gj_mig_cov_boom(i int) RETURNS text LANGUAGE plpgsql AS $$
BEGIN
  IF i > 1 THEN RAISE EXCEPTION 'gj_mig_cov_boom'; END IF;
  RETURN '0001_x.json';
END $$`); err != nil {
		t.Fatalf("建造错函数失败: %v", err)
	}
	t.Cleanup(func() {
		db.Pool.Exec(context.Background(), `DROP VIEW IF EXISTS gj_migrations CASCADE`)
		db.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS gj_mig_cov_boom(int)`)
	})
	// 视图第一行能读出来，第二行报错 -> 错误出现在 rows.Err() 而不是 Query。
	if _, err := db.Pool.Exec(ctx,
		`CREATE VIEW gj_migrations AS SELECT gj_mig_cov_boom(i) AS name FROM generate_series(1,3) i`); err != nil {
		t.Fatalf("建视图失败: %v", err)
	}

	if _, err := Migrate(ctx, db, t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") ||
		!strings.Contains(err.Error(), "gj_mig_cov_boom") {
		t.Errorf("Migrate 应报读取已应用迁移失败，得到 %v", err)
	}
	if _, err := Rollback(ctx, db, t.TempDir(), 1); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") ||
		!strings.Contains(err.Error(), "gj_mig_cov_boom") {
		t.Errorf("Rollback 应报读取已应用迁移失败，得到 %v", err)
	}
	if _, err := appliedMigrations(ctx, db.Pool); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取已应用迁移失败") {
		t.Errorf("appliedMigrations 应报读取失败，得到 %v", err)
	}
}

// TestAppliedMigrationsReadErrors 用假 Execer 逐个覆盖 appliedMigrations 的三种读结果失败。
func TestAppliedMigrationsReadErrors(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	cases := []struct {
		name    string
		reply   gjMigQueryReply
		wantMsg string
	}{
		{
			name:    "查询失败",
			reply:   gjMigQueryReply{match: matchAppliedSelect, queryErr: boom},
			wantMsg: "migrations: 读取已应用迁移失败",
		},
		{
			name:    "扫描失败",
			reply:   gjMigQueryReply{match: matchAppliedSelect, rows: [][]any{{"0001_a.json"}}, scanErr: boom},
			wantMsg: "migrations: 扫描已应用迁移失败",
		},
		{
			name:    "迭代失败",
			reply:   gjMigQueryReply{match: matchAppliedSelect, rows: [][]any{{"0001_a.json"}}, rowsErr: boom},
			wantMsg: "migrations: 读取已应用迁移失败",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := appliedMigrations(ctx, &gjMigFakeExecer{replies: []gjMigQueryReply{tc.reply}})
			if err == nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("错误 = %v，期望包含 %q 并保留原始原因", err, tc.wantMsg)
			}
			if got != nil {
				t.Errorf("失败时不应返回已应用集合，实际 %v", got)
			}
		})
	}

	// 正常路径：多条记录都要进集合
	got, err := appliedMigrations(ctx, &gjMigFakeExecer{replies: []gjMigQueryReply{
		{match: matchAppliedSelect, rows: [][]any{{"0001_a.json"}, {"0002_b.json"}}},
	}})
	if err != nil {
		t.Fatalf("正常路径不应报错: %v", err)
	}
	if len(got) != 2 || !got["0001_a.json"] || !got["0002_b.json"] {
		t.Errorf("已应用集合 = %v，期望两条记录", got)
	}
}

// TestMigrateCorruptMigrationFile 覆盖解析失败的迁移文件：Migrate 与 Rollback 都要报错。
func TestMigrateCorruptMigrationFile(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()
	mustWriteFile(t, dir, "0001_broken.json", `{"name":"broken","ops":[`)

	applied, err := Migrate(ctx, db, dir)
	if err == nil || !strings.Contains(err.Error(), "migrations: 解析迁移文件 0001_broken.json 失败") {
		t.Fatalf("损坏的迁移文件应报解析失败，得到 applied=%v err=%v", applied, err)
	}
	if len(applied) != 0 {
		t.Errorf("未应用任何迁移，applied 应为空，实际 %v", applied)
	}

	mustRecordApplied(t, db, "0001_broken.json")
	rolled, err := Rollback(ctx, db, dir, 1)
	if err == nil || !strings.Contains(err.Error(), "migrations: 解析迁移文件 0001_broken.json 失败") {
		t.Fatalf("Rollback 读损坏文件应报解析失败，得到 rolled=%v err=%v", rolled, err)
	}
	if len(rolled) != 0 {
		t.Errorf("未回退任何迁移，rolled 应为空，实际 %v", rolled)
	}
}

// TestRollbackMissingMigrationFile 覆盖「记录表里有、磁盘上没有」的迁移文件。
func TestRollbackMissingMigrationFile(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()
	mustRecordApplied(t, db, "0001_gone.json")

	rolled, err := Rollback(ctx, db, dir, 1)
	if err == nil || !strings.Contains(err.Error(), "migrations: 读取迁移文件 0001_gone.json 失败") {
		t.Fatalf("文件缺失时 Rollback 应报读取失败，得到 rolled=%v err=%v", rolled, err)
	}
	if len(rolled) != 0 {
		t.Errorf("未回退任何迁移，rolled 应为空，实际 %v", rolled)
	}
}

// TestMigrateSkipsEmptyUpSQL 覆盖 up SQL 为空（含纯空白）的 Op：跳过执行但仍记录为已应用。
func TestMigrateSkipsEmptyUpSQL(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()
	ops := []Op{
		{Up: "", Down: ""},
		{Up: "  \n\t ", Down: "SELECT 1"},
	}
	if _, err := WriteMigration(dir, "noop", ops); err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("空 up SQL 的迁移不应失败: %v", err)
	}
	if len(applied) != 1 || applied[0] != "0001_noop.json" {
		t.Fatalf("applied = %v，期望 [0001_noop.json]", applied)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if !recorded["0001_noop.json"] {
		t.Errorf("空 up SQL 的迁移也应写入记录表，实际 %v", recorded)
	}
}

// TestMigrateUpSQLErrors 覆盖 up SQL 执行失败与记录失败：事务必须整体回滚。
func TestMigrateUpSQLErrors(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)

	t.Run("up SQL 执行失败", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		ops := []Op{{Up: `CREATE TABLE gj_mig_never (id bigint)`, Down: `DROP TABLE gj_mig_never`}}
		ops = append(ops, Op{Up: `THIS IS NOT SQL`, Down: `SELECT 1`})
		if _, err := WriteMigration(dir, "bad", ops); err != nil {
			t.Fatalf("写迁移失败: %v", err)
		}
		applied, err := Migrate(ctx, db, dir)
		if err == nil || !strings.Contains(err.Error(), "执行 up SQL 失败") ||
			!strings.Contains(err.Error(), "THIS IS NOT SQL") {
			t.Fatalf("应报 up SQL 执行失败并带上 SQL，得到 applied=%v err=%v", applied, err)
		}
		if len(applied) != 0 {
			t.Errorf("失败的迁移不应出现在 applied 里，实际 %v", applied)
		}
		// 同事务里的前一条 DDL 必须一起回滚
		snap := mustSnapshotFromDB(t, db)
		if _, ok := snap.Tables["gj_mig_never"]; ok {
			t.Errorf("失败迁移里已执行的建表应随事务回滚")
		}
	})

	t.Run("记录失败", func(t *testing.T) {
		resetTestDB(t, db)
		if err := ensureMigrationsTable(ctx, db.Pool); err != nil {
			t.Fatalf("创建记录表失败: %v", err)
		}
		dir := t.TempDir()
		// up SQL 直接把记录表删掉 -> 随后的 INSERT 记录必然失败
		ops := []Op{{Up: `DROP TABLE "gj_migrations"`, Down: `SELECT 1`}}
		if _, err := WriteMigration(dir, "droptable", ops); err != nil {
			t.Fatalf("写迁移失败: %v", err)
		}
		applied, err := Migrate(ctx, db, dir)
		if err == nil || !strings.Contains(err.Error(), "记录失败") {
			t.Fatalf("记录表被删后应报记录失败，得到 applied=%v err=%v", applied, err)
		}
		if len(applied) != 0 {
			t.Errorf("失败的迁移不应出现在 applied 里，实际 %v", applied)
		}
		// 事务回滚：记录表还在，且没有写入本次迁移
		recorded, err := appliedMigrations(ctx, db.Pool)
		if err != nil {
			t.Fatalf("记录表应随事务回滚保留下来: %v", err)
		}
		if recorded["0001_droptable.json"] {
			t.Errorf("失败的迁移不应留记录，实际 %v", recorded)
		}
	})
}

// TestRollbackSkipsEmptyDownSQL 覆盖 down SQL 为空（含纯空白）的 Op：不执行但仍删除记录。
func TestRollbackSkipsEmptyDownSQL(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()
	ops := []Op{{Up: `SELECT 1`, Down: "  \t "}, {Up: `SELECT 1`, Down: ""}}
	if _, err := WriteMigration(dir, "noopdown", ops); err != nil {
		t.Fatalf("写迁移失败: %v", err)
	}
	mustRecordApplied(t, db, "0001_noopdown.json")

	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("空 down SQL 的回退不应失败: %v", err)
	}
	if len(rolled) != 1 || rolled[0] != "0001_noopdown.json" {
		t.Fatalf("rolled = %v，期望 [0001_noopdown.json]", rolled)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["0001_noopdown.json"] {
		t.Errorf("回退后记录应被删除，实际 %v", recorded)
	}
}

// TestRollbackDownSQLErrors 覆盖 down SQL 执行失败与删记录失败：单份迁移的事务必须整体回滚。
func TestRollbackDownSQLErrors(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)

	t.Run("down SQL 执行失败", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		ops := []Op{
			{Up: `SELECT 1`, Down: `CREATE TABLE gj_mig_rb (id bigint)`},
			{Up: `SELECT 1`, Down: `THIS IS NOT SQL`},
		}
		if _, err := WriteMigration(dir, "bad", ops); err != nil {
			t.Fatalf("写迁移失败: %v", err)
		}
		mustRecordApplied(t, db, "0001_bad.json")

		rolled, err := Rollback(ctx, db, dir, 1)
		if err == nil || !strings.Contains(err.Error(), "执行 down SQL 失败") ||
			!strings.Contains(err.Error(), "THIS IS NOT SQL") {
			t.Fatalf("应报 down SQL 执行失败并带上 SQL，得到 rolled=%v err=%v", rolled, err)
		}
		if len(rolled) != 0 {
			t.Errorf("失败的回退不应出现在 rolled 里，实际 %v", rolled)
		}
		// 逆序执行的第二条失败 -> 第一条的 DDL 必须回滚，记录也必须保留
		snap := mustSnapshotFromDB(t, db)
		if _, ok := snap.Tables["gj_mig_rb"]; ok {
			t.Errorf("失败回退里已执行的建表应随事务回滚")
		}
		recorded, err := appliedMigrations(ctx, db.Pool)
		if err != nil {
			t.Fatalf("读已应用记录失败: %v", err)
		}
		if !recorded["0001_bad.json"] {
			t.Errorf("回退失败时应保留已应用记录，实际 %v", recorded)
		}
	})

	t.Run("删记录失败", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		// down SQL 直接把记录表删掉 -> 随后的 DELETE 必然失败
		ops := []Op{{Up: `SELECT 1`, Down: `DROP TABLE "gj_migrations"`}}
		if _, err := WriteMigration(dir, "droptable", ops); err != nil {
			t.Fatalf("写迁移失败: %v", err)
		}
		mustRecordApplied(t, db, "0001_droptable.json")

		rolled, err := Rollback(ctx, db, dir, 1)
		if err == nil || !strings.Contains(err.Error(), "删除记录失败") {
			t.Fatalf("记录表被删后应报删除记录失败，得到 rolled=%v err=%v", rolled, err)
		}
		if len(rolled) != 0 {
			t.Errorf("失败的回退不应出现在 rolled 里，实际 %v", rolled)
		}
		recorded, err := appliedMigrations(ctx, db.Pool)
		if err != nil {
			t.Fatalf("记录表应随事务回滚保留下来: %v", err)
		}
		if !recorded["0001_droptable.json"] {
			t.Errorf("回退失败时应保留已应用记录，实际 %v", recorded)
		}
	})
}

// TestRollbackOrdersBySequenceNumber 验证回退顺序按序号而不是文件名字符串：
// 序号到 5 位时 "10000_x" 字符串序排在 "9999_x" 前面，但序号更大，
// 必须先回退 10000_x（steps=1 只能回退它）。
func TestRollbackOrdersBySequenceNumber(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	dir := t.TempDir()
	mustRecordApplied(t, db, "9999_old.json")
	mustRecordApplied(t, db, "10000_new.json")
	mustWriteFile(t, dir, "9999_old.json", `{"name":"old","ops":[{"up":"SELECT 1","down":"SELECT 1"}]}`)
	mustWriteFile(t, dir, "10000_new.json", `{"name":"new","ops":[{"up":"SELECT 1","down":"SELECT 1"}]}`)

	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	if len(rolled) != 1 || rolled[0] != "10000_new.json" {
		t.Fatalf("steps=1 应回退序号最大的 10000_new.json，实际 %v", rolled)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["10000_new.json"] || !recorded["9999_old.json"] {
		t.Errorf("应只删掉 10000_new.json 的记录，实际 %v", recorded)
	}
}

// TestMigrationSeqParsing 覆盖 migrationSeq 的边界：无下划线、非数字序号都返回 0。
func TestMigrationSeqParsing(t *testing.T) {
	cases := map[string]int{
		"0001_init.json":   1,
		"10000_big.json":   10000,
		"init.json":        0, // 没有下划线
		"abc_x.json":       0, // 下划线前不是数字
		"_leading.json":    0, // 空序号
		"0007_multi_part":  7,
		"-3_negative.json": -3, // 负号也能被 Atoi 解析
	}
	for name, want := range cases {
		if got := migrationSeq(name); got != want {
			t.Errorf("migrationSeq(%q) = %d，期望 %d", name, got, want)
		}
	}
}

// TestNextSeqEdgeCases 覆盖 nextSeq 扫描目录的边界：
// 目录读不了、非 json、子目录、无下划线、非数字序号都要被安全地跳过。
func TestNextSeqEdgeCases(t *testing.T) {
	if _, err := nextSeq(filepath.Join(t.TempDir(), "nope")); err == nil ||
		!strings.Contains(err.Error(), "migrations: 读取迁移目录") {
		t.Errorf("目录不存在时 nextSeq 应报错，得到 %v", err)
	}

	dir := t.TempDir()
	mustWriteFile(t, dir, "0003_a.json", `{}`)
	mustWriteFile(t, dir, "0007_b.json", `{}`)
	mustWriteFile(t, dir, "nodash.json", `{}`) // 无下划线 -> 跳过
	mustWriteFile(t, dir, "abc_c.json", `{}`)  // 非数字序号 -> 跳过
	mustWriteFile(t, dir, "9999_d.txt", `忽略`)  // 非 json -> 跳过
	if err := os.Mkdir(filepath.Join(dir, "0009_dir.json"), 0o755); err != nil {
		t.Fatalf("建子目录失败: %v", err)
	}
	seq, err := nextSeq(dir)
	if err != nil {
		t.Fatalf("nextSeq 失败: %v", err)
	}
	if seq != 8 {
		t.Errorf("nextSeq = %d，期望 8（忽略子目录、非 json 与无法解析的文件名）", seq)
	}

	// 重复序号：取最大值 +1，不会因为重复而调整
	dup := t.TempDir()
	mustWriteFile(t, dup, "0001_a.json", `{}`)
	mustWriteFile(t, dup, "0001_b.json", `{}`)
	if seq, err := nextSeq(dup); err != nil || seq != 2 {
		t.Errorf("重复序号时 nextSeq = (%d, %v)，期望 (2, nil)", seq, err)
	}

	// WriteMigration 复用 nextSeq：新文件序号接在已有最大值之后
	path, err := WriteMigration(dir, "e", nil)
	if err != nil {
		t.Fatalf("WriteMigration 失败: %v", err)
	}
	if base := filepath.Base(path); base != "0008_e.json" {
		t.Errorf("新迁移文件名 = %q，期望 0008_e.json", base)
	}
}

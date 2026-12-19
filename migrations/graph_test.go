package migrations

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestTopoSortStableOrder 覆盖稳定拓扑排序：平级（或同时可按）的迁移保持传入顺序，
// 不在 names 里的依赖（外部已满足）被忽略。
func TestTopoSortStableOrder(t *testing.T) {
	names := []string{"0001_a.json", "0002_b.json", "0003_c.json", "0004_d.json"}
	deps := map[string][]string{
		"0002_b.json": {"0001_a.json"},
		"0003_c.json": {"0002_b.json"},
		"0004_d.json": {"0001_a.json", "9999_ghost.json"},
	}
	got, err := topoSort(names, deps)
	if err != nil {
		t.Fatalf("topoSort 失败: %v", err)
	}
	if !reflect.DeepEqual(got, names) {
		t.Errorf("topoSort = %v，期望保持文件名顺序 %v", got, names)
	}

	// 依赖的文件名排在后面：被依赖者必须先出，且一旦可应用就按文件名最小优先。
	names = []string{"0001_child.json", "0002_parent.json", "0003_free.json"}
	deps = map[string][]string{"0001_child.json": {"0002_parent.json"}}
	got, err = topoSort(names, deps)
	if err != nil {
		t.Fatalf("topoSort 失败: %v", err)
	}
	want := []string{"0002_parent.json", "0001_child.json", "0003_free.json"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("topoSort = %v，期望 %v（parent 先于 child，child 可与 free 同时可应用时按文件名）", got, want)
	}

	// 空输入。
	if got, err := topoSort(nil, nil); err != nil || len(got) != 0 {
		t.Errorf("空输入 topoSort = (%v, %v)，期望 ([] , nil)", got, err)
	}
}

// TestTopoSortCycle 覆盖循环依赖（两两成环、自依赖）报错，且错误信息列出环上的迁移；
// 与环无关的迁移仍按文件名顺序被排到前面。
func TestTopoSortCycle(t *testing.T) {
	names := []string{"0001_a.json", "0002_b.json", "0003_c.json"}
	deps := map[string][]string{
		"0002_b.json": {"0003_c.json"},
		"0003_c.json": {"0002_b.json"},
	}
	got, err := topoSort(names, deps)
	if err == nil || !strings.Contains(err.Error(), "迁移依赖存在循环") ||
		!strings.Contains(err.Error(), "0002_b.json") || !strings.Contains(err.Error(), "0003_c.json") {
		t.Fatalf("成环应报错并列出环上迁移，得到 %v err=%v", got, err)
	}
	if strings.Contains(err.Error(), "0001_a.json") {
		t.Errorf("错误信息不应把环外的 0001_a.json 算作环上成员: %v", err)
	}

	// 自依赖同样是循环。
	if _, err := topoSort([]string{"0001_self.json"}, map[string][]string{
		"0001_self.json": {"0001_self.json"},
	}); err == nil || !strings.Contains(err.Error(), "迁移依赖存在循环") {
		t.Errorf("自依赖应报循环错误，得到 %v", err)
	}
}

// TestWriteMigrationWithDepsWritesDependencies 覆盖带依赖的写入 API：
// 写出 dependencies 字段、保持顺序；不带依赖的旧 WriteMigration 不写该字段。
func TestWriteMigrationWithDepsWritesDependencies(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteMigrationWithDeps(dir, "child", []Op{{Up: "SELECT 1", Down: "SELECT 1"}}, "0001_base.json")
	if err != nil {
		t.Fatalf("WriteMigrationWithDeps 失败: %v", err)
	}
	if base := filepath.Base(path); base != "0001_child.json" {
		t.Fatalf("迁移文件名 = %q，期望 0001_child.json", base)
	}
	mf, err := readMigration(dir, filepath.Base(path))
	if err != nil {
		t.Fatalf("读回迁移失败: %v", err)
	}
	if !reflect.DeepEqual(mf.Dependencies, []string{"0001_base.json"}) {
		t.Errorf("Dependencies = %v，期望 [0001_base.json]", mf.Dependencies)
	}

	// 多个依赖保持传入顺序。
	if _, err := WriteMigrationWithDeps(dir, "multi", nil, "0001_child.json", "0002_other.json"); err != nil {
		t.Fatalf("WriteMigrationWithDeps 多依赖失败: %v", err)
	}
	mf, err = readMigration(dir, "0002_multi.json")
	if err != nil {
		t.Fatalf("读回多依赖迁移失败: %v", err)
	}
	if !reflect.DeepEqual(mf.Dependencies, []string{"0001_child.json", "0002_other.json"}) {
		t.Errorf("多依赖 Dependencies = %v，期望保持传入顺序", mf.Dependencies)
	}

	// 不传依赖时与原 WriteMigration 一致：JSON 里不出现 dependencies 字段。
	plainPath, err := WriteMigration(dir, "plain", []Op{{Up: "SELECT 1"}})
	if err != nil {
		t.Fatalf("WriteMigration 失败: %v", err)
	}
	data, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatalf("读取迁移文件失败: %v", err)
	}
	if strings.Contains(string(data), "dependencies") {
		t.Errorf("无依赖时不应写出 dependencies 字段:\n%s", data)
	}
	mf, err = readMigration(dir, filepath.Base(plainPath))
	if err != nil {
		t.Fatalf("读回无依赖迁移失败: %v", err)
	}
	if len(mf.Dependencies) != 0 {
		t.Errorf("无依赖迁移读回的 Dependencies = %v，期望为空", mf.Dependencies)
	}

	// 不传依赖的 WriteMigrationWithDeps 也不写 dependencies 字段。
	noDepsPath, err := WriteMigrationWithDeps(dir, "nodeps", nil)
	if err != nil {
		t.Fatalf("WriteMigrationWithDeps 不带依赖失败: %v", err)
	}
	mf, err = readMigration(dir, filepath.Base(noDepsPath))
	if err != nil {
		t.Fatalf("读回不带依赖的迁移失败: %v", err)
	}
	if len(mf.Dependencies) != 0 {
		t.Errorf("不带依赖时 Dependencies = %v，期望为空", mf.Dependencies)
	}

	// 非法名字同样被拒绝。
	if _, err := WriteMigrationWithDeps(dir, "", nil, "0001_base.json"); err == nil ||
		!strings.Contains(err.Error(), "迁移名") {
		t.Errorf("空迁移名应被拒绝，得到 %v", err)
	}
}

// TestMigrationDependencyChainOrder 在真实 PG 上验证乱序文件名下按依赖顺序应用与回退：
// 0001_child.json 依赖 0002_parent.json，且 child 建表带外键引用 parent，
// 顺序错了 CREATE TABLE 会直接失败。
func TestMigrationDependencyChainOrder(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	mustWriteFile(t, dir, "0001_child.json", `{
  "name": "child",
  "ops": [{"up": "CREATE TABLE gj_mig_child (id bigint PRIMARY KEY, parent_id bigint REFERENCES gj_mig_parent (id))", "down": "DROP TABLE gj_mig_child"}],
  "dependencies": ["0002_parent.json"]
}`)
	mustWriteFile(t, dir, "0002_parent.json", `{
  "name": "parent",
  "ops": [{"up": "CREATE TABLE gj_mig_parent (id bigint PRIMARY KEY)", "down": "DROP TABLE gj_mig_parent"}]
}`)

	want := []string{"0002_parent.json", "0001_child.json"}
	planned, err := Plan(ctx, db, dir)
	if err != nil {
		t.Fatalf("Plan 失败: %v", err)
	}
	if !reflect.DeepEqual(planned, want) {
		t.Fatalf("Plan = %v，期望 %v", planned, want)
	}
	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	if !reflect.DeepEqual(applied, want) {
		t.Fatalf("Migrate 应用顺序 = %v，期望 %v（依赖优先）", applied, want)
	}
	snap := mustSnapshotFromDB(t, db)
	for _, tbl := range []string{"gj_mig_parent", "gj_mig_child"} {
		if _, ok := snap.Tables[tbl]; !ok {
			t.Errorf("Migrate 后缺少表 %s", tbl)
		}
	}

	// steps=1 必须回退拓扑序最后的 child，不能先删被依赖的 parent。
	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	if !reflect.DeepEqual(rolled, []string{"0001_child.json"}) {
		t.Fatalf("steps=1 回退顺序 = %v，期望 [0001_child.json]", rolled)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if recorded["0001_child.json"] || !recorded["0002_parent.json"] {
		t.Errorf("只应删掉 child 的记录，实际 %v", recorded)
	}

	// 重新应用（依赖已在记录表里）后全部回退：逆拓扑序 child -> parent。
	if _, err := Migrate(ctx, db, dir); err != nil {
		t.Fatalf("重新 Migrate 失败: %v", err)
	}
	rolled, err = Rollback(ctx, db, dir, 10)
	if err != nil {
		t.Fatalf("全部回退失败: %v", err)
	}
	if !reflect.DeepEqual(rolled, []string{"0001_child.json", "0002_parent.json"}) {
		t.Fatalf("全部回退顺序 = %v，期望 [0001_child.json 0002_parent.json]", rolled)
	}
	recorded, err = appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if len(recorded) != 0 {
		t.Errorf("全部回退后记录应为空，实际 %v", recorded)
	}
}

// TestDependencyFromWriteMigrationWithDeps 覆盖通过写文件 API 声明的依赖 0001 <- 0002：
// 依赖与文件名顺序一致时照常按拓扑序应用与回退（先退依赖者 child）。
func TestDependencyFromWriteMigrationWithDeps(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	if _, err := WriteMigrationWithDeps(dir, "base", []Op{{
		Up:   `CREATE TABLE gj_mig_dep_base (id bigint PRIMARY KEY)`,
		Down: `DROP TABLE gj_mig_dep_base`,
	}}); err != nil {
		t.Fatalf("写 base 迁移失败: %v", err)
	}
	if _, err := WriteMigrationWithDeps(dir, "child", []Op{{
		Up:   `ALTER TABLE gj_mig_dep_base ADD COLUMN note text`,
		Down: `ALTER TABLE gj_mig_dep_base DROP COLUMN note`,
	}}, "0001_base.json"); err != nil {
		t.Fatalf("写 child 迁移失败: %v", err)
	}

	want := []string{"0001_base.json", "0002_child.json"}
	if planned, err := Plan(ctx, db, dir); err != nil || !reflect.DeepEqual(planned, want) {
		t.Fatalf("Plan = (%v, %v)，期望 %v", planned, err, want)
	}
	if applied, err := Migrate(ctx, db, dir); err != nil || !reflect.DeepEqual(applied, want) {
		t.Fatalf("Migrate = (%v, %v)，期望 %v", applied, err, want)
	}
	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil || !reflect.DeepEqual(rolled, []string{"0002_child.json"}) {
		t.Fatalf("Rollback = (%v, %v)，期望 [0002_child.json]", rolled, err)
	}
}

// TestMigrationMissingDependency 覆盖依赖缺失（既不在目录里也未应用）：
// Plan 与 Migrate 都报错且不应用任何迁移；依赖已在记录表里时视为满足。
func TestMigrationMissingDependency(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	mustWriteFile(t, dir, "0001_needs_ghost.json",
		`{"name":"needs_ghost","ops":[{"up":"CREATE TABLE gj_mig_ghost (id bigint)","down":"DROP TABLE gj_mig_ghost"}],"dependencies":["0009_ghost.json"]}`)

	wantErr := "迁移 0001_needs_ghost.json 依赖的 0009_ghost.json 既不在迁移目录里也未应用"
	if _, err := Plan(ctx, db, dir); err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Errorf("Plan 应报依赖缺失，得到 %v", err)
	}
	applied, err := Migrate(ctx, db, dir)
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("Migrate 应报依赖缺失，得到 applied=%v err=%v", applied, err)
	}
	if len(applied) != 0 {
		t.Errorf("依赖缺失时不应应用任何迁移，实际 %v", applied)
	}
	snap := mustSnapshotFromDB(t, db)
	if _, ok := snap.Tables["gj_mig_ghost"]; ok {
		t.Error("依赖缺失时不应执行任何 SQL")
	}

	// 依赖已在记录表里（目录里没有它的文件）视为满足。
	mustRecordApplied(t, db, "0009_ghost.json")
	if planned, err := Plan(ctx, db, dir); err != nil ||
		!reflect.DeepEqual(planned, []string{"0001_needs_ghost.json"}) {
		t.Errorf("依赖已应用时 Plan = (%v, %v)，期望 [0001_needs_ghost.json]", planned, err)
	}
	if applied, err := Migrate(ctx, db, dir); err != nil ||
		!reflect.DeepEqual(applied, []string{"0001_needs_ghost.json"}) {
		t.Fatalf("依赖已应用时 Migrate = (%v, %v)，期望 [0001_needs_ghost.json]", applied, err)
	}
}

// TestMigrationDependencyCycle 覆盖循环依赖（两两成环、自依赖）：
// Plan / Migrate 都报错且不应用任何迁移。
func TestMigrationDependencyCycle(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })

	t.Run("两两成环", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		mustWriteFile(t, dir, "0001_a.json",
			`{"name":"a","ops":[{"up":"SELECT 1"}],"dependencies":["0002_b.json"]}`)
		mustWriteFile(t, dir, "0002_b.json",
			`{"name":"b","ops":[{"up":"SELECT 1"}],"dependencies":["0001_a.json"]}`)
		mustWriteFile(t, dir, "0003_free.json", `{"name":"free","ops":[{"up":"SELECT 1"}]}`)

		if _, err := Plan(ctx, db, dir); err == nil ||
			!strings.Contains(err.Error(), "迁移依赖存在循环") ||
			!strings.Contains(err.Error(), "0001_a.json") {
			t.Errorf("Plan 应报循环依赖，得到 %v", err)
		}
		applied, err := Migrate(ctx, db, dir)
		if err == nil || !strings.Contains(err.Error(), "迁移依赖存在循环") {
			t.Fatalf("Migrate 应报循环依赖，得到 applied=%v err=%v", applied, err)
		}
		if len(applied) != 0 {
			t.Errorf("成环时不应应用任何迁移（包括环外迁移），实际 %v", applied)
		}
		recorded, err := appliedMigrations(ctx, db.Pool)
		if err != nil {
			t.Fatalf("读已应用记录失败: %v", err)
		}
		if len(recorded) != 0 {
			t.Errorf("成环时不应留下任何记录，实际 %v", recorded)
		}
	})

	t.Run("自依赖", func(t *testing.T) {
		resetTestDB(t, db)
		dir := t.TempDir()
		mustWriteFile(t, dir, "0001_self.json",
			`{"name":"self","ops":[],"dependencies":["0001_self.json"]}`)
		if _, err := Plan(ctx, db, dir); err == nil || !strings.Contains(err.Error(), "循环") {
			t.Errorf("Plan 应报自依赖循环，得到 %v", err)
		}
		if _, err := Migrate(ctx, db, dir); err == nil || !strings.Contains(err.Error(), "循环") {
			t.Errorf("Migrate 应报自依赖循环，得到 %v", err)
		}
	})
}

// TestRollbackDependencyCycle 覆盖已应用记录之间成环时 Rollback 报错且不动任何记录。
func TestRollbackDependencyCycle(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	mustWriteFile(t, dir, "0001_a.json",
		`{"name":"a","ops":[{"up":"SELECT 1","down":"SELECT 1"}],"dependencies":["0002_b.json"]}`)
	mustWriteFile(t, dir, "0002_b.json",
		`{"name":"b","ops":[{"up":"SELECT 1","down":"SELECT 1"}],"dependencies":["0001_a.json"]}`)
	mustRecordApplied(t, db, "0001_a.json")
	mustRecordApplied(t, db, "0002_b.json")

	rolled, err := Rollback(ctx, db, dir, 1)
	if err == nil || !strings.Contains(err.Error(), "迁移依赖存在循环") {
		t.Fatalf("已应用迁移成环时 Rollback 应报错，得到 rolled=%v err=%v", rolled, err)
	}
	if len(rolled) != 0 {
		t.Errorf("成环时不应回退任何迁移，实际 %v", rolled)
	}
	recorded, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		t.Fatalf("读已应用记录失败: %v", err)
	}
	if !recorded["0001_a.json"] || !recorded["0002_b.json"] {
		t.Errorf("成环报错后应保留全部记录，实际 %v", recorded)
	}
}

// TestRollbackSameSeqOrdersByFilename 覆盖序号相同的已应用迁移：
// 拓扑排序的基础顺序按文件名升序，回退时即文件名降序（先退字母靠后的）。
func TestRollbackSameSeqOrdersByFilename(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	for _, name := range []string{"0001_a.json", "0001_b.json", "0001_c.json"} {
		mustWriteFile(t, dir, name, `{"name":"x","ops":[{"up":"SELECT 1","down":"SELECT 1"}]}`)
		mustRecordApplied(t, db, name)
	}
	rolled, err := Rollback(ctx, db, dir, 1)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	if !reflect.DeepEqual(rolled, []string{"0001_c.json"}) {
		t.Fatalf("同序号 steps=1 应回退文件名最大的 0001_c.json，实际 %v", rolled)
	}
}

// TestOldFormatFilesKeepFilenameOrder 覆盖旧格式文件（没有 dependencies 字段）：
// 仍按文件名顺序应用，回退按序号降序。
func TestOldFormatFilesKeepFilenameOrder(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	resetTestDB(t, db)
	t.Cleanup(func() { resetTestDB(t, db) })
	dir := t.TempDir()

	mustWriteFile(t, dir, "0001_first.json",
		`{"name":"first","ops":[{"up":"CREATE TABLE gj_mig_first (id bigint)","down":"DROP TABLE gj_mig_first"}]}`)
	mustWriteFile(t, dir, "0002_second.json",
		`{"name":"second","ops":[{"up":"ALTER TABLE gj_mig_first ADD COLUMN note text","down":"ALTER TABLE gj_mig_first DROP COLUMN note"}]}`)
	mustWriteFile(t, dir, "0003_third.json",
		`{"name":"third","ops":[{"up":"ALTER TABLE gj_mig_first ADD COLUMN extra text","down":"ALTER TABLE gj_mig_first DROP COLUMN extra"}]}`)

	want := []string{"0001_first.json", "0002_second.json", "0003_third.json"}
	if planned, err := Plan(ctx, db, dir); err != nil || !reflect.DeepEqual(planned, want) {
		t.Fatalf("Plan = (%v, %v)，期望 %v", planned, err, want)
	}
	applied, err := Migrate(ctx, db, dir)
	if err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	if !reflect.DeepEqual(applied, want) {
		t.Fatalf("旧格式迁移应用顺序 = %v，期望文件名顺序 %v", applied, want)
	}
	rolled, err := Rollback(ctx, db, dir, 2)
	if err != nil {
		t.Fatalf("Rollback 失败: %v", err)
	}
	wantRolled := []string{"0003_third.json", "0002_second.json"}
	if !reflect.DeepEqual(rolled, wantRolled) {
		t.Fatalf("旧格式迁移回退顺序 = %v，期望 %v", rolled, wantRolled)
	}
}

package migrations

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// mustRegisterPython 注册一个数据迁移函数，并在用例结束时注销，避免污染其他用例。
func mustRegisterPython(t *testing.T, name string, fn PythonFunc) {
	t.Helper()
	RegisterPython(name, fn)
	t.Cleanup(func() { RegisterPython(name, nil) })
}

// TestRegisterPythonSemantics 覆盖注册表语义：重名覆盖（后注册者生效）与 nil 注销。
func TestRegisterPythonSemantics(t *testing.T) {
	const name = "gj_mig_py_semantics"
	t.Cleanup(func() { RegisterPython(name, nil) })

	var calls []string
	RegisterPython(name, func(context.Context, orm.Execer) error {
		calls = append(calls, "first")
		return nil
	})
	got, ok := lookupPython(name)
	if !ok {
		t.Fatal("注册后应能查到函数")
	}
	if err := got(context.Background(), nil); err != nil {
		t.Fatalf("调用注册函数失败: %v", err)
	}

	// 重名注册：后注册的函数生效。
	RegisterPython(name, func(context.Context, orm.Execer) error {
		calls = append(calls, "second")
		return nil
	})
	got, ok = lookupPython(name)
	if !ok {
		t.Fatal("覆盖注册后应仍能查到函数")
	}
	if err := got(context.Background(), nil); err != nil {
		t.Fatalf("调用覆盖后的函数失败: %v", err)
	}
	if len(calls) != 2 || calls[0] != "first" || calls[1] != "second" {
		t.Errorf("调用顺序 = %v，期望 [first second]（重名覆盖）", calls)
	}

	// fn 为 nil 表示注销。
	RegisterPython(name, nil)
	if _, ok := lookupPython(name); ok {
		t.Error("RegisterPython(name, nil) 应注销该名字")
	}
}

// TestRegisterPythonConcurrent 并发注册/查询/注销，配合 -race 验证注册表并发安全。
func TestRegisterPythonConcurrent(t *testing.T) {
	const shared = "gj_mig_py_shared"
	t.Cleanup(func() { RegisterPython(shared, nil) })

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("gj_mig_py_conc_%d", i)
			for j := 0; j < 50; j++ {
				RegisterPython(name, func(context.Context, orm.Execer) error { return nil })
				if _, ok := lookupPython(name); !ok {
					t.Errorf("并发场景下刚注册的函数 %s 应能查到", name)
				}
				RegisterPython(shared, func(context.Context, orm.Execer) error { return nil })
				RegisterPython(name, nil)
			}
		}(i)
	}
	wg.Wait()
}

// TestWriteDataMigrationWritesJSON 覆盖数据迁移文件的写出：序号沿用 nextSeq、
// run_up/run_down 字段写入、run_down 为空时省略该字段、非法迁移名被拒绝。
func TestWriteDataMigrationWritesJSON(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteDataMigration(dir, "seed", "gj_mig_py_seed", "gj_mig_py_clear")
	if err != nil {
		t.Fatalf("写数据迁移失败: %v", err)
	}
	if base := filepath.Base(path); base != "0001_seed.json" {
		t.Fatalf("数据迁移文件名 = %q，期望 0001_seed.json", base)
	}
	mf, err := readMigration(dir, filepath.Base(path))
	if err != nil {
		t.Fatalf("读回数据迁移失败: %v", err)
	}
	if mf.Name != "seed" || len(mf.Ops) != 1 {
		t.Fatalf("数据迁移内容 = %+v，期望 name=seed 且 1 个 Op", mf)
	}
	if op := mf.Ops[0]; op.RunUp != "gj_mig_py_seed" || op.RunDown != "gj_mig_py_clear" ||
		op.Up != "" || op.Down != "" {
		t.Errorf("数据迁移 Op = %+v，期望只有 RunUp/RunDown", op)
	}

	// 不可逆数据迁移：run_down 为空时不写该字段（omitempty），旧字段 up/down 仍保留。
	path2, err := WriteDataMigration(dir, "irreversible", "gj_mig_py_seed", "")
	if err != nil {
		t.Fatalf("写不可逆数据迁移失败: %v", err)
	}
	if base := filepath.Base(path2); base != "0002_irreversible.json" {
		t.Fatalf("第二个数据迁移文件名 = %q，期望 0002_irreversible.json", base)
	}
	data, err := os.ReadFile(path2)
	if err != nil {
		t.Fatalf("读取迁移文件失败: %v", err)
	}
	if strings.Contains(string(data), "run_down") {
		t.Errorf("runDown 为空时不应写出 run_down 字段:\n%s", data)
	}
	if !strings.Contains(string(data), `"run_up": "gj_mig_py_seed"`) {
		t.Errorf("JSON 应包含 run_up 字段:\n%s", data)
	}
	mf2, err := readMigration(dir, filepath.Base(path2))
	if err != nil {
		t.Fatalf("读回不可逆数据迁移失败: %v", err)
	}
	if mf2.Ops[0].RunDown != "" {
		t.Errorf("runDown 应为空，实际 %q", mf2.Ops[0].RunDown)
	}

	// 非法名字与 WriteMigration 一样被拒绝。
	if _, err := WriteDataMigration(dir, "bad/name", "f", ""); err == nil ||
		!strings.Contains(err.Error(), "迁移名") {
		t.Errorf("含路径分隔符的数据迁移名应被拒绝，得到 %v", err)
	}
}

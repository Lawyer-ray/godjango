package migrations

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Lawyer-ray/godjango/orm"
)

// PythonFunc 是数据迁移函数（等价 Django 的 RunPython）：Migrate / Rollback 在
// 该份迁移的事务内调用它，tx 就是这份迁移的事务句柄；函数返回错误会让整份迁移
// 的事务回滚（同事务里已执行的 SQL 与数据变更一起撤销），记录表也不留记录。
type PythonFunc = func(ctx context.Context, tx orm.Execer) error

// pythonRegistry 保存数据迁移函数名到实现的映射，由 mu 保证并发安全。
var pythonRegistry = struct {
	mu  sync.RWMutex
	fns map[string]PythonFunc
}{fns: map[string]PythonFunc{}}

// RegisterPython 把数据迁移函数以 name 注册到进程内注册表；迁移 JSON 的
// run_up / run_down 字段引用这个名字。并发安全。同名重复注册会覆盖旧函数
// （后注册者生效），fn 传 nil 表示注销该名字。
func RegisterPython(name string, fn PythonFunc) {
	pythonRegistry.mu.Lock()
	defer pythonRegistry.mu.Unlock()
	if fn == nil {
		delete(pythonRegistry.fns, name)
		return
	}
	pythonRegistry.fns[name] = fn
}

// lookupPython 按名字查已注册的数据迁移函数；未注册返回 false。
func lookupPython(name string) (PythonFunc, bool) {
	pythonRegistry.mu.RLock()
	defer pythonRegistry.mu.RUnlock()
	fn, ok := pythonRegistry.fns[name]
	return fn, ok
}

// WriteDataMigration 写出数据迁移文件 dir/<seq>_<name>.json，seq 沿用 nextSeq 机制。
// runUp / runDown 是通过 RegisterPython 注册的函数名；runDown 为空表示该迁移不可逆，
// Rollback 时对应操作会被跳过（与 down SQL 为空的行为一致），但仍删除已应用记录。
// 返回写出的文件路径。
func WriteDataMigration(dir, name, runUp, runDown string) (string, error) {
	return writeMigrationFile(dir, MigrationFile{
		Name: name,
		Ops:  []Op{{RunUp: runUp, RunDown: runDown}},
	})
}

// applyOp 在迁移事务 tx 内执行一个 Op 的正向（up 侧）操作：
// Up 是 SQL，RunUp 是已注册的数据迁移函数名；两者都声明是非法迁移，
// 两者都为空则跳过（不执行任何东西，整份迁移仍会被记录为已应用）。
func applyOp(ctx context.Context, tx orm.Execer, migration string, op Op) error {
	hasSQL := strings.TrimSpace(op.Up) != ""
	hasPython := strings.TrimSpace(op.RunUp) != ""
	if hasSQL && hasPython {
		return fmt.Errorf("迁移 %s 的 Op 同时声明了 up 与 run_up，只能二选一", migration)
	}
	if !hasSQL && !hasPython {
		return nil
	}
	if hasSQL {
		if _, err := tx.Exec(ctx, op.Up); err != nil {
			return fmt.Errorf("迁移 %s 执行 up SQL 失败: %w\nSQL: %s", migration, err, op.Up)
		}
		return nil
	}
	return execPython(ctx, tx, migration, op.RunUp)
}

// rollbackOp 在迁移事务 tx 内执行一个 Op 的回退（down 侧）操作：
// Down 是 SQL，RunDown 是已注册的数据迁移函数名；两者都声明是非法迁移，
// 两者都为空则跳过（与现有「down 为空跳过」语义一致，记录仍会被删除）。
func rollbackOp(ctx context.Context, tx orm.Execer, migration string, op Op) error {
	hasSQL := strings.TrimSpace(op.Down) != ""
	hasPython := strings.TrimSpace(op.RunDown) != ""
	if hasSQL && hasPython {
		return fmt.Errorf("迁移 %s 的 Op 同时声明了 down 与 run_down，只能二选一", migration)
	}
	if hasSQL {
		if _, err := tx.Exec(ctx, op.Down); err != nil {
			return fmt.Errorf("迁移 %s 执行 down SQL 失败: %w\nSQL: %s", migration, err, op.Down)
		}
		return nil
	}
	if hasPython {
		return execPython(ctx, tx, migration, op.RunDown)
	}
	return nil
}

// execPython 查出名字对应的数据迁移函数并在事务 tx 内调用它。
func execPython(ctx context.Context, tx orm.Execer, migration, funcName string) error {
	fn, ok := lookupPython(funcName)
	if !ok {
		return fmt.Errorf("迁移 %s 引用的数据迁移函数 %q 未注册（请先调用 RegisterPython）", migration, funcName)
	}
	if err := fn(ctx, tx); err != nil {
		return fmt.Errorf("迁移 %s 执行数据迁移函数 %q 失败: %w", migration, funcName, err)
	}
	return nil
}

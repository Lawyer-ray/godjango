// Package migrations 实现 godjango 的迁移系统：把 ORM 模型（或数据库现状）拍成快照，
// 用 Diff 得出可逆的 SQL 操作序列，写成 migrations/<seq>_<name>.json 文件，
// 再用 Migrate / Rollback 按依赖拓扑序（无依赖关系时即文件名顺序）应用与回退；
// 数据迁移（RunPython 等价）通过 RegisterPython 注册 Go 函数，由迁移 JSON 的
// run_up / run_down 字段引用。
package migrations

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Lawyer-ray/godjango/orm"
)

// MigrationsTable 是记录已应用迁移的表名；快照读取时会排除它。
const MigrationsTable = "gj_migrations"

// MigrationFile 是迁移 JSON 文件的内容。
// Dependencies 是依赖的迁移文件名（如 "0001_init.json"），它们必须已应用或在
// 同一批待应用迁移里；旧文件没有该字段时视为无依赖，按文件名顺序应用。
type MigrationFile struct {
	Name         string   `json:"name"`
	Ops          []Op     `json:"ops"`
	Dependencies []string `json:"dependencies,omitempty"`
}

// ensureMigrationsTable 建好记录表（幂等）。
func ensureMigrationsTable(ctx context.Context, e orm.Execer) error {
	sql := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
  name text PRIMARY KEY,
  applied_at timestamptz NOT NULL DEFAULT now()
)`, orm.QuoteIdent(MigrationsTable))
	if _, err := e.Exec(ctx, sql); err != nil {
		return fmt.Errorf("migrations: 创建记录表 %s 失败: %w", MigrationsTable, err)
	}
	return nil
}

// writeMigrationFile 把 mf 写成 dir/<seq>_<name>.json，seq 取目录内现有最大序号 +1。
// 返回写出的文件路径。
func writeMigrationFile(dir string, mf MigrationFile) (string, error) {
	if mf.Name == "" || strings.ContainsAny(mf.Name, `/\`) {
		return "", fmt.Errorf("migrations: 迁移名 %q 不合法（不能为空或含路径分隔符）", mf.Name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("migrations: 创建目录 %s 失败: %w", dir, err)
	}
	seq, err := nextSeq(dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%04d_%s.json", seq, mf.Name))
	// MigrationFile 只有字符串与字符串列表字段，JSON 序列化不会失败（没有不可编码的类型，也不可能循环）。
	data, _ := json.MarshalIndent(mf, "", "  ")
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return "", fmt.Errorf("migrations: 写入迁移文件 %s 失败: %w", path, err)
	}
	return path, nil
}

// WriteMigration 把操作序列写成 dir/<seq>_<name>.json，seq 取目录内现有最大序号 +1。
// 返回写出的文件路径。
func WriteMigration(dir, name string, ops []Op) (string, error) {
	return writeMigrationFile(dir, MigrationFile{Name: name, Ops: ops})
}

// WriteMigrationWithDeps 与 WriteMigration 相同，但额外在文件里记录依赖的迁移文件名
// （如 "0001_init.json"）；Migrate / Plan 会按依赖拓扑序应用，Plan 也会返回该顺序。
func WriteMigrationWithDeps(dir, name string, ops []Op, deps ...string) (string, error) {
	mf := MigrationFile{Name: name, Ops: ops}
	if len(deps) > 0 {
		mf.Dependencies = append([]string(nil), deps...)
	}
	return writeMigrationFile(dir, mf)
}

// Migrate 按依赖拓扑序应用 dir 内所有未应用的迁移，返回本次实际应用的迁移文件名（按应用顺序）。
// 未声明依赖的迁移之间保持文件名升序（稳定拓扑排序）；依赖缺失或循环依赖直接报错，
// 且不会应用任何迁移。每份迁移在单个事务内执行全部 up 操作（up SQL 或 run_up
// 数据迁移函数）并写入记录表；已应用过的直接跳过（幂等）。
func Migrate(ctx context.Context, db *orm.DB, dir string) ([]string, error) {
	names, err := listMigrationFiles(dir)
	if err != nil {
		return nil, err
	}
	if err := ensureMigrationsTable(ctx, db.Pool); err != nil {
		return nil, err
	}
	applied, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		return nil, err
	}
	ordered, files, err := planPending(dir, names, applied)
	if err != nil {
		return nil, err
	}

	out := []string{}
	for _, name := range ordered {
		mf := files[name]
		applyErr := db.Transaction(ctx, func(tx orm.Execer) error {
			for _, op := range mf.Ops {
				if err := applyOp(ctx, tx, name, op); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx,
				fmt.Sprintf("INSERT INTO %s (name) VALUES ($1)", orm.QuoteIdent(MigrationsTable)), name)
			if err != nil {
				return fmt.Errorf("迁移 %s 记录失败: %w", name, err)
			}
			return nil
		})
		if applyErr != nil {
			return out, applyErr
		}
		out = append(out, name)
	}
	return out, nil
}

// Rollback 回退最近 steps 份已应用的迁移：每份迁移在各自的事务内逆序执行 down 操作
// （down SQL 或 run_down 数据迁移函数）并删除记录（条数到哪止，前面已回退的保留——
// 单事务会因一条失败回退全部）。
//
// 回退顺序是「依赖拓扑序的逆序」，保证不会先回退被后续迁移依赖的迁移；同层互不依赖的
// 迁移按序号降序（文件名是 <seq>_<name>.json，按序号而非字符串排序，
// 避免序号到 5 位时 "10000_x" 与 "9999_x" 的字符串序出错）。
// steps 超出已应用数量时回退全部已应用迁移（保持既有 steps 语义：不报错）。
// 构造依赖图需要读取全部已应用迁移文件，文件缺失或损坏时直接报错。
// 返回本次回退的迁移文件名（按回退顺序）。
func Rollback(ctx context.Context, db *orm.DB, dir string, steps int) ([]string, error) {
	if steps <= 0 {
		return nil, nil
	}
	if err := ensureMigrationsTable(ctx, db.Pool); err != nil {
		return nil, err
	}
	applied, err := appliedMigrations(ctx, db.Pool)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(applied))
	for name := range applied {
		names = append(names, name)
	}
	// 拓扑排序的基础顺序按序号升序（同序号按文件名升序），反转后即序号降序。
	sort.Slice(names, func(i, j int) bool {
		si, sj := migrationSeq(names[i]), migrationSeq(names[j])
		if si != sj {
			return si < sj
		}
		return names[i] < names[j]
	})
	files := make(map[string]*MigrationFile, len(names))
	deps := make(map[string][]string, len(names))
	for _, name := range names {
		mf, err := readMigration(dir, name)
		if err != nil {
			return nil, err
		}
		files[name] = mf
		deps[name] = mf.Dependencies
	}
	ordered, err := topoSort(names, deps)
	if err != nil {
		return nil, err
	}
	// 按拓扑序的逆序回退：先回退拓扑序里最后一份。
	for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
		ordered[i], ordered[j] = ordered[j], ordered[i]
	}
	if len(ordered) > steps {
		ordered = ordered[:steps]
	}

	out := []string{}
	for _, name := range ordered {
		mf := files[name]
		rollbackErr := db.Transaction(ctx, func(tx orm.Execer) error {
			// 一份迁移内的操作按写入顺序的逆序回退
			for i := len(mf.Ops) - 1; i >= 0; i-- {
				if err := rollbackOp(ctx, tx, name, mf.Ops[i]); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx,
				fmt.Sprintf("DELETE FROM %s WHERE name = $1", orm.QuoteIdent(MigrationsTable)), name)
			if err != nil {
				return fmt.Errorf("迁移 %s 删除记录失败: %w", name, err)
			}
			return nil
		})
		if rollbackErr != nil {
			return out, rollbackErr
		}
		out = append(out, name)
	}
	return out, nil
}

// listMigrationFiles 返回目录内所有迁移文件的基本名（按文件名升序）。
func listMigrationFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取迁移目录 %s 失败: %w", dir, err)
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

// readMigration 读取并解析一份迁移文件。
func readMigration(dir, fileName string) (*MigrationFile, error) {
	data, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取迁移文件 %s 失败: %w", fileName, err)
	}
	var mf MigrationFile
	if err := json.Unmarshal(data, &mf); err != nil {
		return nil, fmt.Errorf("migrations: 解析迁移文件 %s 失败: %w", fileName, err)
	}
	return &mf, nil
}

// appliedMigrations 返回记录表里的迁移文件名集合。
func appliedMigrations(ctx context.Context, e orm.Execer) (map[string]bool, error) {
	rows, err := e.Query(ctx, fmt.Sprintf("SELECT name FROM %s", orm.QuoteIdent(MigrationsTable)))
	if err != nil {
		return nil, fmt.Errorf("migrations: 读取已应用迁移失败: %w", err)
	}
	defer rows.Close()

	applied := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("migrations: 扫描已应用迁移失败: %w", err)
		}
		applied[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrations: 读取已应用迁移失败: %w", err)
	}
	return applied, nil
}

// migrationSeq 从 <seq>_<name>.json 之类的文件名里抽出序号；无序号返回 0。
func migrationSeq(name string) int {
	seqText, _, ok := strings.Cut(name, "_")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(seqText)
	if err != nil {
		return 0
	}
	return n
}

// nextSeq 扫描目录里 <seq>_<name>.json 形式的文件名，返回下一个可用序号。
func nextSeq(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("migrations: 读取迁移目录 %s 失败: %w", dir, err)
	}
	max := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		seqText, _, ok := strings.Cut(e.Name(), "_")
		if !ok {
			continue
		}
		seq, err := strconv.Atoi(seqText)
		if err != nil {
			continue
		}
		if seq > max {
			max = seq
		}
	}
	return max + 1, nil
}

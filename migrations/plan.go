package migrations

import (
	"context"
	"errors"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/jackc/pgx/v5/pgconn"
)

// Plan 返回按依赖拓扑序将应用的未应用迁移文件名（与 Migrate 的应用顺序一致）。
// 只读：不执行迁移、不建记录表、不改库，重复调用结果一致（幂等）。
// 依赖缺失、循环依赖、迁移文件读取/解析失败同样报错。
func Plan(ctx context.Context, db *orm.DB, dir string) ([]string, error) {
	names, err := listMigrationFiles(dir)
	if err != nil {
		return nil, err
	}
	applied, err := appliedMigrationsIfTable(ctx, db.Pool)
	if err != nil {
		return nil, err
	}
	ordered, _, err := planPending(dir, names, applied)
	if err != nil {
		return nil, err
	}
	return ordered, nil
}

// appliedMigrationsIfTable 读取已应用迁移集合；记录表还不存在时返回空集合
// （Plan 是只读的，不能为了读记录去建表）。其余数据库错误照常返回。
func appliedMigrationsIfTable(ctx context.Context, e orm.Execer) (map[string]bool, error) {
	applied, err := appliedMigrations(ctx, e)
	if err == nil {
		return applied, nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		return map[string]bool{}, nil
	}
	return nil, err
}

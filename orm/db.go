package orm

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB 是 godjango 的数据库句柄：持有连接池 + 模型注册表。
// 与 Django 的 connection/connections 对应。
//
// 注册表用 RWMutex 保护：NewQuerySet/Create 等每次调用都会 Register，
// 并发查询（例如 httptest 多请求）会并发进入，无锁会触发 data race。
type DB struct {
	Pool    *pgxpool.Pool
	DSN     string
	mu      sync.RWMutex
	models  []*Meta
	byTable map[string]*Meta
}

// Open 建立连接池并 ping 一次。
func Open(ctx context.Context, dsn string) (*DB, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("orm: 创建连接池失败: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("orm: ping 失败: %w", err)
	}
	return &DB{Pool: pool, DSN: dsn, byTable: map[string]*Meta{}}, nil
}

// Close 关闭连接池。
func (db *DB) Close() { db.Pool.Close() }

// Register 注册一个模型的元数据（供迁移与 Admin 等使用）。
func (db *DB) Register(m *Meta) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if _, ok := db.byTable[m.Table]; ok {
		return
	}
	db.models = append(db.models, m)
	db.byTable[m.Table] = m
}

// Models 返回已注册模型（按注册顺序的副本）。
func (db *DB) Models() []*Meta {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return append([]*Meta(nil), db.models...)
}

// MetaByTable 按表名取元数据。
func (db *DB) MetaByTable(table string) *Meta {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.byTable[table]
}

// Execer 是 *pgxpool.Pool 与 pgx.Tx 的公共子集，方便把查询放进事务。
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// TransactionOptions 是事务选项。
type TransactionOptions struct {
	ReadOnly     bool
	Isolation    pgx.TxIsoLevel
	SelectForUpd bool
}

// Transaction 在一个事务中执行 fn；fn 返回错误时回滚，否则提交。
// 用法：db.Transaction(ctx, func(tx Execer) error { ... })
func (db *DB) Transaction(ctx context.Context, fn func(tx Execer) error, opts ...TransactionOptions) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("orm: 开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(opts) > 0 {
		o := opts[0]
		if o.ReadOnly || o.Isolation != "" {
			iso := o.Isolation
			if iso == "" {
				iso = pgx.ReadCommitted
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET TRANSACTION ISOLATION LEVEL %s", iso)); err != nil {
				return fmt.Errorf("orm: 设置隔离级别失败: %w", err)
			}
			if o.ReadOnly {
				if _, err := tx.Exec(ctx, "SET TRANSACTION READ ONLY"); err != nil {
					return fmt.Errorf("orm: 设置只读事务失败: %w", err)
				}
			}
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("orm: 提交事务失败: %w", err)
	}
	return nil
}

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
// 读写分离：Pool 是主（写）池，ReadPool 可选——非空时只读查询（QuerySet 的
// All/Count/Exists/Get/Values/Aggregate 等）走 ReadPool，写操作与事务始终走 Pool。
//
// 注册表用 RWMutex 保护：NewQuerySet/Create 等每次调用都会 Register，
// 并发查询（例如 httptest 多请求）会并发进入，无锁会触发 data race。
type DB struct {
	Pool     *pgxpool.Pool // 主（写）池；事务也用它
	ReadPool *pgxpool.Pool // 可选读池；非空时只读查询走它
	DSN      string
	mu       sync.RWMutex
	models   []*Meta
	byTable  map[string]*Meta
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

// OpenReadWrite 建立读写分离的连接池：写池 + 可选读池（readDSN 为空表示不分离）。
// 只读查询走读池；写、DDL 与 Transaction 永远走写池（读写分离不保证事务内一致性，
// 需要读你写的结果时请在事务里用 WithExec(tx)）。
// readDSN 非空就建独立读池（即使与 writeDSN 相同也分开建池，方便读写分别调池大小）。
func OpenReadWrite(ctx context.Context, writeDSN, readDSN string) (*DB, error) {
	db, err := Open(ctx, writeDSN)
	if err != nil {
		return nil, err
	}
	if readDSN == "" {
		return db, nil
	}
	readPool, err := pgxpool.New(ctx, readDSN)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("orm: 创建读池失败: %w", err)
	}
	if err := readPool.Ping(ctx); err != nil {
		readPool.Close()
		db.Close()
		return nil, fmt.Errorf("orm: 读池 ping 失败: %w", err)
	}
	db.ReadPool = readPool
	return db, nil
}

// Close 关闭连接池（包括读池）。
func (db *DB) Close() {
	if db.ReadPool != nil {
		db.ReadPool.Close()
	}
	db.Pool.Close()
}

// reader 返回只读查询应使用的池：有读池用读池，否则用主池。
func (db *DB) reader() *pgxpool.Pool {
	if db.ReadPool != nil {
		return db.ReadPool
	}
	return db.Pool
}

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

// txKey 是存当前事务句柄的 context key。
type txKey struct{}

// txFrom 从 ctx 取事务句柄（存在则说明处在 TransactionCtx 内）。
func txFrom(ctx context.Context) (Execer, bool) {
	if ctx == nil {
		return nil, false
	}
	tx, ok := ctx.Value(txKey{}).(Execer)
	return tx, ok
}

// readExecer 返回只读查询应使用的 Execer：上下文里的事务 > 读池 > 主池。
func (db *DB) readExecer(ctx context.Context) Execer {
	if tx, ok := txFrom(ctx); ok {
		return tx
	}
	return db.reader()
}

// writeExecer 返回写操作应使用的 Execer：上下文里的事务 > 主池。
func (db *DB) writeExecer(ctx context.Context) Execer {
	if tx, ok := txFrom(ctx); ok {
		return tx
	}
	return db.Pool
}

// TransactionCtx 与 Transaction 相同，但会向 fn 传入一个绑定了事务的 ctx：
// 在 fn 内直接调用 orm.Create(ctx, db, ...)、orm.NewQuerySet[T](db)...All(ctx)
// 就会自动落在同一个事务里（无需手动 WithExec / CreateWith）。
//
// 用法：db.TransactionCtx(ctx, func(ctx context.Context) error { ... })
func (db *DB) TransactionCtx(ctx context.Context, fn func(ctx context.Context) error, opts ...TransactionOptions) error {
	var txOpts pgx.TxOptions
	if len(opts) > 0 {
		o := opts[0]
		txOpts.IsoLevel = o.Isolation
		if o.ReadOnly {
			txOpts.AccessMode = pgx.ReadOnly
		}
	}
	tx, err := db.Pool.BeginTx(ctx, txOpts)
	if err != nil {
		return fmt.Errorf("orm: 开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(context.WithValue(ctx, txKey{}, tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("orm: 提交事务失败: %w", err)
	}
	return nil
}

// TransactionOptions 是事务选项。
//
// 隔离级别与只读通过 pgx.TxOptions 传给 BeginTx（由驱动拼协议），
// 不用字符串拼接 SQL——避免把 pgx.TxIsoLevel 这种具名 string 当注入面。
type TransactionOptions struct {
	ReadOnly  bool
	Isolation pgx.TxIsoLevel
}

// Transaction 在一个事务中执行 fn；fn 返回错误时回滚，否则提交。
// 用法：db.Transaction(ctx, func(tx Execer) error { ... })
func (db *DB) Transaction(ctx context.Context, fn func(tx Execer) error, opts ...TransactionOptions) error {
	var txOpts pgx.TxOptions
	if len(opts) > 0 {
		o := opts[0]
		txOpts.IsoLevel = o.Isolation
		if o.ReadOnly {
			txOpts.AccessMode = pgx.ReadOnly
		}
	}
	tx, err := db.Pool.BeginTx(ctx, txOpts)
	if err != nil {
		return fmt.Errorf("orm: 开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("orm: 提交事务失败: %w", err)
	}
	return nil
}

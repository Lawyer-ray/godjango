// Package jobs 实现 godjango 的异步任务队列：任务持久化在 PostgreSQL 的 gj_jobs 表，
// worker 用 FOR UPDATE SKIP LOCKED 领取并执行，支持失败重试（指数退避）、
// 唯一键幂等入队与分钟级 cron 定时入队。
package jobs

import (
	"context"
	"fmt"

	"github.com/Lawyer-ray/godjango/orm"
)

// 任务状态取值（gj_jobs.status）。
const (
	StatusPending = "pending"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

// createJobsTableSQL 是 gj_jobs 的建表语句（gj_ 前缀与 orm 的模型表保持一致）。
// locked_at 是 running 状态的租约时间：worker 崩溃后超时未刷新即可被回收重领。
const createJobsTableSQL = `
CREATE TABLE IF NOT EXISTS gj_jobs (
	id           bigserial PRIMARY KEY,
	task         text NOT NULL,
	payload      jsonb,
	status       text NOT NULL DEFAULT 'pending',
	run_at       timestamptz NOT NULL DEFAULT now(),
	attempts     int NOT NULL DEFAULT 0,
	max_attempts int NOT NULL DEFAULT 3,
	unique_key   text,
	last_error   text,
	locked_at    timestamptz,
	created_at   timestamptz DEFAULT now(),
	updated_at   timestamptz DEFAULT now()
)`

// migrateJobsTableSQL 是向后兼容的在线升级（旧表没有 locked_at 时补上）。
const migrateJobsTableSQL = `
ALTER TABLE gj_jobs ADD COLUMN IF NOT EXISTS locked_at timestamptz`

// createUniqueKeyIndexSQL 建唯一部分索引：只有非 NULL 的 unique_key 参与唯一约束，
// 这样普通任务（unique_key 为 NULL）不会被去重。
const createUniqueKeyIndexSQL = `
CREATE UNIQUE INDEX IF NOT EXISTS gj_jobs_unique_key_idx
	ON gj_jobs (unique_key) WHERE unique_key IS NOT NULL`

// createPendingIndexSQL 建 pending 部分索引：worker 每轮只领取 pending 行，
// 没有部分索引时 ORDER BY id LIMIT 1 会随着历史 done/failed 行累积线性变慢。
const createPendingIndexSQL = `
CREATE INDEX IF NOT EXISTS gj_jobs_pending_idx
	ON gj_jobs (id) WHERE status = 'pending'`

// EnsureTable 幂等创建 gj_jobs 表、租约列与索引；可传 *pgxpool.Pool（orm.DB.Pool）或事务。
func EnsureTable(ctx context.Context, e orm.Execer) error {
	if _, err := e.Exec(ctx, createJobsTableSQL); err != nil {
		return fmt.Errorf("jobs: 创建 gj_jobs 表失败: %w", err)
	}
	if _, err := e.Exec(ctx, migrateJobsTableSQL); err != nil {
		return fmt.Errorf("jobs: 升级 gj_jobs 表（locked_at）失败: %w", err)
	}
	if _, err := e.Exec(ctx, createUniqueKeyIndexSQL); err != nil {
		return fmt.Errorf("jobs: 创建 gj_jobs 唯一键索引失败: %w", err)
	}
	if _, err := e.Exec(ctx, createPendingIndexSQL); err != nil {
		return fmt.Errorf("jobs: 创建 gj_jobs pending 索引失败: %w", err)
	}
	return nil
}

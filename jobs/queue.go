package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Lawyer-ray/godjango/orm"
)

const (
	// defaultMaxAttempts 是未指定 WithMaxAttempts 时的最大尝试次数。
	defaultMaxAttempts = 3
	// defaultBackoffBase 是重试退避基数：第 n 次失败后延迟 base*2^n。
	defaultBackoffBase = 100 * time.Millisecond
	// maxBackoff 是退避上限，避免 2 的幂把 run_at 推到极远的未来。
	maxBackoff = time.Hour
	// defaultPollInterval 是 Run 循环在没有可处理任务时的轮询间隔。
	defaultPollInterval = 100 * time.Millisecond
)

// Handler 是任务处理函数；payload 是入队时 JSON 序列化后的原始字节（入队 nil 时为 nil）。
type Handler func(ctx context.Context, payload []byte) error

// Queue 是任务队列：注册 handler、入队、领取并执行任务。
// 请用 New 创建；Register/SetBackoff/Schedule/Enqueue/Run 都可由多个 goroutine 并发调用。
type Queue struct {
	db *orm.DB

	mu           sync.RWMutex
	handlers     map[string]Handler
	schedules    []scheduleSpec
	backoffBase  time.Duration
	pollInterval time.Duration
	logger       *log.Logger
	// now 是调度计算用的时钟；nil 时用 time.Now。仅内部/测试用。
	now func() time.Time
}

// SetLogger 替换调度/执行时的错误日志输出；nil 表示退回 log.Default()。
func (q *Queue) SetLogger(l *log.Logger) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.logger = l
}

// logf 输出一条错误日志（不影响主流程；未设 logger 时用标准库默认）。
func (q *Queue) logf(format string, args ...any) {
	q.mu.RLock()
	l := q.logger
	q.mu.RUnlock()
	if l == nil {
		l = log.Default()
	}
	l.Printf(format, args...)
}

// New 基于给定数据库创建队列；默认退避基数 100ms、轮询间隔 100ms。
func New(db *orm.DB) *Queue {
	return &Queue{
		db:           db,
		handlers:     make(map[string]Handler),
		backoffBase:  defaultBackoffBase,
		pollInterval: defaultPollInterval,
		now:          time.Now,
	}
}

// nowTime 返回当前时间（可被测试注入假时钟）。
func (q *Queue) nowTime() time.Time {
	if q.now != nil {
		return q.now()
	}
	return time.Now()
}

// Register 注册任务的 handler；同一个 task 重复注册会覆盖旧 handler。
func (q *Queue) Register(task string, h Handler) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.handlers[task] = h
}

// SetBackoff 设置重试退避基数（第 n 次失败后延迟 base*2^n）；base <= 0 表示使用默认 100ms。
func (q *Queue) SetBackoff(base time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.backoffBase = base
}

// enqueueOpts 是 Enqueue 的可选参数。
type enqueueOpts struct {
	runAt       time.Time
	maxAttempts int
	uniqueKey   string
}

// EnqueueOption 修改 Enqueue 的可选参数。
type EnqueueOption func(*enqueueOpts)

// WithRunAt 指定任务最早可被领取的时间（默认 now()）。
func WithRunAt(t time.Time) EnqueueOption {
	return func(o *enqueueOpts) { o.runAt = t }
}

// WithMaxAttempts 指定最大尝试次数（默认 3）。
func WithMaxAttempts(n int) EnqueueOption {
	return func(o *enqueueOpts) { o.maxAttempts = n }
}

// WithUniqueKey 指定幂等键：相同 unique_key 的任务只会存在一条。
func WithUniqueKey(k string) EnqueueOption {
	return func(o *enqueueOpts) { o.uniqueKey = k }
}

// Enqueue 入队一个任务，返回任务 id 与是否新建。
// 指定了 WithUniqueKey 且已有相同键的任务时，幂等返回已存在任务的 id 与 false，不报错。
func (q *Queue) Enqueue(ctx context.Context, task string, payload any, opts ...EnqueueOption) (int64, bool, error) {
	if task == "" {
		return 0, false, errors.New("jobs: task 不能为空")
	}
	o := enqueueOpts{maxAttempts: defaultMaxAttempts}
	for _, opt := range opts {
		opt(&o)
	}
	if o.maxAttempts <= 0 {
		o.maxAttempts = defaultMaxAttempts
	}

	// payload 为 nil 时存 NULL jsonb；json.RawMessage 会被 json.Marshal 原样输出。
	var payloadJSON []byte
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, false, fmt.Errorf("jobs: 序列化 payload 失败: %w", err)
		}
		payloadJSON = b
	}
	var runAt *time.Time
	if !o.runAt.IsZero() {
		t := o.runAt
		runAt = &t
	}
	var uniqueKey *string
	if o.uniqueKey != "" {
		k := o.uniqueKey
		uniqueKey = &k
	}

	var id int64
	if uniqueKey == nil {
		// 无唯一键的任务不需要 ON CONFLICT：写上它反而会在索引未建（未跑 EnsureTable）
		// 时报 42P10，连普通 Enqueue 一起挂。
		err := q.db.Pool.QueryRow(ctx, `
			INSERT INTO gj_jobs (task, payload, run_at, max_attempts)
			VALUES ($1, $2::jsonb, COALESCE($3, now()), $4)
			RETURNING id`,
			task, payloadJSON, runAt, o.maxAttempts).Scan(&id)
		if err != nil {
			return 0, false, fmt.Errorf("jobs: 入队失败: %w", err)
		}
		return id, true, nil
	}

	// 唯一键冲突时 ON CONFLICT DO NOTHING 不返回行，此时再查已存在的 id。
	err := q.db.Pool.QueryRow(ctx, `
		INSERT INTO gj_jobs (task, payload, run_at, max_attempts, unique_key)
		VALUES ($1, $2::jsonb, COALESCE($3, now()), $4, $5)
		ON CONFLICT (unique_key) WHERE unique_key IS NOT NULL DO NOTHING
		RETURNING id`,
		task, payloadJSON, runAt, o.maxAttempts, uniqueKey).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("jobs: 入队失败: %w", err)
	}

	// 走到这里只可能是唯一键冲突。
	if err := q.db.Pool.QueryRow(ctx,
		`SELECT id FROM gj_jobs WHERE unique_key = $1`, *uniqueKey).Scan(&id); err != nil {
		return 0, false, fmt.Errorf("jobs: 查询唯一键已存在任务失败: %w", err)
	}
	return id, false, nil
}

// job 是领取出来的一条任务快照。
type job struct {
	id          int64
	task        string
	payload     []byte
	attempts    int
	maxAttempts int
}

// RunOnce 领取并处理至多一条到期任务；返回是否真的处理了一条。
// 没有到期任务时返回 (false, nil)；handler 失败不算 RunOnce 的错误（记在 gj_jobs 上）。
func (q *Queue) RunOnce(ctx context.Context) (bool, error) {
	j, ok, err := q.claim(ctx)
	if err != nil || !ok {
		return false, err
	}
	// handler 在事务外执行：避免长事务一直持有行锁与连接，
	// 也让 handler 自己的数据库操作（可能就用同一个连接池）不被事务阻塞。
	herr := q.execHandler(ctx, j)
	// 回写用 WithoutCancel + 超时：优雅退出时 ctx 会在 handler 内被取消，
	// 若直接复用已取消的 ctx，markDone/markFailed 必定失败、任务永久卡在 running。
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if herr != nil {
		if err := q.markFailed(writeCtx, j, herr); err != nil {
			return true, err
		}
		return true, nil
	}
	if err := q.markDone(writeCtx, j); err != nil {
		return true, err
	}
	return true, nil
}

// staleLease 是 running 任务的租约上限：超过这么久没有完成（worker 崩溃/被杀）
// 的任务会被重新领取，避免永久卡在 running。
const staleLease = 5 * time.Minute

// claim 在一个事务里用 FOR UPDATE SKIP LOCKED 领取一条到期任务并置为 running。
// SKIP LOCKED 保证多个 worker 并发领取时不会拿到同一条任务；
// 同时回收超过租约仍未完成的 running 任务（worker 崩溃后的自救）。
func (q *Queue) claim(ctx context.Context) (*job, bool, error) {
	var j job
	found := false
	err := q.db.Transaction(ctx, func(tx orm.Execer) error {
		err := tx.QueryRow(ctx, `
			SELECT id, task, payload, attempts, max_attempts
			FROM gj_jobs
			WHERE (status = 'pending' AND run_at <= now())
			   OR (status = 'running' AND locked_at IS NOT NULL
			       AND locked_at < now() - ($1::double precision * interval '1 second'))
			ORDER BY id
			FOR UPDATE SKIP LOCKED
			LIMIT 1`, staleLease.Seconds()).Scan(&j.id, &j.task, &j.payload, &j.attempts, &j.maxAttempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("jobs: 领取任务失败: %w", err)
		}
		found = true
		if _, err := tx.Exec(ctx,
			`UPDATE gj_jobs SET status = 'running', locked_at = now(), updated_at = now() WHERE id = $1`, j.id); err != nil {
			return fmt.Errorf("jobs: 置 running 失败: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	return &j, true, nil
}

// execHandler 取出 handler 并执行；未注册与 panic 都转成普通错误走失败重试流程。
func (q *Queue) execHandler(ctx context.Context, j *job) (err error) {
	q.mu.RLock()
	h := q.handlers[j.task]
	q.mu.RUnlock()
	if h == nil {
		return fmt.Errorf("jobs: 任务未注册 handler: %s", j.task)
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("jobs: handler panic: %v", r)
		}
	}()
	return h(ctx, j.payload)
}

// markDone 把任务置为 done 并清空 last_error。
func (q *Queue) markDone(ctx context.Context, j *job) error {
	if _, err := q.db.Pool.Exec(ctx,
		`UPDATE gj_jobs SET status = 'done', last_error = NULL, updated_at = now() WHERE id = $1`,
		j.id); err != nil {
		return fmt.Errorf("jobs: 置 done 失败: %w", err)
	}
	return nil
}

// markFailed 记录失败：attempts+1，达到 max_attempts 置 failed，
// 否则回到 pending 并把 run_at 推到 now()+退避时间。
func (q *Queue) markFailed(ctx context.Context, j *job, cause error) error {
	attempts := j.attempts + 1
	if attempts >= j.maxAttempts {
		if _, err := q.db.Pool.Exec(ctx, `
			UPDATE gj_jobs SET status = 'failed', attempts = $2, last_error = $3, updated_at = now()
			WHERE id = $1`,
			j.id, attempts, cause.Error()); err != nil {
			return fmt.Errorf("jobs: 置 failed 失败: %w", err)
		}
		return nil
	}
	delay := q.backoffFor(attempts)
	if _, err := q.db.Pool.Exec(ctx, `
		UPDATE gj_jobs
		SET status = 'pending', attempts = $2, last_error = $3,
		    run_at = now() + ($4::double precision * interval '1 millisecond'),
		    updated_at = now()
		WHERE id = $1`,
		j.id, attempts, cause.Error(), delay.Milliseconds()); err != nil {
		return fmt.Errorf("jobs: 任务重试回 pending 失败: %w", err)
	}
	return nil
}

// backoffFor 返回第 attempts 次失败后的退避时长：base * 2^attempts，上限 maxBackoff。
func (q *Queue) backoffFor(attempts int) time.Duration {
	q.mu.RLock()
	base := q.backoffBase
	q.mu.RUnlock()
	if base <= 0 {
		base = defaultBackoffBase
	}
	if attempts > 20 {
		return maxBackoff
	}
	d := base * time.Duration(1<<uint(attempts))
	if d > maxBackoff {
		return maxBackoff
	}
	return d
}

// pollIntervalValue 返回 Run 循环的轮询间隔。
func (q *Queue) pollIntervalValue() time.Duration {
	q.mu.RLock()
	d := q.pollInterval
	q.mu.RUnlock()
	if d <= 0 {
		return defaultPollInterval
	}
	return d
}

// Run 阻塞运行 worker：启动 Schedule 注册的定时任务 goroutine，然后循环处理到期任务。
// ctx 取消时优雅退出并返回 nil（正在执行的 handler 收到的是同一个 ctx）。
func (q *Queue) Run(ctx context.Context) error {
	schedules, err := q.prepareSchedules()
	if err != nil {
		return err
	}

	schedCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	// defer 逆序执行：先 cancel 让调度 goroutine 退出，再等它们全部结束。
	defer wg.Wait()
	defer cancel()

	for _, s := range schedules {
		wg.Add(1)
		go func(s schedule) {
			defer wg.Done()
			q.runSchedule(schedCtx, s)
		}(s)
	}

	for {
		processed, err := q.RunOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if processed {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(q.pollIntervalValue()):
		}
	}
}

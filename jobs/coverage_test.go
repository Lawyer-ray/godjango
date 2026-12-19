package jobs

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// syncBuffer 是并发安全的日志缓冲（log.Logger 可能从调度 goroutine 写、测试 goroutine 读）。
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
func (s *syncBuffer) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Len()
}

// protoErrContext 的 Done() 永远为 nil（select 不会选中取消），Err() 固定返回 err；
// 用于模拟「睡眠完成后、入队时 ctx 已取消」的确定性场景（入队因表不存在失败后应直接退出）。
type protoErrContext struct {
	context.Context
	err error
}

func (c protoErrContext) Done() <-chan struct{} { return nil }
func (c protoErrContext) Err() error            { return c.err }

// failingExecer 是 orm.Execer 的可编程实现：第 failAt 次 Exec（从 1 起）返回错误，
// 用于覆盖 EnsureTable 四步中每一步失败的包装错误。Query/QueryRow 永远不会被调用。
type failingExecer struct {
	calls  int
	failAt int
	err    error
}

func (e *failingExecer) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	e.calls++
	if e.calls == e.failAt {
		return pgconn.CommandTag{}, e.err
	}
	return pgconn.CommandTag{}, nil
}
func (e *failingExecer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("failingExecer: Query 不应被调用")
}
func (e *failingExecer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return errRow{err: errors.New("failingExecer: QueryRow 不应被调用")}
}

// errRow 是总返回错误的 pgx.Row。
type errRow struct{ err error }

func (r errRow) Scan(dest ...any) error { return r.err }

// TestEnsureTableStepErrors 覆盖 EnsureTable 四个步骤各自失败时的错误包装。
func TestEnsureTableStepErrors(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	wantMsgs := []string{
		"创建 gj_jobs 表失败",
		"升级 gj_jobs 表（locked_at）失败",
		"创建 gj_jobs 唯一键索引失败",
		"创建 gj_jobs pending 索引失败",
	}
	for i, want := range wantMsgs {
		e := &failingExecer{failAt: i + 1, err: boom}
		err := EnsureTable(ctx, e)
		if err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, boom) {
			t.Errorf("第 %d 步失败错误 = %v, 期望包含 %q 并包装原错误", i+1, err, want)
		}
	}
}

// TestWithRunAtAndEnqueueValidation 覆盖 WithRunAt 生效、空 task 报错、payload 不可序列化报错。
func TestWithRunAtAndEnqueueValidation(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()

	if _, _, err := q.Enqueue(ctx, "", nil); err == nil || !strings.Contains(err.Error(), "task 不能为空") {
		t.Fatalf("空 task 应报错, 得到 %v", err)
	}
	if _, _, err := q.Enqueue(ctx, "t", func() {}); err == nil || !strings.Contains(err.Error(), "序列化 payload 失败") {
		t.Fatalf("payload 不可序列化应报错, 得到 %v", err)
	}

	// WithMaxAttempts(0) 回退默认值 3。
	idDefault, _, err := q.Enqueue(ctx, "t", nil, WithMaxAttempts(0))
	if err != nil {
		t.Fatalf("WithMaxAttempts(0) 入队失败: %v", err)
	}
	var maxAttempts int
	if err := db.Pool.QueryRow(ctx, `SELECT max_attempts FROM gj_jobs WHERE id = $1`, idDefault).Scan(&maxAttempts); err != nil {
		t.Fatalf("查询 max_attempts 失败: %v", err)
	}
	if maxAttempts != defaultMaxAttempts {
		t.Errorf("max_attempts = %d, 期望默认 %d", maxAttempts, defaultMaxAttempts)
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM gj_jobs`); err != nil {
		t.Fatalf("清理 gj_jobs 失败: %v", err)
	}

	future := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	id, created, err := q.Enqueue(ctx, "t", nil, WithRunAt(future))
	if err != nil || !created {
		t.Fatalf("WithRunAt 入队失败: id=%d created=%v err=%v", id, created, err)
	}
	row := getJob(t, db, id)
	if row.status != StatusPending || !row.runAtInDB {
		t.Fatalf("WithRunAt 任务应 pending 且 run_at 在未来: %+v", row)
	}
}

// TestEnqueueDBErrorPaths 覆盖入队时数据库错误：普通插入被触发器拒绝、唯一键插入被拒绝、
// 以及唯一键冲突后查询已存在 id 失败。
func TestEnqueueDBErrorPaths(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()

	_, err := db.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION gj_cov_enqueue_guard() RETURNS trigger AS $$
BEGIN
  IF NEW.task = 'explode' THEN
    RAISE EXCEPTION 'cov enqueue boom';
  END IF;
  IF NEW.task = 'ghost' THEN
    RETURN NULL;
  END IF;
  RETURN NEW;
END $$ LANGUAGE plpgsql`)
	if err != nil {
		t.Fatalf("创建触发器函数失败: %v", err)
	}
	_, err = db.Pool.Exec(ctx, `CREATE TRIGGER gj_cov_enqueue_trg BEFORE INSERT ON gj_jobs FOR EACH ROW EXECUTE FUNCTION gj_cov_enqueue_guard()`)
	if err != nil {
		t.Fatalf("创建触发器失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS gj_cov_enqueue_trg ON gj_jobs`)
		_, _ = db.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS gj_cov_enqueue_guard()`)
	})

	// 普通插入被数据库拒绝。
	if _, _, err := q.Enqueue(ctx, "explode", nil); err == nil || !strings.Contains(err.Error(), "入队失败") {
		t.Errorf("普通插入被拒应返回入队失败, 得到 %v", err)
	}
	// 带唯一键插入被数据库拒绝（非 ErrNoRows 分支）。
	if _, _, err := q.Enqueue(ctx, "explode", nil, WithUniqueKey("uk-explode")); err == nil || !strings.Contains(err.Error(), "入队失败") {
		t.Errorf("唯一键插入被拒应返回入队失败, 得到 %v", err)
	}
	// 触发器静默丢弃行 → ON CONFLICT DO NOTHING 同样不返回行，再查已存在 id 也查不到。
	if _, _, err := q.Enqueue(ctx, "ghost", nil, WithUniqueKey("uk-ghost")); err == nil || !strings.Contains(err.Error(), "查询唯一键已存在任务失败") {
		t.Errorf("静默丢行应报查询唯一键已存在任务失败, 得到 %v", err)
	}
}

// TestExecHandlerUnregisteredAndPanic 覆盖未注册 handler 与 handler panic 转成普通错误。
func TestExecHandlerUnregisteredAndPanic(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()

	// 未注册 handler：任务最终 failed，last_error 说明未注册。
	id, _, err := q.Enqueue(ctx, "missing_handler", nil, WithMaxAttempts(1))
	if err != nil {
		t.Fatalf("Enqueue 失败: %v", err)
	}
	if processed, err := q.RunOnce(ctx); err != nil || !processed {
		t.Fatalf("RunOnce 结果异常: processed=%v err=%v", processed, err)
	}
	row := getJob(t, db, id)
	if row.status != StatusFailed || row.lastError == nil || !strings.Contains(*row.lastError, "任务未注册 handler") {
		t.Fatalf("未注册 handler 应置 failed 并记录原因: %+v", row)
	}

	// handler panic：恢复为错误，同样走失败流程。
	q.Register("panics", func(ctx context.Context, payload []byte) error { panic("handler 炸了") })
	id2, _, err := q.Enqueue(ctx, "panics", nil, WithMaxAttempts(1))
	if err != nil {
		t.Fatalf("Enqueue 失败: %v", err)
	}
	if processed, err := q.RunOnce(ctx); err != nil || !processed {
		t.Fatalf("RunOnce 结果异常: processed=%v err=%v", processed, err)
	}
	row2 := getJob(t, db, id2)
	if row2.status != StatusFailed || row2.lastError == nil || !strings.Contains(*row2.lastError, "handler panic") {
		t.Fatalf("panic 应置 failed 并记录 panic 原因: %+v", row2)
	}
}

// TestClaimAndMarkErrorPaths 覆盖领取与回写阶段的数据库错误：
// claim 查询失败（表不存在）、claim 置 running 失败、markDone 失败、markFailed（置 failed）失败、
// markFailed（回 pending）失败。
func TestClaimAndMarkErrorPaths(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()
	q.SetBackoff(time.Millisecond)

	// claim 查询失败：表不存在。
	if _, err := db.Pool.Exec(ctx, `DROP TABLE gj_jobs`); err != nil {
		t.Fatalf("删表失败: %v", err)
	}
	if processed, err := q.RunOnce(ctx); err == nil || processed {
		t.Fatalf("表不存在时 RunOnce 应返回错误: processed=%v err=%v", processed, err)
	}
	if err := EnsureTable(ctx, db.Pool); err != nil {
		t.Fatalf("重建 gj_jobs 失败: %v", err)
	}

	// 安装 UPDATE 守卫触发器：任务名以 raise_<状态> 开头、且要更新为该状态时拒绝。
	// 用 substr 比较而不是 IN：raise_pending 在置 running 阶段 NEW.status='running'
	// 不应被拦，到回 pending 阶段 NEW.status='pending' 才拦。
	_, err := db.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION gj_cov_update_guard() RETURNS trigger AS $$
BEGIN
  IF OLD.task LIKE 'raise\_%' AND NEW.status = substr(OLD.task, 7) THEN
    RAISE EXCEPTION 'cov update boom: %', NEW.status;
  END IF;
  RETURN NEW;
END $$ LANGUAGE plpgsql`)
	if err != nil {
		t.Fatalf("创建 UPDATE 守卫函数失败: %v", err)
	}
	_, err = db.Pool.Exec(ctx, `CREATE TRIGGER gj_cov_update_trg BEFORE UPDATE ON gj_jobs FOR EACH ROW EXECUTE FUNCTION gj_cov_update_guard()`)
	if err != nil {
		t.Fatalf("创建 UPDATE 守卫触发器失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS gj_cov_update_trg ON gj_jobs`)
		_, _ = db.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS gj_cov_update_guard()`)
	})

	q.Register("raise_running", nil)
	q.Register("raise_done", func(context.Context, []byte) error { return nil })
	q.Register("raise_failed", func(context.Context, []byte) error { return errors.New("fail") })
	q.Register("raise_pending", func(context.Context, []byte) error { return errors.New("fail") })

	cases := []struct {
		task      string
		maxAtt    int
		wantError string
	}{
		{"raise_running", 1, "置 running 失败"},
		{"raise_done", 1, "置 done 失败"},
		{"raise_failed", 1, "置 failed 失败"},
		{"raise_pending", 2, "任务重试回 pending 失败"},
	}
	for _, tc := range cases {
		// 上一条用例失败后行仍留在 pending（事务已回滚），先清空避免被下一次 claim 抢先领取。
		if _, err := db.Pool.Exec(ctx, `DELETE FROM gj_jobs`); err != nil {
			t.Fatalf("清理 gj_jobs 失败: %v", err)
		}
		if _, _, err := q.Enqueue(ctx, tc.task, nil, WithMaxAttempts(tc.maxAtt)); err != nil {
			t.Fatalf("Enqueue(%s) 失败: %v", tc.task, err)
		}
		if processed, err := q.RunOnce(ctx); err == nil || !strings.Contains(err.Error(), tc.wantError) {
			t.Errorf("%s: 期望错误 %q, 得到 processed=%v err=%v", tc.task, tc.wantError, processed, err)
		}
	}
}

// TestBackoffAndPollIntervalBounds 覆盖退避与轮询间隔的边界分支：
// base <= 0 回退默认、attempts > 20 直接封顶、base*2^n 超 maxBackoff 封顶、pollInterval <= 0 回退默认。
func TestBackoffAndPollIntervalBounds(t *testing.T) {
	q := &Queue{}

	q.SetBackoff(0)
	if got := q.backoffFor(1); got != 2*defaultBackoffBase {
		t.Errorf("base<=0 时 backoffFor(1) = %v, 期望 %v", got, 2*defaultBackoffBase)
	}
	if got := q.backoffFor(21); got != maxBackoff {
		t.Errorf("attempts>20 时 backoffFor = %v, 期望 %v", got, maxBackoff)
	}
	q.SetBackoff(time.Hour)
	if got := q.backoffFor(2); got != maxBackoff {
		t.Errorf("超上限退避应封顶为 %v, 得到 %v", maxBackoff, got)
	}

	q.pollInterval = 0
	if got := q.pollIntervalValue(); got != defaultPollInterval {
		t.Errorf("pollInterval<=0 时应回退默认 %v, 得到 %v", defaultPollInterval, got)
	}
	q.pollInterval = time.Second
	if got := q.pollIntervalValue(); got != time.Second {
		t.Errorf("pollIntervalValue = %v, 期望 1s", got)
	}
}

// TestSetLoggerAndLogf 覆盖 SetLogger 设置自定义日志器与 nil 回退默认日志器。
func TestSetLoggerAndLogf(t *testing.T) {
	q := &Queue{}
	var buf syncBuffer
	q.SetLogger(log.New(&buf, "", 0))
	q.logf("hello %s", "logger")
	if !strings.Contains(buf.String(), "hello logger") {
		t.Errorf("自定义 logger 未收到日志, 得到 %q", buf.String())
	}

	q.SetLogger(nil)
	// 回退 log.Default：把默认输出重定向到缓冲，确认 logf 不会 panic 且确实写出。
	orig := log.Writer()
	var defBuf syncBuffer
	log.SetOutput(&defBuf)
	t.Cleanup(func() { log.SetOutput(orig) })
	q.logf("fallback %d", 7)
	if !strings.Contains(defBuf.String(), "fallback 7") {
		t.Errorf("默认 logger 未收到日志, 得到 %q", defBuf.String())
	}
}

// TestSleepHelpers 覆盖 sleepUntil / sleepFor：已过期立即返回、ctx 已取消返回 false、正常等待返回 true。
func TestSleepHelpers(t *testing.T) {
	ctx := context.Background()
	if !sleepUntil(ctx, time.Now().Add(-time.Second)) {
		t.Error("目标时刻已过去时应立即返回 true")
	}
	if !sleepFor(ctx, 0) {
		t.Error("d<=0 且 ctx 未取消应返回 true")
	}
	if !sleepUntil(ctx, time.Now().Add(5*time.Millisecond)) {
		t.Error("短等待应返回 true")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepUntil(canceled, time.Now().Add(-time.Second)) {
		t.Error("ctx 已取消时 sleepUntil 应返回 false")
	}
	if sleepFor(canceled, -time.Second) {
		t.Error("ctx 已取消时 sleepFor(d<=0) 应返回 false")
	}
	if sleepFor(canceled, time.Second) {
		t.Error("ctx 已取消时 sleepFor 等待应返回 false")
	}
	if sleepUntil(canceled, time.Now().Add(time.Second)) {
		t.Error("ctx 已取消时等待中的 sleepUntil 应返回 false")
	}
}

// TestPrepareSchedulesErrors 覆盖定时规则校验的各错误分支：
// name/task 为空、spec 非法、payload 不可序列化、cron 永不命中。
func TestPrepareSchedulesErrors(t *testing.T) {
	cases := []struct {
		name string
		spec scheduleSpec
		want string
	}{
		{"空 name", scheduleSpec{task: "t", spec: "@every 1s"}, "name/task 不能为空"},
		{"空 task", scheduleSpec{name: "n", spec: "@every 1s"}, "name/task 不能为空"},
		{"spec 非法", scheduleSpec{name: "n", task: "t", spec: "bad"}, "定时规则 \"n\""},
		{"payload 不可序列化", scheduleSpec{name: "n", task: "t", spec: "@every 1s", payload: func() {}}, "序列化 payload 失败"},
		{"cron 永不命中", scheduleSpec{name: "n", task: "t", spec: "0 0 31 2 *"}, "永远不可能命中"},
	}
	for _, tc := range cases {
		q := &Queue{schedules: []scheduleSpec{tc.spec}}
		if _, err := q.prepareSchedules(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: 期望错误包含 %q, 得到 %v", tc.name, tc.want, err)
		}
	}

	// 合法规则应解析成功（含 payload 为 nil 的分支）。
	q := &Queue{schedules: []scheduleSpec{
		{name: "every", task: "t1", spec: "@every 1s"},
		{name: "cron", task: "t2", spec: "*/5 * * * *", payload: map[string]int{"n": 1}},
	}}
	out, err := q.prepareSchedules()
	if err != nil || len(out) != 2 {
		t.Fatalf("合法规则解析失败: out=%d err=%v", len(out), err)
	}
	if out[0].payload != nil || out[1].cron == nil || out[1].every != 0 {
		t.Errorf("解析结果不符: %+v", out)
	}
}

// TestParseCronErrors 覆盖 parseCronSpec 每个字段的错误包装与 parseCronField 的各类非法输入。
func TestParseCronErrors(t *testing.T) {
	cronCases := map[string]string{
		"60 * * * *":   "分钟字段非法",
		"* 24 * * *":   "小时字段非法",
		"* * 0 * *":    "日字段非法",
		"* * 32 * *":   "日字段非法",
		"* * * 13 *":   "月份字段非法",
		"* * * * 7":    "星期字段非法",
		"* * * * -1":   "星期字段非法",
		"1,,2 * * * *": "分钟字段非法",
		"*/x * * * *":  "分钟字段非法",
		"*/0 * * * *":  "分钟字段非法",
		"a-b * * * *":  "分钟字段非法",
		"1- * * * *":   "分钟字段非法",
		"abc * * * *":  "分钟字段非法",
		"5-1 * * * *":  "分钟字段非法",
	}
	for spec, want := range cronCases {
		if _, err := parseCronSpec(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseCronSpec(%q) 错误 = %v, 期望包含 %q", spec, err, want)
		}
	}
}

// TestCronNextSkipBranches 覆盖 next 的跳过分支：月/日/周不匹配、小时不匹配、分钟不匹配、
// 候选时刻早于起点需继续找，以及一年内无匹配返回零值。
func TestCronNextSkipBranches(t *testing.T) {
	// 只在 1 月 1 日 00:00 触发；从 2024-06-15 出发应跳到 2025-01-01。
	cs, err := parseCronSpec("0 0 1 1 *")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	now := time.Date(2024, 6, 15, 12, 30, 0, 0, time.UTC)
	if got, want := cs.next(now), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("next = %v, 期望 %v", got, want)
	}
	if cs.matches(now) {
		t.Error("2024-06-15 12:30 不应匹配 0 0 1 1 *")
	}

	// 同一天内多个小时/分钟，起点后的候选才算；起点前的小时/分钟都应跳过。
	cs2, err := parseCronSpec("30 8,20 * * *")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	now2 := time.Date(2024, 3, 5, 9, 0, 0, 0, time.UTC) // 8:30 已过，应跳到 20:30
	if got, want := cs2.next(now2), time.Date(2024, 3, 5, 20, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("next = %v, 期望 %v", got, want)
	}
	if !cs2.matches(time.Date(2024, 3, 5, 20, 30, 0, 0, time.UTC)) {
		t.Error("20:30 应匹配 30 8,20 * * *")
	}

	// 手工构造一个永不命中的 cronSpec（2 月 31 日）：next 返回零值。
	never := &cronSpec{}
	never.minutes[0] = true
	never.hours[0] = true
	never.dom[31] = true
	never.months[2] = true
	for d := 0; d < 7; d++ {
		never.dow[d] = true
	}
	if got := never.next(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)); !got.IsZero() {
		t.Errorf("永不命中的 cron 应返回零值, 得到 %v", got)
	}
}

// TestRunScheduleCronBranch 驱动 cron 分支：注入假时钟使下次触发只差 40ms，
// 验证入队、唯一键分钟桶、以及 ctx 取消后退出；并覆盖 next 零值退出分支。
func TestRunScheduleCronBranch(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()

	// 假时钟：定在 10:00:59.960，下次 "* * * * *" 触发为 10:01:00，只差 40ms。
	fakeNow := time.Date(2024, 3, 5, 10, 0, 59, 960_000_000, time.UTC)
	q.now = func() time.Time { return fakeNow }
	cs, err := parseCronSpec("* * * * *")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}

	schedCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		q.runSchedule(schedCtx, schedule{name: "minutely", task: "sched_task", payload: []byte(`{"n":1}`), cron: cs})
		close(done)
	}()

	// 等任务入队（最多 2s），唯一键应为 minutely:202403051001。
	deadline := time.Now().Add(2 * time.Second)
	for countJobs(t, db, `task = $1`, "sched_task") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("cron 调度未在 2s 内入队")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var uniqueKey string
	if err := db.Pool.QueryRow(ctx, `SELECT unique_key FROM gj_jobs WHERE task='sched_task' ORDER BY id LIMIT 1`).Scan(&uniqueKey); err != nil {
		t.Fatalf("查询 unique_key 失败: %v", err)
	}
	if uniqueKey != "minutely:202403051001" {
		t.Errorf("cron 唯一键 = %q, 期望 minutely:202403051001", uniqueKey)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 runSchedule 未退出")
	}

	// next 为零值的 cron：runSchedule 应立即返回。
	q.runSchedule(context.Background(), schedule{name: "never", task: "x", cron: &cronSpec{}})
}

// TestRunScheduleCronEnqueueErrors 覆盖 cron 分支入队失败的两种处置：
// ctx 未取消 → 记录日志后继续下一轮；ctx 已取消 → 直接退出。
func TestRunScheduleCronEnqueueErrors(t *testing.T) {
	db, q := setupQueue(t)
	var logBuf syncBuffer
	q.SetLogger(log.New(&logBuf, "", 0))

	fakeNow := time.Date(2024, 3, 5, 10, 0, 59, 960_000_000, time.UTC)
	q.now = func() time.Time { return fakeNow }
	cs, err := parseCronSpec("* * * * *")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}

	// 让入队失败：直接删表。
	if _, err := db.Pool.Exec(context.Background(), `DROP TABLE gj_jobs`); err != nil {
		t.Fatalf("删表失败: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		q.runSchedule(ctx, schedule{name: "failcron", task: "sched_fail", every: 0, cron: cs})
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logBuf.String(), "定时规则 failcron 入队失败") {
		if time.Now().After(deadline) {
			t.Fatalf("入队失败应写日志, 日志=%q", logBuf.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 cron runSchedule 未退出")
	}

	// ctx 在睡眠完成、入队时已 Err()!=nil：表仍不存在使 Enqueue 失败后应直接退出（不记日志）。
	var buf2 syncBuffer
	q.SetLogger(log.New(&buf2, "", 0))
	done2 := make(chan struct{})
	go func() {
		q.runSchedule(protoErrContext{Context: context.Background(), err: context.Canceled}, schedule{name: "cancelcron", task: "t", cron: cs})
		close(done2)
	}()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("入队时 ctx 已取消，runSchedule 应退出")
	}
	if strings.Contains(buf2.String(), "入队失败") {
		t.Errorf("ctx 已取消时不应记录入队失败日志, 得到 %q", buf2.String())
	}
}

// TestHandleScheduleEnqueueErr 直接验证定时入队失败的两种处置：
// ctx 已取消 → 返回 true 不写日志；ctx 未取消 → 写日志并返回 false。
func TestHandleScheduleEnqueueErr(t *testing.T) {
	var buf syncBuffer
	q := &Queue{}
	q.SetLogger(log.New(&buf, "", 0))

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if stop := q.handleScheduleEnqueueErr(canceled, "n", errors.New("boom")); !stop {
		t.Error("ctx 已取消时应返回 true（退出调度循环）")
	}
	if buf.Len() != 0 {
		t.Errorf("ctx 已取消时不应写日志, 得到 %q", buf.String())
	}

	if stop := q.handleScheduleEnqueueErr(context.Background(), "n", errors.New("db down")); stop {
		t.Error("ctx 未取消时应返回 false（继续下一轮）")
	}
	if !strings.Contains(buf.String(), "定时规则 n 入队失败: db down") {
		t.Errorf("ctx 未取消时应写日志, 得到 %q", buf.String())
	}
}

// TestRunScheduleEveryEnqueueErrors 覆盖 @every 分支入队失败的两种处置（未取消写日志、已取消退出）。
func TestRunScheduleEveryEnqueueErrors(t *testing.T) {
	db, q := setupQueue(t)

	if _, err := db.Pool.Exec(context.Background(), `DROP TABLE gj_jobs`); err != nil {
		t.Fatalf("删表失败: %v", err)
	}
	var logBuf syncBuffer
	q.SetLogger(log.New(&logBuf, "", 0))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		q.runSchedule(ctx, schedule{name: "everyfail", task: "t", every: 10 * time.Millisecond})
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logBuf.String(), "定时规则 everyfail 入队失败") {
		if time.Now().After(deadline) {
			t.Fatalf("入队失败应写日志, 日志=%q", logBuf.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 @every runSchedule 未退出")
	}

	// ticker 触发、入队时 ctx 已 Err()!=nil：表仍不存在使 Enqueue 失败后应直接退出（不记日志）。
	var buf2 syncBuffer
	q.SetLogger(log.New(&buf2, "", 0))
	done2 := make(chan struct{})
	go func() {
		q.runSchedule(protoErrContext{Context: context.Background(), err: context.Canceled}, schedule{name: "everycancel", task: "t", every: 5 * time.Millisecond})
		close(done2)
	}()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("入队时 ctx 已取消，@every runSchedule 应退出")
	}
	if strings.Contains(buf2.String(), "入队失败") {
		t.Errorf("ctx 已取消时不应记录入队失败日志, 得到 %q", buf2.String())
	}
}

// TestRunExitsWhenCanceledWhileIdle 覆盖 Run 在无任务可处理、等待轮询时 ctx 取消的退出路径。
func TestRunExitsWhenCanceledWhileIdle(t *testing.T) {
	_, q := setupQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- q.Run(ctx) }()
	time.Sleep(40 * time.Millisecond) // 让 Run 进入轮询等待
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("空队列等待时 ctx 取消，Run 应返回 nil, 得到 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未在 ctx 取消后退出")
	}
}

// TestRunReturnsRunOnceError 覆盖 Run 在 RunOnce 遇到非 ctx 取消错误时把错误返回。
func TestRunReturnsRunOnceError(t *testing.T) {
	db, q := setupQueue(t)
	if _, err := db.Pool.Exec(context.Background(), `DROP TABLE gj_jobs`); err != nil {
		t.Fatalf("删表失败: %v", err)
	}
	if err := q.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "领取任务失败") {
		t.Fatalf("表不存在时 Run 应返回领取失败错误, 得到 %v", err)
	}

	// ctx 已取消时 RunOnce 的错误被吞掉，Run 返回 nil。
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := q.Run(canceled); err != nil {
		t.Fatalf("ctx 已取消时 Run 应返回 nil, 得到 %v", err)
	}
}

// TestQueueNowTimeFallback 验证 nowTime 在 now==nil 时回退 time.Now，注入后使用注入时钟。
func TestQueueNowTimeFallback(t *testing.T) {
	q := &Queue{}
	before := time.Now()
	got := q.nowTime()
	after := time.Now()
	if got.Before(before) || got.After(after) {
		t.Errorf("nowTime 回退值 %v 不在 [%v, %v] 内", got, before, after)
	}
	q.now = func() time.Time { return time.Unix(123, 0) }
	if got := q.nowTime(); got.Unix() != 123 {
		t.Errorf("注入时钟后 nowTime = %v, 期望 Unix=123", got)
	}
}

// TestCronNextExhaustsHours 覆盖 next 在「当天匹配但所有小时都不满足起点之后」时
// 跑完 h<24 的 false 分支并跳到下一个匹配日。
func TestCronNextExhaustsHours(t *testing.T) {
	cs, err := parseCronSpec("0 0 1 1 *")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	// 起点在 1 月 1 日 00:01（00:00 已过），当天所有小时都无候选 → 必须等到次年 1 月 1 日。
	now := time.Date(2024, 1, 1, 0, 0, 30, 0, time.UTC)
	if got, want := cs.next(now), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("next = %v, 期望 %v", got, want)
	}
}

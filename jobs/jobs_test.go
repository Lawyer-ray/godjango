package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// testDSN 返回 jobs 测试库连接串：优先环境变量 GODJANGO_TEST_JOBS_DSN，
// 默认连本机 Unix socket 的 godjango_test_jobs（peer 认证），不触碰其他数据库。
func testDSN() string {
	return testutil.DSN("GODJANGO_TEST_JOBS_DSN",
		"postgres:///godjango_test_jobs?host=/var/run/postgresql")
}

// openTestDB 打开 jobs 测试库。
func openTestDB(t *testing.T) *orm.DB {
	t.Helper()
	db, err := orm.Open(context.Background(), testDSN())
	if err != nil {
		t.Fatalf("连接 jobs 测试库失败: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

// setupQueue 清空 gj_jobs、建表并返回队列；轮询间隔调小让 Run 更灵敏。
func setupQueue(t *testing.T) (*orm.DB, *Queue) {
	t.Helper()
	db := openTestDB(t)
	testutil.ResetTables(t, db, "gj_jobs")
	if err := EnsureTable(context.Background(), db.Pool); err != nil {
		t.Fatalf("EnsureTable 失败: %v", err)
	}
	q := New(db)
	q.pollInterval = 10 * time.Millisecond
	return db, q
}

// jobRow 是断言用的一行任务状态。
type jobRow struct {
	status    string
	attempts  int
	lastError *string
	runAtInDB bool // run_at 是否晚于数据库的 now()
}

// getJob 读出指定任务的状态字段。
func getJob(t *testing.T, db *orm.DB, id int64) jobRow {
	t.Helper()
	var r jobRow
	err := db.Pool.QueryRow(context.Background(),
		`SELECT status, attempts, last_error, run_at > now() FROM gj_jobs WHERE id = $1`, id).
		Scan(&r.status, &r.attempts, &r.lastError, &r.runAtInDB)
	if err != nil {
		t.Fatalf("查询任务 %d 失败: %v", id, err)
	}
	return r
}

// countJobs 统计满足条件的任务条数。
func countJobs(t *testing.T, db *orm.DB, where string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM gj_jobs WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	return n
}

func TestEnsureTableIsIdempotent(t *testing.T) {
	db := openTestDB(t)
	testutil.ResetTables(t, db, "gj_jobs")
	ctx := context.Background()

	// 重复调用（包含从事务里调用）都应成功。
	if err := EnsureTable(ctx, db.Pool); err != nil {
		t.Fatalf("首次 EnsureTable 失败: %v", err)
	}
	if err := EnsureTable(ctx, db.Pool); err != nil {
		t.Fatalf("重复 EnsureTable 失败: %v", err)
	}
	if err := db.Transaction(ctx, func(tx orm.Execer) error { return EnsureTable(ctx, tx) }); err != nil {
		t.Fatalf("事务内 EnsureTable 失败: %v", err)
	}

	var index string
	if err := db.Pool.QueryRow(ctx,
		`SELECT indexname FROM pg_indexes WHERE tablename = 'gj_jobs' AND indexname = 'gj_jobs_unique_key_idx'`).
		Scan(&index); err != nil {
		t.Fatalf("唯一部分索引 gj_jobs_unique_key_idx 不存在: %v", err)
	}
}

func TestEnqueueAndRunOnceTriggersHandler(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()

	type orderPayload struct {
		OrderID int      `json:"order_id"`
		Tags    []string `json:"tags"`
	}
	want := orderPayload{OrderID: 42, Tags: []string{"a", "b"}}

	var gotPayload []byte
	calls := 0
	q.Register("send_mail", func(ctx context.Context, payload []byte) error {
		calls++
		gotPayload = append([]byte(nil), payload...)
		return nil
	})

	id, created, err := q.Enqueue(ctx, "send_mail", want)
	if err != nil || !created || id <= 0 {
		t.Fatalf("Enqueue 结果异常: id=%d created=%v err=%v", id, created, err)
	}

	processed, err := q.RunOnce(ctx)
	if err != nil || !processed {
		t.Fatalf("RunOnce 结果异常: processed=%v err=%v", processed, err)
	}
	if calls != 1 {
		t.Fatalf("handler 调用次数 = %d，期望 1", calls)
	}

	var got orderPayload
	if err := json.Unmarshal(gotPayload, &got); err != nil {
		t.Fatalf("handler 收到的 payload 不是合法 JSON: %v (%s)", err, gotPayload)
	}
	if got.OrderID != want.OrderID || len(got.Tags) != 2 || got.Tags[0] != "a" || got.Tags[1] != "b" {
		t.Fatalf("payload 未原样传递: got=%+v want=%+v", got, want)
	}

	row := getJob(t, db, id)
	if row.status != StatusDone || row.attempts != 0 || row.lastError != nil {
		t.Fatalf("任务状态异常: %+v", row)
	}

	// 已 done 的任务不会再被领取。
	processed, err = q.RunOnce(ctx)
	if err != nil || processed {
		t.Fatalf("重复 RunOnce 结果异常: processed=%v err=%v", processed, err)
	}
}

func TestEnqueueUniqueKeyIdempotent(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()

	id1, created1, err := q.Enqueue(ctx, "t", map[string]int{"n": 1}, WithUniqueKey("k1"))
	if err != nil || !created1 {
		t.Fatalf("首次入队结果异常: id=%d created=%v err=%v", id1, created1, err)
	}
	id2, created2, err := q.Enqueue(ctx, "t", map[string]int{"n": 1}, WithUniqueKey("k1"))
	if err != nil {
		t.Fatalf("重复唯一键入队不应报错: %v", err)
	}
	if created2 || id2 != id1 {
		t.Fatalf("唯一键冲突应幂等返回已有 id: id1=%d id2=%d created2=%v", id1, id2, created2)
	}
	if n := countJobs(t, db, `unique_key = $1`, "k1"); n != 1 {
		t.Fatalf("唯一键 k1 的任务条数 = %d，期望 1", n)
	}

	// 不同唯一键各自入队。
	id3, created3, err := q.Enqueue(ctx, "t", nil, WithUniqueKey("k2"))
	if err != nil || !created3 || id3 == id1 {
		t.Fatalf("不同唯一键入队异常: id3=%d created3=%v err=%v", id3, created3, err)
	}
	// 不带唯一键的重复入队不做去重。
	if _, created, err := q.Enqueue(ctx, "t", nil); err != nil || !created {
		t.Fatalf("无唯一键入队异常: created=%v err=%v", created, err)
	}
	if _, created, err := q.Enqueue(ctx, "t", nil); err != nil || !created {
		t.Fatalf("无唯一键第二次入队异常: created=%v err=%v", created, err)
	}
	if n := countJobs(t, db, `unique_key IS NULL`); n != 2 {
		t.Fatalf("无唯一键任务条数 = %d，期望 2", n)
	}
}

func TestRunOnceRetriesUntilFailed(t *testing.T) {
	db, q := setupQueue(t)
	ctx := context.Background()
	q.SetBackoff(5 * time.Millisecond)

	var calls int
	q.Register("always_fail", func(ctx context.Context, payload []byte) error {
		calls++
		return errors.New("boom: 故意失败")
	})

	id, _, err := q.Enqueue(ctx, "always_fail", nil, WithMaxAttempts(3))
	if err != nil {
		t.Fatalf("Enqueue 失败: %v", err)
	}

	// 第一次失败后应回到 pending，attempts=1，并写入退避后的 run_at。
	processed, err := q.RunOnce(ctx)
	if err != nil || !processed {
		t.Fatalf("首次 RunOnce 结果异常: processed=%v err=%v", processed, err)
	}
	row := getJob(t, db, id)
	if row.status != StatusPending || row.attempts != 1 {
		t.Fatalf("首次失败后状态异常: %+v", row)
	}
	if row.lastError == nil || !strings.Contains(*row.lastError, "boom") {
		t.Fatalf("首次失败后 last_error 异常: %v", row.lastError)
	}
	if !row.runAtInDB {
		t.Fatalf("首次失败后退避应把 run_at 推到未来")
	}

	// 继续处理直到 status=failed（退避很小，轮询等待即可）。
	deadline := time.Now().Add(2 * time.Second)
	for {
		row = getJob(t, db, id)
		if row.status == StatusFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("超时未进入 failed: %+v", row)
		}
		processed, err := q.RunOnce(ctx)
		if err != nil {
			t.Fatalf("RunOnce 失败: %v", err)
		}
		if !processed {
			time.Sleep(5 * time.Millisecond)
		}
	}

	if calls != 3 {
		t.Fatalf("handler 调用次数 = %d，期望 3（max_attempts=3）", calls)
	}
	if row.attempts != 3 {
		t.Fatalf("attempts = %d，期望 3", row.attempts)
	}
	if row.lastError == nil || !strings.Contains(*row.lastError, "boom") {
		t.Fatalf("failed 后 last_error 异常: %v", row.lastError)
	}
	// 已 failed 的任务不会再被领取。
	if processed, err := q.RunOnce(ctx); err != nil || processed {
		t.Fatalf("failed 任务不应再被处理: processed=%v err=%v", processed, err)
	}
	if calls != 3 {
		t.Fatalf("failed 后 handler 又被调用，调用次数 = %d", calls)
	}
}

func TestScheduleEveryTriggersRepeatedly(t *testing.T) {
	db, q := setupQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var triggers atomic.Int64
	q.Register("cron_tick", func(ctx context.Context, payload []byte) error {
		triggers.Add(1)
		return nil
	})
	q.Schedule("tick", "@every 30ms", "cron_tick", map[string]any{"n": 1})

	runErr := make(chan error, 1)
	go func() { runErr <- q.Run(ctx) }()

	// 300ms 内至少触发 2 次。
	deadline := time.Now().Add(300 * time.Millisecond)
	for triggers.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("300ms 内只触发了 %d 次，期望至少 2 次", triggers.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run 在 ctx 取消后应正常退出，得到错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Run 未在 ctx 取消后退出")
	}

	// 定时任务以 task=cron_tick 入库，且每次触发各有一条（按周期桶去重）。
	if n := countJobs(t, db, `task = $1`, "cron_tick"); n < 2 {
		t.Fatalf("cron_tick 任务条数 = %d，期望至少 2", n)
	}
	var payload []byte
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT payload FROM gj_jobs WHERE task = 'cron_tick' ORDER BY id LIMIT 1`).Scan(&payload); err != nil {
		t.Fatalf("查询 cron_tick payload 失败: %v", err)
	}
	var got map[string]int
	if err := json.Unmarshal(payload, &got); err != nil || got["n"] != 1 {
		t.Fatalf("cron_tick payload 异常: %s (err=%v)", payload, err)
	}
}

func TestConcurrentRunOnceExecutesEachJobOnce(t *testing.T) {
	db, q1 := setupQueue(t)
	q2 := New(db)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const total = 6
	var mu sync.Mutex
	executed := make(map[int]int)
	var completed atomic.Int64

	handler := func(ctx context.Context, payload []byte) error {
		var p struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		// 稍微拖长执行时间，扩大两个 worker 的竞争窗口。
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		executed[p.ID]++
		mu.Unlock()
		completed.Add(1)
		return nil
	}
	q1.Register("work", handler)
	q2.Register("work", handler)

	for i := 0; i < total; i++ {
		if _, _, err := q1.Enqueue(ctx, "work", map[string]int{"id": i}); err != nil {
			t.Fatalf("Enqueue 第 %d 条失败: %v", i, err)
		}
	}

	// 两个 Queue 实例并发 RunOnce，直到没有可处理任务。
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, q := range []*Queue{q1, q2} {
		wg.Add(1)
		go func(q *Queue) {
			defer wg.Done()
			for {
				if completed.Load() == total {
					return
				}
				processed, err := q.RunOnce(ctx)
				if err != nil {
					errs <- err
					return
				}
				if !processed {
					if ctx.Err() != nil {
						errs <- ctx.Err()
						return
					}
					// 另一实例可能还在处理任务，稍等再试。
					time.Sleep(2 * time.Millisecond)
				}
			}
		}(q)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发 RunOnce 出错: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(executed) != total {
		t.Fatalf("执行的任务种类 = %d，期望 %d: %v", len(executed), total, executed)
	}
	for id, n := range executed {
		if n != 1 {
			t.Fatalf("任务 %d 被执行了 %d 次，期望 1", id, n)
		}
	}
	if n := countJobs(t, db, `status = $1`, StatusDone); n != total {
		t.Fatalf("done 状态任务数 = %d，期望 %d", n, total)
	}
}

func TestParseSpecAndCronNext(t *testing.T) {
	// @every 解析出周期。
	every, cs, err := parseSpec("@every 30ms")
	if err != nil || every != 30*time.Millisecond || cs != nil {
		t.Fatalf("@every 解析异常: every=%v cs=%v err=%v", every, cs, err)
	}
	// 非法表达式应报错。
	for _, bad := range []string{"@every nope", "@every 0s", "* * * *", "61 * * * *", "*/0 * * * *", ""} {
		if _, _, err := parseSpec(bad); err == nil {
			t.Fatalf("非法表达式 %q 应返回错误", bad)
		}
	}

	// "* * * * *" 的下一分钟就是触发点。
	_, cs, err = parseSpec("* * * * *")
	if err != nil {
		t.Fatalf("解析 * * * * * 失败: %v", err)
	}
	now := time.Date(2024, 3, 5, 10, 7, 30, 0, time.UTC)
	if got, want := cs.next(now), time.Date(2024, 3, 5, 10, 8, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("* * * * * 下一触发点 = %v，期望 %v", got, want)
	}

	// "*/5 * * * *" 只落在 5 的倍数分钟上。
	_, cs, err = parseSpec("*/5 * * * *")
	if err != nil {
		t.Fatalf("解析 */5 * * * * 失败: %v", err)
	}
	if got, want := cs.next(now), time.Date(2024, 3, 5, 10, 10, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("*/5 * * * * 下一触发点 = %v，期望 %v", got, want)
	}
	if cs.matches(time.Date(2024, 3, 5, 10, 12, 0, 0, time.UTC)) {
		t.Fatalf("*/5 * * * * 不应匹配第 12 分钟")
	}
}

func TestRunReturnsErrorOnInvalidSchedule(t *testing.T) {
	_, q := setupQueue(t)
	q.Schedule("bad", "not a cron", "t", nil)
	if err := q.Run(context.Background()); err == nil {
		t.Fatalf("非法定时规则应让 Run 返回错误")
	}
}

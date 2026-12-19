package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// scheduleSpec 是 Schedule 注册的原始定时规则，Run 时再解析并启动 goroutine。
type scheduleSpec struct {
	name    string
	spec    string
	task    string
	payload any
}

// schedule 是解析后的定时规则：@every 用 every，5 段 cron 用 cron，二选一。
type schedule struct {
	name    string
	task    string
	payload json.RawMessage
	every   time.Duration
	cron    *cronSpec
}

// Schedule 注册一条定时规则：按 spec 周期把 task 入队一次。
// spec 支持 "@every <Go duration>"（如 "@every 30ms"）与 5 段 cron（分钟级，如 "*/5 * * * *"）。
// 入队用 "name+触发时刻" 作为唯一键：cron 是 name+分钟，防止同一个分钟桶重复入队。
// spec 或 payload 非法时不在这里报错，而是在 Run 启动时返回错误。
func (q *Queue) Schedule(name, spec, task string, payload any) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.schedules = append(q.schedules, scheduleSpec{name: name, spec: spec, task: task, payload: payload})
}

// prepareSchedules 解析所有已注册的定时规则；任何一条非法都直接返回错误。
func (q *Queue) prepareSchedules() ([]schedule, error) {
	q.mu.RLock()
	specs := append([]scheduleSpec(nil), q.schedules...)
	q.mu.RUnlock()

	out := make([]schedule, 0, len(specs))
	for _, sp := range specs {
		if sp.name == "" || sp.task == "" {
			return nil, fmt.Errorf("jobs: 定时规则 %q 的 name/task 不能为空", sp.spec)
		}
		every, cs, err := parseSpec(sp.spec)
		if err != nil {
			return nil, fmt.Errorf("jobs: 定时规则 %q: %w", sp.name, err)
		}
		var payload json.RawMessage
		if sp.payload != nil {
			b, err := json.Marshal(sp.payload)
			if err != nil {
				return nil, fmt.Errorf("jobs: 定时规则 %q 序列化 payload 失败: %w", sp.name, err)
			}
			payload = b
		}
		// cron 表达式可能语法合法但永远不可能命中（如 0 0 31 2 * = 2 月 31 日）：
		// 提前算一次 next，零值说明该表达式永不触发，直接报错而不是静默空转。
		if cs != nil && cs.next(q.nowTime()).IsZero() {
			return nil, fmt.Errorf("jobs: 定时规则 %q 的 cron 表达式永远不可能命中: %q", sp.name, sp.spec)
		}
		out = append(out, schedule{name: sp.name, task: sp.task, payload: payload, every: every, cron: cs})
	}
	return out, nil
}

// parseSpec 解析定时表达式，返回 @every 周期或 cron 规格之一。
func parseSpec(spec string) (time.Duration, *cronSpec, error) {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "@every") {
		rest := strings.TrimSpace(strings.TrimPrefix(s, "@every"))
		d, err := time.ParseDuration(rest)
		if err != nil {
			return 0, nil, fmt.Errorf("解析 @every 失败: %w", err)
		}
		if d <= 0 {
			return 0, nil, fmt.Errorf("@every 周期必须为正: %q", spec)
		}
		return d, nil, nil
	}
	cs, err := parseCronSpec(s)
	if err != nil {
		return 0, nil, err
	}
	return 0, cs, nil
}

// runSchedule 是单条定时规则的调度循环，ctx 取消时退出。
func (q *Queue) runSchedule(ctx context.Context, s schedule) {
	if s.cron != nil {
		for {
			now := q.nowTime()
			next := s.cron.next(now)
			if next.IsZero() {
				return
			}
			if !sleepFor(ctx, next.Sub(now)) {
				return
			}
			// 分钟桶作幂等键：多实例同时调度也只会有一条任务。
			key := s.name + ":" + next.UTC().Format("200601021504")
			if _, _, err := q.Enqueue(ctx, s.task, s.payload, WithUniqueKey(key), WithRunAt(next)); err != nil {
				if q.handleScheduleEnqueueErr(ctx, s.name, err) {
					return
				}
			}
		}
	}

	ticker := time.NewTicker(s.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-ticker.C:
			// @every 按周期桶（触发时刻向周期取整）作幂等键，允许同一分钟内多次触发。
			key := s.name + ":" + strconv.FormatInt(t.Truncate(s.every).UnixNano(), 10)
			if _, _, err := q.Enqueue(ctx, s.task, s.payload, WithUniqueKey(key)); err != nil {
				if q.handleScheduleEnqueueErr(ctx, s.name, err) {
					return
				}
			}
		}
	}
}

// handleScheduleEnqueueErr 处理定时入队失败：ctx 已取消返回 true（调用方应退出）；
// 其它错误（DB 抖动等）记录日志后返回 false，继续下一轮——
// 不能当 ctx 取消静默吞掉（否则定时触发会无声永久丢失）。
func (q *Queue) handleScheduleEnqueueErr(ctx context.Context, name string, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	q.logf("jobs: 定时规则 %s 入队失败: %v", name, err)
	return false
}

// sleepUntil 睡到 t；ctx 取消时返回 false。
func sleepUntil(ctx context.Context, t time.Time) bool {
	return sleepFor(ctx, time.Until(t))
}

// sleepFor 睡 d 时长；d <= 0 时立即返回（ctx 已取消则返回 false）。
func sleepFor(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// cronSpec 是 5 段分钟级 cron（分 时 日 月 周），各字段支持 "*"、"*/N"、"n"、"a-b" 与逗号列表。
// 日与周字段之间按 AND 语义组合（不实现 Vixie cron 的 OR 语义）。
type cronSpec struct {
	minutes [60]bool
	hours   [24]bool
	dom     [32]bool
	months  [13]bool
	dow     [7]bool
}

// parseCronSpec 解析 5 段 cron 表达式。
func parseCronSpec(spec string) (*cronSpec, error) {
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式需要 5 段（分 时 日 月 周），得到 %d 段: %q", len(fields), spec)
	}
	minutes, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("cron 分钟字段非法: %w", err)
	}
	hours, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("cron 小时字段非法: %w", err)
	}
	dom, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("cron 日字段非法: %w", err)
	}
	months, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("cron 月份字段非法: %w", err)
	}
	dow, err := parseCronField(fields[4], 0, 6)
	if err != nil {
		return nil, fmt.Errorf("cron 星期字段非法: %w", err)
	}

	cs := &cronSpec{}
	for v := range minutes {
		cs.minutes[v] = true
	}
	for v := range hours {
		cs.hours[v] = true
	}
	for v := range dom {
		cs.dom[v] = true
	}
	for v := range months {
		cs.months[v] = true
	}
	for v := range dow {
		cs.dow[v] = true
	}
	return cs, nil
}

// parseCronField 解析单个 cron 字段为取值集合，允许范围 [lo, hi]。
func parseCronField(expr string, lo, hi int) (map[int]bool, error) {
	set := make(map[int]bool)
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("存在空字段")
		}
		step := 1
		if i := strings.Index(part, "/"); i >= 0 {
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("步长非法: %q", part)
			}
			step = n
			part = part[:i]
		}
		start, end := lo, hi
		switch {
		case part == "*":
		case strings.Contains(part, "-"):
			bounds := strings.SplitN(part, "-", 2)
			a, err1 := strconv.Atoi(bounds[0])
			b, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("范围非法: %q", part)
			}
			start, end = a, b
		default:
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("取值非法: %q", part)
			}
			start, end = n, n
		}
		if start < lo || end > hi || start > end {
			return nil, fmt.Errorf("取值越界: %q（允许 %d-%d）", part, lo, hi)
		}
		for v := start; v <= end; v += step {
			set[v] = true
		}
	}
	return set, nil
}

// matches 判断 t 的分钟是否满足规格。
func (c *cronSpec) matches(t time.Time) bool {
	return c.minutes[t.Minute()] && c.hours[t.Hour()] &&
		c.dom[t.Day()] && c.months[int(t.Month())] && c.dow[int(t.Weekday())]
}

// next 返回 now 所在分钟之后第一个匹配的时刻；一年内都没有则返回零值。
func (c *cronSpec) next(now time.Time) time.Time {
	start := now.Truncate(time.Minute).Add(time.Minute)
	y, mo, d := start.Date()
	loc := start.Location()
	for day := 0; day <= 366; day++ {
		dayStart := time.Date(y, mo, d+day, 0, 0, 0, 0, loc)
		if !c.months[int(dayStart.Month())] || !c.dom[dayStart.Day()] || !c.dow[int(dayStart.Weekday())] {
			continue
		}
		for h := 0; h < 24; h++ {
			if !c.hours[h] {
				continue
			}
			for m := 0; m < 60; m++ {
				if !c.minutes[m] {
					continue
				}
				cand := time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), h, m, 0, 0, loc)
				if !cand.Before(start) {
					return cand
				}
			}
		}
	}
	return time.Time{}
}

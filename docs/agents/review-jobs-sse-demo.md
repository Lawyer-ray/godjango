# 独立复核：jobs + sse + demo + 文档（review fanout 3/3）

> 复核者：独立 reviewer（新上下文，只读）· 2026-12-19
> 范围：`jobs/`、`sse/sse.go`、`scripts/ssebench/`、`cmd/demo/main.go`、`README.md`、`docs/BENCH.md`、`docs/DESIGN.md`
> 结论：**BLOCK**（2 个 P1 + 8 个 P2）

## 复核者已核实为「正确」的项

- `sse.go` 同一把 `b.mu` 下先 `delete` 再 `close`，Close/cancel 后 Publish 不会 panic
- `jobs` 用 SKIP LOCKED 并发领取不重复执行；cron `next()` 完整扫描（59→0 进位正确）；`*/N` 解析含边界校验
- 压测脚本 1000 并发是真实独立连接；`cmd/demo` 的 DROP 仅含 `gj_demo_*`/`gj_jobs`/`gj_migrations`，未误删
- README 抽查 5+ 条能力均在代码里存在；BENCH 基准函数与 coverage 包数对得上

## 发现与处置

| 级别 | 发现 | 位置 | 处置 |
|---|---|---|---|
| P1 | 任务永久卡在 running：worker 崩溃无回收；优雅退出时 ctx 已取消导致 `markDone/markFailed` 必败 | `jobs/queue.go` | ✅ 已修 `7d15e09`：claim 写 `locked_at=now()` + 回收超 5 分钟租约的 running；回写用 `context.WithoutCancel` + 5s 超时 |
| P1 | 无 pending 部分索引 + 无清理：`ORDER BY id LIMIT 1` 随历史行线性退化 | `jobs/table.go` | ✅ 已修 `7d15e09`：加 `gj_jobs_pending_idx` 部分索引 + `locked_at` 在线升级列 |
| P2 | cron 入队失败时 `err != nil && ctx.Err() != nil` 静默吞掉 | `jobs/cron.go` | ✅ 已修 `64b0e75`：区分 ctx 取消与其它错误，后者经 `SetLogger/logf` 记录 |
| P2 | 不可满足 cron 表达式（`0 0 31 2 *`）`prepareSchedules` 不报错，`next()` 零值静默退出 | `jobs/cron.go` | ✅ 已修 `64b0e75`：提前校验 `next(now()).IsZero()` 报错 |
| P2 | `ON CONFLICT (unique_key) WHERE ...` 无条件写进 SQL，未建索引时普通 Enqueue 也 42P10 | `jobs/queue.go` | ✅ 已修 `7d15e09`：`uniqueKey==nil` 走不带 ON CONFLICT 的 SQL |
| P2 | `formatEvent` 原样写入 `ev.Name/ev.ID`，含 `\n` 可注入/破坏 SSE 帧 | `sse/sse.go` | ✅ 已修 `12f9978`：`singleLine` 剔除 CR/LF |
| P2 | 缓冲满静默丢事件无计数；DESIGN 写「丢弃/断开」实际只有丢弃 | `sse/sse.go` | ✅ 已修 `12f9978`：加 `drops` 计数与 `Drops()` |
| P2 | JSON 请求体无大小限制 | `sse/sse.go` | ✅ 已修 `12f9978`：`http.MaxBytesReader` 1 MiB |
| P2 | demo 的 SSE 事件发在客户端订阅之前必被丢弃，断言恒为真 | `cmd/demo/main.go:428` | ✅ 已修 `36e0548`：先建流再 Publish，断言真实检查 retry/event 帧 |
| P2 | `GODJANGO_TEST_DSN` / `GODJANGO_DSN` 未在 README 写明 | `testutil/db.go` / `cmd/demo` | ✅ 已修 `06cb4da`：README 快速开始列出两个环境变量及默认值 |

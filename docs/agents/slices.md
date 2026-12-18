# godjango 并行切片记录（火力全开）

> 用户明确指令：「派出多 agent，火力全开模式，多验证，多测试，多优化」。
> 编排方式：`subagent({ workflow: "docs/agents/fanout.js" })`，单 writer 规则——每个 worker 独占一个目录，
> 禁止触碰 orm/、testutil/、cmd/、go.mod、go.sum 与其它切片目录；测试库按切片隔离
> （godjango_test_migrations / _admin / _auth / _jobs / _sse），互不抢表。

## 切片与写边界

| 切片 | Agent | 可写目录 | 测试库 | 验收命令 | 状态 |
|---|---|---|---|---|---|
| migrations | worker | `migrations/` | `godjango_test_migrations` | `go test -race ./migrations/...` | ✅ 完成（8859a5e） |
| admin | worker | `admin/` | `godjango_test_admin` | `go test -race ./admin/...` | ✅ 完成（0038ca6，重派后交付） |
| auth-signals | worker | `auth/`（除 password.go）、`signals/` | 内存 | `go test -race ./auth/... ./signals/...` | ✅ 完成（91ef8e6） |
| jobs | worker | `jobs/` | `godjango_test_jobs` | `go test -race ./jobs/...` | ✅ 完成（0038ca6，重派后交付） |
| sse | worker | `sse/`、`scripts/ssebench/` | 无 | `go test -race ./sse/...` + `go run ./scripts/ssebench -n 1000` | ✅ 完成（5f02499） |

## 交付与验收记录

- 首次 fanout 中有 2 个 worker（admin、jobs）因模型输出长度上限（stopReason `length`）在写文件前失败；
  主会话直接重派 2 个新 worker（带「回复 ≤400 字」约束）后均成功交付，无重复写冲突。
- 各切片交付后主会话逐个独立复验：`gofmt -l`、`go build`、`go vet`、`go test -race -count=1`，均通过。
- 独立 review fanout 结论见 `docs/agents/review-*.md`。

## 前置已由主会话完成（worker 只读依赖）

- `orm/`：元数据、Q、QuerySet、CRUD、事务、关联（3 次提交，-race 全绿）
- `testutil/db.go`：测试库连接约定
- `auth/password.go`：argon2id 散列（worker 复用）
- `go.mod`：pgx v5.13.0、golang.org/x/crypto v0.62.0 已锁定（worker 不得改）

## 时间预算与并发墙

- 本机 40 核 / 60 GB，并发 5 个 worker + 1 主会话，远低于物理墙。
- 每个 worker 20–30 分钟预算，checkpointBeforeDeadlineMs=120000（到点前收尾汇报）。

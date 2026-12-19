# godjango

用 Go 重写 Django 的内核：**ORM · 迁移 · Admin · Auth · Signals · 任务队列 · SSE**，后端是 PostgreSQL。

[![CI](https://github.com/Lawyer-ray/godjango/actions/workflows/ci.yml/badge.svg)](https://github.com/Lawyer-ray/godjango/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go)](https://go.dev)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-14+-336791?logo=postgresql)](https://www.postgresql.org)
[![License](https://img.shields.io/badge/license-MIT-green)](LICENSE)

> Django's core abstractions — ORM, migrations, auto-admin, auth, signals, job queue, SSE — re-implemented in idiomatic Go on PostgreSQL.
> Only two dependencies: [`pgx/v5`](https://github.com/jackc/pgx) and [`x/crypto`](https://pkg.go.dev/golang.org/x/crypto) (argon2id). Everything else is the standard library.

---

## 特性

- **ORM（`orm`）**：struct tag 声明模型 → 反射元数据（`MetaOf[T]()`）；泛型且不可变的 `QuerySet[T]`；`Q` 条件树（AND/OR/NOT）；`F()`/`RawExpr` 表达式与 `QuerySet.Update`；**`Subquery`/`OuterRef`/`CountExpr` 相关子查询**与 `AnnotateExpr`；**`Case`/`When` 条件表达式**；**`ManyToMany[T,R]` 多对多助手**（`EnsureM2MTable` + `Add/Remove/Set/All/IDs/Count`）；`Only/Defer` 部分列投影；`SelectRelated`（LEFT JOIN）与 `PrefetchRelated / PrefetchNested / PrefetchMany`（批量 IN，无 N+1）；事务（`Transaction` / `TransactionCtx`）；`SelectForUpdate`；读写分离。
- **迁移（`migrations`）**：模型快照 ↔ 数据库快照 `Diff`；生成可逆 SQL 对（Up/Down）写入 JSON 迁移文件；`Migrate` 幂等、`Rollback` 倒序回滚。覆盖建表/删表/加列/删列/改类型/默认值/主键/唯一约束/外键/普通索引/自增位，以及 `auto_now` / `auto_now_add` 的 PostgreSQL 触发器。**数据迁移**：`RegisterPython` + `WriteDataMigration`（RunPython 等价物，迁移事务内执行、可回滚）；**迁移依赖图**：`MigrationFile.Dependencies` + `WriteMigrationWithDeps`（稳定拓扑排序、缺失/成环报错）；只读 `Plan` 列出待应用顺序。
- **Admin（`admin`）**：`admin.Register[T](site, Options{...})` 反射生成列表（搜索/筛选/分页/排序）、新建、编辑、删除页面；CSRF 校验；可挂 `auth.Manager` 做登录与 `.view/.add/.change/.delete` 权限（401/403）；批量 action（内置 `delete_selected` + `AddAction`）；**非等值筛选**（`f_<col>__gt/gte/lt/lte/ne/contains/isnull/in`，非法值 400）；**Inline 一对多子表**（编辑页展示/新增/删除，独立 `Inline.Permission`）。
- **Auth（`auth`）**：argon2id 口令散列（常量时间校验）；cookie session（`HttpOnly`、`SameSite=Lax`）；`Store` 接口（默认 `MemoryStore`；**`PGStore`/`PGPermissionStore` 持久化实现** + `EnsureAuthTables` + `SetPermissionStore` 挂接，含最小 `auth_users/auth_groups/auth_user_groups` 表与 `CreateUser`/`VerifyUser`）；`RequireAuth` / `RequirePermission` 中间件。
- **Signals（`signals`）**：进程内事件总线 `Bus`；`orm` 的 Create/Save/Delete 自动发 `PreSave/PostSave/PreDelete/PostDelete`；单回调 panic 隔离；`PGTransport` 用 PostgreSQL `LISTEN/NOTIFY` 做跨进程事件（零新依赖），超 8000 字节 payload 自动落 `gj_signal_outbox` 表并由 NOTIFY 传引用。
- **任务队列（`jobs`）**：PostgreSQL 表 `gj_jobs` 做队列，`FOR UPDATE SKIP LOCKED` 并发领取；失败重试 + 指数退避；worker 崩溃租约回收（5 分钟）；唯一键幂等入队；`@every <duration>` 与 5 段 cron 定时任务。
- **SSE（`sse`）**：`Broker` 广播 + 标准 `text/event-stream` Handler（心跳、重试帧、慢消费者丢弃计数、写超时）+ `PublishHandler`（POST JSON 广播）；附带 1000 并发压测脚本 `scripts/ssebench`。
- **工程质量**：`go test -race` 全绿；核心 7 包语句覆盖率 **100.0%**（每包 100%，345 个测试函数）+ gobco 条件覆盖率 **98.0%**（逐包 ≥95%）；3 份独立对抗式复核报告与修复记录（`docs/agents/`）；`cmd/demo` 一键全栈演示；与 Django 的能力/覆盖/基准对比见 [`docs/DJANGO-COMPARE.md`](docs/DJANGO-COMPARE.md)。

## 安装

```bash
go get github.com/Lawyer-ray/godjango@latest
```

需要 **Go 1.26+**（见 `go.mod`）与 **PostgreSQL 14+**。

## 快速上手

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/Lawyer-ray/godjango/orm"
)

// 模型 = 带 db tag 的 struct。表名默认 snake_case 复数（User → users），
// 也可实现 TableName() string 覆盖。
type User struct {
	ID     int64  `db:"pk;auto"`
	Name   string `db:"unique"`
	Age    int
	Email  string         `db:"null"` // 可空：零值写入 NULL
	Meta   map[string]any `db:"json"` // JSONB
	Active bool
}

func main() {
	ctx := context.Background()
	db, err := orm.Open(ctx, "postgres:///godjango_dev?host=/var/run/postgresql")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	// 1) 插入：自增主键回填
	u := &User{Name: "alice", Age: 30, Active: true, Meta: map[string]any{"role": "admin"}}
	if err := orm.Create(ctx, db, u); err != nil {
		log.Fatal(err)
	}

	// 2) QuerySet：不可变、链式、泛型类型安全；Q 支持 AND / OR / NOT
	users, err := orm.NewQuerySet[User](db).
		Filter(orm.New("age", ">=", 18).And(orm.New("active", "=", true))).
		OrderBy("-age", "name").
		Limit(10).
		All(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(users), u.ID)

	// 3) F() 表达式：数据库侧自增，不需要先读回内存
	n, err := orm.NewQuerySet[User](db).
		Filter(orm.New("name", "=", "alice")).
		Update(ctx, map[string]any{"age": orm.F("age").Add(1)})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("updated rows:", n)

	// 4) 事务：TransactionCtx 把事务放进 ctx，里面所有普通 API 自动落在同一事务
	err = db.TransactionCtx(ctx, func(txctx context.Context) error {
		u.Age++
		return orm.Save(txctx, db, u)
	})
	if err != nil {
		log.Fatal(err)
	}
}
```

### 字段 tag 速查（`db:"..."`，分号分隔）

| tag | 含义 |
|---|---|
| `pk` | 主键（**必须显式声明**，每个模型恰好一个） |
| `auto` | 自增列（`bigserial`）；`Create` 回填主键 |
| `unique` | 唯一约束 / 唯一索引 |
| `index` | 单列普通索引（迁移 Diff 会建/删） |
| `null` | 允许 SQL NULL；Go 零值写入 NULL |
| `json` | 以 `jsonb` 存取（map / slice / struct / 指针） |
| `column=name` | 覆盖列名（默认 `snake_case(GoName)`） |
| `default=expr` | 列默认值（迁移生成 `DEFAULT expr`） |
| `fk=table.col` | 外键列；省略 `.col` 时默认 `id` |
| `auto_now_add` | 创建时写当前时间（Go 侧 + DB 触发器） |
| `auto_now` | 每次保存写当前时间（Go 侧 + DB 触发器） |
| `-` | 非持久化字段（关联/计算）；`-;many=child_table.fk_col` 显式声明一对多反向关系 |

### 模块速览

| 包 | 对应 Django | 核心 API |
|---|---|---|
| `orm` | `django.db.models` + `transaction` | `Open` / `OpenReadWrite`、`MetaOf[T]`、`NewQuerySet[T]`、`Filter/Exclude/OrderBy/Limit/Offset/SelectForUpdate/Only/Defer/SelectRelated/Annotate/AnnotateExpr/GroupBy/Values/First/Count/Exists/Get/All/Aggregate/Update`、`New/And/Or/Not`（Q）、`F/RawExpr`、`Subquery/OuterRef/CountExpr`、`Case/When/Else`、`ManyToMany`（`EnsureM2MTable/NewManyToMany`）、`Create/Save/Delete/DeleteByPK/GetByPK`（+`*With`）、`Transaction/TransactionCtx`、`PrefetchRelated/PrefetchNested/PrefetchMany` |
| `migrations` | `django.db.migrations` | `SnapshotFromModels` / `SnapshotFromDB`、`Diff`、`WriteMigration` / `WriteMigrationWithDeps`、`WriteDataMigration` / `RegisterPython`、`Migrate`、`Rollback`、`Plan` |
| `admin` | `django.contrib.admin` | `NewSite`、`Register[T]`、`Options{ListDisplay,SearchFields,ListFilter,PerPage,Permission,Actions,Inlines}`、`Inline{Table,FKColumn,DisplayFields,Fields,Permission,PKColumn}`、`Site.SetAuth`、`Site.Handler`、`ModelAdmin.AddAction` |
| `auth` | `django.contrib.auth` | `HashPassword` / `VerifyPassword`、`NewManager`、`Login` / `Logout` / `CurrentUser`、`RequireAuth`、`SetPermissions` / `HasPermission` / `RequirePermission`、`EnsureAuthTables`、`NewPGStore` / `NewPGPermissionStore`、`SetPermissionStore`、`CreateUser` / `VerifyUser` |
| `signals` | `django.dispatch` | `New` / `Connect` / `Send`、`Default`、`PreSave/PostSave/PreDelete/PostDelete`、`NewPGTransport`（`Notify/Emit/Listen/CleanupOutbox/Close`） |
| `jobs` | `django-q2` / Celery 简版 | `EnsureTable`、`New`、`Register`、`Enqueue`（`WithRunAt/WithMaxAttempts/WithUniqueKey`）、`RunOnce`、`Run`、`Schedule`、`SetBackoff` |
| `sse` | Channels（SSE 视角） | `NewBroker`、`Subscribe`、`Publish`、`Handler(Options)`、`PublishHandler`、`SubscriberCount`、`Drops`、`Close` |
| `testutil` | 测试夹具 | `TestDSN`、`DSN`、`OpenTestDB`、`MustExec`、`ResetTables` |

## 各子系统示例

### 迁移：模型 → 快照 → diff → 迁移文件 → 执行 / 回滚

```go
import "github.com/Lawyer-ray/godjango/migrations"

snap := migrations.SnapshotFromModels([]*orm.Meta{orm.MetaOf[User]()})
ops := migrations.Diff(&migrations.Snapshot{}, snap) // 空库 → 建表
path, err := migrations.WriteMigration("migrations", "init", ops) // → migrations/0001_init.json

applied, err := migrations.Migrate(ctx, db, "migrations")   // 幂等：已应用的跳过
rolled, err := migrations.Rollback(ctx, db, "migrations", 1) // 倒序回滚最近 1 份
dbSnap, err := migrations.SnapshotFromDB(ctx, db.Pool)       // 读回真实库结构做对照
```

### Admin + Auth：反射后台，可选登录与权限

```go
site := admin.NewSite(db)
admin.Register[User](site, admin.Options{
	ListDisplay:  []string{"name", "age", "active"},
	SearchFields: []string{"name", "email"}, // ?q=xxx → ILIKE OR
	ListFilter:   []string{"active"},        // ?f_active=true
	PerPage:      20,
	Permission:   "users", // 配合 SetAuth：按 users.view / .add / .change / .delete 校验
})
postAdmin := admin.Register[Post](site, admin.Options{ListDisplay: []string{"title", "views"}})
postAdmin.AddAction("publish", "发布所选", func(ctx context.Context, db *orm.DB, items []Post) error {
	// 类型安全的批量操作
	return nil
})

mgr := auth.NewManager(auth.NewMemoryStore(), "gj_session", 24*time.Hour)
site.SetAuth(mgr) // 可选；不设置则不校验

mux := http.NewServeMux()
mux.Handle("/admin/", site.Handler())
mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
	_ = mgr.Login(w, r, 42) // 实际项目里先查用户表 + auth.VerifyPassword
})
http.ListenAndServe(":8080", mux)
```

路由：`GET /admin/`（索引）、`GET /admin/<table>/`（列表 `?page=&q=&sort=&f_<col>=`）、
`GET|POST /admin/<table>/new/`、`GET|POST /admin/<table>/<pk>/change/`、`POST /admin/<table>/<pk>/delete/`、`POST /admin/<table>/action/`。
表单强制 `_csrf`（HMAC token 由站点随机密钥签发）。

### Signals：进程内总线与跨进程 PGTransport

```go
// 进程内：orm 的 Create/Save/Delete 会自动发 PreSave/PostSave/PreDelete/PostDelete
unsub := signals.Connect(signals.PostSave, func(payload any) {
	log.Printf("saved: %v", payload) // map[table:users pk:1]
})
defer unsub()

// 跨进程：PostgreSQL LISTEN/NOTIFY（不引入 Redis 等新依赖）
tr, err := signals.NewPGTransport(ctx, dsn, "godjango_events")
if err != nil {
	log.Fatal(err)
}
defer tr.Close(ctx)
go tr.Listen(ctx, signals.Default) // 别的进程发的事件注入本地 Bus（跳过自己的）
_ = tr.Emit(ctx, signals.Default, signals.PostSave, map[string]any{"table": "users", "pk": 1})
```

超过 8000 字节的 payload 会自动落到 `gj_signal_outbox` 表，NOTIFY 只传行号引用；`Listen` 取走即删，
`CleanupOutbox(ctx, olderThan)` 清理监听端崩溃留下的残留。

### Jobs：PostgreSQL 驱动的异步队列

```go
if err := jobs.EnsureTable(ctx, db.Pool); err != nil { log.Fatal(err) }
q := jobs.New(db)
q.Register("send_email", func(ctx context.Context, payload []byte) error {
	var p struct{ To string `json:"to"` }
	if err := json.Unmarshal(payload, &p); err != nil {
		return err
	}
	return sendEmail(p.To)
})

// 唯一键幂等：同 key 重复入队返回 (已有 id, created=false, nil)
id, created, err := q.Enqueue(ctx, "send_email", map[string]string{"to": "a@b.c"},
	jobs.WithUniqueKey("email:a@b.c"), jobs.WithMaxAttempts(5))

// 定时：@every 30s 或 5 段 cron（分钟级）
q.Schedule("nightly-report", "0 3 * * *", "report", nil)

go q.Run(ctx) // 阻塞 worker；ctx 取消时优雅退出
```

### SSE：广播 Broker + 标准端点

```go
broker := sse.NewBroker()
mux := http.NewServeMux()
mux.Handle("/events", broker.Handler(sse.Options{Heartbeat: 15 * time.Second, Retry: 3 * time.Second}))
mux.Handle("/publish", broker.PublishHandler()) // POST {"name":"...","data":"..."} → 202
http.ListenAndServe(":8080", mux)

// 任意协程广播；非阻塞，慢消费者缓冲满时丢弃并计入 Drops()
broker.Publish(sse.Event{ID: "1", Name: "user.created", Data: []byte(`{"id":1}`)})
```

## 本地开发与测试

测试只连本地 `godjango_test*` 库，**绝不触碰业务库**。默认走 Unix socket + peer 认证（Linux 本机），
也可用环境变量换成 TCP DSN（见 CI 配置 `.github/workflows/ci.yml`）。

```bash
# 1) 建 4 个测试库（用当前系统用户即可）
for db in godjango_test godjango_test_migrations godjango_test_admin godjango_test_jobs; do
  createdb "$db"
done

# 2) 常用命令（也有 Makefile：build / vet / test / race / cover / bench / demo / lint）
go build ./...
go vet ./...
gofmt -l .

go test -race -count=1 ./...
go test -coverprofile=coverage.txt -covermode=atomic ./... && go tool cover -func=coverage.txt | tail -1
go test -bench=. -benchmem -run='^$' ./...

go run ./cmd/demo                  # 一条命令全栈演示（ORM/迁移/signals/auth/admin/jobs/SSE）
go run ./scripts/ssebench -n 1000  # SSE 1000 并发压测
```

| 环境变量 | 默认值 | 用途 |
|---|---|---|
| `GODJANGO_TEST_DSN` | `postgres:///godjango_test?host=/var/run/postgresql` | `orm` / `signals` 测试库 |
| `GODJANGO_TEST_MIGRATIONS_DSN` | `postgres:///godjango_test_migrations?host=/var/run/postgresql` | `migrations` 测试库 |
| `GODJANGO_TEST_ADMIN_DSN` | `postgres:///godjango_test_admin?host=/var/run/postgresql` | `admin` 测试与基准 |
| `GODJANGO_TEST_JOBS_DSN` | `postgres:///godjango_test_jobs?host=/var/run/postgresql` | `jobs` 测试库 |
| `GODJANGO_TEST_AUTH_DSN` | `postgres:///godjango_test_auth?host=/var/run/postgresql` | `auth` 持久化存储测试库 |
| `GODJANGO_DSN` | 同默认测试库 | `cmd/demo` 连接串 |

## 实测数据（2026-12-19，本机实测，明细见 [docs/BENCH.md](docs/BENCH.md)）

| 包 | 语句覆盖率 |
|---|---:|
| `admin` | 100.0% |
| `auth` | 100.0% |
| `jobs` | 100.0% |
| `migrations` | 100.0% |
| `orm` | 100.0% |
| `signals` | 100.0% |
| `sse` | 100.0% |
| **核心 7 包合计** | **100.0%** |

> 口径：核心 7 个库包的 Go 语句覆盖率（`go test -coverprofile=... -covermode=atomic ./admin ./auth ./jobs ./migrations ./orm ./signals ./sse` 后 `go tool cover -func` 的 total）。`cmd/demo`、`scripts/ssebench`、`testutil` 是入口/测试夹具，不计入；每个函数均 100.0%，无不可达死代码（测试过程中发现并删除的不可达分支在提交说明里逐条记录）。

- `go test -race -count=1 ./...`：7 个测试包全绿（345 个测试函数）。
- `GOBIN=/tmp/gobin scripts/branchcov.sh`（gobco 条件覆盖）：**2136/2180 = 98.0%**，逐包 ≥95%（admin 482/482、auth 102/102、jobs 160/160、migrations 394/402、orm 898/934、signals 68/68、sse 32/32）。
- 新特性基准：`BenchmarkSubqueryFilter` ≈ 1.5 ms/op（339 allocs）、`BenchmarkCaseAnnotate` ≈ 194 µs/op（217 allocs）、`BenchmarkM2MAll` ≈ 114 µs/op（79 allocs），均含真实 PG 往返。
- `go run ./scripts/ssebench -n 1000`：`connections=1000 errors=0 p50_ms=124.49 p95_ms=191.65 p99_ms=197.76`
  （`-publish` 模式 p50 95.68 / p95 122.00 / p99 126.10；数值随机器负载波动，以同机重复测量为准）。
- 基准（`BenchmarkMetaOf` ≈ 27 ns/op 零分配、`BenchmarkPublish` ≈ 200 ns/op 零分配、`BenchmarkQuerySetFilter` ≈ 150 µs/op 含真实 PG 往返）见 `docs/BENCH.md`。

## 项目结构

```
orm/          模型元数据、Q 条件树、泛型 QuerySet、CRUD、事务、关联预取、F/Subquery/Case/ManyToMany、读写分离
migrations/   模型/DB 快照、Diff、迁移文件读写、RunPython 数据迁移、依赖图、Plan、Migrate / Rollback、auto_now 触发器
admin/        反射自动 CRUD 后台（列表/搜索/筛选/非等值后缀/分页/CSRF/权限/批量 action/inline 子表）
auth/         argon2id 口令、cookie session、权限中间件、PG 持久化会话/权限存储
signals/      进程内事件总线 + PG LISTEN/NOTIFY 跨进程传输（大 payload outbox 回退）
jobs/         PostgreSQL 任务队列（重试、租约回收、唯一键、cron）
sse/          SSE Broker / Handler / PublishHandler
testutil/     测试库连接夹具
cmd/demo/     一键全栈演示入口
scripts/ssebench/  1000 并发 SSE 压测
docs/DESIGN.md     架构决策与模块设计
docs/BENCH.md      基准与覆盖率原始记录
docs/DJANGO-COMPARE.md  与 Django 的能力 / 覆盖 / 基准对比
docs/agents/       多 agent 并行切片、独立复核报告与修复记录
```

## 设计边界（有意为之）

- **读写分离不保证事务内强一致**：只读查询默认走 `ReadPool`；事务里要读自己刚写的数据，用 `WithExec(tx)` 或 `TransactionCtx`。
- **`Only` / `Defer` 未投影字段保持 Go 零值**：Go 侧不做延迟加载与回查（不像 Django 的 deferred attribute）。
- **PG NOTIFY 本身有 8000 字节上限**：超过时自动走 `gj_signal_outbox` 表 + 引用 NOTIFY 回退，不静默截断。
- **Admin 是最小可用实现**：服务端渲染的纯 HTML 页面（无前端主题/JS 交互），路由与语义对齐 `django.contrib.admin` 核心。
- **Session 默认存内存**：`auth.Store` 是接口；生产环境可挂 `auth.NewPGStore(pool)` + `auth.EnsureAuthTables`（多实例共享），或换 Redis 实现。
- **cron 为分钟粒度**：5 段标准 cron（分 时 日 月 周），秒级周期用 `@every <duration>`。

## 文档

- [docs/DESIGN.md](docs/DESIGN.md) — 架构决策与各子系统设计、能力补齐记录
- [docs/BENCH.md](docs/BENCH.md) — 基准测试、SSE 压测、语句/条件覆盖率原始输出
- [docs/DJANGO-COMPARE.md](docs/DJANGO-COMPARE.md) — 与 Django 的能力对照、覆盖率与基准对比
- [docs/agents/](docs/agents/) — 多 agent 并行切片记录与 3 份独立复核报告

## License

[MIT](LICENSE) © 2026 HuangSong

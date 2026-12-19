# godjango

用 Go 重写 Django 的「内核」——ORM、迁移、Admin、auth、signals、任务队列、SSE。

> 目标不是 1:1 复刻 Django 的每个子系统，而是把 Django 的关键抽象（Model 元数据 / 惰性 QuerySet / Q 组合 /
> 迁移 diff / 反射自动 Admin / session 权限 / signals / 后台任务 / 长连接）以 Go 惯用法重新实现，
> 当成一个可长期维护的框架项目来打磨。

## 快速开始

```bash
# 依赖：Go 1.26+（本机 /usr/bin/go 由 Ubuntu 官方 apt 提供）、本机 PostgreSQL 18。
# 测试库约定（Unix socket + peer 认证，不碰任何业务库）：
#   godjango_test / godjango_test_migrations / godjango_test_admin / godjango_test_jobs
go build ./...
go vet ./...
go test -race ./...
go test -coverprofile=coverage.txt ./... && go tool cover -func=coverage.txt | tail -n 20
go test -bench=. -benchmem -run=^$ ./...
go run ./cmd/demo            # 一条命令全栈演示（ORM/迁移/signals/auth/admin/jobs/SSE，连 godjango_test）
go run ./scripts/ssebench -n 1000   # SSE 1000 并发压测
```

`make` 目标：`build` / `vet` / `test` / `race` / `cover` / `bench` / `demo`。

环境变量（均有默认值，可不设）：
- `GODJANGO_TEST_DSN`：测试库连接串，默认 `postgres:///godjango_test?host=/var/run/postgresql`（`testutil.TestDSN`）。
- `GODJANGO_DSN`：`cmd/demo` 的数据库连接串，默认同 `godjango_test`。

`cmd/demo` 是 Success criteria 3 的一键验收：依次演示模型元数据、迁移 `diff → migrate → rollback → 幂等`、
QuerySet（filter/exclude/Q/排序/分页/聚合/annotate/select_related/prefetch/事务/行锁/JSONB）、signals、
auth（argon2id + session + 权限中间件）、admin（列表/搜索/新建/编辑/删除）、jobs（唯一键 + RunOnce）、
SSE（Broker + 标准 Handler + 读流首帧），最后自动清理演示表。

## 目前实测数据（2026-12-19 复核修复后，详见 docs/BENCH.md）

- `go test -race -count=1 ./...`：7 个测试包全绿
- 核心 7 包覆盖率合计 **77.7%**（admin 78.4% / auth 92.6% / jobs 73.2% / migrations 76.7% / orm 77.2% / signals 74.8% / sse 86.7%，均 ≥ 70%）
- SSE `go run ./scripts/ssebench -n 1000`：`connections=1000 errors=0 p50_ms=126.38 p95_ms=178.10 p99_ms=184.45`
  （`-publish` 模式：p50 81.63 / p95 107.27 / p99 121.31）
- 基准与覆盖率明细见 `docs/BENCH.md`；架构与设计决策见 `docs/DESIGN.md`
- 3 份独立复核报告与修复清单见 `docs/agents/review-*.md`、`docs/agents/final-verify.md`

## 与 Django 能力对照表

| Django | godjango | 状态 |
|---|---|---|
| `models.Model` + 字段类型 | struct + `db:"pk;auto;unique;null;json;column=;default=;fk=;auto_now"` tag；`orm.MetaOf[T]()` 反射 | ✅ |
| `Model.objects.filter(...)` | `orm.NewQuerySet[T](db).Filter(orm.New("field", "=", v))`（不可变、链式） | ✅ |
| `Q` 对象（AND/OR/NOT） | `orm.New(...).Or(...).And(...)` + `orm.And/Or/Not` | ✅ |
| `exclude()` | `QuerySet.Exclude(q)` | ✅ |
| `annotate()` / `aggregate()` | `QuerySet.Annotate(alias, expr)` + `GroupBy` + `Values`；`QuerySet.Aggregate(map)` | ✅ |
| `select_related` | `QuerySet.SelectRelated("Author")`（LEFT JOIN 回填） | ✅ |
| `prefetch_related` | `orm.PrefetchRelated[T, R](ctx, e, items, "AuthorID", "Author")`；多层：`orm.PrefetchNested(ctx, e, items, "Author", "Country")` | ✅ |
| `order_by` / `limit` / `offset` | `OrderBy("-age", "name")` / `Limit` / `Offset` | ✅ |
| `transaction.atomic` | `db.Transaction(ctx, fn, opts...)` + `WithExec(tx)` / `CreateWith` / `SaveWith` | ✅ |
| `select_for_update()` | `QuerySet.SelectForUpdate()`（事务内） | ✅ |
| `get()` / `DoesNotExist` | `QuerySet.Get` / `GetByPK` → `orm.ErrNotFound` / `ErrMultipleObjects` | ✅ |
| `makemigrations`（模型 diff） | `migrations.SnapshotFromModels` + `Diff` + `WriteMigration` | ✅（见 migrations 包） |
| `migrate` / 回滚 / 幂等 | `migrations.Migrate` / `migrations.Rollback`（`gj_migrations` 记录） | ✅ |
| `django.contrib.admin` | `admin.Register[T](site, Options{...})` + `Site.Handler()`（列表/搜索/筛选/分页/排序 + new/change/delete） | ✅ |
| `django.contrib.auth`（口令） | `auth.HashPassword` / `VerifyPassword`（argon2id） | ✅ |
| session / 登录态 | `auth.Manager`（cookie + `MemoryStore`）、`RequireAuth` 中间件 | ✅ |
| 权限 | `auth.SetPermissions` / `HasPermission` / `RequirePermission`（403） | ✅ |
| `django.db.models.signals` | `signals.Bus`（Connect/Send/Default）+ `PreSave/PostSave/PreDelete/PostDelete` | ✅ |
| `django-q2`（异步任务 + cron） | `jobs.Queue`（PG 表 `FOR UPDATE SKIP LOCKED`、重试、唯一键、`@every`/5 段 cron） | ✅ |
| Channels / SSE | `sse.Broker` + `Handler`（标准 SSE、心跳、慢消费者隔离）+ `PublishHandler` | ✅ |
| `F()` 表达式（DB 侧自增） | `orm.F("views").Add(1)` / `RawExpr`；`QuerySet.Update(ctx, map[string]any{...})` | ✅ |
| `defer()` / `only()`（部分列查询） | `QuerySet.Only(...)` / `QuerySet.Defer(...)`（主键始终保留） | ✅ |
| 迁移 diff 的外键/索引/Auto 位 | `diffForeignKeys`、普通索引 DROP+CREATE、`bigint↔bigserial`；`orm` tag `index` | ✅ |
| Admin 权限、批量 action | `Options.Permission` + `Site.SetAuth`（401/403）；`ModelAdmin.AddAction` + 内置 `delete_selected` | ✅ |
| 读写分离 | `orm.OpenReadWrite(ctx, writeDSN, readDSN)` → 只读走 `ReadPool`，写/事务走主池 | ✅ |
| 跨进程 signals | `signals.NewPGTransport(ctx, dsn, channel)`（PG LISTEN/NOTIFY，零新依赖） | ✅ |

## 目录结构

```
orm/          模型元数据、Q 条件树、QuerySet、CRUD、事务、关联加载、注解
migrations/   模型/数据库快照、diff、迁移文件读写、Migrate/Rollback
admin/        反射自动 CRUD（列表/搜索/筛选/分页/new/change/delete）
auth/         argon2id 口令、cookie session、权限中间件
signals/      进程内事件总线
jobs/         PG 驱动的异步任务队列（重试、唯一键、cron）
sse/          SSE Broker / Handler / PublishHandler
testutil/     测试库连接夹具（只连 godjango_test*）
cmd/demo/     可运行演示入口
scripts/ssebench/  1000 并发 SSE 压测脚本
docs/DESIGN.md     架构决策
docs/BENCH.md      基准结果
docs/agents/       多 agent 并行切片与复核记录
```

## 能力边界

原先的 7 项缺口（F 表达式 / only-defer / 多层 prefetch / 读写分离 / 迁移 FK·索引·Auto 位 /
Admin 权限与批量 action / 跨进程 signals）此后又追补 4 项（TransactionCtx 事务上下文自动传播 /
`auto_now` DB 触发器 / `PrefetchMany` 反向一对多 / 大 payload outbox 回退），详见
`docs/DESIGN.md` §9 的「能力补齐记录」。

仅剩两条有意为之的边界：读写分离不保证事务内强一致（用 `WithExec(tx)` 或 `TransactionCtx`）；
PG NOTIFY 本身 8000 字节上限（超长走 `gj_signal_outbox` 表回退）。

# godjango 设计文档（DESIGN）

> 目标：用 Go 重写 Django 的「内核」——ORM / 迁移 / Admin / auth / signals / 任务队列 / SSE。
> 定位：不是把 Django 每个子系统都 1:1 复刻，而是把 Django 的**关键抽象**在 Go 里用最贴合 Go 惯用法的方式实现。
> 决策日期：2026-12-19。证据与数据见各节。

## 1. 模块边界（单一职责，可独立测试）

| 包 | 对应 Django 子系统 | 依赖 |
|---|---|---|
| `orm` | `django.db.models`（Model/QuerySet/Q）+ `transaction` | 仅 `pgx/v5` |
| `migrations` | `django.db.migrations`（makemigrations diff + migrate + rollback） | `orm`（元数据）+ 标准库 |
| `admin` | `django.contrib.admin`（反射自动 CRUD 页面） | `orm` + 标准库 `net/http` |
| `auth` | `django.contrib.auth`（口令散列 + session + 权限中间件） | `x/crypto/argon2` |
| `signals` | `django.dispatch`（django.db.models.signals） | 标准库 |
| `jobs` | `django-q2`（异步任务 + 唯一约束 + cron） | `pgx/v5`（PG 表做队列） |
| `sse` | Django Channels 的 SSE 替代（长连接） | 标准库 |
| `testutil` | 测试基础设施（仅测试用） | `orm` |

设计原则：
1. **零新依赖优先**：除 `pgx`（PG 驱动）与 `golang.org/x/crypto`（argon2id）外，其余全部标准库。
2. **窄接口、泛型优先**：`QuerySet[T any]`、`PrefetchRelated[T, R]`、`Register[T]`，靠 Go 1.26 泛型，不靠 codegen。
3. **反射做元数据**：`db:"pk;auto;unique;..."` struct tag → `Meta`（缓存，`sync.Map`），等价于 Django 的 `Model._meta`。
4. **SQL 拼接必须别名化**：JOIN 查询主表列一律 `"t"."col"`，避免 ambiguous column。

## 2. ORM 设计决策

### 2.1 字段元数据（`orm/meta.go`）
- `Meta` 由 `MetaOfType(reflect.Type)` 构建并缓存，字段载 `Field{GoName, Column, Type, Kind, PK, Auto, Unique, Nullable, HasDefault, Default, AutoNowAdd, AutoNow, FKTable, FKColumn}`。
- 表名：模型可实现 `TableName() string`；否则 `snake_case(类型名)` 复数化（`User`→`users`，`Category`→`categories`）。
- 主键必须显式 `db:"pk"`，缺失直接报错（不允许隐式 id；避免迁移时隐式列漂移）。
- `Kind`：`KindScalar`（普通列）、`KindJSON`（映射 PG `jsonb`，读写经 JSON 编解码）、`KindFK`（存被引用表主键值；`fk=table.col` 或按 `<字段名>ID` 约定）。

### 2.2 条件树 Q（`orm/q.go`）
- 结构：`qLeaf / qAnd / qOr / qNot`，不可变值对象，支持 `And / Or / Not` 组合。
- 运算符：`= != <> > >= < <= IN NOT IN LIKE ILIKE IS NULL IS NOT NULL CONTAINS`（JSONB `@>`）。
- `nil` 值等值判断自动转 `IS NULL`（与 Django 一致）。
- 空 `IN` 列表编译成 `FALSE`（`NOT IN` 编译成 `TRUE`），避免非法 SQL。

### 2.3 QuerySet（`orm/queryset.go`）
- 泛型 `QuerySet[T any]`，**不可变**——每个 `Filter/Exclude/OrderBy/Limit/Offset/SelectForUpdate` 返回克隆（对齐 Django QuerySet 语义）。
- `WithExec(Execer)` 绑定事务句柄；`Execer` 是 `*pgxpool.Pool` 与 `pgx.Tx` 的公共子集。
- 支持：`All / First / Count / Exists / Get`（`ErrNotFound` / `ErrMultipleObjects`）、`Aggregate(map[string]string)`、`Annotate(alias, expr) + GroupBy + Values`。
- 分页：`OrderBy/Offset/Limit` 直接拼 SQL；`PerPage` 在 Admin 层做。

### 2.4 关系加载
- `SelectRelated("Author")`：SQL 层 `LEFT JOIN`（每个关联一个别名 `r0, r1...`），扫描后回填到关联字段（支持指针/值两种结构字段）。
- `PrefetchRelated[T, R](ctx, e, items, fkField, dstField)`：批量 `WHERE pk IN (...)` 查一次关联表再回填（对齐 Django `prefetch_related`），避免 N+1。

### 2.5 扫描与 NULL
- 普通字段用 `reflect.New(T)`；可空字段用 `reflect.New(*T)`（pgx 支持 `**T` 承载 NULL），扫完按 nil 判断。
- `time.Time` 用 `timestamptz`；`KindJSON` 走 `encoding/json`；聚合值（`SUM` 返回 `pgtype.Numeric`）在 `AggregateResult.Int64/Float64` 兼容处理。

### 2.6 事务
- `db.Transaction(ctx, fn, opts...)`：开启→fn→提交/回滚；`opts` 可设只读/隔离级别。
- `SelectForUpdate()` 要求事务内使用（`WithExec(tx)`）。
- 事务内 CRUD 用 `CreateWith / SaveWith / GetByPKWith(ctx, tx, ...)`。

## 3. 迁移系统（migrations）设计

- 目标快照 `SnapshotFromModels([]*orm.Meta)` → `Snapshot{Tables: map[name]Table{Columns: map[name]Column}}`。
- 现状快照 `SnapshotFromDB(ctx, e)` 读 `information_schema`（排除 `gj_migrations`）。
- `Diff(from, to)` 生成 `[]Op{Up, Down}`：建表/删表/加列/删列/改列（类型、NULL、UNIQUE）。
- `WriteMigration(dir, name, ops)` 写 `migrations/<seq>_<name>.json`，`Migrate` 幂等（记录表 `gj_migrations`），`Rollback(steps)` 倒序执行 Down。

## 4. Admin 设计

- 泛型注册 `admin.Register[T](site, Options{ListDisplay, SearchFields, ListFilter, PerPage})`。
- `Site.Handler()` 路由：
  - `GET /admin/<table>/` 列表（分页 `?page=`、搜索 `?q=` → `ILIKE %q%` OR 组合、筛选 `?<col>=<val>`、排序 `?sort=col|-col`）
  - `GET/POST /admin/<table>/new/`、`GET/POST /admin/<table>/<pk>/change/`、`POST /admin/<table>/<pk>/delete/`
- 模板用 `html/template`（内嵌字符串），按字段类型反射生成输入控件（string→text、int/float→number、bool→checkbox、JSON→textarea+JSON 校验）。
- 错误：创建/更新失败 400 + 页面内错误；未知表/主键 404；非法方法 405。

## 5. auth 与 signals 设计

- 口令：argon2id（`x/crypto/argon2`，参数 t=1, m=64MiB, p=4, keyLen=32, salt=16B），编码格式 `argon2id$t$m$p$b64salt$b64hash`；校验常量时间比较。
- 会话：`Manager` + `Store` 接口（`MemoryStore` 线程安全实现），cookie 32 字节随机 token、`HttpOnly`、`SameSite=Lax`、`Path=/`；`RequireAuth` 401、`RequirePermission` 403（JSON）。
- 权限：`SetPermissions(userID, perms...)` / `HasPermission`。
- signals：`Bus`（RWMutex），`Connect(event, fn) (unsubscribe)`、`Send(event, payload)`；事件常量 `PreSave/PostSave/PreDelete/PostDelete`；`EmitPostSave(table, pk)`。全局 `Default` 总线 + 包级函数。

## 6. 任务队列（jobs）设计

- PG 表 `gj_jobs` 做队列（`SELECT ... FOR UPDATE SKIP LOCKED`），字段：`id, task, payload jsonb, status(pending/running/done/failed), run_at, attempts, max_attempts, unique_key, last_error, created_at, updated_at`。
- 唯一约束：`CREATE UNIQUE INDEX ... ON gj_jobs(unique_key) WHERE unique_key IS NOT NULL`，`Enqueue` 冲突时幂等返回 `(id, created=false, nil)`。
- 重试：handler 报错 → `attempts+1`；达 `max_attempts` 置 `failed`，否则回 `pending` 并指数退避 `run_at`。
- cron：`Schedule(name, spec, task, payload)` 支持 `@every <duration>` 与 5 段 cron（`* * * * *`、`*/N * * * *`），`Run` 内起调度 goroutine。
- `RunOnce(ctx)`：处理至多一条，便于测试与手动触发。

## 7. SSE 设计

- `Broker`：`Subscribe() (<-chan Event, cancel)`、`Publish(ev)` 非阻塞（慢消费者丢弃/断开，不拖垮其他订阅者）、`SubscriberCount()`、`Close()`。
- `Handler(opts)`：标准 SSE 头（`text/event-stream`、`no-cache`、`keep-alive`、`X-Accel-Buffering: no`），每次事件 `Flush`，心跳 `: ping\n\n`，`r.Context().Done()` 时退订返回。
- `PublishHandler()`：`POST` JSON `{"name","data"}` → 广播，202。
- 压测脚本 `scripts/ssebench`：`-n 1000` 并发连接，统计 connections/errors/p50/p95/p99。

## 8. 测试约定

- **只连 `godjango_test*` 库**（Unix socket + peer 认证，`postgres:///godjango_test?host=/var/run/postgresql`），绝不触碰任何业务库。
- 每个切片独立库：`godjango_test`（orm）、`_migrations`、`_admin`、`_auth`（内存，不连库）、`_jobs`、`_sse`（无库）。
- 测试表统一前缀：`gj_users/gj_posts/gj_authors/gj_books`（orm）、`gj_mig_*`、`gj_admin_*`、`gj_jobs`。
- 所有测试在 `-race` 下必须全绿；测试内不 sleep 超过 2s（cron 测试用 30ms 周期 + 300ms 窗口）。

## 9. 能力补齐记录（2026-12-19 后续追补）

原先 §9 列的 7 项「已知缺口」已全部实现（均有提交与测试）：

| 能力 | 接口 | 提交 |
|---|---|---|
| `F()` 表达式 + DB 侧自增 | `orm.F(field)` / `RawExpr` / `Add/Sub/Mul/Div`；`QuerySet.Update(ctx, map[string]any{...})`（Filter 右侧也接受 Expr） | `13bbf97` |
| `defer()` / `only()` 部分列投影 | `QuerySet.Only(fields...)` / `Defer(fields...)`；`scanRowsFields` 只限制投影列，主键始终保留 | `5fd700e` |
| 多层嵌套 `prefetch_related` | `orm.PrefetchNested(ctx, e, items, "Author", "Country")`（逐层 IN，无 N+1；指针/值字段都回填） | `5e050de` |
| 读写分离 | `orm.OpenReadWrite(ctx, writeDSN, readDSN)` → `DB.ReadPool`；只读走 read 池，写/事务走主池 | `c98c260` |
| 迁移 diff 的外键/索引/Auto 位 | `diffForeignKeys`（仅引用表在快照内时才发 Op）/ 普通索引 DROP+CREATE / `bigint↔bigserial`；`orm` tag `index` | `db03936` |
| Admin 权限 + 批量 action | `Options.Permission` + `Site.SetAuth(mgr)`（401/403，按 `.view/.add/.change/.delete`）；`ModelAdmin.AddAction` + 内置 `delete_selected` + `POST /admin/<table>/action/` | `7ac0bb1` |
| 跨进程 signals | `signals.NewPGTransport(ctx, dsn, channel)`（PG LISTEN/NOTIFY，零新依赖）；`Emit`=本地 Bus+NOTIFY，`Listen` 注入本地 Bus + origin 去重 | `935c04f` |
| 事务上下文自动传播 | `db.TransactionCtx(ctx, fn)`：fn 内直接调 `Create/Save/Delete/QuerySet.*/Update` 自动落在同一事务（无需 `WithExec`） | `ebc56dd` |
| `auto_now` 数据库触发器 | `migrations` 生成 `gj_autonow_set()` + `gj_autonow_<table>_<col>_trg` 触发器（auto_now=INSERT OR UPDATE，auto_now_add=INSERT）；`SnapshotFromDB` 读回 | `5a86824` |
| 反向一对多关系 | `orm.PrefetchMany(ctx, e, items, "Books")`（[]R / []*R，按子表 FKTable 自动推断外键；`db:"-;many=<table>.<col>"` 可显式指定） | `5711305` |
| 大 payload 跨进程事件 | 超 8000 字节自动落 `gj_signal_outbox` 表 + NOTIFY 带引用 id；`Listen` 取走即删；`CleanupOutbox` 兜底清理 | `74ee5b5` |

仍然存在的边界（有意为之，非缺口）：

- 读写分离不保证事务内强一致（事务里要读自己写的请用 `WithExec(tx)` 或 `TransactionCtx`）。
- PG NOTIFY 本身仍有 8000 字节上限；超过时走 outbox 表回退（而非静默截断，也不报错）。

> 复核 P0/P1/P2 的处置记录逐条见 `docs/agents/review-*.md`（均已标到提交号）。

## 10. 新特性（2026-12-19 第二轮：对标 Django 表达力 + 差异化）

### 10.1 ORM：Subquery / OuterRef / CountExpr、Case/When、ManyToMany

- **渲染上下文**：`Expr.render` 改为 `func(*renderCtx, *[]any) (string, error)`，`renderCtx{meta, alias, outer}`。
  顶层查询别名固定 `"t"`，子查询内层固定 `"sub"`；`F()` 按当前上下文别名渲染列，`OuterRef(field)`
  在子查询内解析 `outer.meta` 并渲染成 `"t"."col"`；脱离子查询渲染 `OuterRef` 报错。
- **`Subquery[T](qs)`**：把内层 `QuerySet[T]` 编译为 `(SELECT "sub"."col" FROM tbl AS "sub" WHERE ... [ORDER BY ...][LIMIT][OFFSET])`，
  默认投影内层主键列，`Only(唯一列)` 时投影该列；参数按外层已用 args 继续编号，因此可直接放在
  `Filter`/`Exclude` 右侧、`Update` 的 SET 值、`AnnotateExpr` 里。
- **`QuerySet.CountExpr()`**：`(SELECT COUNT(*) FROM tbl AS "sub" WHERE ...)`，内层 ORDER BY/LIMIT/OFFSET 忽略。
- **`AnnotateExpr(alias, Expr)`**：与 `Annotate(alias, rawSQL)` 并存；注解在 WHERE 之后编译，占位符与 args 顺序对齐。
- **`Case(When(cond, then)...).Else(v)`**：`CASE WHEN <cond> THEN <val> ... ELSE <val> END`，cond 复用 Q 编译规则
  （支持 Expr 右侧/OuterRef），then/else 可为普通值（占位符）或 Expr；可用于 `AnnotateExpr`、`Update`、`Filter` 右侧。
- **`ManyToMany[T,R]`**：`EnsureM2MTable(ctx, e, table, ownerCol, targetCol)` 幂等建中间表
  （联合主键 + 反向索引）；`NewManyToMany[T,R](db, table, ownerCol, targetCol)` 提供
  `Add`（幂等、去重、校验 owner/target 存在）、`Remove`、`Set`（事务内替换）、`All`（`[]R`）、`IDs`、`Count`。
- 限制：子查询只支持一层（别名固定 `"sub"`），不支持 `SelectRelated`/`SelectForUpdate`/`Defer`。

### 10.2 migrations：RunPython 数据迁移、依赖图、Plan

- `Op` 新增 `RunUp`/`RunDown`（json `run_up`/`run_down`，`omitempty`）；`MigrationFile` 新增 `Dependencies`（json `dependencies`，`omitempty`）。
- `RegisterPython(name, fn)`：并发安全进程内注册表，同名覆盖，`fn=nil` 注销；`PythonFunc = func(ctx, orm.Execer) error`。
- `WriteDataMigration(dir, name, runUp, runDown)`：写出数据迁移 JSON（序号沿用 `nextSeq`）；`runDown` 为空表示不可逆。
- `WriteMigrationWithDeps(dir, name, ops, deps...)`：带依赖声明；旧 `WriteMigration` 签名不变。
- `Migrate`：按依赖拓扑序（稳定：互不依赖保持文件名升序）应用；依赖必须已应用或位于本批待应用集合，缺失/成环报错且不应用任何迁移；
  每个 Op 在单事务内执行 `up` SQL 或 `run_up` 函数（失败整份回滚）；同一 Op 的 up 侧或 down 侧同时声明 `up`+`run_up`/`down`+`run_down` 视为非法报错。
- `Rollback`：按拓扑序逆序回退最近 steps 份（同层按序号降序），不先回退被后续迁移依赖的迁移；down 侧为空（含不可逆）跳过但删记录。
- `Plan(ctx, db, dir)`：只读返回按拓扑序将应用的未应用迁移文件名，不建表不改库；依赖缺失/环/文件损坏报错。
- 已知边界：`Rollback` 需读取全部已应用迁移文件构建依赖图，若记录表里有已应用但磁盘文件丢失会报错（已写入函数注释）。

### 10.3 admin：非等值筛选、Inline 子表；auth：PG 持久化

- **筛选**：`ListFilter` 声明的列支持 `?f_<col>__<suffix>=`，suffix ∈ `gt/gte/lt/lte/ne/contains/isnull/in`；
  等值 `?f_<col>=` 与裸列名/GoName 兼容保持；同列多条件按 AND；非法值/未知后缀 400 ValidationError；`contains` 仅文本/JSON 列。
- **Inline**：`Options.Inlines []Inline`，`Inline{Table, FKColumn, DisplayFields, Fields, Permission, PKColumn}`；
  编辑页渲染子表区块（新建页不展示）；路由
  `POST /admin/<table>/<pk>/inline/<inlineKey>/new/`、`POST .../inline/<inlineKey>/delete/<childPK>/`；
  校验 CSRF、父表 `change` 权限与 `Inline.Permission`；字段白名单（非白名单字段 400）；删除同时按父 FK 限定防越权。
- **auth PG 持久化**：`EnsureAuthTables(ctx, orm.Execer)` 幂等建 `auth_sessions`/`auth_permissions`/`auth_users`/`auth_groups`/`auth_user_groups`；
  `NewPGStore(e)` 实现 `Store`；`NewPGPermissionStore(e)` 实现 `PermissionStore`（`SetPermissions/HasPermission/ListPermissions`）；
  `Manager.SetPermissionStore(ps)` + `SetPermissionsContext`（写穿到存储，失败回落内存缓存）；最小 `CreateUser`/`VerifyUser`。

### 10.4 测试与覆盖

- 核心 7 包语句覆盖 **100.0%**（3655/3655）；`gobco -branch` 条件覆盖 **98.0%**（2136/2180，逐包 ≥95%）；脚本 `scripts/branchcov.sh`。
- 新增真实 PG 测试：`orm/subquery_test.go`、`orm/case_test.go`、`orm/manytomany_test.go`、`orm/bench_features_test.go`；
  `migrations/python_test.go`、`python_migrate_test.go`、`graph_test.go`、`plan_test.go`；
  `admin/filter_test.go`、`filter_internal_test.go`、`inline_test.go`、`inline_internal_test.go`；`auth/pg_store_test.go`。
- 与 Django 的能力/覆盖/基准对照见 `docs/DJANGO-COMPARE.md`。

# godjango vs Django：能力、覆盖与基准对照（2026-12-19 实测）

> 对比基准：Django `stable/6.1.x`（commit `9ddf41b`，2026-12-11，本机临时克隆后用官方
> `tests/.coveragerc` 实跑 19,753 个测试、PostgreSQL 18.7、`--parallel=16`）。
> godjango：本机分支 `test/coverage-100`，PostgreSQL 18.7，`go test -race -count=1 ./...` 全绿。
> 所有数字都是本机同一天实测，不是引用二手资料。

## 1. 一句话结论

| 维度 | godjango | Django 6.1.x（对应子系统） | 判断 |
|---|---:|---:|---|
| **语句覆盖率**（Go cover / coverage.py 行） | **100.0%**（3655/3655） | 95.9%（27,685 stmts） | godjango 更高（口径不同：Go 只算语句） |
| **条件/分支覆盖率** | **98.0%**（gobco：2136/2180，逐包 ≥95%） | 92.6%（coverage.py branch） | godjango 更高，**同口径可比** |
| 代码体量（生产语句） | 3,655 statements（8,368 行 Go） | 27,685 statements（对应子系统） | Django 约 **7.6×** |
| 测试量 | 345 个测试函数（14,708 行测试 Go） | 19,753 个测试（全量） | Django 约 **57×** |
| 数据库后端 | PostgreSQL only | SQLite / MySQL / MariaDB / Oracle / PG | Django 更广 |
| 依赖 | 仅 `pgx/v5` + `x/crypto` | 大量 contrib/第三方 | godjango 极简 |

**准确说法**：在「相同子系统、相同覆盖口径（条件/分支）」上，godjango 的测试覆盖已经**超过** Django
（98.0% vs 92.6%）；但 Django 的工程体量大 7.6 倍、测试量大得多，并覆盖多数据库与更多子系统。
godjango 在 **SSE、跨进程 signals、内置 PG 队列、单二进制部署、零代码生成** 上是 Django core 没有的差异化能力。

## 2. 覆盖率实测对照

### 2.1 语句覆盖率（`go tool cover -func`，核心 7 包）

| 包 | 语句命中/总数 | 语句覆盖率 |
|---|---:|---:|
| `admin` | 681/681 | 100.0% |
| `auth` | 218/218 | 100.0% |
| `jobs` | 305/305 | 100.0% |
| `migrations` | 659/659 | 100.0% |
| `orm` | 1547/1547 | 100.0% |
| `signals` | 140/140 | 100.0% |
| `sse` | 105/105 | 100.0% |
| **合计** | **3655/3655** | **100.0%** |

`go tool cover -func` 中不存在任何低于 100.0% 的函数。

### 2.2 条件（分支）覆盖率（`gobco -branch`，与 coverage.py branch 同口径）

| 包 | 条件命中/总数 | 覆盖率 |
|---|---:|---:|
| `admin` | 482/482 | 100.0% |
| `auth` | 102/102 | 100.0% |
| `jobs` | 160/160 | 100.0% |
| `migrations` | 394/402 | 98.0% |
| `orm` | 898/934 | 96.1% |
| `signals` | 68/68 | 100.0% |
| `sse` | 32/32 | 100.0% |
| **合计** | **2136/2180** | **98.0%** |

一键复跑：`GOBIN=/tmp/gobin scripts/branchcov.sh`（gobco 是外部可选工具，不写入 `go.mod`）。

### 2.3 Django 侧实测（coverage.py，`tests/.coveragerc`：branch=True，排除 locale/tests/autoreload）

| 统计范围 | 语句数 | 行覆盖 | 分支覆盖 | 综合 |
|---|---:|---:|---:|---:|
| Django 全量 | 75,525 | 81.4% | 79.5% | 80.9% |
| 去掉 GIS（本机无 GDAL/GEOS 导致 0%）与未测的多数据库后端 | 64,483 | 94.8% | 90.8% | 93.8% |
| **与 godjango 对应的子系统**（`db.models` + `db.migrations` + `contrib.admin` + `contrib.auth` + `dispatch` + `contrib.sessions` + `contrib.contenttypes`） | 27,685 | **95.9%** | **92.6%** | **95.0%** |

> 注：Django 官方 CI（`.github/workflows/coverage_tests.yml`）只在 PR 打 `coverage` 标签时跑
> diff-cover，不发布全局覆盖率徽章；上表是本机用官方 `.coveragerc` 实跑 19,753 个测试得到的结果
> （1 个失败为 `test_strindex.test_unicode_values` 受本机 `zh_CN.UTF-8` collation 影响，与覆盖率无关；
> 671 skipped / 9 expected failures）。

## 3. 能力对照（godjango 已覆盖 vs Django 核心）

| Django 能力 | godjango 对应 | 状态 |
|---|---|---|
| 模型 `Meta`（tag → 元数据，缓存） | `orm.MetaOf[T]()`（struct tag `db:"..."`） | ✅ |
| 不可变 `QuerySet` 链式 API | 泛型 `orm.QuerySet[T]`（Filter/Exclude/OrderBy/…） | ✅ |
| `Q` 对象（AND/OR/NOT） | `orm.Q` + `New/And/Or/Not` | ✅ |
| `F()` / `Q` 右侧表达式 | `orm.F` / `RawExpr` / `Add/Sub/Mul/Div` | ✅ |
| `QuerySet.update()` 的 SET 表达式 | `QuerySet.Update(ctx, map)` | ✅ |
| **`Subquery` / `OuterRef`** | `orm.Subquery[T]` / `orm.OuterRef` / `QuerySet.CountExpr` | ✅（本次新增） |
| **`Case` / `When`** | `orm.Case(orm.When(cond, then)...).Else(v)` | ✅（本次新增） |
| **`ManyToManyField`** | `orm.NewManyToMany[T,R]` + `EnsureM2MTable` + `Add/Remove/Set/All/IDs/Count` | ✅（本次新增，显式 through 表助手） |
| `only()` / `defer()` | `QuerySet.Only` / `Defer` | ✅ |
| `select_related`（LEFT JOIN） | `QuerySet.SelectRelated` | ✅ |
| `prefetch_related`（含嵌套、反向） | `PrefetchRelated` / `PrefetchNested` / `PrefetchMany` | ✅ |
| `annotate` / `aggregate` / `values` | `Annotate` / `AnnotateExpr` / `GroupBy` / `Aggregate` / `Values` | ✅ |
| `select_for_update` | `QuerySet.SelectForUpdate` | ✅ |
| 事务 `atomic` / 嵌套 / 只读 | `DB.Transaction` / `TransactionCtx` / `TransactionOptions` | ✅（单层事务） |
| 读写分离（`DATABASES` 多路由） | `OpenReadWrite`（主池 + 读池） | ✅（无事务内强一致） |
| `transaction.on_commit` | 未实现（可自行在 TransactionCtx 后再做） | ❌ |
| `defer/only` 延迟回查 | Go 零值（设计边界） | ⚠️ 有意差异 |
| **`makemigrations` diff**（列/类型/默认值/主键/唯一/FK/索引/自增/`auto_now` 触发器） | `migrations.Diff` + `SnapshotFromDB` | ✅ |
| **`RunPython` 数据迁移** | `RegisterPython` + `WriteDataMigration`（事务内执行、可回滚） | ✅（本次新增） |
| **迁移依赖图（`dependencies`、`Plan`）** | `MigrationFile.Dependencies` + `WriteMigrationWithDeps` + 稳定拓扑排序 + `Plan` | ✅（本次新增） |
| `migrate` / `rollback --fake` | `Migrate` / `Rollback`（无 `--fake`） | ⚠️ 部分 |
| Admin 自动 CRUD（列表/搜索/筛选/排序/分页/新建/编辑/删除/CSRF） | `admin.Register[T]` + `Site.Handler` | ✅ |
| Admin 权限（view/add/change/delete，401/403） | `Options.Permission` + `Site.SetAuth` | ✅ |
| Admin 批量 action | `AddAction` + 内置 `delete_selected` | ✅ |
| **Admin `list_filter` 非等值** | `f_<col>__gt/gte/lt/lte/ne/contains/isnull/in` | ✅（本次新增） |
| **Admin Inline（一对多子表）** | `Options.Inlines` + `Inline{Table,FKColumn,Fields,Permission,PKColumn}` | ✅（本次新增） |
| Admin 自定义主题/JS/`list_editable`/历史 | 无（纯服务端 HTML） | ❌ |
| Auth：argon2id 口令 | `HashPassword` / `VerifyPassword`（常量时间） | ✅ |
| Auth：Session | `Manager` + `Store`（`MemoryStore` / `PGStore`） | ✅（本次新增 PG 持久化） |
| Auth：权限 | `SetPermissions` / `HasPermission`；可选 `PGPermissionStore` + `EnsureAuthTables` | ✅（本次新增持久化） |
| Auth：用户/组模型 | 最小 `auth_users` / `auth_groups` / `auth_user_groups` + `CreateUser`/`VerifyUser` | ✅（最小集） |
| Signals（`pre_save/post_save/pre_delete/post_delete`） | `signals.Bus` + `Emit*` + `PGTransport`（跨进程 LISTEN/NOTIFY） | ✅（跨进程 + outbox 回退） |
| 任务队列（Django 本身无，`django-q2`/Celery 生态） | `jobs`（PG `SKIP LOCKED`、重试退避、租约回收、cron） | ✅ |
| 长连接（Channels） | `sse.Broker` + Handler + PublishHandler | ✅ |
| 多数据库后端（SQLite/MySQL/Oracle） | 仅 PostgreSQL | ❌ 有意为之 |
| 模板 / Forms / i18n / 静态文件 / 缓存 / 邮件 / 校验器 | 无 | ❌ 有意为之（非内核范围） |
| GIS | 无 | ❌ |

## 4. 基准对照（真实 PostgreSQL 往返，本机同一天）

godjango 侧（`go test -bench`，`-benchtime=200ms`，含真实 PG）：

| 基准 | 耗时 | 内存/分配 | 说明 |
|---|---:|---:|---|
| `BenchmarkQuerySetFilter` | ≈ 150–160 µs/op | 6,187 B / 118 allocs | 10 行表，`active=true ORDER BY age DESC LIMIT 5` |
| `BenchmarkSubqueryFilter` | ≈ 1.5–2.9 ms/op | 14–22 KB / 339–465 allocs | 50 post × 50 comment 相关子查询过滤 |
| `BenchmarkCaseAnnotate` | ≈ 164–194 µs/op | 12.9 KB / 217 allocs | 20 行 CASE WHEN 注解 + Values |
| `BenchmarkM2MAll` | ≈ 112–114 µs/op | 2.4 KB / 79 allocs | 多对多 All 读取 10 条关联 |
| `BenchmarkMetaOf` | ≈ 27 ns/op | 0 B / 0 allocs | 反射元数据缓存命中（CPU 侧） |
| `BenchmarkJSONMarshal` | ≈ 2.1 µs/op | 304 B / 5 allocs | 模型 struct JSON 序列化（CPU 侧） |
| `BenchmarkPublish`（sse） | ≈ 200 ns/op | 0 B / 0 allocs | 单订阅者广播（CPU 侧） |

Django 侧**未做同负载基准**（本轮只实测覆盖率，未跑 `django-benchmark`/`asv` 套件）；因此这里
**不做数值结论**，只保留 godjango 的回归基线，供后续同机对比。若要对比，应在同机同 PG 上跑
等价模型与查询（`ORM` 层单查询延迟主要受 SQL 往返支配，框架差异通常在微秒级）。

## 5. 仍然存在的差距（诚实清单）

1. **体量**：3,655 vs 27,685 生产语句（对应子系统）；345 个测试函数 vs 19,753 个 Django 测试。
2. **多数据库**：只支持 PostgreSQL；Django 有 SQLite/MySQL/Oracle 后端且本轮实测被未测后端拖低。
3. **Django 有而 godjango 无**：模板、Forms、URL 路由/中间件体系、i18n、静态文件、缓存框架、
   邮件、安全中间件、GIS、`list_editable`/Admin 历史、`on_commit`、`--fake` 迁移、多表继承/代理模型、
   数据迁移的完整 `apps` 历史环境（godjango 的 RunPython 回调直接收 `(ctx, orm.Execer)`）。
4. **分支覆盖剩余 44 条**：集中在 `reflect.Kind` 枚举与 map 去重等不可达条件，见 `docs/BENCH.md`。

## 6. 复现命令

```bash
# 语句覆盖（核心 7 包）
go test -count=1 -coverprofile=/tmp/cov_core.txt -covermode=atomic \
  ./admin ./auth ./jobs ./migrations ./orm ./signals ./sse
go tool cover -func=/tmp/cov_core.txt | tail -1

# 条件覆盖（gobco 为外部可选工具）
GOBIN=/tmp/gobin go install github.com/moneyforward/gobco@latest
GOBIN=/tmp/gobin scripts/branchcov.sh

# 新特性基准
go test -run='^$' -bench='SubqueryFilter|CaseAnnotate|M2MAll' -benchmem ./orm

# 全量测试
go test -race -count=1 ./...
```

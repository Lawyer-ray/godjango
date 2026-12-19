# godjango 基准结果（BENCH）

> 环境：Ubuntu 26.04 / Go 1.26.8 / PostgreSQL 18（本机 unix socket peer）/ CPU Intel Xeon E5-2666 v3 @ 2.90GHz（40 线程）。
> 命令：`go test -bench=. -benchmem -benchtime=200ms -run='^$' ./...`（2026-12-19 实测）。
> 说明：BenchmarkQuerySetFilter 与 BenchmarkAdminListRender 连本机 PostgreSQL 18（数据库 `godjango_test` / `godjango_test_admin`），含真实 SQL 网络往返；其余为纯 CPU 基准。

## 结果汇总

> 注：下表为 2026-12-19 02:29 复核修复后的「最后一次实测」；脚本运行间波动 ±15%，绝对值以本机负载为准。

| 基准 | ns/op | B/op | allocs/op | 说明 |
|---|---:|---:|---:|---|
| `BenchmarkMetaOf`（orm） | 28.73 | 0 | 0 | `orm.MetaOf[T]()` 反射元数据读取（sync.Map 缓存命中，零分配） |
| `BenchmarkJSONMarshal`（orm） | 2393 | 304 | 5 | 模型 struct 的 `encoding/json` 序列化（对照 Django JSONRenderer 的 CPU 侧） |
| `BenchmarkQuerySetFilter`（orm） | 167321 | 6187 | 118 | 连 PG：`Filter(active=true).OrderBy(-age).Limit(5).All()`（10 行表） |
| `BenchmarkAdminListRender`（admin） | 1561311 | 73089 | 1643 | 连 PG + httptest：完整列表页（20 行、PerPage=10、html/template 渲染 + HTTP 往返） |
| `BenchmarkPublish`（sse） | 235.0 | 0 | 0 | 单订阅者 `Broker.Publish`（非阻塞 channel 发送） |
| `BenchmarkSubscribeCancel`（sse） | 3274 | 4264 | 5 | `Subscribe` + 取消（map 注册/注销 + channel 分配） |

原始输出（最后一次）：

```
goos: linux
goarch: amd64
pkg: godjango/admin
cpu: Intel(R) Xeon(R) CPU E5-2666 v3 @ 2.90GHz
BenchmarkAdminListRender-40    	     168	   1561311 ns/op	   73089 B/op	    1643 allocs/op
PASS
ok  	godjango/admin	0.484s

pkg: godjango/orm
BenchmarkMetaOf-40            	 7382606	        28.73 ns/op	       0 B/op	       0 allocs/op
BenchmarkJSONMarshal-40       	   85029	      2393 ns/op	     304 B/op	       5 allocs/op
BenchmarkQuerySetFilter-40    	    1725	    167321 ns/op	    6187 B/op	     118 allocs/op
PASS
ok  	godjango/orm	0.855s

pkg: godjango/sse
BenchmarkPublish-40            	 1886790	       235.0 ns/op	       0 B/op	       0 allocs/op
BenchmarkSubscribeCancel-40    	   78782	      3274 ns/op	    4264 B/op	       5 allocs/op
PASS
ok  	godjango/sse	0.878s
```

## SSE 1000 并发压测

命令：`go run ./scripts/ssebench -n 1000`（随机端口起真 HTTP 服务，1000 个独立连接读首个心跳/事件即断开）。

```
connections=1000 errors=0 p50_ms=126.38 p95_ms=178.10 p99_ms=184.45
```

`-publish` 模式（服务端先发一条事件，客户端读首个 `data:` 即断开）：

```
connections=1000 errors=0 p50_ms=81.63 p95_ms=107.27 p99_ms=121.31
```

> 绝对数值不是纯建连开销——默认心跳间隔 50ms，客户端等首个心跳天然含 0..50ms；本机同时有多 agent 进程，
> 跨机器可比性有限，以同机同负载重复跑为准。

## 覆盖率（`go test -coverprofile=coverage.txt -covermode=atomic ./admin ./auth ./jobs ./migrations ./orm ./signals ./sse`，2026-12-19 追补至 100% 后）

| 包 | 覆盖率 |
|---|---:|
| `godjango/admin` | 100.0% |
| `godjango/auth` | 100.0% |
| `godjango/jobs` | 100.0% |
| `godjango/migrations` | 100.0% |
| `godjango/orm` | 100.0% |
| `godjango/signals` | 100.0% |
| `godjango/sse` | 100.0% |
| **核心 7 包合计** | **100.0%** |

> 口径：核心 7 个库包的 Go **语句覆盖率**（`go tool cover -func` 的 total），不含 `cmd/demo`、`scripts/ssebench`、`testutil` 三个入口/夹具包。
> 每个函数均 100.0%、无 0% 函数。补测过程中顺带修复/清理的生产代码均在对应提交说明里逐条记录：
> - `auth`、`signals`、`admin`：随机数读取改用 `io.ReadFull(rand.Reader)`，使 GetRandom 失败可传播（Go 1.24+ 的 `crypto/rand.Read` 失败会 fatal，错误分支不可达也不可测）；
> - `migrations`：修复删默认值 Down 迁移误用 `to.Default`（空串）生成非法 SQL 的 bug；删除 `json.MarshalIndent` 数学上不可达的错误分支；
> - `orm`：`selectSQL` 一并返回投影列、`Values` 就地解析分组列、`allJoined` 入口先查 `q.err`（修复非 struct 模型 `SelectRelated().All()` 的 panic）、`scanRow` 复用 `scanDest`；
> - `jobs`：`Queue` 增加可注入时钟以便确定性测 cron，定时入队失败处置抽出 `handleScheduleEnqueueErr`。
> 覆盖率从 77.7% 提到 100% 的口径是「真实断言」：未删除/弱化任何既有断言，未用 build 标签或测试排除。

## 条件（分支）覆盖率（`gobco -branch`，2026-12-19 新特性追补后实测）

> 工具：`gobco`（外部可选工具，不写入 `go.mod`；`GOBIN=/tmp/gobin go install github.com/moneyforward/gobco@latest`）。
> 一键复跑：`GOBIN=/tmp/gobin scripts/branchcov.sh`（对核心 7 包逐个跑 `gobco -branch ./<pkg>` 并汇总）。

| 包 | 条件命中/总数 | 分支覆盖率 |
|---|---:|---:|
| `admin` | 482/482 | 100.0% |
| `auth` | 102/102 | 100.0% |
| `jobs` | 160/160 | 100.0% |
| `migrations` | 394/402 | 98.0% |
| `orm` | 898/934 | 96.1% |
| `signals` | 68/68 | 100.0% |
| `sse` | 32/32 | 100.0% |
| **核心 7 包合计** | **2136/2180** | **98.0%** |

> 口径：gobco 统计的是 Go 源码里每个布尔子条件的 true/false 双向命中；逐包均 ≥ 95%。
> 未覆盖的 44 条条件主要是 `migrations/snapshot.go` 与 `orm/model.go` 里 `reflect.Kind` 枚举分支
> （如 `int8/int16/int32`、`uint8/uint16/uint32`、`float32` 等未在测试模型里出现的字段类型）
> 以及 `sortedTableNames/sortedColumnNames` 的去重分支（map 迭代天然不重复）。

## 新特性基准（2026-12-19 追补，真实 PostgreSQL）

```
$ go test -run='^$' -bench='SubqueryFilter|CaseAnnotate|M2MAll' -benchmem -benchtime=200ms ./orm
BenchmarkSubqueryFilter-40    	     156	   2915643 ns/op	   21813 B/op	     465 allocs/op
BenchmarkCaseAnnotate-40      	    1407	    164000 ns/op	   12881 B/op	     217 allocs/op
BenchmarkM2MAll-40            	    1810	    112057 ns/op	    2440 B/op	      79 allocs/op
```

> 说明：`BenchmarkSubqueryFilter` 为 50 post × 50 comment 的相关子查询过滤（含 ORDER BY/LIMIT）；
> `BenchmarkCaseAnnotate` 为 20 行 CASE WHEN 注解 + Values；`BenchmarkM2MAll` 为多对多 All 读取 10 条关联。
> 数值随机器负载波动，以同机重复测量为准。

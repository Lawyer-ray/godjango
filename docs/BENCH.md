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

## 覆盖率（`go test -coverprofile=coverage.txt -covermode=atomic ./...`，复核修复+补测后）

| 包 | 覆盖率 |
|---|---:|
| `godjango/admin` | 79.1% |
| `godjango/auth` | 92.6% |
| `godjango/jobs` | 73.2% |
| `godjango/migrations` | 82.6% |
| `godjango/orm` | 74.8% |
| `godjango/signals` | 87.2% |
| `godjango/sse` | 86.7% |
| **核心 7 包合计** | **78.4%** |

> `cmd/demo`、`scripts/ssebench`、`testutil` 是入口/测试夹具，不计入有效覆盖率；核心 7 个库包均 ≥ 70%。
> 注：signals 覆盖率从 94.9% 降到 87.2% 是补了 `EmitPreSave/EmitPreDelete/EmitPostDelete` 三个新导出函数（仅 demo 调用）所致。

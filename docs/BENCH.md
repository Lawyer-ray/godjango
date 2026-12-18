# godjango 基准结果（BENCH）

> 环境：Ubuntu 26.04 / Go 1.26.8 / PostgreSQL 18（本机 unix socket peer）/ CPU Intel Xeon E5-2666 v3 @ 2.90GHz（40 线程）。
> 命令：`go test -bench=. -benchmem -benchtime=200ms -run='^$' ./...`（2026-12-19 实测）。
> 说明：BenchmarkQuerySetFilter 与 BenchmarkAdminListRender 连本机 PostgreSQL 18（数据库 `godjango_test` / `godjango_test_admin`），含真实 SQL 网络往返；其余为纯 CPU 基准。

## 结果汇总

| 基准 | ns/op | B/op | allocs/op | 说明 |
|---|---:|---:|---:|---|
| `BenchmarkMetaOf`（orm） | 26.95 | 0 | 0 | `orm.MetaOf[T]()` 反射元数据读取（sync.Map 缓存命中，零分配） |
| `BenchmarkJSONMarshal`（orm） | 2137 | 304 | 5 | 模型 struct 的 `encoding/json` 序列化（对照 Django JSONRenderer 的 CPU 侧） |
| `BenchmarkQuerySetFilter`（orm） | 157358 | 6187 | 118 | 连 PG：`Filter(active=true).OrderBy(-age).Limit(5).All()`（10 行表） |
| `BenchmarkAdminListRender`（admin） | 1482346 | 71650 | 1581 | 连 PG + httptest：完整列表页（20 行、PerPage=10、html/template 渲染 + HTTP 往返） |
| `BenchmarkPublish`（sse） | 168.1 | 0 | 0 | 单订阅者 `Broker.Publish`（非阻塞 channel 发送） |
| `BenchmarkSubscribeCancel`（sse） | 2809 | 4264 | 5 | `Subscribe` + 取消（map 注册/注销 + channel 分配） |

原始输出：

```
goos: linux
goarch: amd64
pkg: godjango/admin
cpu: Intel(R) Xeon(R) CPU E5-2666 v3 @ 2.90GHz
BenchmarkAdminListRender-40    	     184	   1482346 ns/op	   71650 B/op	    1581 allocs/op
PASS
ok  	godjango/admin	0.481s

pkg: godjango/orm
BenchmarkMetaOf-40            	 9057104	        26.95 ns/op	       0 B/op	       0 allocs/op
BenchmarkJSONMarshal-40       	  173316	      2137 ns/op	     304 B/op	       5 allocs/op
BenchmarkQuerySetFilter-40    	    1714	    157358 ns/op	    6187 B/op	     118 allocs/op
PASS
ok  	godjango/orm	1.013s

pkg: godjango/sse
BenchmarkPublish-40            	 2209855	       168.1 ns/op	       0 B/op	       0 allocs/op
BenchmarkSubscribeCancel-40    	   80208	      2809 ns/op	    4264 B/op	       5 allocs/op
PASS
ok  	godjango/sse	0.753s
```

## SSE 1000 并发压测

命令：`go run ./scripts/ssebench -n 1000`（随机端口起真 HTTP 服务，1000 个独立连接读首个心跳/事件即断开）。

```
connections=1000 errors=0 p50_ms=136.09 p95_ms=194.10 p99_ms=215.31
```

> 这是**本机负载约 15 时**（其它切片测试同时在跑）的实测；`-publish` 模式（服务端先发事件）曾观测到
> p50 ≈ 94ms / p95 ≈ 121ms。绝对数值不是纯建连开销——默认心跳间隔 50ms，客户端等首个心跳天然含 0..50ms。

## 覆盖率（`go test -coverprofile=coverage.txt -covermode=atomic ./...`）

| 包 | 覆盖率 |
|---|---:|
| `godjango/admin` | 77.8% |
| `godjango/auth` | 92.4% |
| `godjango/jobs` | 77.8% |
| `godjango/migrations` | 84.4% |
| `godjango/orm` | 72.9% |
| `godjango/signals` | 94.9% |
| `godjango/sse` | 88.8% |
| **合计** | **73.2%** |

> `cmd/demo`、`scripts/ssebench`、`testutil` 是入口/测试夹具，不计入有效覆盖率；核心 7 个库包均 ≥ 70%。

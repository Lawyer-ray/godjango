// 并行实现切片：migrations / admin / auth-signals / jobs / sse
// 每个 worker 只写自己的目录，禁止改 orm/、testutil/、cmd/、go.mod、go.sum。
const tasks = [
  {
    key: "migrations",
    label: "实现 migrations 迁移系统",
    agent: "worker",
    cwd: "/home/huangsong/Downloads/Coding/AI/godjango",
    options: { timeoutMs: 1500000, checkpointBeforeDeadlineMs: 120000 },
    task: `你在 Go 项目 /home/huangsong/Downloads/Coding/AI/godjango（module godjango，Go 1.26.8，依赖 pgx v5.13.0）实现【迁移系统】切片。

## 先读这些文件（只读）
- orm/meta.go（Meta/Field 元数据：Table/Fields/PK/Kind（KindScalar/KindJSON/KindFK）/Auto/Nullable/Unique/Column/Type）
- orm/queryset.go、orm/model.go、orm/db.go（orm.DB、orm.Execer、orm.QuoteIdent）
- testutil/db.go（测试库连接约定）

## 你的可写范围（仅此）
migrations/ 目录（新建）。禁止改 orm/、testutil/、auth/、cmd/、go.mod、go.sum、docs/、其他切片目录。不要运行 go mod tidy，不要引入新的外部依赖（只用标准库 + pgx）。

## 要交付的 API（包名 migrations，放在 migrations/ 下）
1. 快照：
   - type Column struct { Name, Type string; Nullable, Unique, PK, Auto bool; Default string }
   - type Table struct { Name string; Columns map[string]Column }
   - type Snapshot struct { Tables map[string]Table }
   - func SnapshotFromModels(models []*orm.Meta) *Snapshot：把 ORM 元数据映射成目标 PG 类型（int/int64→bigint（Auto 且 PK→bigserial），string→text，float64→double precision，bool→boolean，time.Time→timestamptz，KindJSON→jsonb，FK 列→bigint）。
   - func SnapshotFromDB(ctx context.Context, e orm.Execer) (*Snapshot, error)：从 PostgreSQL information_schema 读真实表结构（排除 gj_migrations 和自己记录表）。
2. diff：
   - type Op struct { Up, Down string }（每个元素一条 SQL）
   - func Diff(from, to *Snapshot) []Op：覆盖 新建表 / 删表 / 加列 / 删列 / 改列（类型或 non-null 或 unique）。SQL 里标识符用双引号。
3. 迁移文件与执行：
   - func WriteMigration(dir, name string, ops []Op) (string, error)：写 migrations/<seq>_<name>.json（seq 递增）。
   - func Migrate(ctx context.Context, db *orm.DB, dir string) (applied []string, err error)：按文件名顺序应用未应用的迁移；每份迁移在单个事务内执行 up SQL 并记录到表 gj_migrations (name text primary key, applied_at timestamptz default now())；已应用则跳过（幂等）。
   - func Rollback(ctx context.Context, db *orm.DB, dir string, steps int) (rolledBack []string, err error)：倒序回滚最近 steps 份，执行 down SQL 并删除记录。

## 测试要求
- 只连 postgres:///godjango_test_migrations?host=/var/run/postgresql（可硬编码在测试里）。测试表名统一 gj_mig_ 前缀。
- 必须覆盖：空库→Migrate 建表→再次 Migrate 幂等（applied 为空）；给模型 struct 加一列/改字段后再 Diff→WriteMigration→Migrate 生效→Rollback 回退→再 Migrate 重新生效；SnapshotFromDB 能读回列类型。
- 运行：go build ./migrations/... && go vet ./migrations/... && go test -race ./migrations/...。不要跑 go build ./...（其他切片可能正在写）。
- 代码注释用中文。

## 交付回复
列出新建文件、关键 API 签名、测试命令与原始输出摘要、未解决点。预算 25 分钟，到点前如实汇报进度。`,
  },
  {
    key: "admin",
    label: "实现 admin 自动 CRUD 后台",
    agent: "worker",
    cwd: "/home/huangsong/Downloads/Coding/AI/godjango",
    options: { timeoutMs: 1500000, checkpointBeforeDeadlineMs: 120000 },
    task: `你在 Go 项目 /home/huangsong/Downloads/Coding/AI/godjango（module godjango，Go 1.26.8，依赖 pgx v5.13.0）实现【admin 反射自动 CRUD 后台】切片。

## 先读这些文件（只读）
- orm/meta.go（Meta/Field：GoName/Column/Type/Kind/PK/Auto/Unique/Nullable/HasDefault/Default/AutoNow/AutoNowAdd）
- orm/queryset.go（NewQuerySet[T]、Filter/OrderBy/Limit/Offset/Count/All/Get）
- orm/model.go（Create/Save/Delete/DeleteByPK/GetByPK）
- testutil/db.go

## 你的可写范围（仅此）
admin/ 目录（新建）。禁止改 orm/、testutil/、auth/、jobs/、sse/、cmd/、go.mod、go.sum、其他目录。不要运行 go mod tidy，不要引入新外部依赖（只用标准库 net/http + html/template + pgx）。

## 要交付的 API（包名 admin，放在 admin/ 下）
1. 注册：
   - type Options struct { ListDisplay []string; SearchFields []string; ListFilter []string; PerPage int }（空值用合理默认：ListDisplay 默认全部字段，PerPage=20）
   - type Site struct 和 func NewSite(db *orm.DB) *Site
   - func Register[T any](s *Site, opts Options) *ModelAdmin[T]（泛型注册，反射读元数据）
   - func (s *Site) Handler() http.Handler 负责路由：
     - GET /admin/<table>/ 列表页：展示字段列、分页（?page=）、搜索（?q=，对 SearchFields 用 ILIKE %q% 的 OR 条件）、筛选（?<col>=<val>，对 ListFilter 字段等值过滤）、排序（?sort=col 或 ?sort=-col）
     - GET /admin/<table>/new/ 新建表单；POST 提交创建
     - GET /admin/<table>/<pk>/change/ 编辑表单（按主键查）；POST 提交更新
     - POST /admin/<table>/<pk>/delete/ 删除后 303 跳回列表
2. 页面用 html/template 渲染（模板字符串内嵌即可），字段输入按类型反射生成：string→text、int/float→number、bool→checkbox、KindJSON→textarea（提交时按 JSON 校验）、其他→text。
3. 错误处理：创建/更新失败返回 400 并在页面显示错误；未知表 404；未知主键 404；非期望方法 405。

## 测试要求
- 只连 postgres:///godjango_test_admin?host=/var/run/postgresql。测试表名统一 gj_admin_ 前缀。
- 用 httptest.NewServer 或 httptest.NewRecorder 真跑 HTTP：列表 200 且含数据、搜索过滤生效、分页生效、筛选生效、new 表单 GET/POST 创建成功、change GET/POST 更新成功、delete POST 删除成功、404/405 路径。
- 运行：go build ./admin/... && go vet ./admin/... && go test -race ./admin/...。不要跑 go build ./...。
- 代码注释用中文。

## 交付回复
列出新建文件、路由表、测试命令与原始输出摘要、未解决点。预算 25 分钟，到点前如实汇报进度。`,
  },
  {
    key: "auth-signals",
    label: "实现 auth 会话权限与 signals 事件总线",
    agent: "worker",
    cwd: "/home/huangsong/Downloads/Coding/AI/godjango",
    options: { timeoutMs: 1500000, checkpointBeforeDeadlineMs: 120000 },
    task: `你在 Go 项目 /home/huangsong/Downloads/Coding/AI/godjango（module godjango，Go 1.26.8，依赖 pgx v5.13.0 + golang.org/x/crypto 已在 go.mod）实现【auth 会话/权限 + signals 事件总线】切片。

## 先读这些文件
- auth/password.go（已有：HashPassword/VerifyPassword）
- testutil/db.go

## 你的可写范围（仅此）
auth/ 下除 password.go 外的新文件，以及 signals/ 目录（新建）。禁止改 orm/、testutil/、admin/、jobs/、sse/、cmd/、go.mod、go.sum、password.go 的既有行为。不要运行 go mod tidy，不要引入新外部依赖。

## 要交付的 API
### auth（可与 password.go 同包）
- 会话：type Session struct { UserID int64; ExpiresAt time.Time }；type Store interface { Create(ctx, token string, s Session) error; Get(ctx, token string) (Session, bool, error); Delete(ctx, token string) error }；type MemoryStore struct（线程安全，含过期清理）。
- type Manager struct：func NewManager(store Store, cookieName string, ttl time.Duration) *Manager；Login(w http.ResponseWriter, r *http.Request, userID int64) error（生成 32 字节随机 token，写 HttpOnly + SameSite=Lax + Path=/ 的 cookie）；Logout(w, r)；CurrentUser(r *http.Request) (int64, bool)；RequireAuth(next http.Handler) http.Handler（未登录返回 401 JSON）；权限：SetPermissions(userID int64, perms ...string)、HasPermission(userID int64, perm string) bool、RequirePermission(perm string, next http.Handler) http.Handler（无权限 403 JSON）。
### signals（包名 signals）
- 事件常量：PreSave、PostSave、PreDelete、PostDelete。
- 事件总线：type Bus struct（sync.RWMutex）；func New() *Bus；var Default = New()；Connect(event string, fn func(payload any)) (unsubscribe func())；Send(event string, payload any)；包级包装 Connect/Send 操作 Default。EmitPostSave(table string, pk any) 发送 PostSave 并携带 map[string]any{"table": table, "pk": pk}。

## 测试要求
- auth 测试不依赖数据库（纯内存）；覆盖：Hash/Verify 正确与错误口令、Login 后 CurrentUser 命中、cookie 属性（HttpOnly/SameSite）、Logout 后 401、RequirePermission 允许/拒绝（403）、过期会话失效。
- signals 测试：Connect + Send 触发（含 PostSave 证据）、多监听者、unsubscribe、并发 Send（-race 下安全）。
- 运行：go build ./auth/... ./signals/... && go vet ./auth/... ./signals/... && go test -race ./auth/... ./signals/...。不要跑 go build ./...。
- 代码注释用中文。

## 交付回复
列出新建文件、关键签名、测试输出摘要、未解决点。预算 20 分钟。`,
  },
  {
    key: "jobs",
    label: "实现 jobs 任务队列",
    agent: "worker",
    cwd: "/home/huangsong/Downloads/Coding/AI/godjango",
    options: { timeoutMs: 1800000, checkpointBeforeDeadlineMs: 120000 },
    task: `你在 Go 项目 /home/huangsong/Downloads/Coding/AI/godjango（module godjango，Go 1.26.8，pgx v5.13.0）实现【jobs 任务队列】切片：PostgreSQL 驱动的异步任务（重试+唯一约束+cron）。

## 先读这些文件（只读）
- orm/db.go（orm.DB.Pool、orm.Execer、Transaction）
- testutil/db.go

## 你的可写范围（仅此）
jobs/ 目录（新建）。禁止改 orm/、testutil/、admin/、auth/、signals/、sse/、cmd/、go.mod、go.sum。不要运行 go mod tidy，不要引入新外部依赖（标准库+pgx）。

## 要交付的 API（包名 jobs）
1. 表结构 gj_jobs：提供 func EnsureTable(ctx, e orm.Execer) error 幂等建表：
   id bigserial pk, task text not null, payload jsonb, status text not null default 'pending', run_at timestamptz not null default now(), attempts int not null default 0, max_attempts int not null default 3, unique_key text, last_error text, created_at timestamptz default now(), updated_at timestamptz default now()。并建唯一部分索引 CREATE UNIQUE INDEX ... ON gj_jobs(unique_key) WHERE unique_key IS NOT NULL。
2. 队列：type Handler func(ctx context.Context, payload []byte) error；type Queue struct；func New(db *orm.DB) *Queue；func (q *Queue) Register(task string, h Handler)；type EnqueueOption func(*enqueueOpts) 提供 WithRunAt(t time.Time)、WithMaxAttempts(n int)、WithUniqueKey(k string)；func (q *Queue) Enqueue(ctx context.Context, task string, payload any, opts ...EnqueueOption) (int64, bool, error) 返回 任务id + 是否新建（唯一键冲突时幂等返回已有/0 与 false，不报错）。
3. Worker：func (q *Queue) Run(ctx context.Context) error（阻塞循环，ctx 取消时优雅退出）；内部处理：单事务里 SELECT ... WHERE status='pending' AND run_at <= now() ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1 → 置 running → 执行 handler → 成功置 done；失败时 attempts+1，达到 max_attempts 置 failed，否则回 pending 并 run_at = now() + backoff（如 100ms*2^attempts，可配置）。
   另提供 func (q *Queue) RunOnce(ctx context.Context) (bool, error)（处理至多一条，方便测试与手动触发）。
4. Cron：func (q *Queue) Schedule(name, spec, task string, payload any)；spec 支持 @every <Go duration>（如 @every 30ms）与 5 段 cron（分钟级 * * * * *、*/N * * * *）；Run 时启动调度 goroutine 按周期 Enqueue（唯一键可用 name+分钟去重防重复入队）。

## 测试要求
- 只连 postgres:///godjango_test_jobs?host=/var/run/postgresql。
- 必测：Enqueue + RunOnce 触发 handler（payload 原样）；唯一键重复入队只产生一条；handler 报错 → 重试至 max_attempts → status=failed 且 last_error 记录；cron @every 30ms 在 ~300ms 内至少触发 2 次；并发安全（两个 Queue 实例同时 RunOnce 不会同一任务执行两次，用 -race 验证）。测试要控制时间，不要 sleep 超过 2s。
- 运行：go build ./jobs/... && go vet ./jobs/... && go test -race ./jobs/...。不要跑 go build ./...。
- 代码注释用中文。时间预算 30 分钟。

## 交付回复
列出新建文件、表结构、关键签名、测试输出摘要、未解决点。`,
  },
  {
    key: "sse",
    label: "实现 sse 端点与 1000 并发压测脚本",
    agent: "worker",
    cwd: "/home/huangsong/Downloads/Coding/AI/godjango",
    options: { timeoutMs: 1500000, checkpointBeforeDeadlineMs: 120000 },
    task: `你在 Go 项目 /home/huangsong/Downloads/Coding/AI/godjango（module godjango，Go 1.26.8）实现【SSE 长连接端点 + 1000 并发压测脚本】切片。

## 你的可写范围（仅此）
sse/ 目录（新建）和 scripts/ssebench/（新建）。禁止改 orm/、testutil/、admin/、auth/、signals/、jobs/、cmd/、go.mod、go.sum。不要运行 go mod tidy，只用标准库（net/http、encoding/json、time、sync 等）。

## 要交付的 API（包名 sse）
- type Event struct { ID string; Name string; Data []byte }
- type Broker struct：func NewBroker() *Broker；func (b *Broker) Subscribe() (<-chan Event, func())（取消函数幂等、关闭通道）；func (b *Broker) Publish(ev Event)（非阻塞或有界队列，慢消费者不得拖垮其它订阅者：满了丢弃或断开，自定并写注释）；func (b *Broker) SubscriberCount() int；func (b *Broker) Close()。
- type Options struct { Heartbeat time.Duration; Retry time.Duration }（默认 Heartbeat 15s，Retry 3s）。func (b *Broker) Handler(opts Options) http.Handler：实现标准 SSE——响应头 Content-Type: text/event-stream、Cache-Control: no-cache、Connection: keep-alive、X-Accel-Buffering: no；每次事件 flush；心跳发 ": ping\\n\\n"；客户端断开（r.Context().Done()）时退订并返回；支持 Last-Event-ID 忽略即可。
- func (b *Broker) PublishHandler() http.Handler：POST 接收 JSON {"name": "...", "data": "..."} 转成 Event 广播，返回 202。

## 压测脚本 scripts/ssebench/main.go
- 独立 main：在本机随机空闲端口起一个 http.Server（用 sse.Broker + Handler，Heartbeat 可设短），再起 N 个并发 HTTP 客户端（flag -n 默认 1000）连接 /events，每个客户端读到首个事件/心跳后断开；可选 -publish 让服务端先发一条事件；统计：连接成功数、错误数、延迟 p50/p95/p99（毫秒）。
- 输出格式示例：connections=1000 errors=0 p50_ms=... p95_ms=... p99_ms=...；若有错误退出码 1。
- 注意：客户端并发 1000 时服务端/客户端资源要设好（http.Transport MaxIdleConnsPerHost、客户端不复用也行）；用 context 超时 10s 防止卡死；-n 可调小（200）快速自测。

## 测试要求
- sse/sse_test.go：httptest 起服务：2 个订阅者收到 Publish 的事件；断开后 SubscriberCount 归零；心跳（Heartbeat 10ms）能被读到；PublishHandler 202；-race 通过。不要用 1000 并发做单测。
- 运行：go build ./sse/... ./scripts/ssebench/... && go vet ./sse/... ./scripts/ssebench/... && go test -race ./sse/...。再跑一次 go run ./scripts/ssebench -n 1000 确认 0 错误并记录输出。不要跑 go build ./...。
- 代码注释用中文。

## 交付回复
列出新建文件、压测脚本实际输出（1000 并发 p95 延迟）、未解决点。预算 25 分钟。`,
  },
];

const results = await runs.all(tasks);
return results.map((r) => ({ key: r.key, runId: r.runId, output: r.output }));

// Command demo 是 godjango 的「一条命令全栈演示」：
//
//	go run ./cmd/demo
//
// 依次演示：模型元数据 → 迁移（diff/migrate/rollback/幂等）→ ORM 查询（filter/exclude/Q/
// 排序/分页/聚合/select_related/prefetch/annotate/事务/行锁）→ signals → auth（会话/权限）→
// admin（反射 CRUD 页面）→ jobs（入队/唯一键/RunOnce）→ SSE（Broker/Handler）。
//
// 只连测试库 godjango_test（可用环境变量 GODJANGO_DSN 覆盖），不触碰任何业务库。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Lawyer-ray/godjango/admin"
	"github.com/Lawyer-ray/godjango/auth"
	"github.com/Lawyer-ray/godjango/jobs"
	"github.com/Lawyer-ray/godjango/migrations"
	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/signals"
	"github.com/Lawyer-ray/godjango/sse"
)

// Author / Post 是演示用模型（统一 gj_demo_ 前缀，避免撞测试表）。
type Author struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
}

func (Author) TableName() string { return "gj_demo_authors" }

type Post struct {
	ID       int64  `db:"pk;auto"`
	Title    string `db:"unique"`
	AuthorID int64  `db:"fk=gj_demo_authors.id;null"`
	Views    int
	Meta     map[string]any `db:"json"`
	Author   *Author        `db:"-"`
}

func (Post) TableName() string { return "gj_demo_posts" }

// PostV2 是「改模型」之后的样子：多了一个可空列 Summary（演示 makemigrations diff）。
type PostV2 struct {
	ID       int64  `db:"pk;auto"`
	Title    string `db:"unique"`
	AuthorID int64  `db:"fk=gj_demo_authors.id;null"`
	Views    int
	Meta     map[string]any `db:"json"`
	Summary  string         `db:"null"`
	Author   *Author        `db:"-"`
}

func (PostV2) TableName() string { return "gj_demo_posts" }

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "✗ "+format+"\n", args...)
	os.Exit(1)
}

func ok(format string, args ...any) {
	fmt.Printf("✓ "+format+"\n", args...)
}

func section(n int, title string) {
	fmt.Printf("\n══ %d. %s ══\n", n, title)
}

func main() {
	ctx := context.Background()
	dsn := os.Getenv("GODJANGO_DSN")
	if dsn == "" {
		dsn = "postgres:///godjango_test?host=/var/run/postgresql"
	}
	db, err := orm.Open(ctx, dsn)
	if err != nil {
		fail("连接数据库失败: %v", err)
	}
	defer db.Close()

	// ───────────────────────── 1. 模型元数据 ─────────────────────────
	section(1, "Model 元数据（struct tag + reflect）")
	ma, mp := orm.MetaOf[Author](), orm.MetaOf[Post]()
	ok("Author 表=%s 主键=%s（auto=%v）", ma.Table, ma.PK.Column, ma.PK.Auto)
	ok("Post 表=%s 字段数=%d（json 字段 kind=%v，fk 字段=%s）",
		mp.Table, len(mp.Fields), mp.FieldByGoName("Meta").Kind, mp.FieldByGoName("AuthorID").FKTable)

	// ───────────────────────── 2. 迁移系统 ─────────────────────────
	section(2, "迁移系统（makemigrations diff → migrate → rollback → 幂等）")
	// 清空演示表与迁移记录表，保证可重复运行
	for _, t := range []string{"gj_demo_authors", "gj_demo_posts", migrations.MigrationsTable} {
		if _, err := db.Pool.Exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", orm.QuoteIdent(t))); err != nil {
			fail("清理表 %s 失败: %v", t, err)
		}
	}
	dir, err := os.MkdirTemp("", "godjango-demo-migrations-*")
	if err != nil {
		fail("创建迁移目录失败: %v", err)
	}
	defer os.RemoveAll(dir)

	empty := &migrations.Snapshot{Tables: map[string]migrations.Table{}}
	target := migrations.SnapshotFromModels([]*orm.Meta{ma, mp})
	ops := migrations.Diff(empty, target)
	path, err := migrations.WriteMigration(dir, "create_blog", ops)
	if err != nil {
		fail("WriteMigration 失败: %v", err)
	}
	ok("空库 → 模型 Diff 生成 %d 条操作，写入 %s", len(ops), path)

	applied, err := migrations.Migrate(ctx, db, dir)
	if err != nil {
		fail("Migrate 失败: %v", err)
	}
	ok("Migrate 应用 %d 份迁移: %v", len(applied), applied)

	applied2, err := migrations.Migrate(ctx, db, dir)
	if err != nil {
		fail("二次 Migrate 失败: %v", err)
	}
	ok("再次 Migrate 幂等：应用 %d 份（应为 0）", len(applied2))

	// 「改模型」——加一列 → 生成 diff → 应用
	snap1 := migrations.SnapshotFromModels([]*orm.Meta{ma, mp})
	snap2 := migrations.SnapshotFromModels([]*orm.Meta{ma, orm.MetaOf[PostV2]()})
	ops2 := migrations.Diff(snap1, snap2)
	if _, err := migrations.WriteMigration(dir, "add_summary", ops2); err != nil {
		fail("写入第二份迁移失败: %v", err)
	}
	applied3, err := migrations.Migrate(ctx, db, dir)
	if err != nil {
		fail("Migrate 第二份失败: %v", err)
	}
	ok("改 struct（Post 加 Summary 列）→ Diff %d 条 → Migrate: %v", len(ops2), applied3)

	// 回滚再应用
	rolled, err := migrations.Rollback(ctx, db, dir, 1)
	if err != nil {
		fail("Rollback 失败: %v", err)
	}
	ok("Rollback 1 步: %v", rolled)
	applied4, err := migrations.Migrate(ctx, db, dir)
	if err != nil {
		fail("回滚后重新 Migrate 失败: %v", err)
	}
	ok("回滚后再 Migrate: %v", applied4)

	// 拿真实 DB 快照对照一下
	dbSnap, err := migrations.SnapshotFromDB(ctx, db.Pool)
	if err != nil {
		fail("SnapshotFromDB 失败: %v", err)
	}
	if tbl, exists := dbSnap.Tables["gj_demo_posts"]; exists {
		ok("SnapshotFromDB 读回 gj_demo_posts 列数=%d（含 summary=%v）", len(tbl.Columns), tbl.Columns["summary"].Name != "")
	} else {
		fail("SnapshotFromDB 未读到 gj_demo_posts")
	}

	// ───────────────────────── 3. ORM 查询 ─────────────────────────
	section(3, "QuerySet（filter/exclude/Q/排序/分页/聚合/关联/事务/行锁）")
	a1 := &Author{Name: "鲁迅"}
	a2 := &Author{Name: "老舍"}
	for _, a := range []*Author{a1, a2} {
		if err := orm.Create(ctx, db, a); err != nil {
			fail("创建作者失败: %v", err)
		}
	}
	posts := []*Post{
		{Title: "阿Q正传", AuthorID: a1.ID, Views: 100, Meta: map[string]any{"tag": "novel"}},
		{Title: "故事新编", AuthorID: a1.ID, Views: 50, Meta: map[string]any{"tag": "novel"}},
		{Title: "骆驼祥子", AuthorID: a2.ID, Views: 80, Meta: map[string]any{"tag": "novel"}},
	}
	for _, p := range posts {
		if err := orm.Create(ctx, db, p); err != nil {
			fail("创建文章失败: %v", err)
		}
	}
	ok("Create 插入 2 作者 + 3 文章（自增主键回填: post0.id=%d）", posts[0].ID)

	// filter / order / limit / offset
	got, err := orm.NewQuerySet[Post](db).
		Filter(orm.New("views", ">=", 60)).OrderBy("-views").Limit(2).All(ctx)
	if err != nil {
		fail("Filter 查询失败: %v", err)
	}
	ok("Filter(views>=60).OrderBy(-views).Limit(2) → %d 条，首条=%q", len(got), got[0].Title)

	// Q 组合（OR + AND）与 Exclude
	cond := orm.New("title", "=", "阿Q正传").Or(orm.New("title", "=", "骆驼祥子")).And(orm.New("views", "<", 90))
	got, err = orm.NewQuerySet[Post](db).Filter(cond).All(ctx)
	if err != nil {
		fail("Q 组合查询失败: %v", err)
	}
	ok("Or+And 组合过滤 → %d 条（应 1 条: %q）", len(got), got[0].Title)

	got, err = orm.NewQuerySet[Post](db).Exclude(orm.New("views", ">=", 100)).OrderBy("views").All(ctx)
	if err != nil {
		fail("Exclude 查询失败: %v", err)
	}
	ok("Exclude(views>=100) → %d 条，首条=%q", len(got), got[0].Title)

	// Count / Exists / Get / 不存在
	cnt, _ := orm.NewQuerySet[Post](db).Filter(orm.New("author_id", "=", a1.ID)).Count(ctx)
	ex, _ := orm.NewQuerySet[Post](db).Filter(orm.New("title", "=", "不存在")).Exists(ctx)
	one, err := orm.NewQuerySet[Post](db).Filter(orm.New("title", "=", "阿Q正传")).Get(ctx)
	if err != nil {
		fail("Get 失败: %v", err)
	}
	_, err = orm.NewQuerySet[Post](db).Filter(orm.New("title", "=", "不存在")).Get(ctx)
	ok("Count=%d Exists(不存在)=%v Get=%q Get(不存在)→%v", cnt, ex, one.Title, err == orm.ErrNotFound)

	// JSONB 包含
	got, err = orm.NewQuerySet[Post](db).Filter(orm.New("meta", "CONTAINS", `{"tag":"novel"}`)).All(ctx)
	if err != nil {
		fail("JSONB CONTAINS 失败: %v", err)
	}
	ok("JSONB CONTAINS → %d 条", len(got))

	// 聚合 + annotate + GroupBy + Values
	agg, err := orm.NewQuerySet[Post](db).Aggregate(ctx, map[string]string{
		"n": "COUNT(*)", "total": "SUM(views)", "max": "MAX(views)",
	})
	if err != nil {
		fail("Aggregate 失败: %v", err)
	}
	ok("Aggregate: n=%d total=%d max=%d", agg.Int64("n"), agg.Int64("total"), agg.Int64("max"))

	rows, err := orm.NewQuerySet[Post](db).
		Annotate("cnt", "COUNT(t.id)").Annotate("total", "SUM(t.views)").
		GroupBy("author_id").OrderBy("author_id").Values(ctx)
	if err != nil {
		fail("Annotate/Values 失败: %v", err)
	}
	ok("Annotate+GroupBy → %d 组，首组 cnt=%v total=%v", len(rows), rows[0]["cnt"], rows[0]["total"])

	// select_related（LEFT JOIN 回填关联对象）
	joined, err := orm.NewQuerySet[Post](db).SelectRelated("Author").OrderBy("id").All(ctx)
	if err != nil {
		fail("SelectRelated 失败: %v", err)
	}
	ok("SelectRelated → %q 的作者=%q", joined[0].Title, joined[0].Author.Name)

	// prefetch_related（批量 IN 回填）
	plain, _ := orm.NewQuerySet[Post](db).OrderBy("id").All(ctx)
	if err := orm.PrefetchRelated[Post, Author](ctx, db.Pool, plain, "AuthorID", "Author"); err != nil {
		fail("PrefetchRelated 失败: %v", err)
	}
	ok("PrefetchRelated → %d 条已回填，第 3 条作者=%q", len(plain), plain[2].Author.Name)

	// 事务 + 行锁
	if err := db.Transaction(ctx, func(tx orm.Execer) error {
		p, err := orm.NewQuerySet[Post](db).WithExec(tx).SelectForUpdate().
			Filter(orm.New("title", "=", "阿Q正传")).Get(ctx)
		if err != nil {
			return err
		}
		p.Views += 1
		return orm.SaveWith(ctx, tx, p)
	}); err != nil {
		fail("事务+行锁失败: %v", err)
	}
	now, _ := orm.GetByPK[Post](ctx, db, posts[0].ID)
	ok("事务内 SelectForUpdate 更新 views: 100 → %d", now.Views)

	// ───────────────────────── 4. signals ─────────────────────────
	section(4, "signals（进程内事件总线 / post_save）")
	seen := make(chan any, 1)
	unsub := signals.Connect(signals.PostSave, func(payload any) { seen <- payload })
	signals.EmitPostSave("gj_demo_posts", posts[0].ID)
	payload := <-seen
	unsub()
	ok("Connect + EmitPostSave → payload=%v", payload)

	// ───────────────────────── 5. auth ─────────────────────────
	section(5, "auth（argon2id + cookie session + 权限中间件）")
	hash, err := auth.HashPassword("s3cret")
	if err != nil {
		fail("HashPassword 失败: %v", err)
	}
	good, _ := auth.VerifyPassword("s3cret", hash)
	bad, _ := auth.VerifyPassword("wrong", hash)
	ok("argon2id: 正确口令=%v 错误口令=%v（hash 前缀 %s...）", good, bad, hash[:20])

	mgr := auth.NewManager(auth.NewMemoryStore(), "gj_demo_session", time.Hour)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if err := mgr.Login(w, r, 42); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/me", mgr.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, _ := mgr.CurrentUser(r)
		fmt.Fprintf(w, "user=%d", uid)
	})))
	mux.Handle("/admin-only", mgr.RequirePermission("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	as := httptest.NewServer(mux)
	defer as.Close()

	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	resp, _ := cl.Get(as.URL + "/me")
	ok("未登录访问 /me → %d（应 401）", resp.StatusCode)
	resp, _ = cl.Get(as.URL + "/login")
	if resp.StatusCode != 200 {
		fail("登录失败: %d", resp.StatusCode)
	}
	resp, _ = cl.Get(as.URL + "/me")
	body := readAll(resp)
	ok("登录后 /me → %d body=%q", resp.StatusCode, body)
	resp, _ = cl.Get(as.URL + "/admin-only")
	ok("无权限访问 /admin-only → %d（应 403）", resp.StatusCode)
	mgr.SetPermissions(42, "admin")
	resp, _ = cl.Get(as.URL + "/admin-only")
	ok("SetPermissions 后访问 → %d（应 200）", resp.StatusCode)

	// ───────────────────────── 6. admin ─────────────────────────
	section(6, "admin（反射自动 CRUD 页面）")
	site := admin.NewSite(db)
	admin.Register[Post](site, admin.Options{
		ListDisplay:  []string{"title", "views", "author_id"},
		SearchFields: []string{"title"},
		ListFilter:   []string{"author_id"},
		PerPage:      2,
	})
	admSrv := httptest.NewServer(site.Handler())
	defer admSrv.Close()

	resp, _ = http.Get(admSrv.URL + "/admin/gj_demo_posts/")
	page := readAll(resp)
	ok("GET /admin/gj_demo_posts/ → %d，列表含标题=%v，分页文案含「第 1/2 页」=%v",
		resp.StatusCode, strings.Contains(page, "阿Q正传"), strings.Contains(page, "第 1/2 页"))

	resp, _ = http.Get(admSrv.URL + "/admin/gj_demo_posts/?q=骆驼")
	searchPage := readAll(resp)
	ok("搜索 ?q=骆驼 → %d，命中=%v，未命中阿Q=%v",
		resp.StatusCode, strings.Contains(searchPage, "骆驼祥子"), !strings.Contains(searchPage, "阿Q正传"))

	// 从列表页拿 CSRF token（admin 表单强制 _csrf 校验）。
	csrf := extractCSRF(page)
	if csrf == "" {
		fail("列表页未找到 _csrf 隐藏字段")
	}

	// 表单新建（POST /admin/<table>/new/）
	form := url.Values{"title": {"新文章"}, "views": {"7"}, "author_id": {fmt.Sprint(a1.ID)}, "_csrf": {csrf}}
	cl2 := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = cl2.PostForm(admSrv.URL+"/admin/gj_demo_posts/new/", form)
	if err != nil {
		fail("admin 新建失败: %v", err)
	}
	ok("POST new → %d（应 303），新建后总数=%d", resp.StatusCode, count[int64](ctx, db, "gj_demo_posts"))

	// 编辑：拿新建那行的主键
	created, err := orm.NewQuerySet[Post](db).Filter(orm.New("title", "=", "新文章")).Get(ctx)
	if err != nil {
		fail("找不到新建的文章: %v", err)
	}
	resp, err = cl2.PostForm(admSrv.URL+"/admin/gj_demo_posts/"+fmt.Sprint(created.ID)+"/change/",
		url.Values{"title": {"新文章（已改）"}, "views": {"9"}, "author_id": {fmt.Sprint(a1.ID)}, "_csrf": {csrf}})
	if err != nil {
		fail("admin 编辑失败: %v", err)
	}
	ok("POST change → %d（应 303）", resp.StatusCode)

	// 删除
	resp, err = cl2.PostForm(admSrv.URL+"/admin/gj_demo_posts/"+fmt.Sprint(created.ID)+"/delete/", url.Values{"_csrf": {csrf}})
	if err != nil {
		fail("admin 删除失败: %v", err)
	}
	ok("POST delete → %d（应 303），删除后总数=%d", resp.StatusCode, count[int64](ctx, db, "gj_demo_posts"))

	// CSRF 缺失应被拒（403）
	resp, err = cl2.PostForm(admSrv.URL+"/admin/gj_demo_posts/new/", url.Values{"title": {"无 token"}})
	if err != nil {
		fail("admin CSRF 探测失败: %v", err)
	}
	ok("POST new 不带 _csrf → %d（应 403）", resp.StatusCode)

	// ───────────────────────── 7. jobs ─────────────────────────
	section(7, "jobs（PG 任务队列：入队/唯一键/RunOnce）")
	if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_jobs CASCADE`); err != nil {
		fail("清理 gj_jobs 失败: %v", err)
	}
	if err := jobs.EnsureTable(ctx, db.Pool); err != nil {
		fail("EnsureTable 失败: %v", err)
	}
	q := jobs.New(db)
	var handled bool
	q.Register("demo.echo", func(ctx context.Context, payload []byte) error {
		var p map[string]any
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		handled = p["msg"] == "hi"
		return nil
	})
	id1, created1, err := q.Enqueue(ctx, "demo.echo", map[string]any{"msg": "hi"}, jobs.WithUniqueKey("demo-echo"))
	if err != nil {
		fail("Enqueue 失败: %v", err)
	}
	id2, created2, err := q.Enqueue(ctx, "demo.echo", map[string]any{"msg": "hi"}, jobs.WithUniqueKey("demo-echo"))
	if err != nil {
		fail("重复 Enqueue 失败: %v", err)
	}
	ok("Enqueue 唯一键去重: 首次 id=%d created=%v；重复 id=%d created=%v（create 应 false）", id1, created1, id2, created2)
	did, err := q.RunOnce(ctx)
	if err != nil {
		fail("RunOnce 失败: %v", err)
	}
	ok("RunOnce → processed=%v handler 收到 payload=%v", did, handled)
	var status string
	_ = db.Pool.QueryRow(ctx, `SELECT status FROM gj_jobs WHERE id=$1`, id1).Scan(&status)
	ok("任务状态=%s（应 done）", status)

	// ───────────────────────── 8. SSE ─────────────────────────
	section(8, "sse（Broker + 标准 SSE Handler）")
	br := sse.NewBroker()
	defer br.Close()
	ch, cancel := br.Subscribe()
	br.Publish(sse.Event{Name: "demo", Data: []byte(`{"hello":"sse"}`)})
	ev := <-ch
	cancel()
	ok("Subscribe+Publish → 收到事件 name=%q data=%s，退订后订阅者数=%d", ev.Name, ev.Data, br.SubscriberCount())

	sseSrv := httptest.NewServer(br.Handler(sse.Options{Heartbeat: 50 * time.Millisecond}))
	defer sseSrv.Close()
	// 注意顺序：Broker 不缓存历史事件，必须先建立流（handler 写入 retry 帧并 flush 后
	// Do 才返回），再 Publish，否则事件会对尚未订阅的客户端丢失（之前的 demo 就错在这里）。
	sreq, _ := http.NewRequestWithContext(ctx, http.MethodGet, sseSrv.URL, nil)
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		fail("SSE 连接失败: %v", err)
	}
	// 连接建立后 handler 已订阅，此时再发事件。
	br.Publish(sse.Event{Name: "ping", Data: []byte("ok")})
	sc := bufio.NewScanner(sresp.Body)
	var lines []string
	sawRetry, sawEvent := false, false
	for sc.Scan() && len(lines) < 30 {
		line := sc.Text()
		lines = append(lines, line)
		switch {
		case strings.HasPrefix(line, "retry:"):
			sawRetry = true
		case line == "event: ping":
			sawEvent = true
		case line == "data: ok" && sawEvent:
			sresp.Body.Close()
			goto doneSSE
		}
	}
	sresp.Body.Close()
doneSSE:
	if !sawRetry || !sawEvent {
		fail("SSE 流应包含 retry 帧与 event: ping，实际: %q", lines)
	}
	ok("SSE 流已收到 retry 帧与 event: ping / data: ok（首几行=%q）", lines)

	// ───────────────────────── 9. 清理与总结 ─────────────────────────
	section(9, "清理")
	for _, t := range []string{"gj_demo_authors", "gj_demo_posts", "gj_jobs", migrations.MigrationsTable} {
		if _, err := db.Pool.Exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", orm.QuoteIdent(t))); err != nil {
			fail("清理表 %s 失败: %v", t, err)
		}
	}
	ok("演示表已清理（godjango_test 恢复干净）")
	fmt.Println("\n🎉 godjango 全栈演示完成：ORM → migrations → signals → auth → admin → jobs → SSE")
}

// extractCSRF 从页面 HTML 的 <input type="hidden" name="_csrf" value="..."> 里抽 token。
func extractCSRF(page string) string {
	const marker = `name="_csrf" value="`
	i := strings.Index(page, marker)
	if i < 0 {
		return ""
	}
	rest := page[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func readAll(resp *http.Response) string {
	defer resp.Body.Close()
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 1024)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return string(buf)
}

// count 通用计数：select count(*) from <table>
func count[T ~int | ~int64](ctx context.Context, db *orm.DB, table string) T {
	var n T
	_ = db.Pool.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s", orm.QuoteIdent(table))).Scan(&n)
	return n
}

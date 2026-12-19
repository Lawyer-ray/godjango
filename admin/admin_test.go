package admin_test

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/admin"
	"github.com/Lawyer-ray/godjango/auth"
	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// testDSN 返回 admin 切片测试库连接串：优先环境变量 GODJANGO_TEST_ADMIN_DSN，
// 默认连本机 Unix socket 的 godjango_test_admin（与其它切片不共享表）。
func testDSN() string {
	return testutil.DSN("GODJANGO_TEST_ADMIN_DSN",
		"postgres:///godjango_test_admin?host=/var/run/postgresql")
}

// testTable 是本测试专用的表名（统一 gj_admin_ 前缀）。
const testTable = "gj_admin_posts"

// AdminPost 是后台测试模型：覆盖 string/int/bool/JSON 四类字段。
type AdminPost struct {
	ID        int64             `db:"pk;auto"`
	Title     string            `db:"column=title"`
	Views     int               `db:"column=views"`
	Status    string            `db:"column=status"`
	Published bool              `db:"column=published"`
	Meta      map[string]string `db:"column=meta;json"`
}

// TableName 固定表名，方便测试清理。
func (AdminPost) TableName() string { return testTable }

// openTestDB 打开 admin 切片测试库。
func openTestDB(t *testing.T) *orm.DB {
	t.Helper()
	db, err := orm.Open(context.Background(), testDSN())
	if err != nil {
		t.Fatalf("连接 admin 测试库失败: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

// setupSite 建表、注册模型并启动真实 HTTP 服务。
func setupSite(t *testing.T) (*orm.DB, *httptest.Server) {
	t.Helper()
	db := openTestDB(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+testTable); err != nil {
		t.Fatalf("清理表失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+testTable+` (
		id bigserial PRIMARY KEY,
		title text NOT NULL,
		views bigint NOT NULL DEFAULT 0,
		status text NOT NULL DEFAULT '',
		published boolean NOT NULL DEFAULT false,
		meta jsonb NOT NULL DEFAULT '{}'::jsonb
	)`); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+testTable)
	})
	site := admin.NewSite(db)
	admin.Register[AdminPost](site, admin.Options{
		ListDisplay:  []string{"title", "views", "status", "published"},
		SearchFields: []string{"title", "status"},
		ListFilter:   []string{"status"},
		PerPage:      2,
	})
	srv := httptest.NewServer(site.Handler())
	t.Cleanup(srv.Close)
	return db, srv
}

// client 不跟随重定向，以便断言 303 与 Location。
func client() *http.Client {
	return &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// seed 插入若干种子记录。
func seed(t *testing.T, db *orm.DB, posts ...*AdminPost) {
	t.Helper()
	for _, p := range posts {
		if err := orm.Create(context.Background(), db, p); err != nil {
			t.Fatalf("插入种子数据失败: %v", err)
		}
	}
}

// doGet 发起 GET 请求并返回响应与响应体。
func doGet(t *testing.T, srv *httptest.Server, path string) (*http.Response, string) {
	t.Helper()
	resp, err := client().Get(srv.URL + path)
	if err != nil {
		t.Fatalf("GET %s 失败: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// csrfFor 取表对应的 CSRF token：GET 新建表单页，从隐藏字段里抽出。
func csrfFor(t *testing.T, srv *httptest.Server, table string) string {
	t.Helper()
	_, body := doGet(t, srv, "/admin/"+table+"/new/")
	const marker = `name="_csrf" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("表单页缺少 _csrf 隐藏字段:\n%s", body)
	}
	rest := body[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		t.Fatalf("表单页 _csrf 字段格式异常:\n%s", body)
	}
	return rest[:j]
}

// doPostForm 以表单方式发起 POST 请求；未带 _csrf 时自动从表单页取 token 补上
// （测试大部分场景不关心 CSRF；专门测 403 时请用 doPostFormRaw）。
func doPostForm(t *testing.T, srv *httptest.Server, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	if _, ok := form["_csrf"]; !ok {
		// path 形如 /admin/<table>/...，取 table 段。
		segs := strings.Split(strings.Trim(path, "/"), "/")
		if len(segs) >= 2 {
			form.Set("_csrf", csrfFor(t, srv, segs[1]))
		}
	}
	return doPostFormRaw(t, srv, path, form)
}

// doPostFormRaw 原样 POST（不自动补 _csrf），用于 CSRF 失败用例。
func doPostFormRaw(t *testing.T, srv *httptest.Server, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	resp, err := client().PostForm(srv.URL+path, form)
	if err != nil {
		t.Fatalf("POST %s 失败: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// doRequest 发起任意方法的请求（用于 405 断言）。
func doRequest(t *testing.T, srv *httptest.Server, method, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	resp, err := client().Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败: %v", method, path, err)
	}
	return resp
}

// countPosts 统计当前表行数。
func countPosts(t *testing.T, db *orm.DB) int64 {
	t.Helper()
	n, err := orm.NewQuerySet[AdminPost](db).Count(context.Background())
	if err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	return n
}

// TestListShowsRowsAndPagination 验证列表页 200、展示数据、默认按主键分页。
func TestListShowsRowsAndPagination(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db,
		&AdminPost{Title: "Alpha", Views: 10, Status: "draft"},
		&AdminPost{Title: "Beta", Views: 20, Status: "draft"},
		&AdminPost{Title: "Gamma", Views: 30, Status: "published"},
	)

	resp, body := doGet(t, srv, "/admin/"+testTable+"/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("列表页状态码 = %d，期望 200", resp.StatusCode)
	}
	for _, want := range []string{"Alpha", "Beta", "共 3 条", "第 1/2 页", `href="/admin/` + testTable + `/new/"`} {
		if !strings.Contains(body, want) {
			t.Errorf("列表页缺少 %q\n%s", want, body)
		}
	}
	if strings.Contains(body, "Gamma") {
		t.Errorf("第一页不应出现第三行 Gamma（PerPage=2）")
	}

	// 第二页
	_, body2 := doGet(t, srv, "/admin/"+testTable+"/?page=2")
	if !strings.Contains(body2, "Gamma") || strings.Contains(body2, "Alpha") {
		t.Errorf("第 2 页内容不正确:\n%s", body2)
	}
}

// TestListSearch 验证 ?q= 在 SearchFields 上的 ILIKE OR 搜索。
func TestListSearch(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db,
		&AdminPost{Title: "Alpha", Status: "draft"},
		&AdminPost{Title: "Beta", Status: "published"},
	)

	_, body := doGet(t, srv, "/admin/"+testTable+"/?q=beta")
	if !strings.Contains(body, "Beta") || strings.Contains(body, "Alpha") {
		t.Errorf("搜索 title 未生效:\n%s", body)
	}

	// 搜索命中第二个 SearchFields（status）+ 命中总数
	_, body = doGet(t, srv, "/admin/"+testTable+"/?q=draft")
	if !strings.Contains(body, "Alpha") || strings.Contains(body, "Beta") {
		t.Errorf("搜索 status 未生效:\n%s", body)
	}
}

// TestListFilter 验证 ?<col>=<val> 等值筛选。
func TestListFilter(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db,
		&AdminPost{Title: "Alpha", Status: "draft"},
		&AdminPost{Title: "Beta", Status: "published"},
		&AdminPost{Title: "Gamma", Status: "published"},
	)

	_, body := doGet(t, srv, "/admin/"+testTable+"/?status=published")
	if strings.Contains(body, "Alpha") {
		t.Errorf("筛选 status=published 应排除 draft 行:\n%s", body)
	}
	if !strings.Contains(body, "Beta") || !strings.Contains(body, "共 2 条") {
		t.Errorf("筛选 status=published 结果不正确:\n%s", body)
	}
}

// TestListSort 验证 ?sort=-views 降序排序。
func TestListSort(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db,
		&AdminPost{Title: "Low", Views: 1},
		&AdminPost{Title: "High", Views: 99},
		&AdminPost{Title: "Mid", Views: 50},
	)

	_, body := doGet(t, srv, "/admin/"+testTable+"/?sort=-views")
	hi, mid := strings.Index(body, "High"), strings.Index(body, "Mid")
	if hi < 0 || mid < 0 || hi > mid {
		t.Errorf("sort=-views 应按降序把 High 排在 Mid 前 (High=%d Mid=%d):\n%s", hi, mid, body)
	}
}

// TestNewFormAndCreate 验证新建表单 GET 与 POST 创建。
func TestNewFormAndCreate(t *testing.T) {
	db, srv := setupSite(t)

	resp, body := doGet(t, srv, "/admin/"+testTable+"/new/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("新建表单状态码 = %d，期望 200", resp.StatusCode)
	}
	for _, want := range []string{
		`name="title"`,                     // string → text
		`type="number" name="views"`,       // int → number
		`type="checkbox" name="published"`, // bool → checkbox
		`<textarea name="meta"`,            // JSON → textarea
	} {
		if !strings.Contains(body, want) {
			t.Errorf("新建表单缺少控件 %q\n%s", want, body)
		}
	}

	form := url.Values{
		"title":     {"Created"},
		"views":     {"7"},
		"status":    {"draft"},
		"published": {"on"},
		"meta":      {`{"k":"v"}`},
	}
	resp, body = doPostForm(t, srv, "/admin/"+testTable+"/new/", form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("创建后状态码 = %d，期望 303\n%s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "/change/") {
		t.Errorf("创建后应跳到编辑页，Location = %q", loc)
	}
	got, err := orm.NewQuerySet[AdminPost](db).Filter(orm.New("title", "=", "Created")).Get(context.Background())
	if err != nil {
		t.Fatalf("创建的记录查不到: %v", err)
	}
	if got.Views != 7 || got.Status != "draft" || !got.Published || got.Meta["k"] != "v" {
		t.Errorf("创建结果字段不正确: %+v", got)
	}
}

// TestCreateInvalidJSON 验证 JSON 字段校验失败返回 400 且不落库。
func TestCreateInvalidJSON(t *testing.T) {
	db, srv := setupSite(t)
	form := url.Values{"title": {"Bad"}, "views": {"1"}, "status": {"draft"}, "meta": {"{oops"}}
	resp, body := doPostForm(t, srv, "/admin/"+testTable+"/new/", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法 JSON 状态码 = %d，期望 400\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "不是合法 JSON") {
		t.Errorf("页面应显示 JSON 错误:\n%s", body)
	}
	if n := countPosts(t, db); n != 0 {
		t.Errorf("校验失败不应写入数据库，当前行数 %d", n)
	}
}

// TestChangeFormAndUpdate 验证编辑表单 GET 回显与 POST 更新。
func TestChangeFormAndUpdate(t *testing.T) {
	db, srv := setupSite(t)
	post := &AdminPost{Title: "Before", Views: 5, Status: "draft"}
	seed(t, db, post)
	path := "/admin/" + testTable + "/" + itoa(post.ID)

	resp, body := doGet(t, srv, path+"/change/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("编辑表单状态码 = %d，期望 200", resp.StatusCode)
	}
	if !strings.Contains(body, `value="Before"`) {
		t.Errorf("编辑表单未回显当前值:\n%s", body)
	}
	if strings.Contains(body, `name="id"`) {
		t.Errorf("编辑表单不应包含主键输入项")
	}

	form := url.Values{
		"title":     {"After"},
		"views":     {"42"},
		"status":    {"published"},
		"published": {"on"},
		"meta":      {`{"n":"1"}`},
	}
	resp, body = doPostForm(t, srv, path+"/change/", form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("更新后状态码 = %d，期望 303\n%s", resp.StatusCode, body)
	}
	got, err := orm.GetByPK[AdminPost](context.Background(), db, post.ID)
	if err != nil {
		t.Fatalf("更新后按主键查不到: %v", err)
	}
	if got.Title != "After" || got.Views != 42 || got.Status != "published" || !got.Published {
		t.Errorf("更新结果字段不正确: %+v", got)
	}
}

// TestDelete 验证 POST 删除后 303 跳回列表。
func TestDelete(t *testing.T) {
	db, srv := setupSite(t)
	post := &AdminPost{Title: "Gone", Status: "draft"}
	seed(t, db, post)

	resp, body := doPostForm(t, srv, "/admin/"+testTable+"/"+itoa(post.ID)+"/delete/", url.Values{})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("删除后状态码 = %d，期望 303\n%s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/admin/"+testTable+"/" {
		t.Errorf("删除后 Location = %q，期望跳回列表", loc)
	}
	if n := countPosts(t, db); n != 0 {
		t.Errorf("删除后仍有 %d 行", n)
	}
}

// TestNotFound 验证未知表与未知主键返回 404。
func TestNotFound(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db, &AdminPost{Title: "OnlyOne"})

	cases := []struct {
		name string
		path string
	}{
		{"未知表", "/admin/gj_admin_unknown/"},
		{"未知主键编辑页", "/admin/" + testTable + "/987654/change/"},
		{"非法主键编辑页", "/admin/" + testTable + "/abc/change/"},
		{"未知路径", "/admin/" + testTable + "/1/whatever/"},
	}
	for _, c := range cases {
		resp, _ := doGet(t, srv, c.path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: 状态码 = %d，期望 404", c.name, resp.StatusCode)
		}
	}
	resp, _ := doPostForm(t, srv, "/admin/"+testTable+"/987654/delete/", url.Values{})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("删除不存在的主键状态码 = %d，期望 404", resp.StatusCode)
	}
}

// TestMethodNotAllowed 验证非期望方法返回 405。
func TestMethodNotAllowed(t *testing.T) {
	_, srv := setupSite(t)
	cases := []struct {
		method string
		path   string
		allow  string
	}{
		{http.MethodDelete, "/admin/" + testTable + "/", http.MethodGet},
		{http.MethodPut, "/admin/" + testTable + "/new/", "GET, POST"},
		{http.MethodGet, "/admin/" + testTable + "/1/delete/", http.MethodPost},
		{http.MethodPost, "/admin/" + testTable + "/", http.MethodGet},
	}
	for _, c := range cases {
		resp := doRequest(t, srv, c.method, c.path)
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s 状态码 = %d，期望 405", c.method, c.path, resp.StatusCode)
		}
		if allow := resp.Header.Get("Allow"); allow != c.allow {
			t.Errorf("%s %s 的 Allow = %q，期望 %q", c.method, c.path, allow, c.allow)
		}
	}
}

// itoa 把主键转成 URL 片段。
func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// TestListTableShape 是复核盲区 2：表头列数与每行单元格数必须一致（防错位回归），
// 且 filter + q + sort + page 组合下 Total/Pages 正确。
func TestListTableShape(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db,
		&AdminPost{Title: "Alpha", Views: 10, Status: "draft"},
		&AdminPost{Title: "Beta", Views: 30, Status: "published"},
		&AdminPost{Title: "Gamma", Views: 20, Status: "published"},
		&AdminPost{Title: "Delta", Views: 40, Status: "published"},
	)

	_, body := doGet(t, srv, "/admin/"+testTable+"/?q=a&status=published&sort=-views&page=1")
	if !strings.Contains(body, "共 3 条") || !strings.Contains(body, "第 1/2 页") {
		t.Errorf("组合查询的 Total/Pages 不对:\n%s", body)
	}
	// 表头：批量勾选列 1 + 主键列 1 + ListDisplay 4 列 + 操作列 1 = 7 个 <th>。
	theadStart := strings.Index(body, "<thead>")
	theadEnd := strings.Index(body, "</thead>")
	if theadStart < 0 || theadEnd < 0 {
		t.Fatalf("列表页缺 thead:\n%s", body)
	}
	ths := strings.Count(body[theadStart:theadEnd], "<th>")
	if ths != 7 {
		t.Errorf("表头 <th> 数 = %d，期望 7（勾选 + PK + 4 展示列 + 操作）", ths)
	}
	// 每行：td 数必须与表头一致（PK + Cells + 操作）。数第一行。
	tbodyStart := strings.Index(body, "<tbody>")
	if tbodyStart < 0 {
		t.Fatalf("列表页缺 tbody:\n%s", body)
	}
	rowStart := strings.Index(body[tbodyStart:], "<tr>")
	rowEnd := strings.Index(body[tbodyStart:], "</tr>")
	if rowStart < 0 || rowEnd < 0 {
		t.Fatalf("列表页缺数据行:\n%s", body)
	}
	row := body[tbodyStart+rowStart : tbodyStart+rowEnd]
	tds := strings.Count(row, "<td>")
	if tds != ths {
		t.Errorf("首行 <td> 数 = %d，表头 <th> 数 = %d，两者应一致（防列错位）\n行=%s", tds, ths, row)
	}
	// 第一行应含 PK 值（修复前主键列未渲染）。
	if !strings.Contains(row, "<td>") || strings.Contains(row, "<td></td>") {
		t.Errorf("首行 PK 单元格为空:\n%s", row)
	}
}

// TestUpdateValidationErrorRenders400 是复核盲区 1：update 校验失败 POST 回显 400 分支。
func TestUpdateValidationErrorRenders400(t *testing.T) {
	db, srv := setupSite(t)
	post := &AdminPost{Title: "Keep", Views: 1, Status: "draft"}
	seed(t, db, post)
	path := "/admin/" + testTable + "/" + itoa(post.ID) + "/change/"

	// 提交非法 JSON → 400 并回显表单（含用户刚填的值），不落库。
	form := url.Values{"title": {"Changed"}, "views": {"2"}, "status": {"draft"}, "meta": {"{bad"}}
	resp, body := doPostForm(t, srv, path, form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("update 非法 JSON 状态码 = %d，期望 400\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "不是合法 JSON") {
		t.Errorf("400 页面应显示 JSON 错误:\n%s", body)
	}
	got, err := orm.GetByPK[AdminPost](context.Background(), db, post.ID)
	if err != nil || got.Title != "Keep" {
		t.Errorf("校验失败不应改库: err=%v title=%q", err, got.Title)
	}
}

// TestListInvalidFilterValueReturns400 是复核盲区 1：非法筛选值 GET → 400。
func TestListInvalidFilterValueReturns400(t *testing.T) {
	_, srv := setupSite(t)
	// status 是 string 字段，任何值都合法；用 views（int）作为非法筛选探测。
	// 这里直接把 ListFilter 声明为 views 的站点点建一个独立 httptest 服务。
	db := openTestDB(t)
	ctx := context.Background()
	_, _ = db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+testTable)
	_, _ = db.Pool.Exec(ctx, `CREATE TABLE `+testTable+` (
		id bigserial PRIMARY KEY, title text NOT NULL, views bigint NOT NULL DEFAULT 0,
		status text NOT NULL DEFAULT '', published boolean NOT NULL DEFAULT false,
		meta jsonb NOT NULL DEFAULT '{}'::jsonb)`)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+testTable) })
	site := admin.NewSite(db)
	admin.Register[AdminPost](site, admin.Options{
		ListDisplay: []string{"title"}, ListFilter: []string{"views"}, PerPage: 2,
	})
	srv2 := httptest.NewServer(site.Handler())
	t.Cleanup(srv2.Close)

	resp, body := doGet(t, srv2, "/admin/"+testTable+"/?f_views=not-a-number")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非法筛选值状态码 = %d，期望 400\n%s", resp.StatusCode, body)
	}
	_ = srv
}

// TestAdminPermission 验证 Site.SetAuth 的权限校验：
// 未登录 401；登录无权限 403；有权限 200；按 view/add/change/delete 分别校验。
func TestAdminPermission(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	_, _ = db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+testTable)
	_, _ = db.Pool.Exec(ctx, `CREATE TABLE `+testTable+` (
		id bigserial PRIMARY KEY, title text NOT NULL, views bigint NOT NULL DEFAULT 0,
		status text NOT NULL DEFAULT '', published boolean NOT NULL DEFAULT false,
		meta jsonb NOT NULL DEFAULT '{}'::jsonb)`)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+testTable) })

	site := admin.NewSite(db)
	ma := admin.Register[AdminPost](site, admin.Options{
		ListDisplay: []string{"title"}, PerPage: 2, Permission: "posts",
	})
	mg := auth.NewManager(auth.NewMemoryStore(), "gj_admin_perm", time.Hour)

	// 登录路由（挂在同一个 mux 上，仅用于发 cookie）
	mux := http.NewServeMux()
	mux.Handle("/login", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := mg.Login(w, r, 7); err != nil {
			http.Error(w, err.Error(), 500)
		}
	}))
	mux.Handle("/admin/", site.Handler())
	site.SetAuth(mg)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// 未登录 → 401
	resp, _ := doGet(t, srv, "/admin/"+testTable+"/")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("未登录状态码 = %d，期望 401", resp.StatusCode)
	}

	// 登录（拿 cookie）
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	r0, err := cl.Get(srv.URL + "/login")
	if err != nil || r0.StatusCode != 200 {
		t.Fatalf("登录失败: err=%v resp=%v", err, r0)
	}
	r0.Body.Close()

	// 已登录、无权限 → 403
	resp, _ = client().Get(srv.URL + "/admin/" + testTable + "/")
	// 注意上面的 resp 是未带 cookie 的 client；改用带 jar 的客户端
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Errorf("无 cookie 请求状态码 = %d", resp.StatusCode)
	}
	resp2, body2 := doClientGet(t, cl, srv.URL+"/admin/"+testTable+"/")
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("已登录无权限状态码 = %d，期望 403\n%s", resp2.StatusCode, body2)
	}

	// 给 posts.view → 列表 200（但 add 仍 403）
	mg.SetPermissions(7, "posts.view")
	resp2, _ = doClientGet(t, cl, srv.URL+"/admin/"+testTable+"/")
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("有 posts.view 状态码 = %d，期望 200", resp2.StatusCode)
	}
	resp2, _ = doClientGet(t, cl, srv.URL+"/admin/"+testTable+"/new/")
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("只有 view 时 /new/ 状态码 = %d，期望 403", resp2.StatusCode)
	}
	// 全部权限 → 列表 200
	mg.SetPermissions(7, "posts.view", "posts.add", "posts.change", "posts.delete")
	resp2, _ = doClientGet(t, cl, srv.URL+"/admin/"+testTable+"/new/")
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("有 posts.add 时 /new/ 状态码 = %d，期望 200", resp2.StatusCode)
	}
	_ = ma
}

// doClientGet 用指定 client（带 cookie jar）发起 GET。
func doClientGet(t *testing.T, cl *http.Client, url string) (*http.Response, string) {
	t.Helper()
	resp, err := cl.Get(url)
	if err != nil {
		t.Fatalf("GET %s 失败: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// TestBulkAction 验证列表页批量操作：delete_selected 与自定义 AddAction。
func TestBulkAction(t *testing.T) {
	db, srv := setupSite(t)
	seed(t, db,
		&AdminPost{Title: "A", Status: "draft"},
		&AdminPost{Title: "B", Status: "draft"},
		&AdminPost{Title: "C", Status: "draft"},
	)

	// 列表页应有批量表单与勾选框
	_, body := doGet(t, srv, "/admin/"+testTable+"/")
	if !strings.Contains(body, `id="bulk-form"`) || !strings.Contains(body, `name="pk"`) {
		t.Errorf("列表页缺少批量操作表单/勾选框:\n%s", body)
	}
	if !strings.Contains(body, `value="delete_selected"`) {
		t.Errorf("列表页缺少内置 delete_selected 选项:\n%s", body)
	}

	// 批量删除 2 条
	csrf := csrfFor(t, srv, testTable)
	form := url.Values{
		"_csrf":  {csrf},
		"action": {"delete_selected"},
		"pk":     {"1", "2"},
	}
	resp, _ := doPostForm(t, srv, "/admin/"+testTable+"/action/", form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("批量删除状态码 = %d，期望 303", resp.StatusCode)
	}
	if n := countPosts(t, db); n != 1 {
		t.Errorf("批量删除 2 条后应剩 1 条，实际 %d", n)
	}

	// 未知 action → 400
	form = url.Values{"_csrf": {csrf}, "action": {"nope"}, "pk": {"3"}}
	resp, _ = doPostForm(t, srv, "/admin/"+testTable+"/action/", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("未知 action 状态码 = %d，期望 400", resp.StatusCode)
	}
	// 没选记录 → 400
	form = url.Values{"_csrf": {csrf}, "action": {"delete_selected"}}
	resp, _ = doPostForm(t, srv, "/admin/"+testTable+"/action/", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("未选记录状态码 = %d，期望 400", resp.StatusCode)
	}
}

// TestBulkActionCustom 验证 AddAction 注册的自定义批量操作。
func TestBulkActionCustom(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	_, _ = db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+testTable)
	_, _ = db.Pool.Exec(ctx, `CREATE TABLE `+testTable+` (
		id bigserial PRIMARY KEY, title text NOT NULL, views bigint NOT NULL DEFAULT 0,
		status text NOT NULL DEFAULT '', published boolean NOT NULL DEFAULT false,
		meta jsonb NOT NULL DEFAULT '{}'::jsonb)`)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+testTable) })

	site := admin.NewSite(db)
	ma := admin.Register[AdminPost](site, admin.Options{ListDisplay: []string{"title"}, PerPage: 10})
	var gotIDs []int64
	ma.AddAction("count", "统计所选", func(ctx context.Context, db *orm.DB, items []AdminPost) error {
		for _, it := range items {
			gotIDs = append(gotIDs, it.ID)
		}
		return nil
	})
	seed(t, db,
		&AdminPost{Title: "A", Status: "draft"},
		&AdminPost{Title: "B", Status: "draft"},
	)
	srv := httptest.NewServer(site.Handler())
	t.Cleanup(srv.Close)

	_, body := doGet(t, srv, "/admin/"+testTable+"/")
	if !strings.Contains(body, `value="count"`) {
		t.Errorf("列表页缺少自定义 action:\n%s", body)
	}
	csrf := csrfFor(t, srv, testTable)
	resp, _ := doPostForm(t, srv, "/admin/"+testTable+"/action/", url.Values{
		"_csrf": {csrf}, "action": {"count"}, "pk": {"1", "2"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("自定义批量操作状态码 = %d，期望 303", resp.StatusCode)
	}
	if len(gotIDs) != 2 {
		t.Errorf("自定义 action 收到 %d 个选中项，期望 2: %v", len(gotIDs), gotIDs)
	}
}

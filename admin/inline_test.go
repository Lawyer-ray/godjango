package admin_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/admin"
	"github.com/Lawyer-ray/godjango/auth"
	"github.com/Lawyer-ray/godjango/orm"
)

// inlineParentTable / inlineChildTable 是 inline 测试专用表名（gj_admin_ 前缀）。
const (
	inlineParentTable = "gj_admin_inline_posts"
	inlineChildTable  = "gj_admin_inline_notes"
)

// InlinePost 是 inline 父模型。
type InlinePost struct {
	ID    int64  `db:"pk;auto"`
	Title string `db:"column=title"`
}

// TableName 固定表名。
func (InlinePost) TableName() string { return inlineParentTable }

// setupInlineSite 建父/子表、注册带 Inline 的父模型并启动 httptest 服务。
func setupInlineSite(t *testing.T) (*orm.DB, *httptest.Server) {
	t.Helper()
	db := openTestDB(t)
	ctx := context.Background()
	for _, tbl := range []string{inlineChildTable, inlineParentTable} {
		if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+tbl); err != nil {
			t.Fatalf("清理表失败: %v", err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+inlineParentTable+` (
		id bigserial PRIMARY KEY,
		title text NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("建父表失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+inlineChildTable+` (
		id bigserial PRIMARY KEY,
		post_id bigint NOT NULL,
		body text NOT NULL,
		CHECK (body <> 'boom')
	)`); err != nil {
		t.Fatalf("建子表失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+inlineChildTable)
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+inlineParentTable)
	})

	site := admin.NewSite(db)
	admin.Register[InlinePost](site, admin.Options{
		ListDisplay: []string{"title"},
		Inlines: []admin.Inline{{
			Table:         inlineChildTable,
			FKColumn:      "post_id",
			DisplayFields: []string{"body"},
			Fields:        []string{"body"},
		}},
	})
	srv := httptest.NewServer(site.Handler())
	t.Cleanup(srv.Close)
	return db, srv
}

// seedInlinePost 插入一个父记录并返回其主键。
func seedInlinePost(t *testing.T, db *orm.DB, title string) int64 {
	t.Helper()
	p := &InlinePost{Title: title}
	if err := orm.Create(context.Background(), db, p); err != nil {
		t.Fatalf("插入父记录失败: %v", err)
	}
	return p.ID
}

// countInlineNotes 统计子表行数。
func countInlineNotes(t *testing.T, db *orm.DB) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM `+inlineChildTable).Scan(&n); err != nil {
		t.Fatalf("统计子表失败: %v", err)
	}
	return n
}

// TestInlineRendersOnChangeForm 验证父编辑页展示 inline 子行与新增/删除表单，新建页不展示。
func TestInlineRendersOnChangeForm(t *testing.T) {
	db, srv := setupInlineSite(t)
	pid := seedInlinePost(t, db, "P1")
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO `+inlineChildTable+` (post_id, body) VALUES ($1, 'first-note')`, pid); err != nil {
		t.Fatalf("插入子行失败: %v", err)
	}

	resp, body := doGet(t, srv, "/admin/"+inlineParentTable+"/"+itoa(pid)+"/change/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("编辑页状态码 = %d，期望 200\n%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		"<h2>" + inlineChildTable + "</h2>",
		"first-note",
		`/admin/` + inlineParentTable + `/` + itoa(pid) + `/inline/` + inlineChildTable + `/new/`,
		`/inline/` + inlineChildTable + `/delete/`,
		`name="body"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("编辑页缺少 %q:\n%s", want, body)
		}
	}

	// 新建页（尚无主键）不展示 inline 区块。
	resp, body = doGet(t, srv, "/admin/"+inlineParentTable+"/new/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("新建页状态码 = %d", resp.StatusCode)
	}
	if strings.Contains(body, "<h2>"+inlineChildTable+"</h2>") {
		t.Errorf("新建页不应展示 inline 区块:\n%s", body)
	}
}

// TestInlineNewAndDeleteFlow 验证 inline 新增 303、删除 303 及数据库副作用。
func TestInlineNewAndDeleteFlow(t *testing.T) {
	db, srv := setupInlineSite(t)
	pid := seedInlinePost(t, db, "P1")
	base := "/admin/" + inlineParentTable + "/" + itoa(pid) + "/inline/" + inlineChildTable

	// 新增一行 → 303 回父编辑页。
	resp, body := doPostForm(t, srv, base+"/new/", url.Values{"body": {"hello-inline"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("新增 inline 状态码 = %d，期望 303\n%s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/admin/"+inlineParentTable+"/"+itoa(pid)+"/change/" {
		t.Errorf("新增后 Location = %q", loc)
	}
	if n := countInlineNotes(t, db); n != 1 {
		t.Fatalf("新增后子表应有 1 行，实际 %d", n)
	}
	var childID int64
	var childBody string
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT id, body FROM `+inlineChildTable+` ORDER BY id LIMIT 1`).Scan(&childID, &childBody); err != nil {
		t.Fatalf("读子行失败: %v", err)
	}
	if childBody != "hello-inline" {
		t.Errorf("子行 body = %q", childBody)
	}

	// 删除该行 → 303 回父编辑页，子表清空。
	resp, body = doPostForm(t, srv, base+"/delete/"+itoa(childID)+"/", url.Values{})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("删除 inline 状态码 = %d，期望 303\n%s", resp.StatusCode, body)
	}
	if n := countInlineNotes(t, db); n != 0 {
		t.Errorf("删除后子表应为空，实际 %d 行", n)
	}
}

// TestInlineErrorStatuses 验证 inline 的各类错误响应：CSRF 403、非法字段 400、
// 数据库错误（CHECK 约束）500、未知 inline 404、非 POST 405、父记录不存在 404。
func TestInlineErrorStatuses(t *testing.T) {
	db, srv := setupInlineSite(t)
	pid := seedInlinePost(t, db, "P1")
	base := "/admin/" + inlineParentTable + "/" + itoa(pid) + "/inline/" + inlineChildTable

	// CSRF 缺失 → 403。
	resp, body := doPostFormRaw(t, srv, base+"/new/", url.Values{"body": {"x"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("缺 CSRF 状态码 = %d，期望 403\n%s", resp.StatusCode, body)
	}

	// 非法字段（不在 Fields 白名单）→ 400。
	resp, body = doPostForm(t, srv, base+"/new/", url.Values{"body": {"x"}, "hack": {"1"}})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "非法的 inline 字段") {
		t.Errorf("非法字段应 400 + 提示: code=%d body=%q", resp.StatusCode, body)
	}

	// CHECK 约束失败（body = boom）→ 500 内部错误。
	resp, body = doPostForm(t, srv, base+"/new/", url.Values{"body": {"boom"}})
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("数据库错误应 500: code=%d body=%q", resp.StatusCode, body)
	}

	// 父记录不存在 → 404。
	missing := "/admin/" + inlineParentTable + "/999999/inline/" + inlineChildTable
	resp, _ = doPostForm(t, srv, missing+"/new/", url.Values{"body": {"x"}})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("父记录不存在状态码 = %d，期望 404", resp.StatusCode)
	}
	resp, _ = doPostForm(t, srv, missing+"/delete/1/", url.Values{})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("父记录不存在（delete）状态码 = %d，期望 404", resp.StatusCode)
	}

	// 未配置的 inline → 404。
	resp, body = doPostForm(t, srv, "/admin/"+inlineParentTable+"/"+itoa(pid)+"/inline/no_such_child/new/", url.Values{})
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "未配置的 inline") {
		t.Errorf("未知 inline 应 404: code=%d body=%q", resp.StatusCode, body)
	}
	resp, _ = doPostForm(t, srv, "/admin/"+inlineParentTable+"/"+itoa(pid)+"/inline/no_such_child/delete/1/", url.Values{})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("未知 inline（delete）状态码 = %d，期望 404", resp.StatusCode)
	}

	// 非 POST → 405（带 Allow: POST）。
	for _, path := range []string{base + "/new/", base + "/delete/1/"} {
		r := doRequest(t, srv, http.MethodGet, path)
		r.Body.Close()
		if r.StatusCode != http.StatusMethodNotAllowed || r.Header.Get("Allow") != http.MethodPost {
			t.Errorf("GET %s 应 405 + Allow: POST，实际 code=%d allow=%q", path, r.StatusCode, r.Header.Get("Allow"))
		}
	}
}

// TestInlinePermission 验证 inline 的权限校验：无父 change 权限 403；
// Inline.Permission 缺失 403、授予后 303。
func TestInlinePermission(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	for _, tbl := range []string{inlineChildTable, inlineParentTable} {
		if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+tbl); err != nil {
			t.Fatalf("清理表失败: %v", err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+inlineParentTable+` (
		id bigserial PRIMARY KEY, title text NOT NULL DEFAULT '')`); err != nil {
		t.Fatalf("建父表失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+inlineChildTable+` (
		id bigserial PRIMARY KEY, post_id bigint NOT NULL, body text NOT NULL)`); err != nil {
		t.Fatalf("建子表失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+inlineChildTable)
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+inlineParentTable)
	})

	site := admin.NewSite(db)
	admin.Register[InlinePost](site, admin.Options{
		ListDisplay: []string{"title"},
		Permission:  "posts",
		Inlines: []admin.Inline{{
			Table:         inlineChildTable,
			FKColumn:      "post_id",
			DisplayFields: []string{"body"},
			Fields:        []string{"body"},
			Permission:    "notes.edit",
		}},
	})
	mg := auth.NewManager(auth.NewMemoryStore(), "gj_admin_inline_perm", time.Hour)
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

	pid := seedInlinePost(t, db, "P2")
	base := "/admin/" + inlineParentTable + "/" + itoa(pid) + "/inline/" + inlineChildTable

	// 未登录 POST inline → 401（用 raw 避免 doPostForm 去取 CSRF）。
	resp, _ := doPostFormRaw(t, srv, base+"/new/", url.Values{"body": {"x"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("未登录 inline POST 状态码 = %d，期望 401", resp.StatusCode)
	}

	// 登录拿 cookie。
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{
		Jar:     jar,
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	r0, err := cl.Get(srv.URL + "/login")
	if err != nil || r0.StatusCode != 200 {
		t.Fatalf("登录失败: err=%v", err)
	}
	r0.Body.Close()

	postInline := func(form url.Values) int {
		resp, err := cl.PostForm(srv.URL+base+"/new/", form)
		if err != nil {
			t.Fatalf("POST inline 失败: %v", err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// 有父表 posts.* 但没有 notes.edit：先给 posts.view/change，编辑页可看但 inline 仍 403。
	mg.SetPermissions(7, "posts.view", "posts.change")
	// 用带 jar 的客户端 GET 编辑页取 csrf token（change 页才需要 posts.change）。
	resp2, body2 := doClientGet(t, cl, srv.URL+"/admin/"+inlineParentTable+"/"+itoa(pid)+"/change/")
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("带登录 GET change 失败: %d %s", resp2.StatusCode, body2)
	}
	token := extractCSRF(t, body2)
	if code := postInline(url.Values{"_csrf": {token}, "body": {"x"}}); code != http.StatusForbidden {
		t.Fatalf("缺 notes.edit 权限状态码 = %d，期望 403", code)
	}
	// 授予 notes.edit 后放行 303。
	mg.SetPermissions(7, "posts.view", "posts.change", "notes.edit")
	if code := postInline(url.Values{"_csrf": {token}, "body": {"ok-note"}}); code != http.StatusSeeOther {
		t.Fatalf("有 notes.edit 权限状态码 = %d，期望 303", code)
	}
}

// extractCSRF 从页面里抽出 _csrf 隐藏字段的值。
func extractCSRF(t *testing.T, body string) string {
	t.Helper()
	const marker = `name="_csrf" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("页面缺少 _csrf:\n%s", body)
	}
	rest := body[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		t.Fatalf("_csrf 字段格式异常:\n%s", body)
	}
	return rest[:j]
}

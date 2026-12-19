package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Lawyer-ray/godjango/auth"
	"github.com/Lawyer-ray/godjango/orm"
)

// newAuthManagerForTest 返回测试用的内存 auth.Manager。
func newAuthManagerForTest() *auth.Manager {
	return auth.NewManager(auth.NewMemoryStore(), "gj_cov_inline", time.Hour)
}

// inlineChildModel 是 inline 内部测试的父模型（表 gj_admin_cov_items 已有，直接复用）。
// 这里只需要父表的 resource 能通过 values() 取到行即可。

// TestInlineHelpersEdgeBranches 覆盖 pkColumn/displayFields/formatInlineValue/
// findInline/quoteColumns/placeholders 的边界分支。
func TestInlineHelpersEdgeBranches(t *testing.T) {
	// 自定义 PKColumn 走 PKColumn 分支；空时回退 "id"。
	if got := (Inline{PKColumn: "note_id"}).pkColumn(); got != "note_id" {
		t.Errorf("自定义 PKColumn = %q, 期望 note_id", got)
	}
	if got := (Inline{}).pkColumn(); got != "id" {
		t.Errorf("默认 PKColumn = %q, 期望 id", got)
	}
	// DisplayFields 为空回退 Fields。
	if got := (Inline{Fields: []string{"a", "b"}}).displayFields(); len(got) != 2 || got[0] != "a" {
		t.Errorf("DisplayFields 回退 = %v, 期望 [a b]", got)
	}
	// formatInlineValue(nil) 返回空串。
	if got := formatInlineValue(nil); got != "" {
		t.Errorf("formatInlineValue(nil) = %q, 期望空串", got)
	}
	if got := formatInlineValue(42); got != "42" {
		t.Errorf("formatInlineValue(42) = %q, 期望 42", got)
	}
	// findInline 命中/未命中。
	list := []Inline{{Table: "t1"}, {Table: "t2"}}
	if in, ok := findInline(list, "t2"); !ok || in.Table != "t2" {
		t.Errorf("findInline 未命中 t2: %+v ok=%v", in, ok)
	}
	if _, ok := findInline(list, "nope"); ok {
		t.Error("findInline 对未知 key 应返回 false")
	}
	// quoteColumns / placeholders 正常输出。
	if got := quoteColumns([]string{"a", "b"}); got != `"a", "b"` {
		t.Errorf("quoteColumns = %q", got)
	}
	if got := placeholders(3); got != "$1, $2, $3" {
		t.Errorf("placeholders(3) = %q", got)
	}
}

// TestInlineBuildPagesQueryError 覆盖 buildInlinePages 在子表不存在时返回错误。
func TestInlineBuildPagesQueryError(t *testing.T) {
	db := setupCovTable(t)
	_, err := buildInlinePages(context.Background(), db.Pool,
		[]Inline{{Table: "gj_admin_cov_no_such_child", FKColumn: "parent_id", Fields: []string{"body"}}},
		"/admin/x/", "1", "csrf")
	if err == nil {
		t.Fatal("子表不存在时 buildInlinePages 应返回错误")
	}
}

// TestInlineServeFormPropagatesBuildError 覆盖 serveForm 在 buildInlinePages 失败时
// 走 handleError 并写出 500。
func TestInlineServeFormPropagatesBuildError(t *testing.T) {
	db := setupCovTable(t)
	res := &testResource{opts: Options{Inlines: []Inline{{
		Table: "gj_admin_cov_no_such_child", FKColumn: "parent_id", Fields: []string{"body"},
	}}}}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	s.db = db

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/gj_cov_tbl/1/change/", nil)
	s.serveForm(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", http.StatusOK, nil, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("inline 查询失败时 serveForm 应 500，实际 %d", rec.Code)
	}
}

// TestInlineServeNewParseFormErrorAndDeleteBranches 覆盖 serveInlineNew/serveInlineDelete
// 的 ParseForm 失败、鉴权失败、CSRF 失败与删除执行失败分支。
func TestInlineServeNewParseFormErrorAndDeleteBranches(t *testing.T) {
	db := setupCovTable(t)
	child := "gj_admin_cov_inline_child"
	if _, err := db.Pool.Exec(context.Background(),
		`CREATE TABLE IF NOT EXISTS `+child+` (id bigserial PRIMARY KEY, parent_id bigint NOT NULL, body text NOT NULL)`); err != nil {
		t.Fatalf("建子表失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+child)
	})
	in := Inline{Table: child, FKColumn: "parent_id", Fields: []string{"body"}, Permission: "notes.edit"}
	res := &testResource{opts: Options{Inlines: []Inline{in}, Permission: "posts"}}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	s.db = db

	// ParseForm 失败：带不可读 Body 的请求（有 DB 但未挂 auth，checkInlineAuth 放行）。
	badReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/x", failingBodyReader{})
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	rec := httptest.NewRecorder()
	s.serveInlineNew(rec, badReq(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "表单解析失败") {
		t.Errorf("serveInlineNew ParseForm 失败应 400: code=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.serveInlineDelete(rec, badReq(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child, "1")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "表单解析失败") {
		t.Errorf("serveInlineDelete ParseForm 失败应 400: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// Delete 的 CSRF 失败。
	noCSRF := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("a=b"))
	noCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	s.serveInlineDelete(rec, noCSRF, "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child, "1")
	if rec.Code != http.StatusForbidden {
		t.Errorf("serveInlineDelete 缺 CSRF 应 403，实际 %d", rec.Code)
	}

	// 删除执行失败：子表被删掉后再删 → handleError 500。
	form := url.Values{"_csrf": {s.csrfToken("gj_cov_tbl")}}
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, err := db.Pool.Exec(context.Background(), `DROP TABLE `+child); err != nil {
		t.Fatalf("删子表失败: %v", err)
	}
	rec = httptest.NewRecorder()
	s.serveInlineDelete(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child, "1")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("serveInlineDelete 执行失败应 500，实际 %d", rec.Code)
	}

	// 重新建表，测试 checkInlineAuth 失败：Inline.Permission 非空但 Site 挂了 auth 且未授权。
	if _, err := db.Pool.Exec(context.Background(),
		`CREATE TABLE `+child+` (id bigserial PRIMARY KEY, parent_id bigint NOT NULL, body text NOT NULL)`); err != nil {
		t.Fatalf("重建子表失败: %v", err)
	}
	s.auth = newAuthManagerForTest()
	noLogin := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(""))
	noLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	s.serveInlineDelete(rec, noLogin, "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child, "1")
	// 未登录 → checkAuth 先失败 401（任何 401/403 都算鉴权拒绝分支已覆盖）。
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Errorf("未登录 inline 操作应 401/403，实际 %d", rec.Code)
	}
}

// TestInlineDeleteRowExecError 覆盖 deleteInlineRow 在子表不存在时返回错误。
func TestInlineDeleteRowExecError(t *testing.T) {
	db := setupCovTable(t)
	in := Inline{Table: "gj_admin_cov_no_such_child", FKColumn: "parent_id"}
	if err := deleteInlineRow(context.Background(), db.Pool, in, "1", "1"); err == nil {
		t.Fatal("子表不存在时 deleteInlineRow 应返回错误")
	}
}

// TestInlineDisplayFieldsFallbackRendering 覆盖 DisplayFields 为空时用 Fields 展示
// 以及自定义 PKColumn 的完整渲染路径。
func TestInlineDisplayFieldsFallbackRendering(t *testing.T) {
	db := setupCovTable(t)
	child := "gj_admin_cov_inline_custom"
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+child); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+child+` (
		note_id bigserial PRIMARY KEY, parent_id bigint NOT NULL, body text)`); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+child) })
	if _, err := db.Pool.Exec(ctx, `INSERT INTO `+child+` (parent_id, body) VALUES (1, 'hello'), (1, NULL)`); err != nil {
		t.Fatalf("插数据失败: %v", err)
	}

	in := Inline{Table: child, FKColumn: "parent_id", Fields: []string{"body"}, PKColumn: "note_id"}
	pages, err := buildInlinePages(ctx, db.Pool, []Inline{in}, "/admin/p/", "1", "tok")
	if err != nil {
		t.Fatalf("buildInlinePages 失败: %v", err)
	}
	if len(pages) != 1 || len(pages[0].Columns) != 2 || pages[0].Columns[0] != "note_id" {
		t.Fatalf("inlinePage 结构异常: %+v", pages)
	}
	if len(pages[0].Rows) != 2 {
		t.Fatalf("应有 2 行子行，实际 %d", len(pages[0].Rows))
	}
	// NULL 值渲染为空串。
	if pages[0].Rows[1].Cells[1] != "" {
		t.Errorf("NULL 应渲染为空串，实际 %q", pages[0].Rows[1].Cells[1])
	}
	if !strings.Contains(pages[0].Rows[0].DeleteURL, "/delete/1/") {
		t.Errorf("DeleteURL = %q, 期望按 note_id 定位", pages[0].Rows[0].DeleteURL)
	}
}

// TestInlineCheckInlineAuthDirect 直接覆盖 checkInlineAuth 的各个分支：
// auth 为 nil 放行、有 auth 但 Inline.Permission 为空放行、有 Permission 但未授权 403。
func TestInlineCheckInlineAuthDirect(t *testing.T) {
	res := &testResource{opts: Options{}}

	// auth 为 nil → 只要父表 checkAuth 通过就放行。
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	if !s.checkInlineAuth(rec, req, res, Inline{Permission: "notes.edit"}) {
		t.Errorf("auth 为 nil 时 checkInlineAuth 应放行，code=%d", rec.Code)
	}

	// auth 非 nil 且 Permission 为空 → 登录后放行。
	mgr := newAuthManagerForTest()
	s.auth = mgr
	loginRec := httptest.NewRecorder()
	if err := mgr.Login(loginRec, httptest.NewRequest(http.MethodPost, "/login", nil), 1); err != nil {
		t.Fatalf("Login 失败: %v", err)
	}
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		cookie = c
	}
	req2 := httptest.NewRequest(http.MethodPost, "/x", nil)
	req2.AddCookie(cookie)
	rec2 := httptest.NewRecorder()
	if !s.checkInlineAuth(rec2, req2, res, Inline{}) {
		t.Errorf("已登录 + Permission 空应放行，code=%d", rec2.Code)
	}
	// 已登录但缺 Permission → 403。
	rec3 := httptest.NewRecorder()
	if s.checkInlineAuth(rec3, req2, res, Inline{Permission: "notes.edit"}) {
		t.Error("缺 Inline.Permission 时应拒绝")
	}
	if rec3.Code != http.StatusForbidden {
		t.Errorf("缺权限应 403，实际 %d", rec3.Code)
	}
}

// TestInlineParentValuesErrorPropagates 覆盖 serveInlineNew/Delete 在父记录不存在
// （res.values 返回 ErrNotFound）时走 handleError → 404。
func TestInlineParentValuesErrorPropagates(t *testing.T) {
	db := setupCovTable(t)
	child := "gj_admin_cov_inline_child2"
	if _, err := db.Pool.Exec(context.Background(),
		`CREATE TABLE IF NOT EXISTS `+child+` (id bigserial PRIMARY KEY, parent_id bigint NOT NULL, body text NOT NULL)`); err != nil {
		t.Fatalf("建子表失败: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+child) })
	res := &testResource{
		opts:      Options{Inlines: []Inline{{Table: child, FKColumn: "parent_id", Fields: []string{"body"}}}},
		valuesErr: orm.ErrNotFound,
	}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	s.db = db

	for _, path := range []string{"new", "delete"} {
		form := url.Values{"_csrf": {s.csrfToken("gj_cov_tbl")}, "body": {"x"}}
		req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		if path == "new" {
			s.serveInlineNew(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child)
		} else {
			s.serveInlineDelete(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1", child, "1")
		}
		if rec.Code != http.StatusNotFound {
			t.Errorf("serveInline/%s 父记录不存在应 404，实际 %d", path, rec.Code)
		}
	}
}

// inlineErrRows 是 pgx.Rows 的最小替身：Next 返回 true 一次，但 Values() 返回错误，
// 用于覆盖 buildInlinePages 里 pgx.CollectRows 的回调错误分支。
type inlineErrRows struct {
	next   bool
	values error
}

func (r *inlineErrRows) Close()                                       {}
func (r *inlineErrRows) Err() error                                   { return nil }
func (r *inlineErrRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *inlineErrRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *inlineErrRows) Next() bool {
	if !r.next {
		r.next = true
		return true
	}
	return false
}
func (r *inlineErrRows) Scan(dest ...any) error { return r.values }
func (r *inlineErrRows) Values() ([]any, error) { return nil, r.values }
func (r *inlineErrRows) RawValues() [][]byte    { return nil }
func (r *inlineErrRows) Conn() *pgx.Conn        { return nil }
func (r *inlineErrRows) TypeMap() *pgtype.Map   { return nil }

// inlineStubExecer 返回预置 rows 的 Execer 替身（只实现 buildInlinePages 用到的 Query）。
type inlineStubExecer struct{ rows pgx.Rows }

func (s inlineStubExecer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (s inlineStubExecer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return s.rows, nil
}
func (s inlineStubExecer) QueryRow(context.Context, string, ...any) pgx.Row {
	return inlineErrRow{}
}

// inlineErrRow 是总返回错误的 pgx.Row 替身。
type inlineErrRow struct{}

func (inlineErrRow) Scan(...any) error { return errors.New("inlineErrRow: 不应被调用") }

// TestInlineBuildPagesRowsValueError 覆盖 buildInlinePages 在读取行值失败时返回错误。
func TestInlineBuildPagesRowsValueError(t *testing.T) {
	boom := errors.New("读取行值失败")
	e := inlineStubExecer{rows: &inlineErrRows{values: boom}}
	_, err := buildInlinePages(context.Background(), e,
		[]Inline{{Table: "gj_cov_child", FKColumn: "parent_id", Fields: []string{"body"}}},
		"/admin/p/", "1", "tok")
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("rows.Values 失败时应返回原始错误，得到 %v", err)
	}
}

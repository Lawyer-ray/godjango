package admin

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/auth"
	"github.com/Lawyer-ray/godjango/orm"
)

// failingReader 总是返回错误，用于模拟 crypto/rand 失败。
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("熵源不可用") }

// TestOptionsNormalizeDefaultPerPage 覆盖 Options.normalize 对 PerPage<=0 的默认值回填。
func TestOptionsNormalizeDefaultPerPage(t *testing.T) {
	o := Options{}
	got := o.normalize()
	if got.PerPage != defaultPerPage {
		t.Errorf("PerPage = %d, 期望默认 %d", got.PerPage, defaultPerPage)
	}
	if o.PerPage != 0 {
		t.Errorf("normalize 不应修改原 Options")
	}
	if got2 := (Options{PerPage: 5}).normalize(); got2.PerPage != 5 {
		t.Errorf("显式 PerPage 5 被改成 %d", got2.PerPage)
	}
}

// TestEditableFieldRules 覆盖 editableField 的判定：自增/自动时间列不可编辑，
// 编辑既有记录时主键不可改。
func TestEditableFieldRules(t *testing.T) {
	pk := &orm.Field{GoName: "ID", Column: "id", PK: true}
	if !editableField(pk, false) {
		t.Error("新建时主键应可编辑（除非自增）")
	}
	if editableField(pk, true) {
		t.Error("编辑既有记录时主键不可编辑")
	}
	for _, f := range []*orm.Field{
		{Auto: true}, {AutoNowAdd: true}, {AutoNow: true},
	} {
		if editableField(f, false) {
			t.Errorf("自增/自动时间列 %+v 不应可编辑", f)
		}
	}
}

// TestFormatDisplayKinds 覆盖 formatDisplay 的 uint/float/time.Time/回退分支与 JSON 序列化失败。
func TestFormatDisplayKinds(t *testing.T) {
	uintF := &orm.Field{GoName: "N", Column: "n", Type: reflect.TypeOf(uint(0))}
	if got := formatDisplay(uintF, reflect.ValueOf(uint(42))); got != "42" {
		t.Errorf("uint 格式化 = %q, 期望 42", got)
	}
	floatF := &orm.Field{GoName: "F", Column: "f", Type: reflect.TypeOf(1.5)}
	if got := formatDisplay(floatF, reflect.ValueOf(1.5)); got != "1.5" {
		t.Errorf("float 格式化 = %q, 期望 1.5", got)
	}
	timeF := &orm.Field{GoName: "T", Column: "t", Type: timeType}
	ts := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	if got := formatDisplay(timeF, reflect.ValueOf(ts)); got != ts.Format(time.RFC3339) {
		t.Errorf("time.Time 格式化 = %q, 期望 RFC3339", got)
	}
	sliceF := &orm.Field{GoName: "S", Column: "s", Type: reflect.TypeOf([]int{})}
	if got := formatDisplay(sliceF, reflect.ValueOf([]int{1, 2})); got != "[1 2]" {
		t.Errorf("回退格式化 = %q, 期望 fmt.Sprint 输出", got)
	}

	// JSON 字段序列化失败（含 func 值）→ 回退 fmt.Sprint。
	jsonF := &orm.Field{GoName: "M", Column: "m", Kind: orm.KindJSON, Type: reflect.TypeOf(map[string]any{})}
	bad := map[string]any{"f": func() {}}
	if got := formatDisplay(jsonF, reflect.ValueOf(bad)); got == "" {
		t.Errorf("JSON 序列化失败应回退 fmt.Sprint，得到空串")
	}
}

// TestSetFormValueScalarConversions 覆盖 setFormValue 各标量类型的成功与失败分支。
func TestSetFormValueScalarConversions(t *testing.T) {
	// JSON：空串清空；合法 JSON 解析；合法 JSON 但类型不符（数组→map）报错。
	jsonF := &orm.Field{GoName: "M", Column: "m", Kind: orm.KindJSON, Type: reflect.TypeOf(map[string]string{})}
	mv := reflect.New(jsonF.Type).Elem()
	if err := setFormValue(jsonF, mv, "   "); err != nil || !mv.IsZero() {
		t.Errorf("空 JSON 应清空字段: err=%v zero=%v", err, mv.IsZero())
	}
	if err := setFormValue(jsonF, mv, `{"a":"b"}`); err != nil || mv.Interface().(map[string]string)["a"] != "b" {
		t.Errorf("合法 JSON 解析失败: err=%v v=%v", err, mv.Interface())
	}
	if err := setFormValue(jsonF, mv, `[1,2]`); err == nil || !strings.Contains(err.Error(), "JSON 无法解析") {
		t.Errorf("类型不符 JSON 应报错, 得到 %v", err)
	}

	// time.Time：空串清空；四种布局都能解析；非法格式报错。
	timeF := &orm.Field{GoName: "T", Column: "t", Type: timeType}
	tv := reflect.New(timeType).Elem()
	if err := setFormValue(timeF, tv, ""); err != nil || !tv.IsZero() {
		t.Errorf("空时间应清空字段: err=%v", err)
	}
	for _, s := range []string{
		"2024-01-02T03:04:05Z",
		"2024-01-02T03:04:05",
		"2024-01-02T03:04",
		"2024-01-02",
	} {
		tv.Set(reflect.Zero(timeType))
		if err := setFormValue(timeF, tv, s); err != nil || tv.Interface().(time.Time).IsZero() {
			t.Errorf("时间 %q 应解析成功: err=%v", s, err)
		}
	}
	if err := setFormValue(timeF, tv, "not-a-time"); err == nil || !strings.Contains(err.Error(), "时间格式无效") {
		t.Errorf("非法时间应报错, 得到 %v", err)
	}

	// int：合法与非法。
	intF := &orm.Field{GoName: "I", Column: "i", Type: reflect.TypeOf(int64(0))}
	iv := reflect.New(intF.Type).Elem()
	if err := setFormValue(intF, iv, " 12 "); err != nil || iv.Int() != 12 {
		t.Errorf("int 解析失败: err=%v v=%v", err, iv.Int())
	}
	if err := setFormValue(intF, iv, "abc"); err == nil || !strings.Contains(err.Error(), "需要整数") {
		t.Errorf("非法 int 应报错, 得到 %v", err)
	}

	// uint：合法与非法（负数）。
	uintF := &orm.Field{GoName: "U", Column: "u", Type: reflect.TypeOf(uint32(0))}
	uv := reflect.New(uintF.Type).Elem()
	if err := setFormValue(uintF, uv, "7"); err != nil || uv.Uint() != 7 {
		t.Errorf("uint 解析失败: err=%v v=%v", err, uv.Uint())
	}
	if err := setFormValue(uintF, uv, "-1"); err == nil || !strings.Contains(err.Error(), "需要非负整数") {
		t.Errorf("负数 uint 应报错, 得到 %v", err)
	}

	// float：合法与非法。
	floatF := &orm.Field{GoName: "F", Column: "f", Type: reflect.TypeOf(float64(0))}
	fv := reflect.New(floatF.Type).Elem()
	if err := setFormValue(floatF, fv, "1.25"); err != nil || fv.Float() != 1.25 {
		t.Errorf("float 解析失败: err=%v v=%v", err, fv.Float())
	}
	if err := setFormValue(floatF, fv, "x"); err == nil || !strings.Contains(err.Error(), "需要数值") {
		t.Errorf("非法 float 应报错, 得到 %v", err)
	}

	// 不支持的类型（struct）→ 报错。
	structF := &orm.Field{GoName: "S", Column: "s", Type: reflect.TypeOf(struct{}{})}
	sv := reflect.New(structF.Type).Elem()
	if err := setFormValue(structF, sv, "x"); err == nil || !strings.Contains(err.Error(), "不支持表单编辑") {
		t.Errorf("不支持类型应报错, 得到 %v", err)
	}
}

// TestParseInputValueAllKinds 覆盖 parseInputValue 的 bool/int/uint/float 成功与失败以及不支持类型。
func TestParseInputValueAllKinds(t *testing.T) {
	strF := &orm.Field{GoName: "S", Column: "s", Type: reflect.TypeOf("")}
	if v, err := parseInputValue(strF, "hello"); err != nil || v != "hello" {
		t.Errorf("string 解析 = (%v, %v)", v, err)
	}
	boolF := &orm.Field{GoName: "B", Column: "b", Type: reflect.TypeOf(false)}
	if v, err := parseInputValue(boolF, " true "); err != nil || v != true {
		t.Errorf("bool 解析 = (%v, %v)", v, err)
	}
	if _, err := parseInputValue(boolF, "maybe"); err == nil {
		t.Error("非法 bool 应返回错误")
	}
	intF := &orm.Field{GoName: "I", Column: "i", Type: reflect.TypeOf(int64(0))}
	if v, err := parseInputValue(intF, " -3 "); err != nil || v != int64(-3) {
		t.Errorf("int 解析 = (%v, %v)", v, err)
	}
	if _, err := parseInputValue(intF, "x"); err == nil {
		t.Error("非法 int 应返回错误")
	}
	uintF := &orm.Field{GoName: "U", Column: "u", Type: reflect.TypeOf(uint64(0))}
	if v, err := parseInputValue(uintF, "9"); err != nil || v != uint64(9) {
		t.Errorf("uint 解析 = (%v, %v)", v, err)
	}
	if _, err := parseInputValue(uintF, "-1"); err == nil {
		t.Error("非法 uint 应返回错误")
	}
	floatF := &orm.Field{GoName: "F", Column: "f", Type: reflect.TypeOf(float64(0))}
	if v, err := parseInputValue(floatF, "2.5"); err != nil || v != 2.5 {
		t.Errorf("float 解析 = (%v, %v)", v, err)
	}
	if _, err := parseInputValue(floatF, "x"); err == nil {
		t.Error("非法 float 应返回错误")
	}
	structF := &orm.Field{GoName: "S", Column: "s", Type: reflect.TypeOf(struct{}{})}
	if _, err := parseInputValue(structF, "x"); err == nil || !strings.Contains(err.Error(), "不支持按值查询") {
		t.Errorf("不支持类型应返回错误, 得到 %v", err)
	}
}

// TestBuildFormFieldsCheckbox 覆盖 checkbox 字段按真值解析回填 Checked 的分支。
func TestBuildFormFieldsCheckbox(t *testing.T) {
	m := &orm.Meta{
		Fields: []*orm.Field{
			{GoName: "ID", Column: "id", PK: true, Auto: true, Type: reflect.TypeOf(int64(0))},
			{GoName: "Title", Column: "title", Type: reflect.TypeOf("")},
			{GoName: "On", Column: "on", Type: reflect.TypeOf(false)},
			{GoName: "Off", Column: "off", Type: reflect.TypeOf(false)},
		},
	}
	fields := buildFormFields(m, map[string]string{"title": "T", "on": "on", "off": "no"}, false)
	if len(fields) != 3 {
		t.Fatalf("字段数 = %d, 期望 3（自增列被排除）", len(fields))
	}
	if fields[0].Value != "T" {
		t.Errorf("标题回填 = %q", fields[0].Value)
	}
	if !fields[1].Checked || fields[2].Checked {
		t.Errorf("checkbox 回填异常: on=%v off=%v", fields[1].Checked, fields[2].Checked)
	}
}

// testResource 是可编程的 resource 实现，用于直接驱动 Site 的各路由与错误分支。
type testResource struct {
	opts       Options
	metaInfo   *orm.Meta
	listErr    error
	valuesErr  error
	createVal  string
	createErr  error
	updateErr  error
	deleteErr  error
	actionErr  error
	actionRes  func(name string, pks []string) (int, error)
	actionList []actionInfo
}

func (r *testResource) metaPtr() *orm.Meta {
	if r.metaInfo == nil {
		r.metaInfo = &orm.Meta{Table: "gj_cov_tbl", Fields: []*orm.Field{{GoName: "ID", Column: "id", PK: true, Auto: true, Type: reflect.TypeOf(int64(0))}}, PK: &orm.Field{GoName: "ID", Column: "id", PK: true}}
	}
	return r.metaInfo
}
func (r *testResource) meta() *orm.Meta  { return r.metaPtr() }
func (r *testResource) options() Options { return r.opts }
func (r *testResource) list(ctx context.Context, p listParams) (*listResult, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return &listResult{Columns: []string{"id"}, Total: 0, Page: 1, Pages: 1, PerPage: 20}, nil
}
func (r *testResource) values(ctx context.Context, pk string) (map[string]string, error) {
	if r.valuesErr != nil {
		return nil, r.valuesErr
	}
	return map[string]string{}, nil
}
func (r *testResource) create(ctx context.Context, vals map[string]string) (string, error) {
	return r.createVal, r.createErr
}
func (r *testResource) update(ctx context.Context, pk string, vals map[string]string) error {
	return r.updateErr
}
func (r *testResource) delete(ctx context.Context, pk string) error { return r.deleteErr }
func (r *testResource) actions() []actionInfo {
	if r.actionList != nil {
		return r.actionList
	}
	return []actionInfo{{Name: "delete_selected", Label: "删除所选"}}
}
func (r *testResource) runAction(ctx context.Context, name string, pks []string) (int, error) {
	if r.actionRes != nil {
		return r.actionRes(name, pks)
	}
	return 0, r.actionErr
}

// newTestSiteWith 构造一个挂载了 testResource 的 Site（无需数据库）。
func newTestSiteWith(t *testing.T, table string, res resource) *Site {
	t.Helper()
	s := &Site{entries: map[string]resource{table: res}, order: []string{table}, csrfSecret: []byte("test-secret")}
	return s
}

// TestNewSitePanicsOnRandFailure 覆盖 NewSite 在 crypto/rand 失败时的 panic 分支。
func TestNewSitePanicsOnRandFailure(t *testing.T) {
	orig := rand.Reader
	rand.Reader = failingReader{}
	t.Cleanup(func() { rand.Reader = orig })

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("rand 失败时 NewSite 应 panic")
		}
		if !strings.Contains(r.(string), "无法生成 CSRF 密钥") {
			t.Errorf("panic 信息 = %v, 期望包含 CSRF 密钥提示", r)
		}
	}()
	NewSite(nil)
}

// TestVerifyCSRFFailures 覆盖 verifyCSRF 在缺 token 与错 token 时返回 403。
func TestVerifyCSRFFailures(t *testing.T) {
	s := &Site{csrfSecret: []byte("k")}
	for name, form := range map[string]url.Values{
		"缺 token": {},
		"错 token": {"_csrf": {"wrong"}},
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/t/new/", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		if s.verifyCSRF(rec, req, "t") {
			t.Errorf("%s: verifyCSRF 应返回 false", name)
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: 状态码 = %d, 期望 403", name, rec.Code)
		}
	}
}

// TestCheckAuthNoPermissionPrefix 覆盖已登录且未设置 Permission 前缀时放行。
func TestCheckAuthNoPermissionPrefix(t *testing.T) {
	mgr := auth.NewManager(auth.NewMemoryStore(), "gj_cov", time.Hour)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	if err := mgr.Login(rec, req, 1); err != nil {
		t.Fatalf("Login 失败: %v", err)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "gj_cov" {
			cookie = c
		}
	}

	s := &Site{auth: mgr}
	res := &testResource{opts: Options{}}
	r := httptest.NewRequest(http.MethodGet, "/admin/t/", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	if !s.checkAuth(w, r, res, "view") {
		t.Fatalf("未设 Permission 前缀时应放行, 状态码=%d", w.Code)
	}
}

// TestHandleErrorMappings 覆盖 handleError 的三种映射：校验错误（GET→400 文本）、
// ErrNotFound→404、内部错误→500（不回显原始错误）。
func TestHandleErrorMappings(t *testing.T) {
	s := &Site{csrfSecret: []byte("k")}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/t/", nil)
	s.handleError(rec, req, &testResource{}, "/admin/t/", "", &ValidationError{Messages: []string{"坏输入"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "坏输入") {
		t.Errorf("GET 校验错误应 400 文本: code=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.handleError(rec, req, &testResource{}, "/admin/t/", "", orm.ErrNotFound)
	if rec.Code != http.StatusNotFound {
		t.Errorf("ErrNotFound 应 404, 得到 %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	s.handleError(rec, req, &testResource{}, "/admin/t/", "", errors.New("内部 SQL 细节"))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("内部错误应 500, 得到 %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "内部 SQL 细节") {
		t.Errorf("500 响应不应回显内部错误: %q", rec.Body.String())
	}
}

// TestRenderPageTemplateError 覆盖 renderPage 在模板名不存在时返回 500。
func TestRenderPageTemplateError(t *testing.T) {
	rec := httptest.NewRecorder()
	renderPage(rec, http.StatusOK, "no-such-template", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("模板错误状态码 = %d, 期望 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "模板渲染失败") {
		t.Errorf("响应应包含模板渲染失败: %q", rec.Body.String())
	}
}

// TestServeIndex 覆盖索引页渲染（列出注册的表）与非 GET 的 405。
func TestServeIndex(t *testing.T) {
	s := newTestSiteWith(t, "gj_cov_tbl", &testResource{})

	rec := httptest.NewRecorder()
	s.serveAdmin(rec, httptest.NewRequest(http.MethodGet, "/admin/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/admin/gj_cov_tbl/") {
		t.Errorf("索引页应列出注册表: code=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.serveAdmin(rec, httptest.NewRequest(http.MethodPost, "/admin/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /admin/ 状态码 = %d, 期望 405", rec.Code)
	}
}

// TestServeAdminAuthAndMethodBranches 覆盖路由层未测到的鉴权/方法分支：
// new POST 需 add 权限；action 非 POST→405、需 change 权限；change 其他方法→405、需 change 权限；
// delete 需 delete 权限。
func TestServeAdminAuthAndMethodBranches(t *testing.T) {
	mgr := auth.NewManager(auth.NewMemoryStore(), "gj_cov2", time.Hour)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	if err := mgr.Login(rec, req, 2); err != nil {
		t.Fatalf("Login 失败: %v", err)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "gj_cov2" {
			cookie = c
		}
	}
	res := &testResource{opts: Options{Permission: "posts"}}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	s.SetAuth(mgr)
	mgr.SetPermissions(2, "posts.view") // 只有 view 权限

	do := func(method, path string) int {
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		s.serveAdmin(w, r)
		return w.Code
	}

	cases := []struct {
		name         string
		method, path string
		wantCode     int
	}{
		{"new POST 无 add 权限→403", http.MethodPost, "/admin/gj_cov_tbl/new/", http.StatusForbidden},
		{"action GET→405", http.MethodGet, "/admin/gj_cov_tbl/action/", http.StatusMethodNotAllowed},
		{"action POST 无 change 权限→403", http.MethodPost, "/admin/gj_cov_tbl/action/", http.StatusForbidden},
		{"change PUT→405", http.MethodPut, "/admin/gj_cov_tbl/1/change/", http.StatusMethodNotAllowed},
		{"change GET 无 change 权限→403", http.MethodGet, "/admin/gj_cov_tbl/1/change/", http.StatusForbidden},
		{"change POST 无 change 权限→403", http.MethodPost, "/admin/gj_cov_tbl/1/change/", http.StatusForbidden},
		{"delete POST 无 delete 权限→403", http.MethodPost, "/admin/gj_cov_tbl/1/delete/", http.StatusForbidden},
	}
	for _, c := range cases {
		if got := do(c.method, c.path); got != c.wantCode {
			t.Errorf("%s: 状态码 = %d, 期望 %d", c.name, got, c.wantCode)
		}
	}
}

// TestServeBulkActionErrorBranches 覆盖批量操作路由的 ParseForm 失败、缺 action、
// CSRF 失败与内部错误处理（handleError）。
func TestServeBulkActionErrorBranches(t *testing.T) {
	res := &testResource{opts: Options{}}
	s := newTestSiteWith(t, "gj_cov_tbl", res)

	// ParseForm 失败：Body 读取即报错。
	badBody := httptest.NewRequest(http.MethodPost, "/admin/gj_cov_tbl/action/", failingBodyReader{})
	badBody.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.serveBulkAction(rec, badBody, "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "表单解析失败") {
		t.Errorf("ParseForm 失败应 400 表单解析失败: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// CSRF 失败。
	form := url.Values{"action": {"delete_selected"}, "pk": {"1"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/gj_cov_tbl/action/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	s.serveBulkAction(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusForbidden {
		t.Errorf("缺 CSRF 应 403, 得到 %d", rec.Code)
	}

	// 缺 action 参数。
	form = url.Values{"_csrf": {s.csrfToken("gj_cov_tbl")}, "pk": {"1"}}
	req = httptest.NewRequest(http.MethodPost, "/admin/gj_cov_tbl/action/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	s.serveBulkAction(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "缺少 action 参数") {
		t.Errorf("缺 action 应 400: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// runAction 返回非未知操作错误 → handleError（500）。
	res.actionErr = errors.New("内部失败")
	form = url.Values{"_csrf": {s.csrfToken("gj_cov_tbl")}, "action": {"boom"}, "pk": {"1"}}
	req = httptest.NewRequest(http.MethodPost, "/admin/gj_cov_tbl/action/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	s.serveBulkAction(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("runAction 内部错误应 500, 得到 %d", rec.Code)
	}
}

// failingBodyReader 在 Read 时直接返回错误，用于制造 ParseForm 失败。
type failingBodyReader struct{}

func (failingBodyReader) Read([]byte) (int, error) { return 0, errors.New("读取失败") }

// TestServeCreateUpdateDeleteParseAndCSRF 覆盖新建/更新/删除三个处理器的
// ParseForm 失败与 CSRF 失败分支，以及成功路径。
func TestServeCreateUpdateDeleteParseAndCSRF(t *testing.T) {
	res := &testResource{opts: Options{}, createVal: "7"}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	badReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/x", failingBodyReader{})
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	noCSRF := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("title=a"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}

	// serveCreate
	rec := httptest.NewRecorder()
	s.serveCreate(rec, badReq(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("serveCreate ParseForm 失败状态码 = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.serveCreate(rec, noCSRF(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusForbidden {
		t.Errorf("serveCreate 缺 CSRF 状态码 = %d", rec.Code)
	}

	// serveUpdate
	rec = httptest.NewRecorder()
	s.serveUpdate(rec, badReq(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("serveUpdate ParseForm 失败状态码 = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.serveUpdate(rec, noCSRF(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1")
	if rec.Code != http.StatusForbidden {
		t.Errorf("serveUpdate 缺 CSRF 状态码 = %d", rec.Code)
	}

	// serveDelete
	rec = httptest.NewRecorder()
	s.serveDelete(rec, badReq(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("serveDelete ParseForm 失败状态码 = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.serveDelete(rec, noCSRF(), "gj_cov_tbl", res, "/admin/gj_cov_tbl/", "1")
	if rec.Code != http.StatusForbidden {
		t.Errorf("serveDelete 缺 CSRF 状态码 = %d", rec.Code)
	}
}

// TestServeListUnknownFilterField 覆盖 ListFilter 里声明了不存在的字段时被跳过。
func TestServeListUnknownFilterField(t *testing.T) {
	res := &testResource{
		opts: Options{ListFilter: []string{"no_such_field"}},
	}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	rec := httptest.NewRecorder()
	s.serveList(rec, httptest.NewRequest(http.MethodGet, "/admin/gj_cov_tbl/", nil), "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
	if rec.Code != http.StatusOK {
		t.Errorf("未知筛选字段应被跳过并正常渲染, 状态码 = %d", rec.Code)
	}
}

// TestModelAdminBranches 直接调用 ModelAdmin 的内部方法覆盖未被 HTTP 测试触达的分支。
func TestModelAdminBranches(t *testing.T) {
	// 无数据库依赖的部分：actions 的 label 回退、runAction 的 nil Run 与错误透传。
	ma := &ModelAdmin[struct{}]{
		site: &Site{},
		info: &orm.Meta{
			Table: "t",
			Fields: []*orm.Field{
				{GoName: "ID", Column: "id", PK: true, Auto: true, Type: reflect.TypeOf(int64(0))},
				{GoName: "Name", Column: "name", Type: reflect.TypeOf("")},
			},
			PK: &orm.Field{GoName: "ID", Column: "id", PK: true, Auto: true},
		},
	}
	ma.opts.Actions = []BulkAction{
		{Name: "n1", Label: ""}, // label 回退为 name
		{Name: "boom", Label: "B", Run: func(context.Context, *orm.DB, []string) error { return errors.New("动作失败") }},
	}
	actions := ma.actions()
	if len(actions) != 3 || actions[0].Label != "n1" || actions[2].Name != "delete_selected" {
		t.Fatalf("actions 结果异常: %+v", actions)
	}
	if _, err := ma.runAction(context.Background(), "n1", nil); err == nil || !strings.Contains(err.Error(), "没有实现 Run") {
		t.Errorf("Run 为 nil 应报错, 得到 %v", err)
	}
	if _, err := ma.runAction(context.Background(), "boom", nil); err == nil || !strings.Contains(err.Error(), "动作失败") {
		t.Errorf("Run 错误应透传, 得到 %v", err)
	}
	if _, err := ma.runAction(context.Background(), "unknown", nil); !errors.Is(err, errUnknownAction) {
		t.Errorf("未知操作应返回 errUnknownAction, 得到 %v", err)
	}
}

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
)

// fieldOf 构造一个只有类型/列名的最小 orm.Field（用于纯函数级分支测试）。
func fieldOf(kind reflect.Kind, typ reflect.Type, jsonKind bool) *orm.Field {
	f := &orm.Field{GoName: "V", Column: "v", Type: typ}
	if jsonKind {
		f.Kind = orm.KindJSON
	}
	_ = kind
	return f
}

// TestFieldInputTypeAllKinds 覆盖 fieldInputType 对 bool / 各宽度 int / uint / float / string / JSON 的映射。
func TestFieldInputTypeAllKinds(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeOf(false), "checkbox"},
		{reflect.TypeOf(int(0)), "number"},
		{reflect.TypeOf(int8(0)), "number"},
		{reflect.TypeOf(int16(0)), "number"},
		{reflect.TypeOf(int32(0)), "number"},
		{reflect.TypeOf(int64(0)), "number"},
		{reflect.TypeOf(uint(0)), "number"},
		{reflect.TypeOf(uint8(0)), "number"},
		{reflect.TypeOf(uint16(0)), "number"},
		{reflect.TypeOf(uint32(0)), "number"},
		{reflect.TypeOf(uint64(0)), "number"},
		{reflect.TypeOf(float32(0)), "number"},
		{reflect.TypeOf(float64(0)), "number"},
		{reflect.TypeOf(""), "text"},
		{reflect.TypeOf([]string{}), "text"},
	}
	for _, c := range cases {
		f := fieldOf(c.typ.Kind(), c.typ, false)
		if got := fieldInputType(f); got != c.want {
			t.Errorf("fieldInputType(%s) = %q, 期望 %q", c.typ, got, c.want)
		}
	}
	// JSON 类型优先于底层 kind：即使底层是 string 也走 textarea。
	jf := fieldOf(reflect.String, reflect.TypeOf(""), true)
	if got := fieldInputType(jf); got != "textarea" {
		t.Errorf("JSON 字段控件 = %q, 期望 textarea", got)
	}
}

// TestFormatDisplayAllScalarKinds 覆盖 formatDisplay 对 bool/各宽度 int/uint/float/string/time 的格式化。
func TestFormatDisplayAllScalarKinds(t *testing.T) {
	cases := []struct {
		val  any
		want string
	}{
		{true, "true"},
		{int(-3), "-3"},
		{int8(-8), "-8"},
		{int16(-16), "-16"},
		{int32(-32), "-32"},
		{int64(-64), "-64"},
		{uint(3), "3"},
		{uint8(8), "8"},
		{uint16(16), "16"},
		{uint32(32), "32"},
		{uint64(64), "64"},
		{float32(1.5), "1.5"},
		{float64(2.25), "2.25"},
		{"hi", "hi"},
	}
	for _, c := range cases {
		v := reflect.ValueOf(c.val)
		f := fieldOf(v.Kind(), v.Type(), false)
		if got := formatDisplay(f, v); got != c.want {
			t.Errorf("formatDisplay(%T %v) = %q, 期望 %q", c.val, c.val, got, c.want)
		}
	}
	ts := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := formatDisplay(fieldOf(reflect.Struct, reflect.TypeOf(ts), false), reflect.ValueOf(ts)); got != ts.Format(time.RFC3339) {
		t.Errorf("time 格式化 = %q", got)
	}
}

// TestIsTruthyValues 覆盖 isTruthy 对全部真值词与假值词的判定。
func TestIsTruthyValues(t *testing.T) {
	for _, s := range []string{"on", "true", "1", "yes", " TRUE ", "Yes"} {
		if !isTruthy(s) {
			t.Errorf("isTruthy(%q) 应为 true", s)
		}
	}
	for _, s := range []string{"off", "false", "0", "no", ""} {
		if isTruthy(s) {
			t.Errorf("isTruthy(%q) 应为 false", s)
		}
	}
}

// TestSetFormValueAllNumericKinds 覆盖 setFormValue 对 int8/16/32/64、uint/8/16/32/64、float32/64 的成功解析。
func TestSetFormValueAllNumericKinds(t *testing.T) {
	targets := []struct {
		typ  reflect.Type
		text string
	}{
		{reflect.TypeOf(int8(0)), "-8"},
		{reflect.TypeOf(int16(0)), "-16"},
		{reflect.TypeOf(int32(0)), "-32"},
		{reflect.TypeOf(int64(0)), "-64"},
		{reflect.TypeOf(uint(0)), "3"},
		{reflect.TypeOf(uint8(0)), "8"},
		{reflect.TypeOf(uint16(0)), "16"},
		{reflect.TypeOf(uint32(0)), "32"},
		{reflect.TypeOf(uint64(0)), "64"},
		{reflect.TypeOf(float32(0)), "1.5"},
		{reflect.TypeOf(float64(0)), "2.25"},
	}
	for _, tc := range targets {
		f := fieldOf(tc.typ.Kind(), tc.typ, false)
		fv := reflect.New(tc.typ).Elem()
		if err := setFormValue(f, fv, tc.text); err != nil {
			t.Errorf("setFormValue(%s, %q) 失败: %v", tc.typ, tc.text, err)
			continue
		}
		if got := formatDisplay(f, fv); got != tc.text {
			t.Errorf("setFormValue(%s) 回读 = %q, 期望 %q", tc.typ, got, tc.text)
		}
	}
}

// TestParseInputValueAllNumericKinds 覆盖 parseInputValue 对 int8/16/32/64、uint/8/16/32/64、float32/64 的解析。
func TestParseInputValueAllNumericKinds(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		text string
	}{
		{reflect.TypeOf(int8(0)), "-8"},
		{reflect.TypeOf(int16(0)), "-16"},
		{reflect.TypeOf(int32(0)), "-32"},
		{reflect.TypeOf(int64(0)), "-64"},
		{reflect.TypeOf(uint(0)), "3"},
		{reflect.TypeOf(uint8(0)), "8"},
		{reflect.TypeOf(uint16(0)), "16"},
		{reflect.TypeOf(uint32(0)), "32"},
		{reflect.TypeOf(uint64(0)), "64"},
		{reflect.TypeOf(float32(0)), "1.5"},
		{reflect.TypeOf(float64(0)), "2.25"},
	}
	for _, tc := range cases {
		f := fieldOf(tc.typ.Kind(), tc.typ, false)
		v, err := parseInputValue(f, tc.text)
		if err != nil {
			t.Errorf("parseInputValue(%s, %q) 失败: %v", tc.typ, tc.text, err)
			continue
		}
		if v == nil {
			t.Errorf("parseInputValue(%s, %q) 返回 nil", tc.typ, tc.text)
		}
	}
}

// TestRegisterDuplicateKeepsOrder 覆盖 add 对重复注册同一张表时 order 不重复追加（!ok 的 false 分支）。
func TestRegisterDuplicateKeepsOrder(t *testing.T) {
	s := &Site{entries: map[string]resource{}, order: nil, csrfSecret: []byte("k")}
	r1 := &testResource{}
	r2 := &testResource{}
	s.add(r1)
	s.add(r2)
	if len(s.order) != 1 || s.order[0] != "gj_cov_tbl" {
		t.Fatalf("重复注册后 order = %v, 期望只有 1 项", s.order)
	}
	if got, ok := s.lookup("gj_cov_tbl"); !ok || got != r2 {
		t.Fatalf("重复注册应覆盖旧 resource")
	}
}

// TestServeListInvalidPageParamFallsBack 覆盖 ?page= 非法或 <=0 时保留默认页码（err!=nil 与 n<=0 的 false 分支）。
func TestServeListInvalidPageParamFallsBack(t *testing.T) {
	res := &testResource{}
	s := newTestSiteWith(t, "gj_cov_tbl", res)
	for _, q := range []string{"?page=abc", "?page=0", "?page=-2"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/gj_cov_tbl/"+q, nil)
		s.serveList(rec, req, "gj_cov_tbl", res, "/admin/gj_cov_tbl/")
		if rec.Code != http.StatusOK {
			t.Errorf("page 参数 %q 时应回退默认页码并 200, 得到 %d", q, rec.Code)
		}
	}
}

// TestRunActionDeleteSelectedMissingPKNotCounted 覆盖 delete_selected 对「合法但不存在的主键」不计入删除数（ok=false 分支）。
func TestRunActionDeleteSelectedMissingPKNotCounted(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[covItem](site, Options{})
	ctx := context.Background()

	n, err := ma.runAction(ctx, "delete_selected", []string{"999999"})
	if err != nil {
		t.Fatalf("不存在的主键不应报错: %v", err)
	}
	if n != 0 {
		t.Errorf("不存在的主键不应计入删除数, 得到 %d", n)
	}
}

// TestFormValuesIgnoresEmptyValueSlice 覆盖 formValues 遇到空 value 切片时跳过（len(vs)>0 的 false 分支）。
func TestFormValuesIgnoresEmptyValueSlice(t *testing.T) {
	r := &http.Request{PostForm: url.Values{
		"a": {"x"},
		"b": {},
	}}
	got := formValues(r)
	if len(got) != 1 || got["a"] != "x" {
		t.Fatalf("formValues = %v, 期望只有 a=x", got)
	}
	if _, ok := got["b"]; ok {
		t.Errorf("空 value 切片不应写入结果, 得到 %v", got)
	}
}

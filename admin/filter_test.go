package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/admin"
	"github.com/Lawyer-ray/godjango/orm"
)

// filterTable 是非等值筛选测试专用表名（gj_admin_ 前缀）。
const filterTable = "gj_admin_filter_posts"

// FilterPost 是筛选测试模型：note 为可空列（零值写入 NULL），用于 isnull 筛选。
type FilterPost struct {
	ID    int64  `db:"pk;auto"`
	Title string `db:"column=title"`
	Views int    `db:"column=views"`
	Note  string `db:"column=note;null"`
}

// TableName 固定表名，方便测试清理。
func (FilterPost) TableName() string { return filterTable }

// setupFilterSite 建表、注册模型并启动真实 HTTP 服务。
func setupFilterSite(t *testing.T) (*orm.DB, *httptest.Server) {
	t.Helper()
	db := openTestDB(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+filterTable); err != nil {
		t.Fatalf("清理表失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+filterTable+` (
		id bigserial PRIMARY KEY,
		title text NOT NULL,
		views bigint NOT NULL DEFAULT 0,
		note text
	)`); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+filterTable)
	})
	site := admin.NewSite(db)
	admin.Register[FilterPost](site, admin.Options{
		ListDisplay: []string{"title", "views", "note"},
		ListFilter:  []string{"title", "views", "note"},
		PerPage:     10,
	})
	srv := httptest.NewServer(site.Handler())
	t.Cleanup(srv.Close)
	return db, srv
}

// seedFilterPosts 插入 3 条种子：Alpha(10,keep) / Beta(20,NULL) / Gamma(30,hello)。
func seedFilterPosts(t *testing.T, db *orm.DB) {
	t.Helper()
	for _, p := range []*FilterPost{
		{Title: "Alpha", Views: 10, Note: "keep"},
		{Title: "Beta", Views: 20},
		{Title: "Gamma", Views: 30, Note: "hello"},
	} {
		if err := orm.Create(context.Background(), db, p); err != nil {
			t.Fatalf("插入种子数据失败: %v", err)
		}
	}
}

// TestListFilterSuffixOperators 覆盖 gt/gte/lt/lte/ne/contains/in/isnull 各后缀命中正确行。
func TestListFilterSuffixOperators(t *testing.T) {
	db, srv := setupFilterSite(t)
	seedFilterPosts(t, db)

	cases := []struct {
		name       string
		query      string
		want       []string
		wantAbsent []string
	}{
		{"gt", "?f_views__gt=20", []string{"Gamma"}, []string{"Alpha", "Beta"}},
		{"gte", "?f_views__gte=20", []string{"Beta", "Gamma"}, []string{"Alpha"}},
		{"lt", "?f_views__lt=20", []string{"Alpha"}, []string{"Beta", "Gamma"}},
		{"lte", "?f_views__lte=20", []string{"Alpha", "Beta"}, []string{"Gamma"}},
		{"ne", "?f_views__ne=20", []string{"Alpha", "Gamma"}, []string{"Beta"}},
		{"contains 大小写不敏感", "?f_title__contains=ALPH", []string{"Alpha"}, []string{"Beta", "Gamma"}},
		{"in 字符串", "?f_title__in=Alpha,Gamma", []string{"Alpha", "Gamma"}, []string{"Beta"}},
		{"in 数字", "?f_views__in=10,%2030", []string{"Alpha", "Gamma"}, []string{"Beta"}},
		{"isnull true", "?f_note__isnull=true", []string{"Beta"}, []string{"Alpha", "Gamma"}},
		{"isnull false", "?f_note__isnull=false", []string{"Alpha", "Gamma"}, []string{"Beta"}},
		{"in 空片段忽略", "?f_views__in=,", []string{"Alpha", "Beta", "Gamma"}, nil},
		{"空后缀值忽略", "?f_views__gt=&f_views__lt=", []string{"Alpha", "Beta", "Gamma"}, nil},
		{"未知列后缀忽略", "?f_nope__bogus=1", []string{"Alpha", "Beta", "Gamma"}, nil},
	}
	for _, c := range cases {
		resp, body := doGet(t, srv, "/admin/"+filterTable+"/"+c.query)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: 状态码 = %d, 期望 200\n%s", c.name, resp.StatusCode, body)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: 结果缺少 %q\n%s", c.name, w, body)
			}
		}
		for _, w := range c.wantAbsent {
			if strings.Contains(body, w) {
				t.Errorf("%s: 结果不应包含 %q\n%s", c.name, w, body)
			}
		}
	}
}

// TestListFilterSuffixCombined 覆盖多个后缀/等值条件同时生效（AND）。
func TestListFilterSuffixCombined(t *testing.T) {
	db, srv := setupFilterSite(t)
	seedFilterPosts(t, db)

	// 同一列两个后缀：10 < views < 30 → 只剩 Beta。
	resp, body := doGet(t, srv, "/admin/"+filterTable+"/?f_views__gt=10&f_views__lt=30")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("范围筛选状态码 = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Beta") || strings.Contains(body, "Alpha") || strings.Contains(body, "Gamma") {
		t.Errorf("views__gt=10&views__lt=30 应只命中 Beta:\n%s", body)
	}

	// 等值 + 后缀组合。
	resp, body = doGet(t, srv, "/admin/"+filterTable+"/?f_title=Alpha&f_views__gte=10")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("等值+后缀状态码 = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Alpha") || strings.Contains(body, "Beta") || strings.Contains(body, "Gamma") {
		t.Errorf("等值+后缀组合结果不正确:\n%s", body)
	}

	// 互相矛盾的条件 → 0 行。
	resp, body = doGet(t, srv, "/admin/"+filterTable+"/?f_views__gt=30&f_views__lt=10")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "共 0 条") {
		t.Errorf("矛盾条件应返回 0 条: code=%d\n%s", resp.StatusCode, body)
	}

	// 后缀条件应被表单输入框回显，并保留在排序/分页链接里。
	resp, body = doGet(t, srv, "/admin/"+filterTable+"/?f_views__gt=10&sort=-views")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("带排序的状态码 = %d", resp.StatusCode)
	}
	for _, want := range []string{`name="f_views__gt"`, `value="10"`, "f_views__gt=10"} {
		if !strings.Contains(body, want) {
			t.Errorf("列表页缺少 %q:\n%s", want, body)
		}
	}
}

// TestListFilterSuffixInvalidValues 覆盖非法后缀/非法值返回 400 ValidationError。
func TestListFilterSuffixInvalidValues(t *testing.T) {
	_, srv := setupFilterSite(t)
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"int 列 gt 非数字", "?f_views__gt=abc", "值无效"},
		{"in 中存在非数字", "?f_views__in=1,abc", "值无效"},
		{"未知后缀", "?f_views__bogus=1", "未知后缀"},
		{"isnull 非 true/false", "?f_note__isnull=maybe", "isnull 值无效"},
		{"contains 只支持文本/JSON", "?f_views__contains=1", "不支持 contains"},
	}
	for _, c := range cases {
		resp, body := doGet(t, srv, "/admin/"+filterTable+"/"+c.query)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: 状态码 = %d, 期望 400\n%s", c.name, resp.StatusCode, body)
		}
		if !strings.Contains(body, c.want) {
			t.Errorf("%s: 响应应包含 %q, 实际 %q", c.name, c.want, body)
		}
	}
}

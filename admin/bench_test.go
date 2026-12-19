package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Lawyer-ray/godjango/admin"
	"github.com/Lawyer-ray/godjango/orm"
)

// benchPost 是 Admin 渲染基准专用模型（表 gj_admin_bench）。
type benchPost struct {
	ID        int64             `db:"pk;auto"`
	Title     string            `db:"column=title"`
	Views     int               `db:"column=views"`
	Status    string            `db:"column=status"`
	Published bool              `db:"column=published"`
	Meta      map[string]string `db:"column=meta;json"`
}

func (benchPost) TableName() string { return "gj_admin_bench" }

// BenchmarkAdminListRender 测「列表页渲染」的单次成本：一次 ORM 查询 + 一次 html/template 渲染 + HTTP 写回。
// 连 godjango_test_admin 库；建表/种子在 b.ResetTimer 之前完成，不计入基准。
func BenchmarkAdminListRender(b *testing.B) {
	ctx := context.Background()
	db, err := orm.Open(ctx, testDSN())
	if err != nil {
		b.Skipf("无法连接 admin 测试库: %v", err)
	}
	defer db.Close()
	_, _ = db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_admin_bench`)
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE gj_admin_bench (
		id bigserial PRIMARY KEY,
		title text NOT NULL,
		views bigint NOT NULL DEFAULT 0,
		status text NOT NULL DEFAULT '',
		published boolean NOT NULL DEFAULT false,
		meta jsonb NOT NULL DEFAULT '{}'::jsonb
	)`); err != nil {
		b.Fatalf("建表失败: %v", err)
	}
	for i := 0; i < 20; i++ {
		p := &benchPost{Title: "标题" + string(rune('A'+i)), Views: i, Status: "draft"}
		if err := orm.Create(ctx, db, p); err != nil {
			b.Fatalf("种子数据失败: %v", err)
		}
	}
	site := admin.NewSite(db)
	admin.Register[benchPost](site, admin.Options{
		ListDisplay:  []string{"title", "views", "status", "published"},
		SearchFields: []string{"title"},
		ListFilter:   []string{"status"},
		PerPage:      10,
	})
	srv := httptest.NewServer(site.Handler())
	defer srv.Close()
	url := srv.URL + "/admin/gj_admin_bench/"

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := http.Get(url)
		if err != nil {
			b.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("列表页状态码 = %d", resp.StatusCode)
		}
	}
	b.StopTimer()
	_, _ = db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_admin_bench`)
}

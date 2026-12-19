package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// benchSubqueryFilter 测相关子查询过滤（连 godjango_test，表 gj_bench_posts/gj_bench_comments）。
func BenchmarkSubqueryFilter(b *testing.B) {
	db := testutil.OpenTestDB(b)
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS gj_bench_comments CASCADE`)
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS gj_bench_posts CASCADE`)
	testutil.MustExec(b, db, `CREATE TABLE gj_bench_posts (
		id bigserial PRIMARY KEY, title text NOT NULL, score integer NOT NULL DEFAULT 0)`)
	testutil.MustExec(b, db, `CREATE TABLE gj_bench_comments (
		id bigserial PRIMARY KEY, post_id bigint NOT NULL, body text NOT NULL, approved boolean NOT NULL DEFAULT false)`)

	ctx := context.Background()
	for i := 0; i < 50; i++ {
		p := &sqPost{Title: "p", Score: i}
		if err := orm.Create(ctx, db, p); err != nil {
			b.Fatal(err)
		}
		c := &sqComment{PostID: p.ID, Body: "c", Approved: i%2 == 0}
		if err := orm.Create(ctx, db, c); err != nil {
			b.Fatal(err)
		}
	}

	sub := orm.NewQuerySet[sqComment](db).
		Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
		Filter(orm.New("approved", "=", true)).
		OrderBy("-id").Limit(1).Only("post_id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		posts, err := orm.NewQuerySet[sqPost](db).
			Filter(orm.New("id", "=", orm.Subquery(sub))).OrderBy("id").All(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(posts) == 0 {
			b.Fatal("空的查询结果")
		}
	}
}

// BenchmarkCaseAnnotate 测 CASE WHEN 表达式注解 + Values 读取（连 godjango_test，复用 gj_case_items）。
func BenchmarkCaseAnnotate(b *testing.B) {
	db := testutil.OpenTestDB(b)
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS gj_case_items CASCADE`)
	testutil.MustExec(b, db, `CREATE TABLE gj_case_items (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL, score integer NOT NULL DEFAULT 0, grade text)`)

	ctx := context.Background()
	for i := 0; i < 20; i++ {
		it := &caseItem{Name: "n" + string(rune('a'+i)), Score: i * 5}
		if err := orm.Create(ctx, db, it); err != nil {
			b.Fatal(err)
		}
	}

	expr := orm.Case(
		orm.When(orm.New("score", ">=", 90), "A"),
		orm.When(orm.New("score", ">=", 60), "B"),
	).Else("F")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := orm.NewQuerySet[caseItem](db).
			AnnotateExpr("grade_calc", expr).
			OrderBy("id").Values(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(rows) == 0 {
			b.Fatal("空的查询结果")
		}
	}
}

// BenchmarkM2MAll 测多对多 All 读取（连 godjango_test，复用 gj_m2m_owners/gj_m2m_tags + 独立中间表）。
func BenchmarkM2MAll(b *testing.B) {
	db := testutil.OpenTestDB(b)
	const table, ownerCol, targetCol = "gj_bench_owners_tags", "owner_id", "tag_id"
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS `+table+` CASCADE`)
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS gj_m2m_owners CASCADE`)
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS gj_m2m_tags CASCADE`)
	testutil.MustExec(b, db, `CREATE TABLE gj_m2m_owners (id bigserial PRIMARY KEY, name text UNIQUE NOT NULL)`)
	testutil.MustExec(b, db, `CREATE TABLE gj_m2m_tags (id bigserial PRIMARY KEY, label text UNIQUE NOT NULL)`)

	ctx := context.Background()
	if err := orm.EnsureM2MTable(ctx, db.Pool, table, ownerCol, targetCol); err != nil {
		b.Fatal(err)
	}
	owner := &m2mOwner{Name: "bench"}
	if err := orm.Create(ctx, db, owner); err != nil {
		b.Fatal(err)
	}
	tags := make([]m2mTag, 0, 10)
	for i := 0; i < 10; i++ {
		t := m2mTag{Label: "t" + string(rune('a'+i))}
		if err := orm.Create(ctx, db, &t); err != nil {
			b.Fatal(err)
		}
		tags = append(tags, t)
	}
	m2m := orm.NewManyToMany[m2mOwner, m2mTag](db, table, ownerCol, targetCol)
	ids := make([]any, len(tags))
	for i, t := range tags {
		ids[i] = t.ID
	}
	if err := m2m.Add(ctx, owner.ID, ids...); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := m2m.All(ctx, owner.ID)
		if err != nil {
			b.Fatal(err)
		}
		if len(got) != len(tags) {
			b.Fatalf("关联数 = %d, 期望 %d", len(got), len(tags))
		}
	}
}

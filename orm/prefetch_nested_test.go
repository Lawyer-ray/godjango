package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// Country / Author2 / Book2 用于三层嵌套预取测试（Book2 → Author2 → Country）。
type Country struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
}

func (Country) TableName() string { return "gj_countries" }

type Author2 struct {
	ID        int64    `db:"pk;auto"`
	Name      string   `db:"unique"`
	CountryID int64    `db:"fk=gj_countries.id;null"`
	Country   *Country `db:"-"`
}

func (Author2) TableName() string { return "gj_authors2" }

type Book2 struct {
	ID       int64 `db:"pk;auto"`
	Title    string
	AuthorID int64    `db:"fk=gj_authors2.id"`
	Author   *Author2 `db:"-"`
}

func (Book2) TableName() string { return "gj_books2" }

func setupNested(t *testing.T) (*orm.DB, []*Book2) {
	t.Helper()
	db := testutil.OpenTestDB(t)
	ctx := context.Background()
	for _, tbl := range []string{"gj_books2", "gj_authors2", "gj_countries"} {
		testutil.MustExec(t, db, `DROP TABLE IF EXISTS `+tbl+` CASCADE`)
	}
	testutil.MustExec(t, db, `CREATE TABLE gj_countries (id bigserial PRIMARY KEY, name text UNIQUE NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_authors2 (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL, country_id bigint)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_books2 (
		id bigserial PRIMARY KEY, title text NOT NULL, author_id bigint NOT NULL)`)
	t.Cleanup(func() {
		for _, tbl := range []string{"gj_books2", "gj_authors2", "gj_countries"} {
			_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+tbl+` CASCADE`)
		}
	})

	cn := &Country{Name: "中国"}
	us := &Country{Name: "美国"}
	for _, c := range []*Country{cn, us} {
		if err := orm.Create(ctx, db, c); err != nil {
			t.Fatal(err)
		}
	}
	lu := &Author2{Name: "鲁迅", CountryID: cn.ID}
	he := &Author2{Name: "海明威", CountryID: us.ID}
	for _, a := range []*Author2{lu, he} {
		if err := orm.Create(ctx, db, a); err != nil {
			t.Fatal(err)
		}
	}
	books := []*Book2{
		{Title: "阿Q正传", AuthorID: lu.ID},
		{Title: "故事新编", AuthorID: lu.ID},
		{Title: "老人与海", AuthorID: he.ID},
	}
	for _, b := range books {
		if err := orm.Create(ctx, db, b); err != nil {
			t.Fatal(err)
		}
	}
	return db, books
}

// TestPrefetchNested 验证两层路径 Book→Author→Country 的嵌套预取。
func TestPrefetchNested(t *testing.T) {
	db, books := setupNested(t)
	ctx := context.Background()

	got, err := orm.NewQuerySet[Book2](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if err := orm.PrefetchNested(ctx, db.Pool, got, "Author", "Country"); err != nil {
		t.Fatalf("PrefetchNested 失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("应 3 本书，得 %d", len(got))
	}
	if got[0].Author == nil || got[0].Author.Name != "鲁迅" {
		t.Errorf("第一层（Author）未回填: %+v", got[0].Author)
	}
	if got[0].Author.Country == nil || got[0].Author.Country.Name != "中国" {
		t.Errorf("第二层（Country）未回填: %+v", got[0].Author.Country)
	}
	if got[2].Author == nil || got[2].Author.Name != "海明威" {
		t.Errorf("第三本的 Author 不对: %+v", got[2].Author)
	}
	if got[2].Author.Country == nil || got[2].Author.Country.Name != "美国" {
		t.Errorf("第三本的 Country 不对: %+v", got[2].Author.Country)
	}
	// 同一作者被多本书共享时，Country 都应回填。
	if got[1].Author == nil || got[1].Author.Country == nil || got[1].Author.Country.Name != "中国" {
		t.Errorf("第二本的嵌套关联未回填: %+v", got[1].Author)
	}
	_ = books

	// 单层路径也支持
	got2, _ := orm.NewQuerySet[Book2](db).OrderBy("id").All(ctx)
	if err := orm.PrefetchNested(ctx, db.Pool, got2, "Author"); err != nil {
		t.Fatalf("单层 PrefetchNested 失败: %v", err)
	}
	if got2[0].Author == nil || got2[0].Author.Name != "鲁迅" {
		t.Errorf("单层预取未回填: %+v", got2[0].Author)
	}
}

// TestPrefetchNestedErrors 验证错误路径：非切片、未知字段。
func TestPrefetchNestedErrors(t *testing.T) {
	db, _ := setupNested(t)
	ctx := context.Background()
	if err := orm.PrefetchNested(ctx, db.Pool, 123, "Author"); err == nil {
		t.Error("非切片 items 应报错")
	}
	got, _ := orm.NewQuerySet[Book2](db).OrderBy("id").All(ctx)
	if err := orm.PrefetchNested(ctx, db.Pool, got, "NoSuchField"); err == nil {
		t.Error("未知关联字段应报错")
	}
}

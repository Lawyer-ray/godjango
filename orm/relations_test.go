package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// Author 用于关联测试。
type Author struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
}

func (Author) TableName() string { return "gj_authors" }

// Book 带外键 + 关联字段（db:"-" 不落库）。
type Book struct {
	ID        int64 `db:"pk;auto"`
	Title     string
	AuthorID  int64 `db:"fk=gj_authors.id"`
	Price     float64
	Author    *Author `db:"-"`
	AuthorObj Author  `db:"-"`
}

func (Book) TableName() string { return "gj_books" }

func setupBooks(t *testing.T) (*orm.DB, []Author) {
	t.Helper()
	db := testutil.OpenTestDB(t)
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_books CASCADE`)
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_authors CASCADE`)
	testutil.MustExec(t, db, `CREATE TABLE gj_authors (id bigserial PRIMARY KEY, name text UNIQUE NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_books (
		id bigserial PRIMARY KEY,
		title text NOT NULL,
		author_id bigint NOT NULL,
		price double precision NOT NULL DEFAULT 0
	)`)
	ctx := context.Background()
	authors := []Author{{Name: "鲁迅"}, {Name: "老舍"}}
	for i := range authors {
		if err := orm.Create(ctx, db, &authors[i]); err != nil {
			t.Fatalf("创建作者失败: %v", err)
		}
	}
	books := []Book{
		{Title: "阿Q正传", AuthorID: authors[0].ID, Price: 10},
		{Title: "骆驼祥子", AuthorID: authors[1].ID, Price: 20},
		{Title: "故事新编", AuthorID: authors[0].ID, Price: 30},
	}
	for i := range books {
		if err := orm.Create(ctx, db, &books[i]); err != nil {
			t.Fatalf("创建书失败: %v", err)
		}
	}
	return db, authors
}

func TestSelectRelated(t *testing.T) {
	db, authors := setupBooks(t)
	ctx := context.Background()

	books, err := orm.NewQuerySet[Book](db).SelectRelated("Author").OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("SelectRelated 查询失败: %v", err)
	}
	if len(books) != 3 {
		t.Fatalf("期望 3 本书，得到 %d", len(books))
	}
	if books[0].Author == nil || books[0].Author.Name != "鲁迅" {
		t.Errorf("第一本书的 Author 未回填: %+v", books[0].Author)
	}
	if books[1].Author == nil || books[1].Author.Name != "老舍" {
		t.Errorf("第二本书的 Author 未回填: %+v", books[1].Author)
	}
	if books[0].Author.ID != authors[0].ID {
		t.Errorf("Author ID 不对: %d", books[0].Author.ID)
	}
	// 带过滤 + 关联
	books, err = orm.NewQuerySet[Book](db).SelectRelated("Author").
		Filter(orm.New("title", "=", "骆驼祥子")).All(ctx)
	if err != nil || len(books) != 1 || books[0].Author.Name != "老舍" {
		t.Errorf("关联+过滤失败: %v %+v", err, books)
	}
	// 关联字段是值类型（非指针）时同样可回填
	books, err = orm.NewQuerySet[Book](db).SelectRelated("AuthorObj").Filter(orm.New("title", "=", "阿Q正传")).All(ctx)
	if err != nil || len(books) != 1 || books[0].AuthorObj.Name != "鲁迅" {
		t.Errorf("值类型关联字段回填失败: %v %+v", err, books)
	}
	// 不存在的关联字段应报错
	if _, err := orm.NewQuerySet[Book](db).SelectRelated("NotExist").All(ctx); err == nil {
		t.Error("不存在的关联字段应报错")
	}
}

func TestAnnotateAndValues(t *testing.T) {
	db, authors := setupBooks(t)
	ctx := context.Background()

	// 按作者聚合书的数量与总价
	rows, err := orm.NewQuerySet[Book](db).
		Annotate("cnt", "COUNT(t.id)").
		Annotate("total", "COALESCE(SUM(t.price), 0)").
		GroupBy("author_id").
		OrderBy("author_id").
		Values(ctx)
	if err != nil {
		t.Fatalf("Values 查询失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("期望 2 组，得到 %d: %+v", len(rows), rows)
	}
	if rows[0]["cnt"] != int64(2) {
		t.Errorf("第一组数量 %v, want 2", rows[0]["cnt"])
	}
	if rows[1]["cnt"] != int64(1) {
		t.Errorf("第二组数量 %v, want 1", rows[1]["cnt"])
	}
	// 自动按主键分组（不显式 GroupBy）
	rows, err = orm.NewQuerySet[Book](db).Annotate("n", "COUNT(*)").OrderBy("id").Values(ctx)
	if err != nil {
		t.Fatalf("自动分组失败: %v", err)
	}
	if len(rows) != 3 {
		t.Errorf("自动按主键分组应得 3 行，得到 %d", len(rows))
	}
	// 无注解时 Values 返回普通投影
	rows, err = orm.NewQuerySet[Book](db).Filter(orm.New("author_id", "=", authors[0].ID)).OrderBy("id").Values(ctx)
	if err != nil || len(rows) != 2 {
		t.Errorf("普通 Values 失败: %v %d", err, len(rows))
	}
	if _, ok := rows[0]["title"]; !ok {
		t.Errorf("Values 应含 title 列: %+v", rows[0])
	}
}

func TestPrefetchRelated(t *testing.T) {
	db, _ := setupBooks(t)
	ctx := context.Background()

	books, err := orm.NewQuerySet[Book](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if err := orm.PrefetchRelated[Book, Author](ctx, db.Pool, books, "AuthorID", "Author"); err != nil {
		t.Fatalf("PrefetchRelated 失败: %v", err)
	}
	if books[0].Author == nil || books[0].Author.Name != "鲁迅" {
		t.Errorf("prefetch 未回填第一本: %+v", books[0].Author)
	}
	if books[1].Author == nil || books[1].Author.Name != "老舍" {
		t.Errorf("prefetch 未回填第二本: %+v", books[1].Author)
	}
	// 空列表不应报错
	if err := orm.PrefetchRelated[Book, Author](ctx, db.Pool, nil, "AuthorID", "Author"); err != nil {
		t.Errorf("空列表 prefetch 失败: %v", err)
	}
	// 非外键字段应报错
	if err := orm.PrefetchRelated[Book, Author](ctx, db.Pool, books, "Title", "Author"); err == nil {
		t.Error("非外键字段应报错")
	}
}

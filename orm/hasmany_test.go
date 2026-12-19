package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// Country / Author2 / Book2 已在 prefetch_nested_test.go 定义（gj_countries / gj_authors2 / gj_books2）。
// 这里给 Author2 加上反向切片字段的等价模型（不能改原 struct，故新建）。
type AuthorMany struct {
	ID        int64    `db:"pk;auto"`
	Name      string   `db:"unique"`
	CountryID int64    `db:"fk=gj_countries.id;null"`
	Books     []Book2  `db:"-"`
	BookPtrs  []*Book2 `db:"-"`
}

func (AuthorMany) TableName() string { return "gj_authors2" }

func TestPrefetchMany(t *testing.T) {
	db, span := setupNested(t)
	ctx := context.Background()
	_ = span

	// 作者切片（用 AuthorMany 读出，带 Books 反向字段）
	authors, err := orm.NewQuerySet[AuthorMany](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询作者失败: %v", err)
	}
	if len(authors) != 2 {
		t.Fatalf("应 2 位作者，得 %d", len(authors))
	}
	if err := orm.PrefetchMany(ctx, db.Pool, authors, "Books", "BookPtrs"); err != nil {
		t.Fatalf("PrefetchMany 失败: %v", err)
	}
	// 鲁迅（id=1）有 2 本书；海明威（id=2）有 1 本
	if len(authors[0].Books) != 2 {
		t.Errorf("鲁迅应 2 本书，得 %d", len(authors[0].Books))
	}
	if len(authors[1].Books) != 1 || authors[1].Books[0].Title != "老人与海" {
		t.Errorf("海明威的书不对: %+v", authors[1].Books)
	}
	// 指针切片版本
	if len(authors[0].BookPtrs) != 2 || authors[0].BookPtrs[0] == nil {
		t.Errorf("BookPtrs 应 2 本且非 nil: %+v", authors[0].BookPtrs)
	}
	if authors[0].Books[0].AuthorID != authors[0].ID {
		t.Errorf("回填的书的 AuthorID 不对: %+v", authors[0].Books[0])
	}
}

func TestPrefetchManyErrors(t *testing.T) {
	db, _ := setupNested(t)
	ctx := context.Background()
	authors, _ := orm.NewQuerySet[AuthorMany](db).OrderBy("id").All(ctx)
	if err := orm.PrefetchMany(ctx, db.Pool, authors, "NoSuchField"); err == nil {
		t.Error("未知字段应报错")
	}
	if err := orm.PrefetchMany(ctx, db.Pool, 123, "Books"); err == nil {
		t.Error("非切片 items 应报错")
	}
	// 空切片不报错
	if err := orm.PrefetchMany(ctx, db.Pool, []AuthorMany{}, "Books"); err != nil {
		t.Errorf("空切片应不报错: %v", err)
	}
}

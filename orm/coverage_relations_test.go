package orm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// ---------- 测试替身：可控的 Execer / pgx.Rows ----------

// errRow 是 pgx.Row 的替身，Scan 直接返回预设错误。
type errRow struct{ err error }

func (r errRow) Scan(dest ...any) error { return r.err }

// errRows 是 pgx.Rows 的替身：Next 立刻返回 false，Err 返回预设错误。
type errRows struct{ err error }

func (r errRows) Close()                                       {}
func (r errRows) Err() error                                   { return r.err }
func (r errRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r errRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r errRows) Next() bool                                   { return false }
func (r errRows) Scan(dest ...any) error                       { return r.err }
func (r errRows) Values() ([]any, error)                       { return nil, r.err }
func (r errRows) RawValues() [][]byte                          { return nil }
func (r errRows) Conn() *pgx.Conn                              { return nil }
func (r errRows) TypeMap() *pgtype.Map                         { return nil }

// badValuesRows 的 Next 返回 true（走完一行的循环体），但读取列值时出错。
type badValuesRows struct {
	errRows
	done bool
}

func (r *badValuesRows) Next() bool {
	if r.done {
		return false
	}
	r.done = true
	return true
}

func (r *badValuesRows) Values() ([]any, error) {
	return nil, errors.New("读取列值失败")
}

// stubExecer 是可注入错误的 Execer 替身：Query 返回预设 rows/err，Exec/QueryRow 返回预设 err。
type stubExecer struct {
	rows pgx.Rows
	err  error
}

func (s stubExecer) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, s.err
}

func (s stubExecer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

func (s stubExecer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return errRow{err: s.err}
}

// ---------- 关联测试模型 ----------

type covAuthor struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
	Nick string `db:"null"`
}

func (covAuthor) TableName() string { return "gj_cov_authors" }

type covBook struct {
	ID        int64 `db:"pk;auto"`
	Title     string
	AuthorID  int64      `db:"fk=gj_cov_authors.id"`
	Note      string     `db:"null"`
	Author    *covAuthor `db:"-"`
	AuthorObj covAuthor  `db:"-"`
}

func (covBook) TableName() string { return "gj_cov_books" }

// covBookNoCol 的 fk 标签没写目标列，JOIN 时应回退到被关联表主键。
type covBookNoCol struct {
	ID       int64 `db:"pk;auto"`
	Title    string
	AuthorID int64      `db:"fk=gj_cov_authors."`
	Author   *covAuthor `db:"-"`
}

func (covBookNoCol) TableName() string { return "gj_cov_books_nocol" }

// covGhostBook 指向不存在的表，用来覆盖带 JOIN 的查询失败分支。
type covGhostBook struct {
	ID       int64 `db:"pk;auto"`
	Title    string
	AuthorID int64      `db:"fk=gj_cov_authors.id"`
	Author   *covAuthor `db:"-"`
}

func (covGhostBook) TableName() string { return "gj_cov_ghost_books" }

// covBadRel 没有主键 → 元数据非法。
type covBadRel struct {
	Name string
}

type covBadRelHolder struct {
	ID  int64      `db:"pk;auto"`
	Bad *covBadRel `db:"-"`
}

func (covBadRelHolder) TableName() string { return "gj_cov_badrel" }

// covNoFK 有指向 covAuthor 的关联字段，却没有任何外键字段。
type covNoFK struct {
	ID     int64 `db:"pk;auto"`
	Name   string
	Author *covAuthor `db:"-"`
}

func (covNoFK) TableName() string { return "gj_cov_nofk" }

// covNoFKChild 没有任何外键 → resolveManyFK 返回 nil。
type covNoFKChild struct {
	ID   int64 `db:"pk;auto"`
	Name string
}

func (covNoFKChild) TableName() string { return "gj_cov_nofk_children" }

type covItem struct {
	ID      int64 `db:"pk;auto"`
	Name    string
	OwnerID int64 `db:"fk=gj_cov_owners.id"`
}

func (covItem) TableName() string { return "gj_cov_items" }

// covOwner 覆盖 PrefetchMany 的多种目标字段：显式 many=（带后续片段）、指针切片、
// 非 struct 元素、子表元数据非法、找不到外键。
type covOwner struct {
	ID     int64          `db:"pk;auto"`
	Name   string         `db:"unique"`
	Items  []covItem      `db:"-;many=gj_cov_items.owner_id;extra"`
	Ptrs   []*covItem     `db:"-"`
	Labels []string       `db:"-"`
	Bad    []covBadRel    `db:"-"`
	Plain  []covNoFKChild `db:"-"`
}

func (covOwner) TableName() string { return "gj_cov_owners" }

// covOtherChild 的外键指向别的表 → resolveManyFK 只能走「任意 KindFK」兜底。
type covOtherChild struct {
	ID      int64 `db:"pk;auto"`
	Title   string
	OtherID int64 `db:"fk=gj_cov_authors.id"`
}

func (covOtherChild) TableName() string { return "gj_cov_other_children" }

type covOwner2 struct {
	ID       int64           `db:"pk;auto"`
	Name     string          `db:"unique"`
	Children []covOtherChild `db:"-"`
}

func (covOwner2) TableName() string { return "gj_cov_owners2" }

// 嵌套预取模型：covNBook → covNAuthor → covNCountry。
type covNCountry struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
}

func (covNCountry) TableName() string { return "gj_cov_ncountries" }

type covNAuthor struct {
	ID        int64        `db:"pk;auto"`
	Name      string       `db:"unique"`
	CountryID int64        `db:"fk=gj_cov_ncountries.id;null"`
	Country   *covNCountry `db:"-"`
}

func (covNAuthor) TableName() string { return "gj_cov_nauthors" }

type covNBook struct {
	ID        int64 `db:"pk;auto"`
	Title     string
	AuthorID  int64       `db:"fk=gj_cov_nauthors.id"`
	Author    *covNAuthor `db:"-"`
	AuthorVal covNAuthor  `db:"-"`
}

func (covNBook) TableName() string { return "gj_cov_nbooks" }

// covNBook2 的外键字段名不是 <关联名>ID 约定 → resolveFKField 走 FKTable 回退。
type covNBook2 struct {
	ID       int64 `db:"pk;auto"`
	Title    string
	WriterID int64       `db:"fk=gj_cov_nauthors.id"`
	Author   *covNAuthor `db:"-"`
}

func (covNBook2) TableName() string { return "gj_cov_nbooks2" }

// covNBook3 没有外键字段 → resolveFKField 报错。
type covNBook3 struct {
	ID     int64 `db:"pk;auto"`
	Title  string
	Author *covNAuthor `db:"-"`
}

func (covNBook3) TableName() string { return "gj_cov_nbooks3" }

var covRelTables = []string{
	"gj_cov_authors", "gj_cov_books", "gj_cov_books_nocol",
	"gj_cov_owners", "gj_cov_items", "gj_cov_owners2", "gj_cov_other_children",
	"gj_cov_ncountries", "gj_cov_nauthors", "gj_cov_nbooks", "gj_cov_nbooks2",
}

// setupCovRelations 建表并灌入关联测试数据。
func setupCovRelations(t *testing.T, db *orm.DB) {
	t.Helper()
	ctx := context.Background()
	for _, tbl := range covRelTables {
		testutil.MustExec(t, db, `DROP TABLE IF EXISTS `+tbl+` CASCADE`)
	}
	t.Cleanup(func() {
		for _, tbl := range covRelTables {
			_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+tbl+` CASCADE`)
		}
	})
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_authors (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL, nick text)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_books (
		id bigserial PRIMARY KEY, title text, author_id bigint NOT NULL, note text)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_books_nocol (
		id bigserial PRIMARY KEY, title text NOT NULL, author_id bigint NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_owners (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_items (
		id bigserial PRIMARY KEY, name text NOT NULL, owner_id bigint NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_owners2 (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_other_children (
		id bigserial PRIMARY KEY, title text NOT NULL, other_id bigint NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_ncountries (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL)`)
	// name 允许 NULL：用来制造 scanRowsReflect 的扫描失败
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_nauthors (
		id bigserial PRIMARY KEY, name text UNIQUE, country_id bigint)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_nbooks (
		id bigserial PRIMARY KEY, title text NOT NULL, author_id bigint NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_nbooks2 (
		id bigserial PRIMARY KEY, title text NOT NULL, writer_id bigint NOT NULL)`)

	// 作者：鲁迅有昵称，老舍的昵称为 NULL
	lu := &covAuthor{Name: "鲁迅", Nick: "周树人"}
	sh := &covAuthor{Name: "老舍"}
	for _, a := range []*covAuthor{lu, sh} {
		if err := orm.Create(ctx, db, a); err != nil {
			t.Fatalf("建作者失败: %v", err)
		}
	}
	// 三本书：正常命中 / 命中但可空列为 NULL / 外键指向不存在的作者
	books := []covBook{
		{Title: "阿Q正传", AuthorID: lu.ID, Note: "n1"},
		{Title: "骆驼祥子", AuthorID: sh.ID},
		{Title: "孤儿书", AuthorID: 999999, Note: "n3"},
	}
	for i := range books {
		if err := orm.Create(ctx, db, &books[i]); err != nil {
			t.Fatalf("建书失败: %v", err)
		}
	}
	if err := orm.Create(ctx, db, &covBookNoCol{Title: "无列表", AuthorID: lu.ID}); err != nil {
		t.Fatalf("建 covBookNoCol 失败: %v", err)
	}

	// 一对多：owner → items
	o1 := &covOwner{Name: "owner1"}
	o2 := &covOwner{Name: "owner2"}
	for _, o := range []*covOwner{o1, o2} {
		if err := orm.Create(ctx, db, o); err != nil {
			t.Fatalf("建 owner 失败: %v", err)
		}
	}
	items := []covItem{
		{Name: "i1", OwnerID: o1.ID},
		{Name: "i2", OwnerID: o1.ID},
		{Name: "i3", OwnerID: o2.ID},
	}
	for i := range items {
		if err := orm.Create(ctx, db, &items[i]); err != nil {
			t.Fatalf("建 item 失败: %v", err)
		}
	}
	// 兜底外键（指向别的表）场景：other_id 复用 owner id
	for _, it := range items {
		testutil.MustExec(t, db, `INSERT INTO gj_cov_other_children (title, other_id) VALUES ($1, $2)`,
			"child-"+it.Name, it.OwnerID)
	}

	// 嵌套：country ← author ← book
	cn := &covNCountry{Name: "中国"}
	us := &covNCountry{Name: "美国"}
	for _, c := range []*covNCountry{cn, us} {
		if err := orm.Create(ctx, db, c); err != nil {
			t.Fatalf("建 country 失败: %v", err)
		}
	}
	nlu := &covNAuthor{Name: "鲁迅", CountryID: cn.ID}
	nobody := &covNAuthor{Name: "无名"} // country_id 为 NULL
	for _, a := range []*covNAuthor{nlu, nobody} {
		if err := orm.Create(ctx, db, a); err != nil {
			t.Fatalf("建嵌套 author 失败: %v", err)
		}
	}
	nbooks := []covNBook{
		{Title: "阿Q正传", AuthorID: nlu.ID},
		{Title: "无国之书", AuthorID: nobody.ID},
		{Title: "孤儿书", AuthorID: 999999},
	}
	for i := range nbooks {
		if err := orm.Create(ctx, db, &nbooks[i]); err != nil {
			t.Fatalf("建嵌套 book 失败: %v", err)
		}
	}
	if err := orm.Create(ctx, db, &covNBook2{Title: "改名的外键", WriterID: nlu.ID}); err != nil {
		t.Fatalf("建 covNBook2 失败: %v", err)
	}
}

// TestSelectRelatedNullableAndMiss 覆盖带 JOIN 查询的可空列回填、关联未命中以及与 LIMIT/OFFSET 组合。
func TestSelectRelatedNullableAndMiss(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	books, err := orm.NewQuerySet[covBook](db).SelectRelated("Author").OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("SelectRelated 失败: %v", err)
	}
	if len(books) != 3 {
		t.Fatalf("应 3 本书，得 %d", len(books))
	}
	// 可空列有值 / 关联对象可空列有值
	if books[0].Note != "n1" || books[0].Author == nil || books[0].Author.Nick != "周树人" {
		t.Errorf("第一本回填不对: note=%q author=%+v", books[0].Note, books[0].Author)
	}
	// 主表可空列为 NULL、关联对象可空列为 NULL
	if books[1].Note != "" {
		t.Errorf("note 为 NULL 时应为零值，得到 %q", books[1].Note)
	}
	if books[1].Author == nil || books[1].Author.Nick != "" {
		t.Errorf("关联对象可空列 NULL 时 Nick 应为空: %+v", books[1].Author)
	}
	// LEFT JOIN 未命中 → 关联字段归零
	if books[2].Author != nil {
		t.Errorf("关联未命中时 Author 应为 nil，得到 %+v", books[2].Author)
	}
	if books[2].AuthorObj.Name != "" || books[2].AuthorObj.ID != 0 {
		t.Errorf("关联未命中时值类型关联字段应为零值: %+v", books[2].AuthorObj)
	}

	// 带 LIMIT / OFFSET 的关联查询
	page, err := orm.NewQuerySet[covBook](db).SelectRelated("Author").
		OrderBy("id").Limit(2).Offset(1).All(ctx)
	if err != nil || len(page) != 2 {
		t.Fatalf("带分页的关联查询失败: %v len=%d", err, len(page))
	}
	if page[0].Title != "骆驼祥子" || page[1].Title != "孤儿书" {
		t.Errorf("分页结果不对: %+v", page)
	}

	// fk 标签未写目标列 → JOIN 回退到被关联表主键
	nocol, err := orm.NewQuerySet[covBookNoCol](db).SelectRelated("Author").All(ctx)
	if err != nil || len(nocol) != 1 {
		t.Fatalf("无列表关联查询失败: %v len=%d", err, len(nocol))
	}
	if nocol[0].Author == nil || nocol[0].Author.Name != "鲁迅" {
		t.Errorf("未写目标列时应回退到主键: %+v", nocol[0].Author)
	}
}

// TestSelectRelatedErrors 覆盖关联解析与 JOIN 查询的错误分支。
func TestSelectRelatedErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	calls := []struct {
		desc string
		run  func() error
	}{
		{"关联字段不是 struct", func() error {
			_, err := orm.NewQuerySet[covBook](db).SelectRelated("Title").All(ctx)
			return err
		}},
		{"关联字段元数据非法", func() error {
			_, err := orm.NewQuerySet[covBadRelHolder](db).SelectRelated("Bad").All(ctx)
			return err
		}},
		{"找不到外键字段", func() error {
			_, err := orm.NewQuerySet[covNoFK](db).SelectRelated("Author").All(ctx)
			return err
		}},
		{"关联查询过滤条件错误", func() error {
			_, err := orm.NewQuerySet[covBook](db).SelectRelated("Author").
				Filter(orm.New("nope", "=", 1)).All(ctx)
			return err
		}},
		{"关联查询排序字段错误", func() error {
			_, err := orm.NewQuerySet[covBook](db).SelectRelated("Author").OrderBy("nope").All(ctx)
			return err
		}},
		{"关联表不存在", func() error {
			_, err := orm.NewQuerySet[covGhostBook](db).SelectRelated("Author").All(ctx)
			return err
		}},
	}
	for _, c := range calls {
		if err := c.run(); err == nil {
			t.Errorf("%s 应报错", c.desc)
		}
	}

	// 主表不可空列在库里是 NULL → 扫描失败
	var id int64
	if err := db.Pool.QueryRow(ctx,
		`INSERT INTO gj_cov_books (title, author_id) VALUES (NULL, 1) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := orm.NewQuerySet[covBook](db).SelectRelated("Author").All(ctx); err == nil {
		t.Error("关联查询扫描到 NULL 应报错")
	}
}

// TestValuesGroupByLimitOffset 覆盖 Values 的 GroupBy 未知字段、LIMIT/OFFSET 与列值读取失败。
func TestValuesGroupByLimitOffset(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	// GroupBy 未知字段
	if _, err := orm.NewQuerySet[covBook](db).GroupBy("nope").Values(ctx); err == nil {
		t.Error("GroupBy 未知字段应报错")
	}
	// LIMIT / OFFSET
	rows, err := orm.NewQuerySet[covBook](db).OrderBy("id").Limit(1).Offset(1).Values(ctx)
	if err != nil || len(rows) != 1 || rows[0]["title"] != "骆驼祥子" {
		t.Fatalf("Values 分页失败: %v %+v", err, rows)
	}
	// rows.Values() 出错（替身）
	stub := stubExecer{rows: &badValuesRows{}}
	if _, err := orm.NewQuerySet[covBook](db).WithExec(stub).Values(ctx); err == nil {
		t.Error("rows.Values 出错时 Values 应报错")
	}
}

// TestPrefetchRelatedBranches 覆盖 PrefetchRelated 的错误与边界：
// 目标字段不存在、空外键、外键查不到、值类型关联字段、查询/扫描失败。
func TestPrefetchRelatedBranches(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	books, err := orm.NewQuerySet[covBook](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	// 目标关联字段不存在
	if err := orm.PrefetchRelated[covBook, covAuthor](ctx, db.Pool, books, "AuthorID", "NoSuchField"); err == nil {
		t.Error("不存在的关联字段应报错")
	}
	// 全部外键为 0 → 直接返回
	if err := orm.PrefetchRelated[covBook, covAuthor](ctx, db.Pool, []covBook{{Title: "x"}}, "AuthorID", "Author"); err != nil {
		t.Errorf("外键全为 0 应直接返回: %v", err)
	}
	// 混合：一个正常、一个外键为 0、一个外键查不到
	mixed := []covBook{books[0], {Title: "zero"}, {Title: "missing", AuthorID: 888888}}
	if err := orm.PrefetchRelated[covBook, covAuthor](ctx, db.Pool, mixed, "AuthorID", "AuthorObj"); err != nil {
		t.Fatalf("混合列表 prefetch 失败: %v", err)
	}
	if mixed[0].AuthorObj.Name != "鲁迅" {
		t.Errorf("值类型关联字段应回填: %+v", mixed[0].AuthorObj)
	}
	if mixed[1].AuthorObj.ID != 0 || mixed[2].AuthorObj.ID != 0 {
		t.Errorf("无外键/查不到外键的项不应被回填: %+v %+v", mixed[1].AuthorObj, mixed[2].AuthorObj)
	}
	// 查询失败（替身）
	if err := orm.PrefetchRelated[covBook, covAuthor](ctx, stubExecer{err: errors.New("boom")},
		books, "AuthorID", "Author"); err == nil {
		t.Error("prefetch 查询失败应报错")
	}
	// 扫描失败（替身 rows.Err）
	if err := orm.PrefetchRelated[covBook, covAuthor](ctx, stubExecer{rows: errRows{err: errors.New("rows")}},
		books, "AuthorID", "Author"); err == nil {
		t.Error("prefetch 扫描失败应报错")
	}
}

// TestPrefetchManyBranches 覆盖 PrefetchMany 的全部错误与边界分支。
func TestPrefetchManyBranches(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	owners, err := orm.NewQuerySet[covOwner](db).OrderBy("id").All(ctx)
	if err != nil || len(owners) != 2 {
		t.Fatalf("查询 owner 失败: %v len=%d", err, len(owners))
	}
	// 没给字段名 → 直接返回
	if err := orm.PrefetchMany(ctx, db.Pool, owners); err != nil {
		t.Errorf("没给字段名应直接返回: %v", err)
	}
	// 显式 many= 声明（tag 里带后续片段）
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Items"); err != nil {
		t.Fatalf("显式 many= 预取失败: %v", err)
	}
	if len(owners[0].Items) != 2 || len(owners[1].Items) != 1 {
		t.Errorf("显式 many= 回填数量不对: %d %d", len(owners[0].Items), len(owners[1].Items))
	}
	// 指针子切片 + 自动推断外键（FKTable 匹配）
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Ptrs"); err != nil {
		t.Fatalf("指针切片预取失败: %v", err)
	}
	if len(owners[0].Ptrs) != 2 || owners[0].Ptrs[0] == nil {
		t.Errorf("指针切片回填不对: %+v", owners[0].Ptrs)
	}

	// 元素全为 nil 指针 → 收集不到任何父主键
	if err := orm.PrefetchMany(ctx, db.Pool, []*covOwner{nil, nil}, "Ptrs"); err != nil {
		t.Errorf("全 nil 元素应直接返回: %v", err)
	}
	// 元素是指针的切片 + 含 nil 元素
	ptrs := []*covOwner{owners[0].Clone(), nil, owners[1].Clone()}
	if err := orm.PrefetchMany(ctx, db.Pool, ptrs, "Ptrs"); err != nil {
		t.Fatalf("指针元素切片预取失败: %v", err)
	}
	if len(ptrs[0].Ptrs) != 2 || len(ptrs[2].Ptrs) != 1 {
		t.Errorf("指针元素回填不对: %d %d", len(ptrs[0].Ptrs), len(ptrs[2].Ptrs))
	}

	// 各类错误
	if err := orm.PrefetchMany(ctx, db.Pool, []int{1}, "X"); err == nil {
		t.Error("元素不是 struct 应报错")
	}
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Name"); err == nil {
		t.Error("目标字段不是切片应报错")
	}
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Labels"); err == nil {
		t.Error("切片元素不是 struct 应报错")
	}
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Bad"); err == nil {
		t.Error("子表元数据非法应报错")
	}
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Plain"); err == nil {
		t.Error("找不到子表外键应报错")
	}

	// 兜底：子表只有一个指向别处的外键
	testutil.MustExec(t, db, `INSERT INTO gj_cov_owners2 (name) VALUES ('o2-1'), ('o2-2')`)
	owners2, err := orm.NewQuerySet[covOwner2](db).OrderBy("id").All(ctx)
	if err != nil || len(owners2) != 2 {
		t.Fatalf("查询 owner2 失败: %v len=%d", err, len(owners2))
	}
	if err := orm.PrefetchMany(ctx, db.Pool, owners2, "Children"); err != nil {
		t.Fatalf("兜底外键预取失败: %v", err)
	}
	if len(owners2[0].Children) != 2 {
		t.Errorf("兜底外键应回填 2 个子项，得到 %d", len(owners2[0].Children))
	}

	// 查询失败 / 扫描失败（替身）
	if err := orm.PrefetchMany(ctx, stubExecer{err: errors.New("boom")}, owners, "Ptrs"); err == nil {
		t.Error("PrefetchMany 查询失败应报错")
	}
	if err := orm.PrefetchMany(ctx, stubExecer{rows: errRows{err: errors.New("rows")}}, owners, "Ptrs"); err == nil {
		t.Error("PrefetchMany 扫描失败应报错")
	}
}

// Clone 返回一份独立的拷贝（测试里用于构造指针切片时不改动原值）。
func (o covOwner) Clone() *covOwner {
	c := o
	c.Items = nil
	c.Ptrs = nil
	return &c
}

// TestPrefetchNestedBranches 覆盖 PrefetchNested 的全部错误与边界分支。
func TestPrefetchNestedBranches(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	books, err := orm.NewQuerySet[covNBook](db).OrderBy("id").All(ctx)
	if err != nil || len(books) != 3 {
		t.Fatalf("查询嵌套 book 失败: %v len=%d", err, len(books))
	}

	// 没给字段 / 空切片 → 直接返回
	if err := orm.PrefetchNested(ctx, db.Pool, books); err != nil {
		t.Errorf("没给字段应直接返回: %v", err)
	}
	if err := orm.PrefetchNested(ctx, db.Pool, []covNBook{}, "Author"); err != nil {
		t.Errorf("空切片应直接返回: %v", err)
	}
	// 元素不是 struct
	if err := orm.PrefetchNested(ctx, db.Pool, []int{1}, "Author"); err == nil {
		t.Error("元素不是 struct 应报错")
	}
	// 关联字段不是 struct
	if err := orm.PrefetchNested(ctx, db.Pool, books, "Title"); err == nil {
		t.Error("关联字段不是 struct 应报错")
	}
	// 关联模型元数据非法
	if err := orm.PrefetchNested(ctx, db.Pool, []covBadRelHolder{{}}, "Bad"); err == nil {
		t.Error("关联模型元数据非法应报错")
	}
	// 找不到外键
	if err := orm.PrefetchNested(ctx, db.Pool, []covNBook3{{Title: "x"}}, "Author"); err == nil {
		t.Error("找不到外键应报错")
	}

	// 正常两层预取：含外键查不到（第 3 本）与 country_id 为 NULL 的作者
	if err := orm.PrefetchNested(ctx, db.Pool, books, "Author", "Country"); err != nil {
		t.Fatalf("嵌套预取失败: %v", err)
	}
	if books[0].Author == nil || books[0].Author.Country == nil || books[0].Author.Country.Name != "中国" {
		t.Errorf("第一本两层预取不对: %+v", books[0].Author)
	}
	if books[1].Author == nil || books[1].Author.Country != nil {
		t.Errorf("country_id 为 NULL 时 Country 应为 nil: %+v", books[1].Author)
	}
	if books[2].Author != nil {
		t.Errorf("外键查不到时 Author 应为 nil: %+v", books[2].Author)
	}

	// 值类型关联字段 + 两层路径（回填靠 backfills）
	valBooks, err := orm.NewQuerySet[covNBook](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if err := orm.PrefetchNested(ctx, db.Pool, valBooks, "AuthorVal", "Country"); err != nil {
		t.Fatalf("值类型关联的嵌套预取失败: %v", err)
	}
	if valBooks[0].AuthorVal.Name != "鲁迅" || valBooks[0].AuthorVal.Country == nil ||
		valBooks[0].AuthorVal.Country.Name != "中国" {
		t.Errorf("值类型关联两层回填失败: %+v", valBooks[0].AuthorVal)
	}

	// 递归层出错（第二层关联字段不存在）
	if err := orm.PrefetchNested(ctx, db.Pool, books, "Author", "NoSuchField"); err == nil {
		t.Error("递归层关联字段不存在应报错")
	}

	// 指针元素切片 + nil 元素 + 外键为 0 的元素 + 正常元素
	ptrs := []*covNBook{nil, &books[0], {Title: "zero"}, &books[1]}
	if err := orm.PrefetchNested(ctx, db.Pool, ptrs, "Author"); err != nil {
		t.Fatalf("指针元素嵌套预取失败: %v", err)
	}
	if ptrs[1].Author == nil || ptrs[3].Author == nil {
		t.Errorf("指针元素回填失败: %+v %+v", ptrs[1].Author, ptrs[3].Author)
	}
	// 外键全为 0 → 直接返回
	if err := orm.PrefetchNested(ctx, db.Pool, []covNBook{{Title: "zero"}}, "Author"); err != nil {
		t.Errorf("外键全为 0 应直接返回: %v", err)
	}

	// 外键字段名不符合 <关联名>ID 约定 → 走 FKTable 回退
	nb2, err := orm.NewQuerySet[covNBook2](db).All(ctx)
	if err != nil || len(nb2) != 1 {
		t.Fatalf("查询 covNBook2 失败: %v len=%d", err, len(nb2))
	}
	if err := orm.PrefetchNested(ctx, db.Pool, nb2, "Author"); err != nil {
		t.Fatalf("FKTable 回退预取失败: %v", err)
	}
	if nb2[0].Author == nil || nb2[0].Author.Name != "鲁迅" {
		t.Errorf("FKTable 回退未回填: %+v", nb2[0].Author)
	}

	// 查询失败 / 扫描失败（替身）
	if err := orm.PrefetchNested(ctx, stubExecer{err: errors.New("boom")}, books, "Author"); err == nil {
		t.Error("PrefetchNested 查询失败应报错")
	}
	if err := orm.PrefetchNested(ctx, stubExecer{rows: errRows{err: errors.New("rows")}}, books, "Author"); err == nil {
		t.Error("PrefetchNested 扫描失败应报错")
	}
}

// TestScanRowsReflectErrors 覆盖 scanRowsReflect 的真实扫描失败：关联表不可空列是 NULL。
func TestScanRowsReflectErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovRelations(t, db)

	// gj_cov_nauthors.name 在库里允许 NULL，但模型字段不可空；
	// 把某本书指向这个作者，预取时就会扫到 NULL。
	var badID int64
	if err := db.Pool.QueryRow(ctx,
		`INSERT INTO gj_cov_nauthors (name, country_id) VALUES (NULL, NULL) RETURNING id`).Scan(&badID); err != nil {
		t.Fatalf("插入 NULL 作者失败: %v", err)
	}
	testutil.MustExec(t, db, `UPDATE gj_cov_nbooks SET author_id = $1 WHERE title = '无国之书'`, badID)
	books, err := orm.NewQuerySet[covNBook](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if err := orm.PrefetchNested(ctx, db.Pool, books, "Author"); err == nil {
		t.Error("关联表扫描到 NULL 应报错")
	}
	owners, err := orm.NewQuerySet[covOwner](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("查询 owner 失败: %v", err)
	}
	if err := orm.PrefetchMany(ctx, db.Pool, owners, "Ptrs"); err != nil {
		t.Errorf("PrefetchMany 不应受无关表影响: %v", err)
	}
}

// TestGetByPKWithRowsErr 覆盖 queryRowContext 在 rows.Err() 非空时返回错误的分支。
func TestGetByPKWithRowsErr(t *testing.T) {
	ctx := context.Background()

	boom := errors.New("读取结果集失败")
	stub := stubExecer{rows: errRows{err: boom}}
	if _, err := orm.GetByPKWith[User](ctx, stub, 1); !errors.Is(err, boom) {
		t.Errorf("rows.Err 非空时应返回该错误，得到 %v", err)
	}
}

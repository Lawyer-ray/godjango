package orm_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// sqPost / sqComment 是子查询测试专用的模型（表 gj_sq_posts / gj_sq_comments），
// 与 orm_test 其它用例的表互不干扰。
type sqPost struct {
	ID    int64 `db:"pk;auto"`
	Title string
	Score int
}

func (sqPost) TableName() string { return "gj_sq_posts" }

type sqComment struct {
	ID       int64 `db:"pk;auto"`
	PostID   int64 `db:"fk=gj_sq_posts.id"`
	Body     string
	Approved bool
}

func (sqComment) TableName() string { return "gj_sq_comments" }

// setupSubquery 建表并灌入固定数据：
//
//	posts:    1 alpha(10) / 2 beta(30) / 3 gamma(20) / 4 hidden(5)
//	comments: 1→p1 nice(true) / 2→p1 spam(false) / 3→p2 great(true) /
//	          4→p3 meh(true)   / 5→p3 good(true)；p4 没有评论
func setupSubquery(t *testing.T) (*orm.DB, []sqPost, []sqComment) {
	t.Helper()
	db := testutil.OpenTestDB(t)
	testutil.ResetTables(t, db, "gj_sq_comments", "gj_sq_posts")
	testutil.MustExec(t, db, `CREATE TABLE gj_sq_posts (
		id bigserial PRIMARY KEY,
		title text NOT NULL,
		score integer NOT NULL DEFAULT 0)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_sq_comments (
		id bigserial PRIMARY KEY,
		post_id bigint NOT NULL,
		body text NOT NULL,
		approved boolean NOT NULL DEFAULT false)`)

	ctx := context.Background()
	posts := []sqPost{
		{Title: "alpha", Score: 10},
		{Title: "beta", Score: 30},
		{Title: "gamma", Score: 20},
		{Title: "hidden", Score: 5},
	}
	for i := range posts {
		if err := orm.Create(ctx, db, &posts[i]); err != nil {
			t.Fatalf("插入 post 失败: %v", err)
		}
	}
	comments := []sqComment{
		{PostID: 1, Body: "nice", Approved: true},
		{PostID: 1, Body: "spam"},
		{PostID: 2, Body: "great", Approved: true},
		{PostID: 3, Body: "meh", Approved: true},
		{PostID: 3, Body: "good", Approved: true},
	}
	for i := range comments {
		if err := orm.Create(ctx, db, &comments[i]); err != nil {
			t.Fatalf("插入 comment 失败: %v", err)
		}
	}
	return db, posts, comments
}

// TestSubqueryFilterCorrelated 验证相关子查询作 Filter 右侧：
// 找出「有已通过评论」的 posts（子查询用 OuterRef 关联外层列，Only 指定投影列）。
func TestSubqueryFilterCorrelated(t *testing.T) {
	db, _, _ := setupSubquery(t)
	ctx := context.Background()

	sub := orm.NewQuerySet[sqComment](db).
		Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
		Filter(orm.New("approved", "=", true)).
		OrderBy("-id").Limit(1).Only("post_id")

	posts, err := orm.NewQuerySet[sqPost](db).
		Filter(orm.New("id", "=", orm.Subquery(sub))).
		OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("相关子查询过滤失败: %v", err)
	}
	if len(posts) != 3 {
		t.Fatalf("应有 3 篇有已通过评论的 post，实际 %d: %+v", len(posts), posts)
	}
	for i, want := range []string{"alpha", "beta", "gamma"} {
		if posts[i].Title != want {
			t.Errorf("第 %d 篇应为 %s，实际 %s", i, want, posts[i].Title)
		}
	}
}

// TestSubqueryUncorrelatedAndExclude 验证无关联子查询（单值标量子查询）作 Filter/Exclude 右侧，
// 以及子查询内的 OFFSET。
func TestSubqueryUncorrelatedAndExclude(t *testing.T) {
	db, posts, _ := setupSubquery(t)
	ctx := context.Background()

	// 最高分（子查询只投影 score 一列）
	top := orm.NewQuerySet[sqPost](db).OrderBy("-score").Limit(1).Only("score")
	rest, err := orm.NewQuerySet[sqPost](db).
		Exclude(orm.New("score", "=", orm.Subquery(top))).
		OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("Exclude + 子查询失败: %v", err)
	}
	if len(rest) != 3 {
		t.Fatalf("应排除最高分的 1 篇，剩 3 篇，实际 %d", len(rest))
	}
	for _, p := range rest {
		if p.Title == "beta" {
			t.Error("最高分（beta 30）不应出现在 Exclude 结果里")
		}
	}

	// 第二高分：子查询里用 OFFSET 1 跳过最高分
	second := orm.NewQuerySet[sqPost](db).OrderBy("-score").Offset(1).Limit(1).Only("score")
	got, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("score", "=", orm.Subquery(second))).All(ctx)
	if err != nil {
		t.Fatalf("子查询 OFFSET 失败: %v", err)
	}
	if len(got) != 1 || got[0].ID != posts[2].ID {
		t.Errorf("第二高分应为 gamma(id=%d)，实际 %+v", posts[2].ID, got)
	}
}

// TestSubqueryAnnotateExprValues 验证 AnnotateExpr + Values：
// 同一查询里既有外层参数又有子查询内层参数（占位符必须重编号且与外层对齐），
// 同时覆盖 CountExpr（聚合子查询）与默认主键投影的标量子查询。
func TestSubqueryAnnotateExprValues(t *testing.T) {
	db, _, _ := setupSubquery(t)
	ctx := context.Background()

	rows, err := orm.NewQuerySet[sqPost](db).
		Filter(orm.New("title", "!=", "hidden")). // 外层参数
		AnnotateExpr("comment_count", orm.NewQuerySet[sqComment](db).
			Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
			Filter(orm.New("body", "!=", "spam")). // 内层参数
			CountExpr()).
		AnnotateExpr("latest_comment_id", orm.Subquery(orm.NewQuerySet[sqComment](db).
			Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
			OrderBy("-id").Limit(1))).
		OrderBy("id").Values(ctx)
	if err != nil {
		t.Fatalf("AnnotateExpr + Values 失败: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("应返回 3 行（hidden 被外层条件排除），实际 %d: %+v", len(rows), rows)
	}
	type want struct {
		title string
		count int64
		last  int64
	}
	wants := []want{
		{"alpha", 1, 2},
		{"beta", 1, 3},
		{"gamma", 2, 5},
	}
	for i, w := range wants {
		row := rows[i]
		if row["title"] != w.title {
			t.Errorf("第 %d 行 title = %v, want %s", i, row["title"], w.title)
		}
		if got := row["comment_count"]; got != w.count {
			t.Errorf("%s 的 comment_count = %v, want %d", w.title, got, w.count)
		}
		if got := row["latest_comment_id"]; got != w.last {
			t.Errorf("%s 的 latest_comment_id = %v, want %d", w.title, got, w.last)
		}
	}
}

// TestSubqueryInUpdate 验证子查询作 Update 的 SET 值：
// SET 里的子查询参数先登记、WHERE 参数后登记，占位符序号必须与最终 args 对齐。
func TestSubqueryInUpdate(t *testing.T) {
	db, _, _ := setupSubquery(t)
	ctx := context.Background()

	// score = 该 post 的「已通过评论数」；外层还带一个条件参数
	countExpr := orm.NewQuerySet[sqComment](db).
		Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
		Filter(orm.New("approved", "=", true)).
		CountExpr()
	n, err := orm.NewQuerySet[sqPost](db).
		Filter(orm.New("title", "!=", "hidden")).
		Update(ctx, map[string]any{"score": countExpr})
	if err != nil {
		t.Fatalf("Update + 计数子查询失败: %v", err)
	}
	if n != 3 {
		t.Errorf("Update 影响行数 = %d, want 3", n)
	}
	assertScores(t, db, map[int64]int{1: 1, 2: 1, 3: 2, 4: 5})
}

// TestSubqueryInUpdateScalar 验证标量子查询（Subquery）作 Update 的 SET 值。
func TestSubqueryInUpdateScalar(t *testing.T) {
	db, posts, _ := setupSubquery(t)
	ctx := context.Background()

	// 把第一篇 post 的 score 设成全表最高分（30）
	maxScore := orm.NewQuerySet[sqPost](db).OrderBy("-score").Limit(1).Only("score")
	n, err := orm.NewQuerySet[sqPost](db).
		Filter(orm.New("id", "=", posts[0].ID)).
		Update(ctx, map[string]any{"score": orm.Subquery(maxScore)})
	if err != nil {
		t.Fatalf("Update + 标量子查询失败: %v", err)
	}
	if n != 1 {
		t.Errorf("Update 影响行数 = %d, want 1", n)
	}
	assertScores(t, db, map[int64]int{1: 30, 2: 30, 3: 20, 4: 5})
}

// assertScores 断言各 post 的 score。
func assertScores(t *testing.T, db *orm.DB, want map[int64]int) {
	t.Helper()
	ctx := context.Background()
	posts, err := orm.NewQuerySet[sqPost](db).OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("读回 posts 失败: %v", err)
	}
	for _, p := range posts {
		if w, ok := want[p.ID]; ok && p.Score != w {
			t.Errorf("post %d(%s) score = %d, want %d", p.ID, p.Title, p.Score, w)
		}
	}
}

// TestSubqueryErrors 覆盖 Subquery / CountExpr / OuterRef 的全部错误分支。
func TestSubqueryErrors(t *testing.T) {
	db, _, _ := setupSubquery(t)
	ctx := context.Background()

	cases := []struct {
		desc string
		run  func() error
		want string
	}{
		{"Subquery(nil)", func() error {
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery[sqPost](nil))).All(ctx)
			return err
		}, "nil"},
		{"内层 QuerySet 带错误(Subquery)", func() error {
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(orm.NewQuerySet[int](db)))).All(ctx)
			return err
		}, "struct"},
		{"内层 QuerySet 带错误(CountExpr)", func() error {
			_, err := orm.NewQuerySet[sqPost](db).AnnotateExpr("x", orm.NewQuerySet[int](db).CountExpr()).Values(ctx)
			return err
		}, "struct"},
		{"OuterRef 脱离子查询", func() error {
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.OuterRef("id"))).All(ctx)
			return err
		}, "只能用在 Subquery 内"},
		{"OuterRef 未知字段", func() error {
			sub := orm.NewQuerySet[sqComment](db).Filter(orm.New("post_id", "=", orm.OuterRef("nope")))
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "OuterRef 引用了未知字段"},
		{"内层过滤字段错误", func() error {
			sub := orm.NewQuerySet[sqComment](db).Filter(orm.New("nope", "=", 1))
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "未知字段"},
		{"内层排序字段错误", func() error {
			sub := orm.NewQuerySet[sqComment](db).OrderBy("nope")
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "排序字段"},
		{"内层 CountExpr 过滤字段错误", func() error {
			expr := orm.NewQuerySet[sqComment](db).Filter(orm.New("nope", "=", 1)).CountExpr()
			_, err := orm.NewQuerySet[sqPost](db).AnnotateExpr("x", expr).Values(ctx)
			return err
		}, "未知字段"},
		{"子查询内 SelectForUpdate", func() error {
			sub := orm.NewQuerySet[sqComment](db).SelectForUpdate()
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "SelectForUpdate"},
		{"子查询内 SelectRelated", func() error {
			sub := orm.NewQuerySet[sqComment](db).SelectRelated("Post")
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "SelectRelated"},
		{"子查询内 Defer", func() error {
			sub := orm.NewQuerySet[sqComment](db).Defer("body")
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "Defer"},
		{"Only 多列", func() error {
			sub := orm.NewQuerySet[sqComment](db).Only("body", "post_id")
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "只能投影一列"},
		{"Only 未知字段", func() error {
			sub := orm.NewQuerySet[sqComment](db).Only("nope")
			_, err := orm.NewQuerySet[sqPost](db).Filter(orm.New("id", "=", orm.Subquery(sub))).All(ctx)
			return err
		}, "Only 字段"},
		{"AnnotateExpr 空 Expr", func() error {
			_, err := orm.NewQuerySet[sqPost](db).AnnotateExpr("x", orm.Expr{}).Values(ctx)
			return err
		}, "空 Expr"},
		{"AnnotateExpr 渲染失败", func() error {
			_, err := orm.NewQuerySet[sqPost](db).AnnotateExpr("x", orm.F("nope")).Values(ctx)
			return err
		}, "未知字段"},
	}
	for _, c := range cases {
		err := c.run()
		if err == nil {
			t.Errorf("%s 应报错", c.desc)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s 的错误信息应包含 %q，实际 %q", c.desc, c.want, err.Error())
		}
	}
}

package orm_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// caseItem 是 Case/When 测试专用模型（表 gj_case_items）。
type caseItem struct {
	ID    int64  `db:"pk;auto"`
	Name  string `db:"unique"`
	Score int
	Grade string `db:"null"`
}

func (caseItem) TableName() string { return "gj_case_items" }

// setupCase 建表并灌入固定数据：alpha 95 / beta 75 / gamma 40 / delta 10。
func setupCase(t *testing.T) (*orm.DB, []caseItem) {
	t.Helper()
	db := testutil.OpenTestDB(t)
	testutil.ResetTables(t, db, "gj_case_items")
	testutil.MustExec(t, db, `CREATE TABLE gj_case_items (
		id bigserial PRIMARY KEY,
		name text UNIQUE NOT NULL,
		score integer NOT NULL DEFAULT 0,
		grade text)`)
	ctx := context.Background()
	items := []caseItem{
		{Name: "alpha", Score: 95},
		{Name: "beta", Score: 75},
		{Name: "gamma", Score: 40},
		{Name: "delta", Score: 10},
	}
	for i := range items {
		if err := orm.Create(ctx, db, &items[i]); err != nil {
			t.Fatalf("插入 caseItem 失败: %v", err)
		}
	}
	return db, items
}

// TestCaseAnnotateExprValues 验证 Case 用于 AnnotateExpr + Values（多分支 + Else）。
func TestCaseAnnotateExprValues(t *testing.T) {
	db, _ := setupCase(t)
	ctx := context.Background()

	rows, err := orm.NewQuerySet[caseItem](db).
		AnnotateExpr("rank", orm.Case(
			orm.When(orm.New("score", ">=", 90), "A"),
			orm.When(orm.New("score", ">=", 60), "B"),
			orm.When(orm.New("score", ">=", 30), "C"),
		).Else("F")).
		OrderBy("score").Values(ctx)
	if err != nil {
		t.Fatalf("Case + Values 失败: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("应返回 4 行，实际 %d", len(rows))
	}
	want := []struct {
		name string
		rank string
	}{
		{"delta", "F"}, {"gamma", "C"}, {"beta", "B"}, {"alpha", "A"},
	}
	for i, w := range want {
		if rows[i]["name"] != w.name || rows[i]["rank"] != w.rank {
			t.Errorf("第 %d 行 = (%v, %v)，want (%s, %s)", i, rows[i]["name"], rows[i]["rank"], w.name, w.rank)
		}
	}
}

// TestCaseInUpdate 验证 Case 作 Update 的 SET 值，且 then 里可以嵌 Expr 与嵌套 Case。
func TestCaseInUpdate(t *testing.T) {
	db, _ := setupCase(t)
	ctx := context.Background()

	// 第一轮：两分支 + Else
	n, err := orm.NewQuerySet[caseItem](db).Update(ctx, map[string]any{
		"grade": orm.Case(orm.When(orm.New("score", ">=", 90), "top")).Else("normal"),
	})
	if err != nil || n != 4 {
		t.Fatalf("Case Update 失败: n=%d err=%v", n, err)
	}
	grades := func() map[string]string {
		t.Helper()
		items, err := orm.NewQuerySet[caseItem](db).All(ctx)
		if err != nil {
			t.Fatalf("读回 caseItem 失败: %v", err)
		}
		out := map[string]string{}
		for _, it := range items {
			out[it.Name] = it.Grade
		}
		return out
	}
	got := grades()
	if got["alpha"] != "top" || got["beta"] != "normal" || got["delta"] != "normal" {
		t.Errorf("第一轮 grade 不符: %v", got)
	}

	// 第二轮：then 是嵌套 Case（Expr），Else 也是 Expr（F("name")）
	n, err = orm.NewQuerySet[caseItem](db).Update(ctx, map[string]any{
		"grade": orm.Case(
			orm.When(orm.New("name", "=", "delta"), orm.Case(
				orm.When(orm.New("score", "<", 20), "low"),
			).Else("n/a")),
		).Else(orm.F("name")),
	})
	if err != nil || n != 4 {
		t.Fatalf("嵌套 Case Update 失败: n=%d err=%v", n, err)
	}
	got = grades()
	if got["delta"] != "low" {
		t.Errorf("delta 应命中嵌套 Case → low，实际 %q", got["delta"])
	}
	if got["alpha"] != "alpha" || got["beta"] != "beta" {
		t.Errorf("其它行应落到 Else = name，实际 %v", got)
	}
}

// TestCaseInFilter 验证 Case 作 Filter 条件的右侧（条件里带参数占位符）。
//
// PG 在比较上下文里不会把外层类型反推到 CASE 分支：分支全是未定型的占位符时
// 它按 text 解析（于是 `integer >= text` 报错）。所以数值比较要给任一分支显式类型：
// 这里用 orm.RawExpr("$1::integer", 90)。分支全是字符串时天然就是 text，不用写类型。
func TestCaseInFilter(t *testing.T) {
	db, _ := setupCase(t)
	ctx := context.Background()

	// 阈值随行变化：beta 要求 90 分，其它行要求 30 分
	threshold := orm.Case(orm.When(orm.New("name", "=", "beta"), orm.RawExpr("$1::integer", 90))).Else(30)
	items, err := orm.NewQuerySet[caseItem](db).
		Filter(orm.New("score", ">=", threshold)).
		OrderBy("score").All(ctx)
	if err != nil {
		t.Fatalf("Case 数值过滤失败: %v", err)
	}
	if len(items) != 2 || items[0].Name != "gamma" || items[1].Name != "alpha" {
		t.Errorf("应命中 gamma(40) 与 alpha(95)，实际 %+v", items)
	}

	// 文本比较：分支都是普通字符串，PG 直接按 text 解析
	label := orm.Case(orm.When(orm.New("score", "<", 50), "delta")).Else("alpha")
	named, err := orm.NewQuerySet[caseItem](db).
		Filter(orm.New("name", "=", label)).
		OrderBy("id").All(ctx)
	if err != nil {
		t.Fatalf("Case 文本过滤失败: %v", err)
	}
	if len(named) != 2 || named[0].Name != "alpha" || named[1].Name != "delta" {
		t.Errorf("应命中 alpha 与 delta，实际 %+v", named)
	}
}

// TestCaseThenIsExpr 验证 then 为算术 Expr、Else 为列 Expr。
func TestCaseThenIsExpr(t *testing.T) {
	db, _ := setupCase(t)
	ctx := context.Background()

	rows, err := orm.NewQuerySet[caseItem](db).
		Filter(orm.New("name", "=", "alpha")).
		AnnotateExpr("adjusted", orm.Case(
			orm.When(orm.New("score", ">=", 60), orm.F("score").Add(5)),
		).Else(orm.F("score"))).
		Values(ctx)
	if err != nil {
		t.Fatalf("Case + Expr 失败: %v", err)
	}
	if len(rows) != 1 || rows[0]["adjusted"] != int32(100) {
		t.Errorf("alpha 的 adjusted 应为 100，实际 %v", rows)
	}
}

// TestCaseWithSubqueryCond 验证 Case 的条件里可以嵌 Subquery/OuterRef
// （渲染上下文要一路传到 Case 的 cond）。
func TestCaseWithSubqueryCond(t *testing.T) {
	db, _, _ := setupSubquery(t)
	ctx := context.Background()

	approvedSub := orm.NewQuerySet[sqComment](db).
		Filter(orm.New("post_id", "=", orm.OuterRef("id"))).
		Filter(orm.New("approved", "=", true)).
		OrderBy("-id").Limit(1).Only("post_id")
	rows, err := orm.NewQuerySet[sqPost](db).
		AnnotateExpr("commented", orm.Case(
			orm.When(orm.New("id", "=", orm.Subquery(approvedSub)), "yes"),
		).Else("no")).
		OrderBy("id").Values(ctx)
	if err != nil {
		t.Fatalf("Case + 子查询失败: %v", err)
	}
	want := map[string]string{"alpha": "yes", "beta": "yes", "gamma": "yes", "hidden": "no"}
	if len(rows) != len(want) {
		t.Fatalf("应返回 %d 行，实际 %d", len(want), len(rows))
	}
	for _, row := range rows {
		name, _ := row["title"].(string)
		if row["commented"] != want[name] {
			t.Errorf("%s 的 commented = %v, want %s", name, row["commented"], want[name])
		}
	}
}

// TestCaseErrors 覆盖 Case/When 的全部错误分支。
func TestCaseErrors(t *testing.T) {
	db, _ := setupCase(t)
	ctx := context.Background()

	cases := []struct {
		desc string
		run  func() error
		want string
	}{
		{"空 whens", func() error {
			_, err := orm.NewQuerySet[caseItem](db).AnnotateExpr("x", orm.Case().Else("v")).Values(ctx)
			return err
		}, "至少需要一个 When 分支"},
		{"cond 未知字段", func() error {
			expr := orm.Case(orm.When(orm.New("nope", "=", 1), "v")).Else("w")
			_, err := orm.NewQuerySet[caseItem](db).AnnotateExpr("x", expr).Values(ctx)
			return err
		}, "未知字段"},
		{"then 的 Expr 渲染失败", func() error {
			expr := orm.Case(orm.When(orm.New("score", ">=", 1), orm.F("nope"))).Else("w")
			_, err := orm.NewQuerySet[caseItem](db).AnnotateExpr("x", expr).Values(ctx)
			return err
		}, "未知字段"},
		{"else 的 Expr 渲染失败", func() error {
			expr := orm.Case(orm.When(orm.New("score", ">=", 1), "v")).Else(orm.F("nope"))
			_, err := orm.NewQuerySet[caseItem](db).Update(ctx, map[string]any{"grade": expr})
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

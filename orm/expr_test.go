package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// TestFExpressionInFilter 验证 F() 表达式可用于过滤条件右侧（列与列比较）。
func TestFExpressionInFilter(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	users := seedUsers(t, db)

	// 数据：alice age 30 score 9.5；bob 25 / 7.0；carol 35 / 8.2
	_ = users
	// 列与列比较：age > score → 三人（30>9.5, 25>7, 35>8.2）
	list, err := orm.NewQuerySet[User](db).
		Filter(orm.New("age", ">", orm.F("score"))).
		OrderBy("name").All(ctx)
	if err != nil {
		t.Fatalf("F() 过滤失败: %v", err)
	}
	if len(list) != 3 {
		t.Errorf("age > score 应命中 3 人，实际 %d: %+v", len(list), list)
	}

	// 表达式含运算：age > score + 15 → carol(35>23.2) 与 alice(30>24.5)，bob 25>22 也为真…
	// 用更精确的：age > score + 20 → carol 35 > 28.2 true；alice 30 > 29.5 true；bob 25 > 27 false。
	two, err := orm.NewQuerySet[User](db).Filter(orm.New("age", ">", orm.F("score").Add(20))).OrderBy("age").All(ctx)
	if err != nil || len(two) != 2 || two[0].Name != "alice" || two[1].Name != "carol" {
		t.Errorf("age > score+20 应命中 alice/carol: %v %+v", err, two)
	}

	// 永假：age > age
	none, err := orm.NewQuerySet[User](db).Filter(orm.New("age", ">", orm.F("age"))).All(ctx)
	if err != nil || len(none) != 0 {
		t.Errorf("age > age 应命中 0 行: %v %+v", err, none)
	}
}

// TestFExpressionInUpdate 验证 F()+Update 的数据库侧自增（Django QuerySet.update(views=F('views')+1)）。
func TestFExpressionInUpdate(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// alice age 30 → age = age + 1
	n, err := orm.NewQuerySet[User](db).
		Filter(orm.New("name", "=", "alice")).
		Update(ctx, map[string]any{"age": orm.F("age").Add(1)})
	if err != nil {
		t.Fatalf("Update 失败: %v", err)
	}
	if n != 1 {
		t.Errorf("Update 影响行数 = %d, want 1", n)
	}
	got, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "alice")).Get(ctx)
	if err != nil || got.Age != 31 {
		t.Errorf("alice age 应为 31: %v %+v", err, got)
	}

	// 批量：所有 age < 35 的 age += 10
	n, err = orm.NewQuerySet[User](db).Filter(orm.New("age", "<", 35)).
		Update(ctx, map[string]any{"age": orm.F("age").Add(10)})
	if err != nil {
		t.Fatalf("批量 Update 失败: %v", err)
	}
	if n != 2 {
		t.Errorf("批量 Update 影响 = %d, want 2（alice 31, bob 25）", n)
	}
	carol, _ := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "carol")).Get(ctx)
	if carol.Age != 35 {
		t.Errorf("carol 不应被改: %+v", carol)
	}

	// 表达式 + 字面量混合；Update 未知字段报错
	if _, err := orm.NewQuerySet[User](db).Update(ctx, map[string]any{"nope": 1}); err == nil {
		t.Error("Update 未知字段应报错")
	}
	// 不能改主键
	if _, err := orm.NewQuerySet[User](db).Update(ctx, map[string]any{"id": 1}); err == nil {
		t.Error("Update 改主键应报错")
	}
	// RawExpr（带类型转换：PG 会把 COALESCE($1, 0) 的 $1 推成 int4，1.5 会被截成 1）
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "bob")).
		Update(ctx, map[string]any{"score": orm.RawExpr("COALESCE($1::double precision, 0)", 1.5)}); err != nil {
		t.Errorf("RawExpr Update 失败: %v", err)
	}
	bob, _ := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "bob")).Get(ctx)
	if bob.Score != 1.5 {
		t.Errorf("RawExpr 应把 score 设为 1.5: %+v", bob)
	}
}

package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

func names(users []User) []string {
	out := make([]string, len(users))
	for i, u := range users {
		out[i] = u.Name
	}
	return out
}

// TestQPackageCombinators 覆盖包级 And/Or/Not：单条、多条、空列表（编译成 TRUE）。
func TestQPackageCombinators(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	alice := orm.New("name", "=", "alice")
	bob := orm.New("name", "=", "bob")

	// And 只有一条：直接返回该条件
	got, err := orm.NewQuerySet[User](db).Filter(orm.And(alice)).All(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "alice" {
		t.Errorf("And(单条) 失败: %v %v", err, names(got))
	}
	// And 多条
	got, err = orm.NewQuerySet[User](db).Filter(orm.And(
		orm.New("age", ">=", 25), orm.New("age", "<=", 30))).All(ctx)
	if err != nil || len(got) != 2 {
		t.Errorf("And(多条) 失败: %v %v", err, names(got))
	}
	// Or 只有一条
	got, err = orm.NewQuerySet[User](db).Filter(orm.Or(bob)).All(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "bob" {
		t.Errorf("Or(单条) 失败: %v %v", err, names(got))
	}
	// Or 多条
	got, err = orm.NewQuerySet[User](db).Filter(orm.Or(alice, bob)).All(ctx)
	if err != nil || len(got) != 2 {
		t.Errorf("Or(多条) 失败: %v %v", err, names(got))
	}
	// Not
	got, err = orm.NewQuerySet[User](db).Filter(orm.Not(alice)).All(ctx)
	if err != nil || len(got) != 2 {
		t.Errorf("Not 失败: %v %v", err, names(got))
	}
	// 空 And / 空 Or 编译成 TRUE（不筛掉任何行）
	for _, empty := range []orm.Q{orm.And(), orm.Or()} {
		got, err = orm.NewQuerySet[User](db).Filter(empty).All(ctx)
		if err != nil || len(got) != 3 {
			t.Errorf("空组合条件应命中全部 3 行: %v %v", err, names(got))
		}
	}
}

// TestQOperatorAliases 覆盖 normalizeOp 的运算符别名（== EQ != <> NE GT GTE LT LTE）。
func TestQOperatorAliases(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)
	// alice 30 / bob 25 / carol 35

	cases := []struct {
		q    orm.Q
		want int
	}{
		{orm.New("name", "==", "alice"), 1},
		{orm.New("name", "EQ", "alice"), 1},
		{orm.New("name", "!=", "alice"), 2},
		{orm.New("name", "<>", "alice"), 2},
		{orm.New("name", "NE", "alice"), 2},
		{orm.New("age", "GT", 25), 2},
		{orm.New("age", "GTE", 30), 2},
		{orm.New("age", "LT", 30), 1},
		{orm.New("age", "LTE", 30), 2},
	}
	for _, c := range cases {
		got, err := orm.NewQuerySet[User](db).Filter(c.q).All(ctx)
		if err != nil {
			t.Fatalf("别名过滤失败: %v", err)
		}
		if len(got) != c.want {
			t.Errorf("条件 %+v 命中 %d 行，want %d", c.q, len(got), c.want)
		}
	}
}

// TestQNilValueAndNullOps 覆盖 nil 值等值判断转 IS NULL，以及 IS NULL/IS NOT NULL 的显式用法。
func TestQNilValueAndNullOps(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db) // bob 的 email 为 NULL

	cases := []struct {
		desc string
		q    orm.Q
		want int
	}{
		{"= nil 转 IS NULL", orm.New("email", "=", nil), 1},
		{"<> nil 转 IS NOT NULL", orm.New("email", "<>", nil), 2},
		{"IS NOT NULL + nil 值", orm.New("email", "IS NOT NULL", nil), 2},
		{"IS NULL + 非 nil 值", orm.New("email", "IS NULL", 1), 1},
		{"IS NOT NULL + 非 nil 值", orm.New("email", "IS NOT NULL", 1), 2},
	}
	for _, c := range cases {
		got, err := orm.NewQuerySet[User](db).Filter(c.q).All(ctx)
		if err != nil {
			t.Fatalf("%s 失败: %v", c.desc, err)
		}
		if len(got) != c.want {
			t.Errorf("%s: 命中 %d 行，want %d", c.desc, len(got), c.want)
		}
	}
}

// TestQInVariantsAndEmpty 覆盖 sliceValues 的四种输入形态，以及空集合的 IN/NOT IN。
func TestQInVariantsAndEmpty(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	cases := []struct {
		desc string
		q    orm.Q
		want int
	}{
		{"[]any", orm.New("name", "IN", []any{"alice", "bob"}), 2},
		{"[]string", orm.New("name", "IN", []string{"carol"}), 1},
		{"[]int64", orm.New("age", "IN", []int64{25, 35}), 2},
		{"[]int", orm.New("age", "IN", []int{30}), 1},
		{"非切片退化成单元素", orm.New("name", "IN", "bob"), 1},
		{"空 IN 恒假", orm.New("name", "IN", []string{}), 0},
		{"空 NOT IN 恒真", orm.New("name", "NOT IN", []any{}), 3},
		{"NOT IN 正常", orm.New("name", "NOT IN", []string{"alice"}), 2},
	}
	for _, c := range cases {
		got, err := orm.NewQuerySet[User](db).Filter(c.q).All(ctx)
		if err != nil {
			t.Fatalf("%s 失败: %v", c.desc, err)
		}
		if len(got) != c.want {
			t.Errorf("%s: 命中 %d 行，want %d", c.desc, len(got), c.want)
		}
	}
}

// TestQCompileErrors 覆盖条件编译的各类错误：未知字段、不支持的运算符、子条件错误。
func TestQCompileErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	bad := []struct {
		desc string
		q    orm.Q
	}{
		{"未知字段", orm.New("nope", "=", 1)},
		{"不支持的运算符", orm.New("name", "&&", "x")},
		{"Expr 引用未知字段", orm.New("age", ">", orm.F("nope"))},
		{"And 子条件错误", orm.And(orm.New("nope", "=", 1), orm.New("name", "=", "alice"))},
		{"Or 子条件错误", orm.Or(orm.New("nope", "=", 1), orm.New("name", "=", "alice"))},
		{"Not 子条件错误", orm.Not(orm.New("nope", "=", 1))},
	}
	for _, c := range bad {
		if _, err := orm.NewQuerySet[User](db).Filter(c.q).All(ctx); err == nil {
			t.Errorf("%s 应报错", c.desc)
		}
	}
}

// TestExprArithmeticInUpdate 覆盖 Sub/Mul/Div 与表达式为空/引用未知字段的错误分支。
func TestExprArithmeticInUpdate(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db) // alice age 30

	// Sub / Mul / Div 在数据库侧求值
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "alice")).
		Update(ctx, map[string]any{"age": orm.F("age").Sub(5)}); err != nil {
		t.Fatalf("Sub Update 失败: %v", err)
	}
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "alice")).
		Update(ctx, map[string]any{"age": orm.F("age").Mul(4)}); err != nil {
		t.Fatalf("Mul Update 失败: %v", err)
	}
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "alice")).
		Update(ctx, map[string]any{"age": orm.F("age").Div(2)}); err != nil {
		t.Fatalf("Div Update 失败: %v", err)
	}
	got, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "alice")).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := (30 - 5) * 4 / 2; got.Age != want {
		t.Errorf("算术运算结果 age = %d, want %d", got.Age, want)
	}

	bad := []struct {
		desc string
		vals map[string]any
	}{
		{"空 Expr 作值", map[string]any{"age": orm.Expr{}}},
		{"对空 Expr 做算术", map[string]any{"age": orm.Expr{}.Add(1)}},
		{"左侧引用未知字段", map[string]any{"age": orm.F("nope").Add(1)}},
		{"右侧引用未知字段", map[string]any{"age": orm.F("age").Add(orm.F("nope"))}},
		{"右侧是空 Expr", map[string]any{"age": orm.F("age").Sub(orm.Expr{})}},
	}
	for _, c := range bad {
		if _, err := orm.NewQuerySet[User](db).Update(ctx, c.vals); err == nil {
			t.Errorf("%s 应报错", c.desc)
		}
	}
}

// TestUpdateErrorBranches 覆盖 Update 的其余错误分支：非法模型、空 vals、条件错误、执行错误。
func TestUpdateErrorBranches(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 非法模型（非 struct）→ q.err
	if _, err := orm.NewQuerySet[int](db).Update(ctx, map[string]any{"age": 1}); err == nil {
		t.Error("非 struct 模型 Update 应报错")
	}
	// vals 为空
	if _, err := orm.NewQuerySet[User](db).Update(ctx, nil); err == nil {
		t.Error("空 vals 应报错")
	}
	// 过滤条件编译失败
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("nope", "=", 1)).
		Update(ctx, map[string]any{"age": 1}); err == nil {
		t.Error("过滤条件错误应报错")
	}
	// 执行失败：表不存在
	if _, err := orm.NewQuerySet[ghostAutoPK](db).Update(ctx, map[string]any{"name": "x"}); err == nil {
		t.Error("表不存在时 Update 应报错")
	}
}

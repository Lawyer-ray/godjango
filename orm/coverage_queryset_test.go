package orm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// TestInvalidModelQuerySetErrors 覆盖「非 struct 模型」时各查询入口的 q.err 短路分支。
func TestInvalidModelQuerySetErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	q := orm.NewQuerySet[int](db)
	if _, err := q.All(ctx); err == nil {
		t.Error("非 struct 模型 All 应报错")
	}
	if _, err := q.Count(ctx); err == nil {
		t.Error("非 struct 模型 Count 应报错")
	}
	if _, err := q.Exists(ctx); err == nil {
		t.Error("非 struct 模型 Exists 应报错")
	}
	if _, err := q.Get(ctx); err == nil {
		t.Error("非 struct 模型 Get 应报错")
	}
	if _, err := q.Values(ctx); err == nil {
		t.Error("非 struct 模型 Values 应报错")
	}
	if _, err := q.Aggregate(ctx, map[string]string{"n": "COUNT(*)"}); err == nil {
		t.Error("非 struct 模型 Aggregate 应报错")
	}
	if _, err := q.Update(ctx, map[string]any{"x": 1}); err == nil {
		t.Error("非 struct 模型 Update 应报错")
	}
	// 带 SelectRelated 时也应返回错误而不是 panic
	if _, err := q.SelectRelated("Author").All(ctx); err == nil {
		t.Error("非 struct 模型 SelectRelated 应返回错误")
	}
}

// TestQuerySetCompileErrors 覆盖 SQL 编译阶段的错误：未知过滤字段、未知排序字段。
func TestQuerySetCompileErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	badFilter := orm.NewQuerySet[User](db).Filter(orm.New("nope", "=", 1))
	badOrder := orm.NewQuerySet[User](db).OrderBy("nope")

	calls := []struct {
		desc string
		run  func() error
	}{
		{"All(过滤字段错)", func() error { _, err := badFilter.All(ctx); return err }},
		{"All(排序字段错)", func() error { _, err := badOrder.All(ctx); return err }},
		{"Count(过滤字段错)", func() error { _, err := badFilter.Count(ctx); return err }},
		{"Exists(过滤字段错)", func() error { _, err := badFilter.Exists(ctx); return err }},
		{"Get(过滤字段错)", func() error { _, err := badFilter.Get(ctx); return err }},
		{"Values(过滤字段错)", func() error { _, err := badFilter.Values(ctx); return err }},
		{"Values(排序字段错)", func() error { _, err := badOrder.Values(ctx); return err }},
		{"Aggregate(过滤字段错)", func() error {
			_, err := badFilter.Aggregate(ctx, map[string]string{"n": "COUNT(*)"})
			return err
		}},
		{"First(过滤字段错)", func() error { _, err := badFilter.First(ctx); return err }},
	}
	for _, c := range calls {
		if err := c.run(); err == nil {
			t.Errorf("%s 应报错", c.desc)
		}
	}
}

// TestQuerySetExecErrors 覆盖 SQL 执行失败（表不存在）时各入口的错误分支。
func TestQuerySetExecErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	q := orm.NewQuerySet[ghostAutoPK](db)
	if _, err := q.All(ctx); err == nil {
		t.Error("表不存在时 All 应报错")
	}
	if _, err := q.Count(ctx); err == nil {
		t.Error("表不存在时 Count 应报错")
	}
	if _, err := q.Exists(ctx); err == nil {
		t.Error("表不存在时 Exists 应报错")
	}
	if _, err := q.Get(ctx); err == nil {
		t.Error("表不存在时 Get 应报错")
	}
	if _, err := q.First(ctx); err == nil {
		t.Error("表不存在时 First 应报错")
	}
	if _, err := q.Values(ctx); err == nil {
		t.Error("表不存在时 Values 应报错")
	}
	if _, err := q.Aggregate(ctx, map[string]string{"n": "COUNT(*)"}); err == nil {
		t.Error("表不存在时 Aggregate 应报错")
	}
}

// TestFirst 覆盖 First 的默认主键排序、显式排序、空结果与带条件的场景。
func TestFirst(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 未指定排序 → 默认按主键升序取第一条
	first, err := orm.NewQuerySet[User](db).First(ctx)
	if err != nil || first == nil || first.Name != "alice" {
		t.Fatalf("First 默认排序失败: %v %+v", err, first)
	}
	// 显式排序 → 不追加主键排序
	first, err = orm.NewQuerySet[User](db).OrderBy("-age").First(ctx)
	if err != nil || first == nil || first.Name != "carol" {
		t.Errorf("First 显式排序失败: %v %+v", err, first)
	}
	// 没有命中任何行 → (nil, nil)
	first, err = orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "nobody")).First(ctx)
	if err != nil {
		t.Errorf("First 空结果不应报错: %v", err)
	}
	if first != nil {
		t.Errorf("First 空结果应返回 nil，得到 %+v", first)
	}
	// 带条件命中
	first, err = orm.NewQuerySet[User](db).Filter(orm.New("active", "=", true)).First(ctx)
	if err != nil || first == nil {
		t.Fatalf("First 带条件失败: %v", err)
	}
}

// TestExistsTrue 覆盖 Exists 命中时的 true 分支。
func TestExistsTrue(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	ok, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "bob")).Exists(ctx)
	if err != nil || !ok {
		t.Errorf("存在行时 Exists 应返回 true: ok=%v err=%v", ok, err)
	}
}

// TestGetLimitAndNotFound 覆盖 Get 忽略 limit 的语义与未命中返回 ErrNotFound。
func TestGetLimitAndNotFound(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 即使设了 Limit(1)，多行时 Get 仍应判定为多行
	if _, err := orm.NewQuerySet[User](db).Limit(1).Get(ctx); !errors.Is(err, orm.ErrMultipleObjects) {
		t.Errorf("Limit(1).Get() 仍应返回 ErrMultipleObjects，得到 %v", err)
	}
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "nobody")).Get(ctx); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("Get 未命中应返回 ErrNotFound，得到 %v", err)
	}
}

// TestAggregateEdgeCases 覆盖 Aggregate 的空结果集、空表达式表与 Get/Int64/Float64 的取值。
func TestAggregateEdgeCases(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 命中 0 行：COUNT 返回 0，SUM 返回 NULL
	empty := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "nobody"))
	res, err := empty.Aggregate(ctx, map[string]string{
		"n":   "COUNT(*)",
		"sum": "SUM(age)",
		"avg": "AVG(score)",
	})
	if err != nil {
		t.Fatalf("Aggregate 空结果失败: %v", err)
	}
	if res.Get("n") != int64(0) {
		t.Errorf("空集 COUNT(*) = %v, want int64(0)", res.Get("n"))
	}
	if res.Get("sum") != nil {
		t.Errorf("空集 SUM(age) 应为 NULL，得到 %v", res.Get("sum"))
	}
	if res.Get("nope") != nil {
		t.Errorf("不存在的 key 应返回 nil，得到 %v", res.Get("nope"))
	}
	if got := res.Int64("sum"); got != 0 {
		t.Errorf("NULL 列 Int64 应为 0，得到 %d", got)
	}
	if got := res.Int64("nope"); got != 0 {
		t.Errorf("不存在的 key Int64 应为 0，得到 %d", got)
	}
	if got := res.Float64("sum"); got != 0 {
		t.Errorf("NULL 列 Float64 应为 0，得到 %v", got)
	}
	if got := res.Float64("nope"); got != 0 {
		t.Errorf("不存在的 key Float64 应为 0，得到 %v", got)
	}

	// 全量：Float64 读 int64（COUNT）与 int32（MAX(int)）
	all, err := orm.NewQuerySet[User](db).Aggregate(ctx, map[string]string{
		"n":   "COUNT(*)",
		"max": "MAX(age)",
		"avg": "AVG(score)",
	})
	if err != nil {
		t.Fatalf("Aggregate 失败: %v", err)
	}
	if got := all.Float64("n"); got != 3 {
		t.Errorf("Float64(COUNT(*)) = %v, want 3", got)
	}
	if got := all.Float64("max"); got != 35 {
		t.Errorf("Float64(MAX(age)) = %v, want 35", got)
	}
	if got := all.Int64("avg"); got < 8 || got > 9 {
		t.Errorf("Int64(AVG(score)) = %d, want 8", got)
	}

	// 表达式返回 0 行（QueryRow 得到 ErrNoRows）→ 返回空结果而不是错误
	res, err = orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "nobody")).
		Aggregate(ctx, map[string]string{"x": "generate_series(1, 0)"})
	if err != nil {
		t.Fatalf("空行集 Aggregate 不应报错: %v", err)
	}
	if res.Get("x") != nil {
		t.Errorf("空行集结果应为空，得到 %v", res.Get("x"))
	}

	// 非法聚合表达式 → 数据库报错
	if _, err := orm.NewQuerySet[User](db).Aggregate(ctx, map[string]string{"bad": "NOSUCHFUNC(age)"}); err == nil {
		t.Error("非法聚合表达式应报错")
	}
	// 空表达式表：PG 允许空投影（SELECT FROM t），返回空结果而不报错
	same, err := orm.NewQuerySet[User](db).Aggregate(ctx, map[string]string{})
	if err != nil {
		t.Errorf("空表达式表不应报错: %v", err)
	}
	if same.Get("nope") != nil {
		t.Errorf("空结果表不应有值，得到 %v", same.Get("nope"))
	}
}

// TestWithExecUpdate 覆盖 WithExec 绑定的 Execer 用于 Update（writeExecer 的 q.exec 分支）。
func TestWithExecUpdate(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	err := db.Transaction(ctx, func(tx orm.Execer) error {
		n, err := orm.NewQuerySet[User](db).WithExec(tx).
			Filter(orm.New("name", "=", "bob")).
			Update(ctx, map[string]any{"age": orm.F("age").Add(1)})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("事务内 Update 应影响 1 行")
		}
		// 事务内能看到自己刚改的值
		got, err := orm.NewQuerySet[User](db).WithExec(tx).
			Filter(orm.New("name", "=", "bob")).Get(ctx)
		if err != nil {
			return err
		}
		if got.Age != 26 {
			return errors.New("事务内更新未生效")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("事务内 WithExec Update 失败: %v", err)
	}
}

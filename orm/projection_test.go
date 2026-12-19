package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// TestOnlyProjection 验证 .Only() 只取指定列 + 主键，其余字段保持零值。
func TestOnlyProjection(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	list, err := orm.NewQuerySet[User](db).Only("name").OrderBy("name").All(ctx)
	if err != nil {
		t.Fatalf("Only 查询失败: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("Only 应命中 3 行，得 %d", len(list))
	}
	u := list[0] // alice
	if u.Name != "alice" {
		t.Errorf("name 应被取出: %+v", u)
	}
	if u.ID == 0 {
		t.Errorf("主键应始终取出: %+v", u)
	}
	// 未投影字段保持零值（不是库里的 30/9.5/true）
	if u.Age != 0 || u.Score != 0 || u.Active {
		t.Errorf("未投影字段应为零值，实际: age=%d score=%v active=%v", u.Age, u.Score, u.Active)
	}
}

// TestDeferProjection 验证 .Defer() 取除指定列之外的所有列（主键保留）。
func TestDeferProjection(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	list, err := orm.NewQuerySet[User](db).Defer("meta", "score").OrderBy("name").All(ctx)
	if err != nil {
		t.Fatalf("Defer 查询失败: %v", err)
	}
	u := list[0]
	if u.Name != "alice" || u.Age != 30 || !u.Active {
		t.Errorf("非 defer 字段应正常取出: %+v", u)
	}
	if u.Meta != nil || u.Score != 0 {
		t.Errorf("defer 字段应为零值: meta=%v score=%v", u.Meta, u.Score)
	}
	if u.ID == 0 {
		t.Errorf("主键应始终保留: %+v", u)
	}
}

// TestOnlyDeferErrors 验证 Only/Defer 的边界：不能同时用、未知字段报错。
func TestOnlyDeferErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	if _, err := orm.NewQuerySet[User](db).Only("name").Defer("age").All(ctx); err == nil {
		t.Error("Only 与 Defer 同时使用应报错")
	}
	if _, err := orm.NewQuerySet[User](db).Only("nope").All(ctx); err == nil {
		t.Error("Only 未知字段应报错")
	}
	if _, err := orm.NewQuerySet[User](db).Defer("nope").All(ctx); err == nil {
		t.Error("Defer 未知字段应报错")
	}
}

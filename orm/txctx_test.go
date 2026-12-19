package orm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// TestTransactionCtxPropagates 验证 TransactionCtx 内直接调用普通 orm API
// （Create / QuerySet.All / Save）会自动落在同一个事务里：回滚后全部消失。
func TestTransactionCtxPropagates(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	boom := errors.New("boom")
	err := db.TransactionCtx(ctx, func(txctx context.Context) error {
		// 用普通 Create（未显式传 tx）：应落在事务内
		u := &User{Name: "txctx-user", Age: 1}
		if err := orm.Create(txctx, db, u); err != nil {
			return err
		}
		// 普通 QuerySet 查询也应看到自己刚插的行
		n, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "txctx-user")).Count(txctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("事务内应能查到自己插入的行")
		}
		// 普通 Save 也走同一事务
		u.Age = 2
		if err := orm.Save(txctx, db, u); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("应返回 boom，得到 %v", err)
	}
	// 回滚后：这行不应存在
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "txctx-user")).Get(ctx); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("回滚后不应查到 txctx-user，得到 %v", err)
	}
}

// TestTransactionCtxCommit 验证 TransactionCtx 提交后数据落盘，且普通 Update 也走事务。
func TestTransactionCtxCommit(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	if err := db.TransactionCtx(ctx, func(txctx context.Context) error {
		u := &User{Name: "txctx-commit", Age: 10}
		if err := orm.Create(txctx, db, u); err != nil {
			return err
		}
		_, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "txctx-commit")).
			Update(txctx, map[string]any{"age": orm.F("age").Add(5)})
		return err
	}); err != nil {
		t.Fatalf("TransactionCtx 提交失败: %v", err)
	}
	got, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "txctx-commit")).Get(ctx)
	if err != nil {
		t.Fatalf("提交后应能查到: %v", err)
	}
	if got.Age != 15 {
		t.Errorf("age = %d, want 15", got.Age)
	}
}

// TestTransactionCtxDelete 验证 Delete/DeleteByPK 在 TransactionCtx 里也跟随事务。
func TestTransactionCtxDelete(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	u := &User{Name: "txctx-del", Age: 3}
	if err := orm.Create(ctx, db, u); err != nil {
		t.Fatal(err)
	}
	// 事务里删了但回滚 → 行仍存在
	boom := errors.New("undo")
	err := db.TransactionCtx(ctx, func(txctx context.Context) error {
		if _, err := orm.DeleteByPK[User](txctx, db, u.ID); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("应返回 boom，得到 %v", err)
	}
	if _, err := orm.GetByPK[User](ctx, db, u.ID); err != nil {
		t.Errorf("回滚后行应仍存在: %v", err)
	}
}

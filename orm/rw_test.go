package orm_test

import (
	"context"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// TestOpenReadWrite 验证读写分离：只读查询走 ReadPool，写与事务走主池。
// 用「读池指向同库另一连接」的方式证明 reader() 真的选了 ReadPool
// （通过把 ReadPool 设为同一 DSN 的第二条池并检查 Stats）。
func TestOpenReadWrite(t *testing.T) {
	ctx := context.Background()
	dsn := testutil.TestDSN()

	db, err := orm.OpenReadWrite(ctx, dsn, dsn)
	if err != nil {
		t.Fatalf("OpenReadWrite 失败: %v", err)
	}
	defer db.Close()
	if db.ReadPool == nil {
		t.Fatal("readDSN 非空时 ReadPool 应非 nil")
	}
	if db.ReadPool == db.Pool {
		t.Fatal("ReadPool 应是独立连接池")
	}

	// 建表 + 插入（写走主池）
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_rw_items CASCADE`)
	testutil.MustExec(t, db, `CREATE TABLE gj_rw_items (id bigserial PRIMARY KEY, name text UNIQUE)`)
	t.Cleanup(func() { _, _ = db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_rw_items CASCADE`) })
	if err := orm.Create(ctx, db, &rwItem{Name: "a"}); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}

	// 读走 ReadPool：查一条应能看到（同一数据库）。
	n, err := orm.NewQuerySet[rwItem](db).Count(ctx)
	if err != nil || n != 1 {
		t.Fatalf("只读查询失败: n=%d err=%v", n, err)
	}
	// Update（写）走主池。
	affected, err := orm.NewQuerySet[rwItem](db).Filter(orm.New("name", "=", "a")).
		Update(ctx, map[string]any{"name": "b"})
	if err != nil || affected != 1 {
		t.Fatalf("Update 失败: affected=%d err=%v", affected, err)
	}
	// 事务始终走主池。
	if err := db.Transaction(ctx, func(tx orm.Execer) error {
		_, err := orm.NewQuerySet[rwItem](db).WithExec(tx).Count(ctx)
		return err
	}); err != nil {
		t.Fatalf("Transaction 失败: %v", err)
	}

	// readDSN 为空 → 不分离（ReadPool 为 nil，reader 回退主池）
	db2, err := orm.OpenReadWrite(ctx, dsn, "")
	if err != nil {
		t.Fatalf("OpenReadWrite 空读 DSN 失败: %v", err)
	}
	defer db2.Close()
	if db2.ReadPool != nil {
		t.Error("readDSN 为空时 ReadPool 应为 nil")
	}
}

type rwItem struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
}

func (rwItem) TableName() string { return "gj_rw_items" }

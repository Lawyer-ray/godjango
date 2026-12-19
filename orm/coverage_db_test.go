package orm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
	"github.com/jackc/pgx/v5"
)

// badWriteDSN / badReadDSN 是语法层面就无法解析的连接串，pgxpool.New 会直接报错。
const (
	badWriteDSN = "postgres://user:pw@host:notaport/db"
	badReadDSN  = "postgres://user:pw@host:notaport/db"
	// noSuchDBDSN 语法合法但库不存在：pgxpool.New 成功，Ping 失败。
	noSuchDBDSN = "postgres:///godjango_no_such_db_for_cov?host=/var/run/postgresql"
)

// TestOpenErrors 覆盖 Open 的两条错误分支：连接串无法解析、Ping 失败。
func TestOpenErrors(t *testing.T) {
	ctx := context.Background()

	if _, err := orm.Open(ctx, badWriteDSN); err == nil {
		t.Error("非法 DSN 应返回错误")
	}
	if _, err := orm.Open(ctx, noSuchDBDSN); err == nil {
		t.Error("不存在的数据库 Ping 应失败")
	}
}

// TestOpenReadWriteErrors 覆盖 OpenReadWrite 的错误分支：写池失败、读池创建失败、读池 Ping 失败。
func TestOpenReadWriteErrors(t *testing.T) {
	ctx := context.Background()
	dsn := testutil.TestDSN()

	// 写池就失败 → 直接返回
	if _, err := orm.OpenReadWrite(ctx, badWriteDSN, dsn); err == nil {
		t.Error("写 DSN 非法应返回错误")
	}
	// 写池正常、读池 DSN 非法 → 读池创建失败并关闭写池
	if _, err := orm.OpenReadWrite(ctx, dsn, badReadDSN); err == nil {
		t.Error("读 DSN 非法应返回错误")
	}
	// 写池正常、读池 Ping 失败 → 关闭两个池并报错
	if _, err := orm.OpenReadWrite(ctx, dsn, noSuchDBDSN); err == nil {
		t.Error("读池 Ping 失败应返回错误")
	}
}

// setupCommitFailTable 建一张带 DEFERRABLE INITIALLY DEFERRED 唯一约束的表：
// 重复插入不会在 INSERT 时报错，而是在 COMMIT 时才报错——用它覆盖提交失败分支。
func setupCommitFailTable(t *testing.T, db *orm.DB) {
	t.Helper()
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_cov_commitfail CASCADE`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_commitfail (
		id bigserial PRIMARY KEY,
		k integer NOT NULL,
		CONSTRAINT gj_cov_commitfail_k_uniq UNIQUE (k) DEFERRABLE INITIALLY DEFERRED
	)`)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS gj_cov_commitfail CASCADE`)
	})
}

// covCommitFail 映射 gj_cov_commitfail：k 上有延迟唯一约束，用来触发提交失败。
type covCommitFail struct {
	ID int64 `db:"pk;auto"`
	K  int
}

func (covCommitFail) TableName() string { return "gj_cov_commitfail" }

// TestTransactionCtxOptionsAndErrors 覆盖 TransactionCtx 的选项分支、开启失败与提交失败。
func TestTransactionCtxOptionsAndErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 带选项（隔离级别 + 只读）：只读事务内可以查询
	err := db.TransactionCtx(ctx, func(txctx context.Context) error {
		n, err := orm.NewQuerySet[User](db).Count(txctx)
		if err != nil {
			return err
		}
		if n != 3 {
			return errors.New("只读事务内应能查到 3 行")
		}
		return nil
	}, orm.TransactionOptions{Isolation: pgx.Serializable, ReadOnly: true})
	if err != nil {
		t.Fatalf("带选项的 TransactionCtx 失败: %v", err)
	}

	// 开启事务失败：连接池已关闭
	closed, err := orm.Open(ctx, testutil.TestDSN())
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	closed.Close()
	if err := closed.TransactionCtx(ctx, func(context.Context) error { return nil }); err == nil {
		t.Error("关闭的池开启事务应失败")
	}

	// 提交失败：延迟唯一约束在 COMMIT 时才报错
	setupCommitFailTable(t, db)
	err = db.TransactionCtx(ctx, func(txctx context.Context) error {
		// 普通 Create 会跟随 ctx 里的事务；两次插入同一个 k 不立即报错。
		if err := orm.Create(txctx, db, &covCommitFail{K: 1}); err != nil {
			return err
		}
		return orm.Create(txctx, db, &covCommitFail{K: 1})
	})
	if err == nil {
		t.Error("提交时违反延迟约束应返回错误")
	}
}

// TestTransactionOptionsAndErrors 覆盖 Transaction 的选项分支、开启失败与提交失败。
func TestTransactionOptionsAndErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 带选项（隔离级别 + 只读）
	err := db.Transaction(ctx, func(tx orm.Execer) error {
		n, err := orm.NewQuerySet[User](db).WithExec(tx).Count(ctx)
		if err != nil {
			return err
		}
		if n != 3 {
			return errors.New("只读事务内应能查到 3 行")
		}
		return nil
	}, orm.TransactionOptions{Isolation: pgx.Serializable, ReadOnly: true})
	if err != nil {
		t.Fatalf("带选项的 Transaction 失败: %v", err)
	}

	// 开启事务失败：连接池已关闭
	closed, err := orm.Open(ctx, testutil.TestDSN())
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	closed.Close()
	if err := closed.Transaction(ctx, func(orm.Execer) error { return nil }); err == nil {
		t.Error("关闭的池开启事务应失败")
	}

	// 提交失败：延迟唯一约束在 COMMIT 时才报错
	setupCommitFailTable(t, db)
	err = db.Transaction(ctx, func(tx orm.Execer) error {
		if _, err := tx.Exec(ctx, `INSERT INTO gj_cov_commitfail (k) VALUES (1)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO gj_cov_commitfail (k) VALUES (1)`)
		return err
	})
	if err == nil {
		t.Error("提交时违反延迟约束应返回错误")
	}
}

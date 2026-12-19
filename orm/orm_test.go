package orm_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

type User struct {
	ID        int64  `db:"pk;auto"`
	Name      string `db:"unique"`
	Age       int
	Email     string         `db:"null"`
	Meta      map[string]any `db:"json"`
	Score     float64
	Active    bool
	CreatedAt string `db:"column=created_at"`
}

func (User) TableName() string { return "gj_users" }

type Post struct {
	ID       int64 `db:"pk;auto"`
	Title    string
	AuthorID int64 `db:"fk=gj_users.id"`
	Views    int
}

func (Post) TableName() string { return "gj_posts" }

func setupUsers(t *testing.T) *orm.DB {
	t.Helper()
	db := testutil.OpenTestDB(t)
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_posts CASCADE`)
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_users CASCADE`)
	testutil.MustExec(t, db, `
		CREATE TABLE gj_users (
			id bigserial PRIMARY KEY,
			name text UNIQUE NOT NULL,
			age integer NOT NULL DEFAULT 0,
			email text,
			meta jsonb,
			score double precision NOT NULL DEFAULT 0,
			active boolean NOT NULL DEFAULT false,
			created_at text NOT NULL DEFAULT ''
		)`)
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_posts`)
	testutil.MustExec(t, db, `
		CREATE TABLE gj_posts (
			id bigserial PRIMARY KEY,
			title text NOT NULL,
			author_id bigint NOT NULL,
			views integer NOT NULL DEFAULT 0
		)`)
	return db
}

func seedUsers(t *testing.T, db *orm.DB) []User {
	t.Helper()
	ctx := context.Background()
	users := []User{
		{Name: "alice", Age: 30, Email: "alice@x.io", Meta: map[string]any{"role": "admin", "n": 1}, Score: 9.5, Active: true},
		{Name: "bob", Age: 25, Meta: map[string]any{"role": "user"}, Score: 7.0, Active: false},
		{Name: "carol", Age: 35, Email: "carol@x.io", Score: 8.2, Active: true},
	}
	for i := range users {
		if err := orm.Create(ctx, db, &users[i]); err != nil {
			t.Fatalf("种子数据插入失败: %v", err)
		}
	}
	return users
}

func TestCreateAndGetByPK(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	users := seedUsers(t, db)
	if users[0].ID == 0 {
		t.Fatal("Create 应回填自增主键")
	}
	got, err := orm.GetByPK[User](ctx, db, users[0].ID)
	if err != nil {
		t.Fatalf("GetByPK 失败: %v", err)
	}
	if got.Name != "alice" || got.Age != 30 || got.Email != "alice@x.io" || !got.Active {
		t.Errorf("读回的值不对: %+v", got)
	}
	// JSONB 往返
	if got.Meta == nil || got.Meta["role"] != "admin" {
		t.Errorf("JSON 字段往返失败: %#v", got.Meta)
	}
	if _, err := orm.GetByPK[User](ctx, db, int64(999999)); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("不存在的主键应返回 ErrNotFound，得到 %v", err)
	}
}

func TestSaveUpdateAndDelete(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	users := seedUsers(t, db)

	u := users[0]
	u.Age = 31
	u.Email = ""
	u.Meta = map[string]any{"role": "super"}
	if err := orm.Save(ctx, db, &u); err != nil {
		t.Fatalf("Save 更新失败: %v", err)
	}
	got, _ := orm.GetByPK[User](ctx, db, u.ID)
	if got.Age != 31 || got.Meta["role"] != "super" {
		t.Errorf("更新未生效: %+v", got)
	}
	// 可空字段空串写入为 NULL
	var isNull bool
	if err := db.Pool.QueryRow(ctx, `SELECT email IS NULL FROM gj_users WHERE id=$1`, u.ID).Scan(&isNull); err != nil {
		t.Fatal(err)
	}
	if !isNull {
		t.Errorf("空的可空字段应存为 NULL")
	}

	ok, err := orm.Delete(ctx, db, &u)
	if err != nil || !ok {
		t.Fatalf("Delete 失败: ok=%v err=%v", ok, err)
	}
	if _, err := orm.GetByPK[User](ctx, db, u.ID); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("删除后应 ErrNotFound, 得到 %v", err)
	}
}

func TestQuerySetFilters(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// 等值
	list, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "bob")).All(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "bob" {
		t.Fatalf("等值过滤失败: %v %+v", err, list)
	}
	// 比较
	list, _ = orm.NewQuerySet[User](db).Filter(orm.New("age", ">=", 30)).OrderBy("age").All(ctx)
	if len(list) != 2 || list[0].Name != "alice" {
		t.Errorf("age>=30 过滤/排序失败: %+v", list)
	}
	// OR + AND 组合
	q := orm.New("name", "=", "alice").Or(orm.New("name", "=", "carol")).And(orm.New("active", "=", true))
	list, _ = orm.NewQuerySet[User](db).Filter(q).OrderBy("name").All(ctx)
	if len(list) != 2 {
		t.Errorf("组合条件失败: %+v", list)
	}
	// Exclude
	list, _ = orm.NewQuerySet[User](db).Exclude(orm.New("active", "=", true)).All(ctx)
	if len(list) != 1 || list[0].Name != "bob" {
		t.Errorf("Exclude 失败: %+v", list)
	}
	// IN
	list, _ = orm.NewQuerySet[User](db).Filter(orm.New("name", "IN", []string{"alice", "carol"})).All(ctx)
	if len(list) != 2 {
		t.Errorf("IN 失败: %+v", list)
	}
	// IS NULL
	list, _ = orm.NewQuerySet[User](db).Filter(orm.New("email", "IS NULL", nil)).All(ctx)
	if len(list) != 1 || list[0].Name != "bob" {
		t.Errorf("IS NULL 失败: %+v", list)
	}
	// LIKE
	list, _ = orm.NewQuerySet[User](db).Filter(orm.New("email", "LIKE", "%@x.io")).All(ctx)
	if len(list) != 2 {
		t.Errorf("LIKE 失败: %+v", list)
	}
	// 降序 + Limit / Offset
	list, _ = orm.NewQuerySet[User](db).OrderBy("-age").Limit(2).All(ctx)
	if len(list) != 2 || list[0].Name != "carol" {
		t.Errorf("降序/limit 失败: %+v", list)
	}
	list, _ = orm.NewQuerySet[User](db).OrderBy("age").Offset(1).Limit(1).All(ctx)
	if len(list) != 1 || list[0].Name != "alice" {
		t.Errorf("offset 失败: %+v", list)
	}
	// Count / Exists / Get
	n, _ := orm.NewQuerySet[User](db).Count(ctx)
	if n != 3 {
		t.Errorf("Count = %d, want 3", n)
	}
	ok, _ := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "nobody")).Exists(ctx)
	if ok {
		t.Error("Exists 应为 false")
	}
	if _, err := orm.NewQuerySet[User](db).Get(ctx); !errors.Is(err, orm.ErrMultipleObjects) {
		t.Errorf("Get 多行应返回 ErrMultipleObjects，得到 %v", err)
	}
	one, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "bob")).Get(ctx)
	if err != nil || one.Name != "bob" {
		t.Errorf("Get 单行失败: %v %+v", err, one)
	}
}

func TestQuerySetJSONContains(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	list, err := orm.NewQuerySet[User](db).Filter(orm.New("meta", "CONTAINS", `{"role":"admin"}`)).All(ctx)
	if err != nil {
		t.Fatalf("CONTAINS 查询失败: %v", err)
	}
	if len(list) != 1 || list[0].Name != "alice" {
		t.Errorf("JSONB @> 过滤失败: %+v", list)
	}
}

func TestAggregate(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	res, err := orm.NewQuerySet[User](db).Aggregate(ctx, map[string]string{
		"n":   "COUNT(*)",
		"sum": "SUM(age)",
		"max": "MAX(age)",
		"avg": "AVG(score)",
	})
	if err != nil {
		t.Fatalf("Aggregate 失败: %v", err)
	}
	if res.Int64("n") != 3 || res.Int64("sum") != 90 || res.Int64("max") != 35 {
		t.Errorf("聚合结果不对: %+v", res)
	}
	if got := res.Float64("avg"); got < 8.2 || got > 8.3 {
		t.Errorf("avg = %v", got)
	}
}

// TestAggregateBigintSum 是回归测试：PG 对 SUM(bigint) 返回 numeric，
// pgx 扫成 pgtype.Numeric（不是 int64），此前 Int64() 的类型断言漏了它，
// 导致 SUM(bigint) 静默返回 0（demo 暴露：total=0 而实际 230）。
func TestAggregateBigintSum(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	// bigint 列验证：PG 的 SUM(bigint) 返回 numeric（pgtype.Numeric），不是 int64。
	type BigUser struct {
		ID     int64 `db:"pk;auto"`
		Amount int64
	}
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS big_users`)
	testutil.MustExec(t, db, `CREATE TABLE big_users (id bigserial PRIMARY KEY, amount bigint NOT NULL DEFAULT 0)`)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS big_users`) })
	for _, amt := range []int64{100, 80, 50} {
		u := &BigUser{Amount: amt}
		if err := orm.Create(ctx, db, u); err != nil {
			t.Fatalf("创建 BigUser 失败: %v", err)
		}
	}
	res, err := orm.NewQuerySet[BigUser](db).Aggregate(ctx, map[string]string{
		"total": "SUM(amount)",
		"n":     "COUNT(*)",
	})
	if err != nil {
		t.Fatalf("Aggregate 失败: %v", err)
	}
	if got := res.Int64("total"); got != 230 {
		t.Errorf("SUM(bigint) total = %d, want 230", got)
	}
	if got := res.Float64("total"); got != 230 {
		t.Errorf("Float64(SUM(bigint)) = %v, want 230", got)
	}
	if got := res.Int64("n"); got != 3 {
		t.Errorf("COUNT(*) = %d, want 3", got)
	}
}

func TestTransactionCommitAndRollback(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	// commit
	err := db.Transaction(ctx, func(tx orm.Execer) error {
		u := &User{Name: "tx-commit", Age: 20}
		return orm.CreateWith(ctx, tx, u)
	})
	if err != nil {
		t.Fatalf("事务提交失败: %v", err)
	}
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "tx-commit")).Get(ctx); err != nil {
		t.Errorf("提交后应该能查到: %v", err)
	}

	// rollback
	boom := errors.New("boom")
	err = db.Transaction(ctx, func(tx orm.Execer) error {
		u := &User{Name: "tx-rollback", Age: 21}
		if err := orm.CreateWith(ctx, tx, u); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("事务应返回原始错误，得到 %v", err)
	}
	if _, err := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "tx-rollback")).Get(ctx); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("回滚后不应查到，得到 %v", err)
	}
}

func TestSelectForUpdateInTx(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	var updated int
	err := db.Transaction(ctx, func(tx orm.Execer) error {
		u, err := orm.NewQuerySet[User](db).WithExec(tx).SelectForUpdate().
			Filter(orm.New("name", "=", "alice")).Get(ctx)
		if err != nil {
			return err
		}
		u.Age = 99
		if err := orm.SaveWith(ctx, tx, u); err != nil {
			return err
		}
		updated = u.Age
		return nil
	})
	if err != nil || updated != 99 {
		t.Fatalf("行锁更新失败: err=%v updated=%d", err, updated)
	}
	got, _ := orm.NewQuerySet[User](db).Filter(orm.New("name", "=", "alice")).Get(ctx)
	if got.Age != 99 {
		t.Errorf("更新未持久化: %+v", got)
	}
}

func TestWithExecQueryInTx(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	err := db.Transaction(ctx, func(tx orm.Execer) error {
		n, err := orm.NewQuerySet[User](db).WithExec(tx).Count(ctx)
		if err != nil {
			return err
		}
		if n != 3 {
			return fmt.Errorf("事务内 count = %d, want 3", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreateFKAndPosts(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	users := seedUsers(t, db)

	posts := []Post{
		{Title: "p1", AuthorID: users[0].ID, Views: 10},
		{Title: "p2", AuthorID: users[0].ID, Views: 20},
		{Title: "p3", AuthorID: users[1].ID, Views: 5},
	}
	for i := range posts {
		if err := orm.Create(ctx, db, &posts[i]); err != nil {
			t.Fatalf("创建 post 失败: %v", err)
		}
	}
	// 按 FK 过滤
	n, err := orm.NewQuerySet[Post](db).Filter(orm.New("author_id", "=", users[0].ID)).Count(ctx)
	if err != nil || n != 2 {
		t.Errorf("FK 过滤失败: n=%d err=%v", n, err)
	}
	// 聚合
	res, err := orm.NewQuerySet[Post](db).Filter(orm.New("author_id", "=", users[0].ID)).
		Aggregate(ctx, map[string]string{"v": "SUM(views)"})
	if err != nil || res.Int64("v") != 30 {
		t.Errorf("FK 聚合失败: %v", res)
	}
}

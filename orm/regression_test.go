package orm_test

import (
	"context"
	"sync"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// TestConcurrentNewQuerySet 是复核盲区 1：DB.Register/Models 并发安全。
// 未加锁时 -race 下多 goroutine 同时 NewQuerySet 会报 concurrent map read/write。
func TestConcurrentNewQuerySet(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 每次 NewQuerySet 都会 db.Register（写注册表），同时 Models() 会读。
			for j := 0; j < 20; j++ {
				if _, err := orm.NewQuerySet[User](db).Count(ctx); err != nil {
					errs <- err
					return
				}
				if _, err := orm.NewQuerySet[Post](db).Limit(1).All(ctx); err != nil {
					errs <- err
					return
				}
				_ = db.Models()
				_ = db.MetaByTable("gj_users")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发查询出错: %v", err)
	}
	if len(db.Models()) < 2 {
		t.Errorf("Models() 应至少注册 2 个模型，得到 %d", len(db.Models()))
	}
	// Models 返回副本：改返回值不应影响内部状态。
	ms := db.Models()
	ms[0] = nil
	if db.Models()[0] == nil {
		t.Error("Models() 应返回副本，外部修改不应影响注册表")
	}
}

// jsonPtrUser 用于 *string JSONB 往返测试（复核盲区 2）。
type jsonPtrUser struct {
	ID      int64   `db:"pk;auto"`
	Name    string  `db:"unique"`
	Payload *string `db:"column=payload;json;null"`
}

func (jsonPtrUser) TableName() string { return "gj_jsonptr_users" }

// TestJSONPtrStringRoundTrip 是复核盲区 2：*string 的 JSONB 字段往返。
// pgx 对 Go string 原样写入 JSONB 列，不 marshal 会导致写 `abc` 报 22P02；
// 修复后统一 json.Marshal → 存 `"abc"`（带引号的 JSON 字符串），读回 *string。
func TestJSONPtrStringRoundTrip(t *testing.T) {
	db := testutil.OpenTestDB(t)
	ctx := context.Background()
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_jsonptr_users CASCADE`)
	testutil.MustExec(t, db, `CREATE TABLE gj_jsonptr_users (
		id bigserial PRIMARY KEY,
		name text UNIQUE NOT NULL,
		payload jsonb
	)`)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS gj_jsonptr_users`)
	})

	// 写一个普通字符串（修复前写这里会因 22P02 失败）
	s := "abc"
	if err := orm.Create(ctx, db, &jsonPtrUser{Name: "p1", Payload: &s}); err != nil {
		t.Fatalf("Create 带 *string JSONB 失败: %v", err)
	}
	got, err := orm.NewQuerySet[jsonPtrUser](db).Filter(orm.New("name", "=", "p1")).Get(ctx)
	if err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if got.Payload == nil || *got.Payload != "abc" {
		t.Errorf("Payload 往返 = %v, want \"abc\"", got.Payload)
	}

	// nil 指针 → SQL NULL（不是 JSON null）
	if err := orm.Create(ctx, db, &jsonPtrUser{Name: "p2", Payload: nil}); err != nil {
		t.Fatalf("Create 带 nil *string 失败: %v", err)
	}
	var isNull bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT payload IS NULL FROM gj_jsonptr_users WHERE name = 'p2'`).Scan(&isNull); err != nil {
		t.Fatal(err)
	}
	if !isNull {
		t.Error("nil *string 应存 SQL NULL，实际不是")
	}
}

// jsonNullMapUser 用于 db:"json;null" 的 nil map → SQL NULL 测试。
type jsonNullMapUser struct {
	ID   int64          `db:"pk;auto"`
	Name string         `db:"unique"`
	Data map[string]any `db:"column=data;json;null"`
}

func (jsonNullMapUser) TableName() string { return "gj_jsonnull_users" }

// TestJSONNullMapStoresSQLNull 验证 db:"json;null" 的 nil map 存 SQL NULL 而非 JSON null。
func TestJSONNullMapStoresSQLNull(t *testing.T) {
	db := testutil.OpenTestDB(t)
	ctx := context.Background()
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_jsonnull_users CASCADE`)
	testutil.MustExec(t, db, `CREATE TABLE gj_jsonnull_users (
		id bigserial PRIMARY KEY,
		name text UNIQUE NOT NULL,
		data jsonb
	)`)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS gj_jsonnull_users`)
	})

	if err := orm.Create(ctx, db, &jsonNullMapUser{Name: "nil-map", Data: nil}); err != nil {
		t.Fatalf("Create nil map 失败: %v", err)
	}
	n, err := orm.NewQuerySet[jsonNullMapUser](db).Filter(orm.New("data", "IS NULL", nil)).Count(ctx)
	if err != nil {
		t.Fatalf("IS NULL 查询失败: %v", err)
	}
	if n != 1 {
		t.Errorf("nil map 应存 SQL NULL（IS NULL 查到 1 行），实际 %d", n)
	}

	// 非 nil map 正常存 JSONB
	if err := orm.Create(ctx, db, &jsonNullMapUser{Name: "has-map", Data: map[string]any{"k": "v"}}); err != nil {
		t.Fatalf("Create 非 nil map 失败: %v", err)
	}
	got, err := orm.NewQuerySet[jsonNullMapUser](db).Filter(orm.New("name", "=", "has-map")).Get(ctx)
	if err != nil || got.Data["k"] != "v" {
		t.Errorf("非 nil map 往返失败: %v %+v", err, got)
	}
}

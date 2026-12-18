package orm_test

import (
	"context"
	"encoding/json"
	"testing"

	"godjango/orm"
	"godjango/testutil"
)

// BenchmarkMetaOf 测反射元数据的读取成本（有缓存，应接近零分配）。
func BenchmarkMetaOf(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = orm.MetaOf[User]()
	}
}

// BenchmarkJSONMarshal 测模型 JSON 序列化（对应 Django 的 JSONRenderer 成本）。
func BenchmarkJSONMarshal(b *testing.B) {
	u := User{ID: 1, Name: "alice", Age: 30, Email: "a@x.io", Meta: map[string]any{"role": "admin"}, Score: 9.5, Active: true}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := json.Marshal(u); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkQuerySetFilter 测带过滤条件的查询（连 godjango_test；库不可用时跳过）。
func BenchmarkQuerySetFilter(b *testing.B) {
	db := testutil.OpenTestDB(b)
	testutil.MustExec(b, db, `DROP TABLE IF EXISTS gj_bench_users CASCADE`)
	testutil.MustExec(b, db, `CREATE TABLE gj_bench_users (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL, age int NOT NULL DEFAULT 0,
		email text, meta jsonb, score double precision NOT NULL DEFAULT 0,
		active boolean NOT NULL DEFAULT false, created_at text NOT NULL DEFAULT '')`)
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		u := &User{Name: "b" + string(rune('a'+i)), Age: 20 + i, Active: i%2 == 0}
		if err := orm.Create(ctx, db, u); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		items, err := orm.NewQuerySet[User](db).Filter(orm.New("active", "=", true)).OrderBy("-age").Limit(5).All(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(items) == 0 {
			b.Fatal("空的查询结果")
		}
	}
}

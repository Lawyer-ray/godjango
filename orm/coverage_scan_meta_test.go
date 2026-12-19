package orm_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// covTagModel 覆盖 buildMeta 的各类 tag 分支：index / default= / fk=<表>（未写列）/
// 空 tag 片段 / 未导出字段。
type covTagModel struct {
	ID      int64  `db:"pk;;auto"` // 中间的空片段应被忽略
	Name    string `db:"index"`
	Status  int    `db:"default=1"`
	OwnerID int64  `db:"fk=gj_users"`
	hidden  string // 未导出字段不参与映射
}

func TestBuildMetaTagVariants(t *testing.T) {
	m, err := orm.MetaOfType(reflect.TypeOf(covTagModel{}))
	if err != nil {
		t.Fatalf("MetaOfType 失败: %v", err)
	}
	if f := m.FieldByGoName("ID"); f == nil || !f.PK || !f.Auto {
		t.Errorf("pk;auto 解析失败: %+v", f)
	}
	if f := m.FieldByGoName("Name"); f == nil || !f.Index {
		t.Errorf("index tag 未生效: %+v", f)
	}
	if f := m.FieldByGoName("Status"); f == nil || !f.HasDefault || f.Default != "1" {
		t.Errorf("default= tag 未生效: %+v", f)
	}
	if f := m.FieldByGoName("OwnerID"); f == nil || f.Kind != orm.KindFK || f.FKTable != "gj_users" || f.FKColumn != "id" {
		t.Errorf("fk=<表> 应回退到 id 列: %+v", f)
	}
	if m.FieldByGoName("hidden") != nil {
		t.Error("未导出字段不应出现在元数据里")
	}
}

// covNoPersistFields 所有字段都不可持久化 → buildMeta 应报错。
type covNoPersistFields struct {
	Skip   string `db:"-"`
	hidden string
}

func TestBuildMetaErrors(t *testing.T) {
	// 非 struct
	if _, err := orm.MetaOfType(reflect.TypeOf(42)); err == nil {
		t.Error("非 struct 类型应报错")
	}
	// 没有任何可持久化字段
	if _, err := orm.MetaOfType(reflect.TypeOf(covNoPersistFields{})); err == nil {
		t.Error("没有可持久化字段应报错")
	}
	// MetaOf 在元数据非法时 panic，错误信息应说明原因
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("MetaOf 对非法模型应 panic")
		}
		err, ok := r.(error)
		if !ok || !strings.Contains(err.Error(), "struct") {
			t.Errorf("panic 值应是说明 struct 要求的错误，得到 %v", r)
		}
	}()
	_ = orm.MetaOf[int]()
}

// TestMetaOfPointerType 覆盖 MetaOfType 的指针类型处理：*T 与 T 得到同一份元数据。
func TestMetaOfPointerType(t *testing.T) {
	byValue := orm.MetaOf[User]()
	byPtr := orm.MetaOf[*User]()
	if byPtr != byValue {
		t.Errorf("*User 应复用 User 的元数据缓存: %p vs %p", byPtr, byValue)
	}
	if _, err := orm.MetaOfType(reflect.TypeOf(&covTagModel{})); err != nil {
		t.Errorf("指针类型 MetaOfType 失败: %v", err)
	}
}

// TestQuoteIdent 覆盖 QuoteIdent 的导出包装与内部双引号转义。
func TestQuoteIdent(t *testing.T) {
	cases := map[string]string{
		"id":         `"id"`,
		"users":      `"users"`,
		`we"ird`:     `"we""ird"`,
		`a""b`:       `"a""""b"`,
		`select *`:   `"select *"`,
		`表名`:         `"表名"`,
		"":           `""`,
		"with_引号\"x": `"with_引号""x"`,
	}
	for in, want := range cases {
		if got := orm.QuoteIdent(in); got != want {
			t.Errorf("QuoteIdent(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestScanNullIntoNonNullableField 覆盖扫描失败分支：表里某列是 NULL，
// 而模型字段没标 null → 扫描报错（扫全表 / 投影 / 按主键三种入口）。
func TestScanNullIntoNonNullableField(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovModelTables(t, db)

	var id int64
	if err := db.Pool.QueryRow(ctx,
		`INSERT INTO gj_cov_nullrows (name) VALUES (NULL) RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("插入 NULL 行失败: %v", err)
	}

	if _, err := orm.NewQuerySet[covNullRow](db).All(ctx); err == nil {
		t.Error("扫到 NULL 进非空字段应报错（All）")
	}
	if _, err := orm.NewQuerySet[covNullRow](db).Only("name").All(ctx); err == nil {
		t.Error("扫到 NULL 进非空字段应报错（Only 投影）")
	}
	if _, err := orm.GetByPK[covNullRow](ctx, db, id); err == nil {
		t.Error("扫到 NULL 进非空字段应报错（GetByPK）")
	}
}

package orm_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// ghostAutoPK / ghostManualPK / ghostGhostOnlyPK 指向从不存在的表，
// 用来覆盖「数据库报错」的分支。
type ghostAutoPK struct {
	ID   int64 `db:"pk;auto"`
	Name string
}

func (ghostAutoPK) TableName() string { return "gj_cov_ghost_auto" }

type ghostManualPK struct {
	ID   int64 `db:"pk"`
	Name string
}

func (ghostManualPK) TableName() string { return "gj_cov_ghost_manual" }

type ghostOnlyPK struct {
	ID int64 `db:"pk;auto"`
}

func (ghostOnlyPK) TableName() string { return "gj_cov_ghost_onlypk" }

// covOnlyPK 映射真实表 gj_cov_onlypk：只有主键列，插入走 DEFAULT VALUES，
// 更新退化成「检查该行是否存在」。
type covOnlyPK struct {
	ID int64 `db:"pk;auto"`
}

func (covOnlyPK) TableName() string { return "gj_cov_onlypk" }

// covUintPK 用无符号主键，验证 setPK 的 SetUint 分支。
type covUintPK struct {
	ID   uint64 `db:"pk;auto"`
	Name string
}

func (covUintPK) TableName() string { return "gj_cov_uintpk" }

// covStamp 带 auto_now_add / auto_now 时间列。
type covStamp struct {
	ID        int64     `db:"pk;auto"`
	Name      string    `db:"unique"`
	CreatedAt time.Time `db:"auto_now_add;column=created_at"`
	UpdatedAt time.Time `db:"auto_now;column=updated_at"`
}

func (covStamp) TableName() string { return "gj_cov_stamps" }

// covBadJSON 的 chan 字段无法 JSON 序列化，插入与更新都会在 fieldToDB 处失败。
type covBadJSON struct {
	ID   int64    `db:"pk;auto"`
	Data chan int `db:"json"`
}

func (covBadJSON) TableName() string { return "gj_cov_badjson" }

// covJSONNil 的 JSON 字段不可空：nil 指针与 nil 接口都应写入 SQL NULL。
type covJSONNil struct {
	ID      int64   `db:"pk;auto"`
	Name    string  `db:"unique"`
	Payload *string `db:"json"`
	Data    any     `db:"column=data;json"`
}

func (covJSONNil) TableName() string { return "gj_cov_jsonnil" }

// covNullRow 的非空字段在表里允许 NULL，用于制造扫描失败。
// 多一个字段，使 Only("name") 成为严格子集，从而走 scanRowsFields 分支。
type covNullRow struct {
	ID    int64 `db:"pk;auto"`
	Name  string
	Extra string
}

func (covNullRow) TableName() string { return "gj_cov_nullrows" }

func setupCovModelTables(t *testing.T, db *orm.DB) {
	t.Helper()
	tables := []string{
		"gj_cov_onlypk", "gj_cov_uintpk", "gj_cov_stamps",
		"gj_cov_jsonnil", "gj_cov_nullrows",
	}
	for _, tbl := range tables {
		testutil.MustExec(t, db, `DROP TABLE IF EXISTS `+tbl+` CASCADE`)
	}
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_onlypk (id bigserial PRIMARY KEY)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_uintpk (
		id bigserial PRIMARY KEY, name text NOT NULL DEFAULT '')`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_stamps (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL,
		created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_jsonnil (
		id bigserial PRIMARY KEY, name text UNIQUE NOT NULL,
		payload jsonb, data jsonb)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_cov_nullrows (
		id bigserial PRIMARY KEY, name text, extra text)`)
	t.Cleanup(func() {
		for _, tbl := range tables {
			_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+tbl+` CASCADE`)
		}
	})
}

// TestInsertAutoNowAndDefaultValues 覆盖 auto_now_add/auto_now 回填、只有自增列的 DEFAULT VALUES、
// 以及无符号主键回填。
func TestInsertAutoNowAndDefaultValues(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovModelTables(t, db)

	// auto_now_add + auto_now 在插入时填当前时间
	st := &covStamp{Name: "s1"}
	if err := orm.Create(ctx, db, st); err != nil {
		t.Fatalf("Create covStamp 失败: %v", err)
	}
	if st.CreatedAt.IsZero() || st.UpdatedAt.IsZero() {
		t.Errorf("auto_now_add / auto_now 应回填时间: %+v", st)
	}
	created := st.CreatedAt

	// 只有自增主键的模型：INSERT ... DEFAULT VALUES RETURNING id
	only := &covOnlyPK{}
	if err := orm.Create(ctx, db, only); err != nil {
		t.Fatalf("Create covOnlyPK 失败: %v", err)
	}
	if only.ID == 0 {
		t.Error("covOnlyPK 应回填自增主键")
	}

	// 无符号主键：setPK 走 SetUint
	up := &covUintPK{Name: "u1"}
	if err := orm.Create(ctx, db, up); err != nil {
		t.Fatalf("Create covUintPK 失败: %v", err)
	}
	if up.ID == 0 {
		t.Error("uint64 主键应回填非零值")
	}

	// 更新时 auto_now 再次刷新，auto_now_add 保持不变
	st.UpdatedAt = time.Time{}
	if err := orm.Save(ctx, db, st); err != nil {
		t.Fatalf("Save covStamp 失败: %v", err)
	}
	got, err := orm.GetByPK[covStamp](ctx, db, st.ID)
	if err != nil {
		t.Fatalf("GetByPK covStamp 失败: %v", err)
	}
	if got.UpdatedAt.IsZero() {
		t.Error("更新应刷新 auto_now 字段")
	}
	// PG 的 timestamptz 精度是微秒，Go 侧是纳秒，故按微秒比较。
	if got.CreatedAt.UnixMicro() != created.UnixMicro() {
		t.Errorf("auto_now_add 字段不应被改动: got=%v want=%v", got.CreatedAt, created)
	}
}

// TestInsertErrors 覆盖插入的错误分支：JSON 序列化失败、自增与非自增主键的 SQL 失败。
func TestInsertErrors(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()

	// fieldToDB 失败（JSON 无法序列化）——在建表之前就返回
	if err := orm.Create(ctx, db, &covBadJSON{Data: make(chan int)}); err == nil {
		t.Error("chan 字段 JSON 序列化应失败")
	}
	// 自增主键：QueryRow/Scan 报「表不存在」
	if err := orm.Create(ctx, db, &ghostAutoPK{Name: "x"}); err == nil {
		t.Error("表不存在时 Create 应失败")
	}
	// 非自增主键：Exec 报「表不存在」
	if err := orm.Create(ctx, db, &ghostManualPK{ID: 1, Name: "x"}); err == nil {
		t.Error("表不存在时 Create（非自增主键）应失败")
	}
	// CreateWith 的两条同类路径
	if err := orm.CreateWith(ctx, db.Pool, &ghostAutoPK{Name: "x"}); err == nil {
		t.Error("CreateWith 表不存在应失败")
	}
	// 非 struct 模型：MetaOfType 报错
	var n int
	if err := orm.Create(ctx, db, &n); err == nil {
		t.Error("非 struct 模型 Create 应报错")
	}
	if err := orm.CreateWith(ctx, db.Pool, &n); err == nil {
		t.Error("非 struct 模型 CreateWith 应报错")
	}
}

// TestUpdateModelBranches 覆盖 updateModel 的各个分支：
// 只有主键列的 EXISTS 检查（命中/未命中/出错）、JSON 失败、Exec 失败。
func TestUpdateModelBranches(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovModelTables(t, db)

	// 只有主键列：行存在 → ok
	only := &covOnlyPK{}
	if err := orm.Create(ctx, db, only); err != nil {
		t.Fatal(err)
	}
	if err := orm.Save(ctx, db, only); err != nil {
		t.Errorf("只有主键列的模型 Save 已存在行应成功: %v", err)
	}
	// 只有主键列：行不存在 → ErrNotFound
	missing := &covOnlyPK{ID: 987654}
	if err := orm.Save(ctx, db, missing); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("已不存在的主键 Save 应返回 ErrNotFound，得到 %v", err)
	}
	// 只有主键列：EXISTS 查询本身失败（表不存在）
	if err := orm.Save(ctx, db, &ghostOnlyPK{ID: 1}); err == nil {
		t.Error("表不存在时只有主键列的 Save 应报错")
	}

	// fieldToDB 失败（更新路径）
	if err := orm.Save(ctx, db, &covBadJSON{ID: 1, Data: make(chan int)}); err == nil {
		t.Error("更新时 JSON 序列化失败应报错")
	}
	// Exec 失败（更新路径，非自增主键模型）
	if err := orm.Save(ctx, db, &ghostManualPK{ID: 1, Name: "x"}); err == nil {
		t.Error("表不存在时 Save 更新应报错")
	}
}

// TestSaveInsertAndNotFound 覆盖 Save/SaveWith 的插入分支、未命中分支与非 struct 模型。
func TestSaveInsertAndNotFound(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	// Save 主键为 0 → 插入
	u := &User{Name: "save-new", Age: 7}
	if err := orm.Save(ctx, db, u); err != nil {
		t.Fatalf("Save 插入失败: %v", err)
	}
	if u.ID == 0 {
		t.Error("Save 插入应回填主键")
	}
	// SaveWith 主键为 0 → 插入
	u2 := &User{Name: "savewith-new", Age: 8}
	if err := orm.SaveWith(ctx, db.Pool, u2); err != nil {
		t.Fatalf("SaveWith 插入失败: %v", err)
	}
	if u2.ID == 0 {
		t.Error("SaveWith 插入应回填主键")
	}
	// Save 更新不存在的行 → ErrNotFound
	if err := orm.Save(ctx, db, &User{ID: 987654, Name: "ghost"}); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("Save 不存在的行应返回 ErrNotFound，得到 %v", err)
	}
	// SaveWith 更新不存在的行 → ErrNotFound
	if err := orm.SaveWith(ctx, db.Pool, &User{ID: 987654, Name: "ghost"}); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("SaveWith 不存在的行应返回 ErrNotFound，得到 %v", err)
	}
	// SaveWith 更新报错（表不存在）
	if err := orm.SaveWith(ctx, db.Pool, &ghostManualPK{ID: 1, Name: "x"}); err == nil {
		t.Error("SaveWith 更新表不存在应报错")
	}
	// Save / SaveWith 插入报错（表不存在）
	if err := orm.Save(ctx, db, &ghostAutoPK{Name: "x"}); err == nil {
		t.Error("Save 插入表不存在应报错")
	}
	if err := orm.SaveWith(ctx, db.Pool, &ghostAutoPK{Name: "x"}); err == nil {
		t.Error("SaveWith 插入表不存在应报错")
	}
	// SaveWith 更新已存在的行（成功路径）
	u2.Age = 9
	if err := orm.SaveWith(ctx, db.Pool, u2); err != nil {
		t.Errorf("SaveWith 更新失败: %v", err)
	}
	got2, err := orm.GetByPK[User](ctx, db, u2.ID)
	if err != nil || got2.Age != 9 {
		t.Errorf("SaveWith 更新未生效: %v %+v", err, got2)
	}
	// 非 struct 模型
	var n int
	if err := orm.Save(ctx, db, &n); err == nil {
		t.Error("非 struct 模型 Save 应报错")
	}
	if err := orm.SaveWith(ctx, db.Pool, &n); err == nil {
		t.Error("非 struct 模型 SaveWith 应报错")
	}
}

// TestDeleteAndGetByPKErrorBranches 覆盖 Delete / DeleteByPK / GetByPK / GetByPKWith 的错误分支。
func TestDeleteAndGetByPKErrorBranches(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	seedUsers(t, db)

	var n int
	// 非 struct 模型
	if _, err := orm.Delete(ctx, db, &n); err == nil {
		t.Error("非 struct 模型 Delete 应报错")
	}
	if _, err := orm.DeleteByPK[bool](ctx, db, 1); err == nil {
		t.Error("非 struct 模型 DeleteByPK 应报错")
	}
	if _, err := orm.GetByPK[int](ctx, db, 1); err == nil {
		t.Error("非 struct 模型 GetByPK 应报错")
	}
	if _, err := orm.GetByPKWith[int](ctx, db.Pool, 1); err == nil {
		t.Error("非 struct 模型 GetByPKWith 应报错")
	}
	// 表不存在 → deleteModel / queryRowContext 的 SQL 错误
	if _, err := orm.Delete(ctx, db, &ghostAutoPK{ID: 1}); err == nil {
		t.Error("表不存在时 Delete 应报错")
	}
	if _, err := orm.DeleteByPK[ghostAutoPK](ctx, db, 1); err == nil {
		t.Error("表不存在时 DeleteByPK 应报错")
	}
	if _, err := orm.GetByPK[ghostAutoPK](ctx, db, 1); err == nil {
		t.Error("表不存在时 GetByPK 应报错")
	}
	if _, err := orm.GetByPKWith[ghostAutoPK](ctx, db.Pool, 1); err == nil {
		t.Error("表不存在时 GetByPKWith 应报错")
	}

	// GetByPKWith 正常路径 + 未命中
	users, err := orm.NewQuerySet[User](db).OrderBy("id").All(ctx)
	if err != nil || len(users) == 0 {
		t.Fatalf("查询用户失败: %v", err)
	}
	got, err := orm.GetByPKWith[User](ctx, db.Pool, users[0].ID)
	if err != nil || got.Name != users[0].Name {
		t.Errorf("GetByPKWith 失败: %v %+v", err, got)
	}
	if _, err := orm.GetByPKWith[User](ctx, db.Pool, 987654); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("GetByPKWith 未命中应返回 ErrNotFound，得到 %v", err)
	}
	// DeleteByPK 删除不存在的行 → (false, nil)
	if ok, err := orm.DeleteByPK[User](ctx, db, 987654); err != nil || ok {
		t.Errorf("DeleteByPK 未命中应返回 (false, nil)，得到 (%v, %v)", ok, err)
	}
	// DeleteByPK 删除存在的行 → (true, nil)
	if ok, err := orm.DeleteByPK[User](ctx, db, users[len(users)-1].ID); err != nil || !ok {
		t.Errorf("DeleteByPK 命中应返回 (true, nil)，得到 (%v, %v)", ok, err)
	}
}

// TestJSONNilValuesStoreSQLNull 覆盖 jsonValue 的 nil 指针与 nil 接口分支：
// 不可空的 JSON 字段写 nil 时仍应落成 SQL NULL。
func TestJSONNilValuesStoreSQLNull(t *testing.T) {
	db := setupUsers(t)
	ctx := context.Background()
	setupCovModelTables(t, db)

	if err := orm.Create(ctx, db, &covJSONNil{Name: "nil-both"}); err != nil {
		t.Fatalf("Create covJSONNil 失败: %v", err)
	}
	var payloadNull, dataNull bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT payload IS NULL, data IS NULL FROM gj_cov_jsonnil WHERE name = 'nil-both'`).
		Scan(&payloadNull, &dataNull); err != nil {
		t.Fatal(err)
	}
	if !payloadNull || !dataNull {
		t.Errorf("nil 指针/nil 接口应存 SQL NULL: payloadNull=%v dataNull=%v", payloadNull, dataNull)
	}
}

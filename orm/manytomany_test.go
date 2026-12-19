package orm_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// m2mOwner / m2mTag 是 ManyToMany 测试专用模型（表 gj_m2m_owners / gj_m2m_tags）。
// 中间表 gj_m2m_owners_tags 由 EnsureM2MTable 建。
type m2mOwner struct {
	ID   int64  `db:"pk;auto"`
	Name string `db:"unique"`
}

func (m2mOwner) TableName() string { return "gj_m2m_owners" }

type m2mTag struct {
	ID    int64  `db:"pk;auto"`
	Label string `db:"unique"`
}

func (m2mTag) TableName() string { return "gj_m2m_tags" }

const (
	m2mTable     = "gj_m2m_owners_tags"
	m2mOwnerCol  = "owner_id"
	m2mTargetCol = "tag_id"
)

// setupM2M 建 owner/target/中间表并灌入 3 个 owner、4 个 tag。
func setupM2M(t *testing.T) (*orm.DB, *orm.ManyToMany[m2mOwner, m2mTag], []m2mOwner, []m2mTag) {
	t.Helper()
	db := testutil.OpenTestDB(t)
	testutil.ResetTables(t, db, m2mTable, "gj_m2m_owners", "gj_m2m_tags")
	testutil.MustExec(t, db, `CREATE TABLE gj_m2m_owners (
		id bigserial PRIMARY KEY,
		name text UNIQUE NOT NULL)`)
	testutil.MustExec(t, db, `CREATE TABLE gj_m2m_tags (
		id bigserial PRIMARY KEY,
		label text UNIQUE NOT NULL)`)

	ctx := context.Background()
	if err := orm.EnsureM2MTable(ctx, db.Pool, m2mTable, m2mOwnerCol, m2mTargetCol); err != nil {
		t.Fatalf("EnsureM2MTable 失败: %v", err)
	}
	owners := []m2mOwner{{Name: "alice"}, {Name: "bob"}, {Name: "carol"}}
	for i := range owners {
		if err := orm.Create(ctx, db, &owners[i]); err != nil {
			t.Fatalf("插入 owner 失败: %v", err)
		}
	}
	tags := []m2mTag{{Label: "go"}, {Label: "pg"}, {Label: "sql"}, {Label: "orm"}}
	for i := range tags {
		if err := orm.Create(ctx, db, &tags[i]); err != nil {
			t.Fatalf("插入 tag 失败: %v", err)
		}
	}
	m2m := orm.NewManyToMany[m2mOwner, m2mTag](db, m2mTable, m2mOwnerCol, m2mTargetCol)
	return db, m2m, owners, tags
}

// TestEnsureM2MTableIdempotent 验证 EnsureM2MTable 可重复调用，且建出了联合主键（重复插入被拒绝）。
func TestEnsureM2MTableIdempotent(t *testing.T) {
	db, _, _, _ := setupM2M(t)
	ctx := context.Background()

	if err := orm.EnsureM2MTable(ctx, db.Pool, m2mTable, m2mOwnerCol, m2mTargetCol); err != nil {
		t.Fatalf("第二次 EnsureM2MTable 应幂等成功: %v", err)
	}
	// 联合主键生效：同一对 (owner, target) 直接插两次会冲突
	testutil.MustExec(t, db, `INSERT INTO gj_m2m_owners_tags (owner_id, tag_id) VALUES (1, 1)`)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gj_m2m_owners_tags (owner_id, tag_id) VALUES (1, 1)`); err == nil {
		t.Error("重复插入应因联合主键冲突而失败")
	}
	// 反向索引建出来了
	var idx int
	if err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND indexname = $2`,
		m2mTable, m2mTable+"_"+m2mTargetCol+"_idx").Scan(&idx); err != nil {
		t.Fatalf("查索引失败: %v", err)
	}
	if idx != 1 {
		t.Errorf("应有 1 个反向索引 %s_%s_idx，实际 %d", m2mTable, m2mTargetCol, idx)
	}
}

// TestManyToManyAddIdempotent 验证 Add 的幂等性（重复关联、同批重复 ID、int32/int 传参都只留一条）。
func TestManyToManyAddIdempotent(t *testing.T) {
	db, m2m, owners, tags := setupM2M(t)
	ctx := context.Background()

	if err := m2m.Add(ctx, owners[0].ID, tags[0].ID, tags[1].ID); err != nil {
		t.Fatalf("Add 失败: %v", err)
	}
	// 重复 Add 同一批 → 不报错、不重复
	if err := m2m.Add(ctx, owners[0].ID, tags[0].ID, tags[1].ID); err != nil {
		t.Fatalf("重复 Add 应幂等: %v", err)
	}
	// 同一批里重复 ID + int/int32 传参
	if err := m2m.Add(ctx, int(owners[0].ID), int32(tags[1].ID), tags[1].ID, tags[2].ID); err != nil {
		t.Fatalf("Add(int/int32) 失败: %v", err)
	}
	// 空 targetIDs 是空操作
	if err := m2m.Add(ctx, owners[0].ID); err != nil {
		t.Fatalf("Add 空 targetIDs 应无副作用: %v", err)
	}
	n, err := m2m.Count(ctx, owners[0].ID)
	if err != nil || n != 3 {
		t.Fatalf("alice 应有 3 个关联，实际 n=%d err=%v", n, err)
	}
	// 另一个 owner 的关联互不影响
	if n, err := m2m.Count(ctx, owners[1].ID); err != nil || n != 0 {
		t.Errorf("bob 应没有关联，实际 n=%d err=%v", n, err)
	}

	ids, err := m2m.IDs(ctx, owners[0].ID)
	if err != nil {
		t.Fatalf("IDs 失败: %v", err)
	}
	if len(ids) != 3 || ids[0] != tags[0].ID || ids[1] != tags[1].ID || ids[2] != tags[2].ID {
		t.Errorf("IDs = %v，want [%d %d %d]（按升序）", ids, tags[0].ID, tags[1].ID, tags[2].ID)
	}

	got, err := m2m.All(ctx, owners[0].ID)
	if err != nil {
		t.Fatalf("All 失败: %v", err)
	}
	if len(got) != 3 || got[0].Label != "go" || got[1].Label != "pg" || got[2].Label != "sql" {
		t.Errorf("All = %+v，want go/pg/sql", got)
	}

	// IDs 可直接喂回 QuerySet
	tagged, err := orm.NewQuerySet[m2mTag](db).Filter(orm.New("id", "IN", ids)).OrderBy("id").All(ctx)
	if err != nil || len(tagged) != 3 {
		t.Errorf("用 IDs 反查 tag 失败: %v %+v", err, tagged)
	}
}

// TestManyToManyRemove 验证 Remove 只解除指定关联，空操作与不存在的关联都静默忽略。
func TestManyToManyRemove(t *testing.T) {
	_, m2m, owners, tags := setupM2M(t)
	ctx := context.Background()

	if err := m2m.Add(ctx, owners[0].ID, tags[0].ID, tags[1].ID, tags[2].ID); err != nil {
		t.Fatalf("Add 失败: %v", err)
	}
	if err := m2m.Remove(ctx, owners[0].ID, tags[1].ID); err != nil {
		t.Fatalf("Remove 失败: %v", err)
	}
	ids, err := m2m.IDs(ctx, owners[0].ID)
	if err != nil || len(ids) != 2 || ids[0] != tags[0].ID || ids[1] != tags[2].ID {
		t.Fatalf("Remove 后 IDs = %v err=%v", ids, err)
	}
	// 空 targetIDs 空操作
	if err := m2m.Remove(ctx, owners[0].ID); err != nil {
		t.Errorf("Remove 空 targetIDs 应无副作用: %v", err)
	}
	// 本来就不存在的关联（也含不存在的 target ID）静默忽略
	if err := m2m.Remove(ctx, owners[0].ID, tags[1].ID, 999999); err != nil {
		t.Errorf("Remove 不存在的关联应静默忽略: %v", err)
	}
	if n, err := m2m.Count(ctx, owners[0].ID); err != nil || n != 2 {
		t.Errorf("Remove 后应剩 2 个关联，实际 n=%d err=%v", n, err)
	}
}

// TestManyToManySet 验证 Set 整体替换：删旧加新、空参数清空、未知 ID 不破坏旧关联。
func TestManyToManySet(t *testing.T) {
	_, m2m, owners, tags := setupM2M(t)
	ctx := context.Background()

	if err := m2m.Set(ctx, owners[0].ID, tags[0].ID, tags[1].ID); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	if err := m2m.Set(ctx, owners[0].ID, tags[2].ID); err != nil {
		t.Fatalf("Set 替换失败: %v", err)
	}
	ids, err := m2m.IDs(ctx, owners[0].ID)
	if err != nil || len(ids) != 1 || ids[0] != tags[2].ID {
		t.Fatalf("Set 替换后 IDs = %v err=%v", ids, err)
	}
	// 未知 target ID：报错，且旧关联保持不变（事务回滚）
	if err := m2m.Set(ctx, owners[0].ID, 999999); err == nil {
		t.Error("Set 未知 target ID 应报错")
	} else if !strings.Contains(err.Error(), "不存在的 ID") {
		t.Errorf("错误信息应说明 ID 不存在，实际 %q", err)
	}
	ids, err = m2m.IDs(ctx, owners[0].ID)
	if err != nil || len(ids) != 1 || ids[0] != tags[2].ID {
		t.Fatalf("Set 失败后旧关联应保留，实际 IDs = %v err=%v", ids, err)
	}
	// 空 targetIDs → 清空
	if err := m2m.Set(ctx, owners[0].ID); err != nil {
		t.Fatalf("Set 清空失败: %v", err)
	}
	if n, err := m2m.Count(ctx, owners[0].ID); err != nil || n != 0 {
		t.Errorf("Set 清空后应 0 个关联，实际 n=%d err=%v", n, err)
	}
	// 同一批里重复 ID 只留一条
	if err := m2m.Set(ctx, owners[1].ID, tags[0].ID, tags[0].ID); err != nil {
		t.Fatalf("Set 重复 ID 失败: %v", err)
	}
	if n, err := m2m.Count(ctx, owners[1].ID); err != nil || n != 1 {
		t.Errorf("Set 重复 ID 后应 1 个关联，实际 n=%d err=%v", n, err)
	}
}

// TestManyToManyErrors 覆盖 ManyToMany 的错误分支：
// 构造期校验、ID 非法、owner/target 不存在、未建表、列类型不符。
func TestManyToManyErrors(t *testing.T) {
	db, m2m, owners, tags := setupM2M(t)
	ctx := context.Background()

	// 构造期：空表名/列名 → 每个方法都短路返回该错误
	bad := orm.NewManyToMany[m2mOwner, m2mTag](db, "", m2mOwnerCol, m2mTargetCol)
	if err := bad.Add(ctx, 1, 1); err == nil || !strings.Contains(err.Error(), "不能为空") {
		t.Errorf("空表名的 Add 应报错，实际 %v", err)
	}
	if err := bad.Remove(ctx, 1, 1); err == nil {
		t.Error("空表名的 Remove 应报错")
	}
	if err := bad.Set(ctx, 1, 1); err == nil {
		t.Error("空表名的 Set 应报错")
	}
	if _, err := bad.All(ctx, 1); err == nil {
		t.Error("空表名的 All 应报错")
	}
	if _, err := bad.IDs(ctx, 1); err == nil {
		t.Error("空表名的 IDs 应报错")
	}
	if _, err := bad.Count(ctx, 1); err == nil {
		t.Error("空表名的 Count 应报错")
	}

	// 构造期：owner / target 不是 struct 模型
	if m := orm.NewManyToMany[int, m2mTag](db, m2mTable, m2mOwnerCol, m2mTargetCol); m.Add(ctx, 1, 1) == nil {
		t.Error("owner 非 struct 应报错")
	}
	if m := orm.NewManyToMany[m2mOwner, int](db, m2mTable, m2mOwnerCol, m2mTargetCol); m.Add(ctx, 1, 1) == nil {
		t.Error("target 非 struct 应报错")
	}

	// ID 非法：ownerID 为空/非整数、targetID 非整数
	if err := m2m.Add(ctx, nil, tags[0].ID); err == nil || !strings.Contains(err.Error(), "ownerID 非法") {
		t.Errorf("nil ownerID 应报错，实际 %v", err)
	}
	if err := m2m.Add(ctx, "alice", tags[0].ID); err == nil || !strings.Contains(err.Error(), "ownerID 非法") {
		t.Errorf("字符串 ownerID 应报错，实际 %v", err)
	}
	if err := m2m.Add(ctx, owners[0].ID, "go"); err == nil || !strings.Contains(err.Error(), "targetID 非法") {
		t.Errorf("字符串 targetID 应报错，实际 %v", err)
	}
	if err := m2m.Remove(ctx, owners[0].ID, "go"); err == nil {
		t.Error("Remove 字符串 targetID 应报错")
	}
	if err := m2m.Set(ctx, owners[0].ID, "go"); err == nil || !strings.Contains(err.Error(), "targetID 非法") {
		t.Errorf("Set 字符串 targetID 应报错，实际 %v", err)
	}
	if _, err := m2m.All(ctx, nil); err == nil {
		t.Error("All nil ownerID 应报错")
	}
	if _, err := m2m.IDs(ctx, nil); err == nil {
		t.Error("IDs nil ownerID 应报错")
	}
	if _, err := m2m.Count(ctx, nil); err == nil {
		t.Error("Count nil ownerID 应报错")
	}

	// 未知 owner / target ID
	if err := m2m.Add(ctx, 999999, tags[0].ID); err == nil || !strings.Contains(err.Error(), "gj_m2m_owners") {
		t.Errorf("未知 owner ID 应报错，实际 %v", err)
	}
	if err := m2m.Add(ctx, owners[0].ID, tags[0].ID, 999999); err == nil || !strings.Contains(err.Error(), "gj_m2m_tags") {
		t.Errorf("未知 target ID 应报错，实际 %v", err)
	}
	if err := m2m.Set(ctx, 999999, tags[0].ID); err == nil || !strings.Contains(err.Error(), "gj_m2m_owners") {
		t.Errorf("Set 未知 owner ID 应报错，实际 %v", err)
	}
	// 未知 ID 时不写入任何关联
	if n, err := m2m.Count(ctx, owners[0].ID); err != nil || n != 0 {
		t.Errorf("Add 失败后不应留下关联，实际 n=%d err=%v", n, err)
	}

	// 未 EnsureM2MTable：中间表不存在
	ghost := orm.NewManyToMany[m2mOwner, m2mTag](db, "gj_m2m_ghost_links", m2mOwnerCol, m2mTargetCol)
	if err := ghost.Add(ctx, owners[0].ID, tags[0].ID); err == nil {
		t.Error("中间表不存在时 Add 应报错")
	}
	if err := ghost.Remove(ctx, owners[0].ID, tags[0].ID); err == nil {
		t.Error("中间表不存在时 Remove 应报错")
	}
	if err := ghost.Set(ctx, owners[0].ID, tags[0].ID); err == nil {
		t.Error("中间表不存在时 Set 应报错")
	}
	if _, err := ghost.All(ctx, owners[0].ID); err == nil {
		t.Error("中间表不存在时 All 应报错")
	}
	if _, err := ghost.IDs(ctx, owners[0].ID); err == nil {
		t.Error("中间表不存在时 IDs 应报错")
	}
	if _, err := ghost.Count(ctx, owners[0].ID); err == nil {
		t.Error("中间表不存在时 Count 应报错")
	}

	// owner 表不存在：存在性校验本身失败
	noOwnerTable := orm.NewManyToMany[ghostAutoPK, m2mTag](db, m2mTable, m2mOwnerCol, m2mTargetCol)
	if err := noOwnerTable.Add(ctx, 1, tags[0].ID); err == nil || !strings.Contains(err.Error(), "存在性") {
		t.Errorf("owner 表不存在时应报存在性校验错误，实际 %v", err)
	}
}

// TestManyToManyColumnTypeMismatch 覆盖中间表列类型不符时各写入/读取路径的数据库错误分支
// （EnsureM2MTable 建的是 bigint，这里手工建出错的表）。
func TestManyToManyColumnTypeMismatch(t *testing.T) {
	db, _, owners, tags := setupM2M(t)
	ctx := context.Background()

	// 0) EnsureM2MTable 的建表错误：ownerCol 与 targetCol 同名（列重复定义）
	if err := orm.EnsureM2MTable(ctx, db.Pool, "gj_m2m_dupcols", "id", "id"); err == nil ||
		!strings.Contains(err.Error(), "创建多对多表") {
		t.Errorf("列同名时应报建表失败，实际 %v", err)
	}

	// 1) EnsureM2MTable 的建索引错误：表已存在但列对不上
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_m2m_badcols`)
	testutil.MustExec(t, db, `CREATE TABLE gj_m2m_badcols (owner_id bigint NOT NULL)`)
	if err := orm.EnsureM2MTable(ctx, db.Pool, "gj_m2m_badcols", "owner_id", "tag_id"); err == nil ||
		!strings.Contains(err.Error(), "反向索引") {
		t.Errorf("列缺失时应报建索引失败，实际 %v", err)
	}

	// 2) owner 列是 bigint、target 列是 boolean：Add/Set 的插入、IDs 的扫描会失败
	// （bigint → boolean 没有隐式转换，所以写入直接报错）
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_m2m_badtype`)
	testutil.MustExec(t, db, `CREATE TABLE gj_m2m_badtype (owner_id bigint NOT NULL, tag_id boolean NOT NULL)`)
	badType := orm.NewManyToMany[m2mOwner, m2mTag](db, "gj_m2m_badtype", m2mOwnerCol, m2mTargetCol)
	if err := badType.Add(ctx, owners[0].ID, tags[0].ID); err == nil ||
		!strings.Contains(err.Error(), "插入失败") {
		t.Errorf("target 列为 boolean 时 Add 应报插入失败，实际 %v", err)
	}
	if err := badType.Set(ctx, owners[0].ID, tags[0].ID); err == nil ||
		!strings.Contains(err.Error(), "插入失败") {
		t.Errorf("target 列为 boolean 时 Set 应报插入失败，实际 %v", err)
	}
	testutil.MustExec(t, db, `INSERT INTO gj_m2m_badtype (owner_id, tag_id) VALUES ($1, true)`, owners[0].ID)
	if _, err := badType.IDs(ctx, owners[0].ID); err == nil ||
		!strings.Contains(err.Error(), "扫描") {
		t.Errorf("target 列为 boolean 时 IDs 应报扫描失败，实际 %v", err)
	}

	// 3) owner 列是 text：DELETE 的比较会失败
	testutil.MustExec(t, db, `DROP TABLE IF EXISTS gj_m2m_textowner`)
	testutil.MustExec(t, db, `CREATE TABLE gj_m2m_textowner (owner_id text NOT NULL, tag_id bigint NOT NULL)`)
	textOwner := orm.NewManyToMany[m2mOwner, m2mTag](db, "gj_m2m_textowner", m2mOwnerCol, m2mTargetCol)
	if err := textOwner.Remove(ctx, owners[0].ID, tags[0].ID); err == nil ||
		!strings.Contains(err.Error(), "删除失败") {
		t.Errorf("owner 列为 text 时 Remove 应报删除失败，实际 %v", err)
	}
	if err := textOwner.Set(ctx, owners[0].ID, tags[0].ID); err == nil ||
		!strings.Contains(err.Error(), "清空旧关联失败") {
		t.Errorf("owner 列为 text 时 Set 应报清空失败，实际 %v", err)
	}
}

// TestManyToManyInTxCtx 验证 ctx 里带着事务时 Add/Remove 自动落在同一事务里。
func TestManyToManyInTxCtx(t *testing.T) {
	db, m2m, owners, tags := setupM2M(t)
	ctx := context.Background()

	err := db.TransactionCtx(ctx, func(ctx context.Context) error {
		if err := m2m.Add(ctx, owners[0].ID, tags[0].ID); err != nil {
			return err
		}
		return m2m.Remove(ctx, owners[0].ID, tags[0].ID)
	})
	if err != nil {
		t.Fatalf("事务内 Add/Remove 失败: %v", err)
	}
	if n, err := m2m.Count(ctx, owners[0].ID); err != nil || n != 0 {
		t.Errorf("事务提交后应 0 个关联，实际 n=%d err=%v", n, err)
	}
}

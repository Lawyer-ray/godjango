package admin

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// 本文件是 package admin 内部测试的数据库分支补充：modeladmin.go 里凡是走 ORM
// 的失败/跳过分支（Count/All/GetByPK/Create/Save/DeleteByPK 出错、排序与分页边界）
// 都需要真实连接 PostgreSQL 才能触发，因此这里建一张 gj_admin_ 前缀的专用表。

// covItemTable 是 modeladmin 数据库分支测试专用表名（gj_admin_ 前缀，
// 与 admin_test.go 的 gj_admin_posts 互不干扰）。
const covItemTable = "gj_admin_cov_items"

// covItem 是测试模型：views 列带表级 CHECK 约束（views >= 0），
// 用于制造 Create/Save 的数据库写入错误。
type covItem struct {
	ID    int64  `db:"pk;auto"`
	Title string `db:"column=title"`
	Views int    `db:"column=views"`
	On    bool   `db:"column=on_flag"`
}

// TableName 固定表名，方便测试清理。
func (covItem) TableName() string { return covItemTable }

// covItemGhost 与 covItem 指向同一张表，但多声明一个表里不存在的列 ghost：
// SELECT COUNT(*) 不碰列所以 Count 成功，All 会选列所以失败——用来单独覆盖
// list 里「Count 之后、All 之前」的错误分支。
type covItemGhost struct {
	ID    int64  `db:"pk;auto"`
	Title string `db:"column=title"`
	Ghost string `db:"column=ghost"`
}

// TableName 与 covItem 同表（列故意对不上）。
func (covItemGhost) TableName() string { return covItemTable }

// covItemNoTable 指向一张永不建的表：用于制造 GetByPK/Create/DeleteByPK/Count
// 的「非 ErrNotFound」数据库错误。
type covItemNoTable struct {
	ID    int64  `db:"pk;auto"`
	Title string `db:"column=title"`
}

// TableName 返回不存在的表名。
func (covItemNoTable) TableName() string { return "gj_admin_cov_missing" }

// covTestDSN 返回 admin 切片的测试库连接串（与 admin_test.go 的 testDSN 同一份约定，
// 内部测试包无法复用 admin_test 包的辅助函数，故在此重复声明）。
func covTestDSN() string {
	return testutil.DSN("GODJANGO_TEST_ADMIN_DSN",
		"postgres:///godjango_test_admin?host=/var/run/postgresql")
}

// setupCovTable 连测试库并重建 gj_admin_cov_items（含 views >= 0 的 CHECK 约束）。
func setupCovTable(t *testing.T) *orm.DB {
	t.Helper()
	db, err := orm.Open(context.Background(), covTestDSN())
	if err != nil {
		t.Fatalf("连接 admin 测试库失败: %v", err)
	}
	t.Cleanup(db.Close)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS `+covItemTable); err != nil {
		t.Fatalf("清理表失败: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TABLE `+covItemTable+` (
		id bigserial PRIMARY KEY,
		title text NOT NULL DEFAULT '',
		views bigint NOT NULL DEFAULT 0,
		on_flag boolean NOT NULL DEFAULT false,
		CHECK (views >= 0)
	)`); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+covItemTable)
	})
	return db
}

// seedCovItems 按给定 views 插入若干行，返回它们的自增主键（按插入顺序）。
func seedCovItems(t *testing.T, db *orm.DB, views ...int) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(views))
	for i, v := range views {
		it := &covItem{Title: fmt.Sprintf("行%d", i+1), Views: v}
		if err := orm.Create(context.Background(), db, it); err != nil {
			t.Fatalf("插入 %s 失败: %v", covItemTable, err)
		}
		ids = append(ids, it.ID)
	}
	return ids
}

// installSkipUpdateTrigger 装一个 BEFORE UPDATE 触发器：触发器返回 NULL 表示跳过
// 该行更新，使 UPDATE 影响 0 行（于是 orm.Save 返回 orm.ErrNotFound）。
func installSkipUpdateTrigger(t *testing.T, db *orm.DB) {
	t.Helper()
	ctx := context.Background()
	stmts := []string{
		`CREATE OR REPLACE FUNCTION gj_admin_cov_skip_update() RETURNS trigger AS $$
BEGIN
	RETURN NULL;
END;
$$ LANGUAGE plpgsql`,
		`CREATE TRIGGER gj_admin_cov_no_update BEFORE UPDATE ON ` + covItemTable + `
	 FOR EACH ROW EXECUTE FUNCTION gj_admin_cov_skip_update()`,
	}
	for _, s := range stmts {
		if _, err := db.Pool.Exec(ctx, s); err != nil {
			t.Fatalf("安装跳过更新触发器失败: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(),
			`DROP TRIGGER IF EXISTS gj_admin_cov_no_update ON `+covItemTable)
		_, _ = db.Pool.Exec(context.Background(),
			`DROP FUNCTION IF EXISTS gj_admin_cov_skip_update()`)
	})
}

// covIDs 把主键切片转成列表页 PK 文本切片（用于断言排序结果）。
func covIDs(ids []int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out
}

// rowPKs 取列表结果各行主键文本。
func rowPKs(res *listResult) []string {
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, r.PK)
	}
	return out
}

// TestModelAdminListSkipsUnknownFilterSearchAndDisplayFields 覆盖 list 里三处
// 「配置了不存在的字段名 → 跳过」的分支：ListFilter、SearchFields、ListDisplay。
func TestModelAdminListSkipsUnknownFilterSearchAndDisplayFields(t *testing.T) {
	db := setupCovTable(t)
	seedCovItems(t, db, 1, 2, 3)

	site := NewSite(db)
	ma := Register[covItem](site, Options{
		ListFilter:   []string{"no_such_filter"},
		SearchFields: []string{"no_such_search"},
		ListDisplay:  []string{"no_such_display", "id", "title"},
		PerPage:      2,
	})

	res, err := ma.list(context.Background(), listParams{Q: "行", Page: 1})
	if err != nil {
		t.Fatalf("未知字段应被跳过而非报错: %v", err)
	}
	// 筛选/搜索条件全被跳过 → 全表 3 行；展示列只剩主键 + title。
	if res.Total != 3 || res.Pages != 2 {
		t.Errorf("Total/Pages = %d/%d, 期望 3/2", res.Total, res.Pages)
	}
	if got := strings.Join(res.Columns, ","); got != "id,title" {
		t.Errorf("展示列 = %q, 期望 \"id,title\"", got)
	}
	if len(res.Rows) != 2 {
		t.Errorf("首页行数 = %d, 期望 2", len(res.Rows))
	}
}

// TestModelAdminListSortByPrimaryKeyField 覆盖「排序字段就是主键」时走
// OrderBy(order) 而不追加 tiebreaker 的分支（升序与降序各一次）。
func TestModelAdminListSortByPrimaryKeyField(t *testing.T) {
	db := setupCovTable(t)
	ids := seedCovItems(t, db, 1, 2, 3)

	site := NewSite(db)
	ma := Register[covItem](site, Options{ListDisplay: []string{"title"}, PerPage: 10})

	asc, err := ma.list(context.Background(), listParams{Page: 1, Sort: "id"})
	if err != nil {
		t.Fatalf("按主键升序失败: %v", err)
	}
	if got, want := rowPKs(asc), covIDs(ids); !reflect.DeepEqual(got, want) {
		t.Errorf("按主键升序 = %v, 期望 %v", got, want)
	}

	desc, err := ma.list(context.Background(), listParams{Page: 1, Sort: "-id"})
	if err != nil {
		t.Fatalf("按主键降序失败: %v", err)
	}
	wantDesc := []string{covIDs(ids)[2], covIDs(ids)[1], covIDs(ids)[0]}
	if got := rowPKs(desc); !reflect.DeepEqual(got, wantDesc) {
		t.Errorf("按主键降序 = %v, 期望 %v", got, wantDesc)
	}
}

// TestModelAdminListClampsPageBeyondLastPage 覆盖 page > pages 时夹紧到最后一页。
func TestModelAdminListClampsPageBeyondLastPage(t *testing.T) {
	db := setupCovTable(t)
	ids := seedCovItems(t, db, 1, 2, 3)

	site := NewSite(db)
	ma := Register[covItem](site, Options{ListDisplay: []string{"title"}, PerPage: 2})

	res, err := ma.list(context.Background(), listParams{Page: 99})
	if err != nil {
		t.Fatalf("越界页码查询失败: %v", err)
	}
	if res.Page != res.Pages || res.Page != 2 {
		t.Errorf("Page = %d, Pages = %d, 期望夹紧到第 2 页", res.Page, res.Pages)
	}
	// 夹紧后返回的是最后一页（第 3 行）。
	if got, want := rowPKs(res), covIDs(ids)[2:]; !reflect.DeepEqual(got, want) {
		t.Errorf("末页主键 = %v, 期望 %v", got, want)
	}
}

// TestModelAdminListDefaultsDisplayToAllFields 覆盖 ListDisplay 为空时按模型字段
// 顺序回退，且主键列只出现一次（PK 列被跳过、由 Columns 头部补齐）。
func TestModelAdminListDefaultsDisplayToAllFields(t *testing.T) {
	db := setupCovTable(t)
	seedCovItems(t, db, 7)

	site := NewSite(db)
	ma := Register[covItem](site, Options{PerPage: 10})

	res, err := ma.list(context.Background(), listParams{Page: 1})
	if err != nil {
		t.Fatalf("默认展示列查询失败: %v", err)
	}
	if got := strings.Join(res.Columns, ","); got != "id,title,views,on_flag" {
		t.Errorf("默认展示列 = %q, 期望 \"id,title,views,on_flag\"", got)
	}
	if len(res.Rows) != 1 || len(res.Rows[0].Cells) != 3 {
		t.Fatalf("行/单元格数异常: rows=%d cells=%d", len(res.Rows), len(res.Rows[0].Cells))
	}
	// 主键列单独展示，Cells 里不含主键。
	if res.Rows[0].PK == "" {
		t.Error("主键列不应为空")
	}
}

// TestModelAdminListCountErrorPropagates 覆盖 list 里 qs.Count 的数据库错误透传。
func TestModelAdminListCountErrorPropagates(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[covItemNoTable](site, Options{PerPage: 5})

	res, err := ma.list(context.Background(), listParams{Page: 1})
	if err == nil {
		t.Fatal("表不存在时 list 应返回错误")
	}
	if res != nil {
		t.Errorf("出错时不应返回结果, 得到 %+v", res)
	}
	if !strings.Contains(err.Error(), "Count") {
		t.Errorf("err = %v, 期望是 Count 阶段的失败", err)
	}
}

// TestModelAdminListAllErrorPropagates 覆盖 list 里 qs.All 的数据库错误透传
// （Count 只做 COUNT(*) 成功，All 选到不存在的列才失败）。
func TestModelAdminListAllErrorPropagates(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[covItemGhost](site, Options{ListDisplay: []string{"title"}, PerPage: 5})

	res, err := ma.list(context.Background(), listParams{Page: 1})
	if err == nil {
		t.Fatal("列不存在时 list 应返回错误")
	}
	if res != nil {
		t.Errorf("出错时不应返回结果, 得到 %+v", res)
	}
	if !strings.Contains(err.Error(), "ghost") {
		t.Errorf("err = %v, 期望指出 ghost 列", err)
	}
}

// TestModelAdminByPKPropagatesDBError 覆盖 byPK 里「非 ErrNotFound」的数据库错误透传
// （不能被当成 404）。
func TestModelAdminByPKPropagatesDBError(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[covItemNoTable](site, Options{})

	item, err := ma.byPK(context.Background(), "1")
	if err == nil {
		t.Fatal("表不存在时 byPK 应返回错误")
	}
	if errors.Is(err, orm.ErrNotFound) {
		t.Errorf("数据库错误不应被折叠成 ErrNotFound: %v", err)
	}
	if item != nil {
		t.Errorf("出错时不应返回记录, 得到 %+v", item)
	}
}

// TestModelAdminApplyValuesSkipsMissingNonBoolField 覆盖 applyValues 里
// 「非 bool 字段没提交 → 保持原值」的分支。
func TestModelAdminApplyValuesSkipsMissingNonBoolField(t *testing.T) {
	site := NewSite(nil)
	ma := Register[covItem](site, Options{})

	var item covItem
	item.Views = 5
	rv := reflect.ValueOf(&item).Elem()
	msgs := ma.applyValues(rv, map[string]string{"title": "只改了标题"}, false)
	if len(msgs) != 0 {
		t.Fatalf("缺少非 bool 字段不应报错: %v", msgs)
	}
	if item.Title != "只改了标题" {
		t.Errorf("Title = %q, 期望已写入", item.Title)
	}
	if item.Views != 5 {
		t.Errorf("Views = %d, 期望保持原值 5", item.Views)
	}
	if item.On {
		t.Error("未提交的 bool 字段应解析为 false")
	}
}

// TestModelAdminCreateWrapsDBErrorAsValidationError 覆盖 create 里 orm.Create 失败
// → ValidationError（CHECK 约束：views 不能为负）。
func TestModelAdminCreateWrapsDBErrorAsValidationError(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[covItem](site, Options{})

	pk, err := ma.create(context.Background(), map[string]string{
		"title": "负浏览数", "views": "-1",
	})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Create 失败应返回 ValidationError, 得到 %v", err)
	}
	if pk != "" {
		t.Errorf("失败时不应返回主键, 得到 %q", pk)
	}
	if len(ve.Messages) == 0 || !strings.Contains(ve.Error(), "views") {
		t.Errorf("错误信息应指出 views 约束: %v", ve.Messages)
	}
	// 约束失败不应留下记录。
	n, err := orm.NewQuerySet[covItem](db).Count(context.Background())
	if err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if n != 0 {
		t.Errorf("校验失败不应写入数据库, 当前行数 %d", n)
	}
}

// TestModelAdminUpdateErrorBranches 覆盖 update 的两条错误分支：
// byPK 取不到记录 → 透传 ErrNotFound；orm.Save 的普通数据库错误 → ValidationError。
func TestModelAdminUpdateErrorBranches(t *testing.T) {
	db := setupCovTable(t)
	ids := seedCovItems(t, db, 3)
	site := NewSite(db)
	ma := Register[covItem](site, Options{})
	ctx := context.Background()

	// byPK 失败：主键不存在 → ErrNotFound（编辑页据此 404）。
	if err := ma.update(ctx, "987654", map[string]string{"title": "X"}); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("不存在主键的 update = %v, 期望 ErrNotFound", err)
	}

	// orm.Save 失败（CHECK 约束）→ ValidationError，且原值不变。
	err := ma.update(ctx, strconv.FormatInt(ids[0], 10), map[string]string{"title": "X", "views": "-1"})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Save 失败应返回 ValidationError, 得到 %v", err)
	}
	if len(ve.Messages) == 0 || !strings.Contains(ve.Error(), "views") {
		t.Errorf("错误信息应指出 views 约束: %v", ve.Messages)
	}
	got, err := orm.GetByPK[covItem](ctx, db, ids[0])
	if err != nil {
		t.Fatalf("按主键重查失败: %v", err)
	}
	if got.Title != "行1" || got.Views != 3 {
		t.Errorf("保存失败后原值被改: %+v", got)
	}
}

// TestModelAdminUpdateReturnsNotFoundWhenSaveAffectsNoRow 覆盖 update 里
// orm.Save 返回 ErrNotFound 的分支：byPK 能查到记录，但 UPDATE 被触发器跳过（影响 0 行）。
func TestModelAdminUpdateReturnsNotFoundWhenSaveAffectsNoRow(t *testing.T) {
	db := setupCovTable(t)
	ids := seedCovItems(t, db, 4)
	installSkipUpdateTrigger(t, db)

	site := NewSite(db)
	ma := Register[covItem](site, Options{})
	ctx := context.Background()

	err := ma.update(ctx, strconv.FormatInt(ids[0], 10), map[string]string{"title": "改了但没落库"})
	if !errors.Is(err, orm.ErrNotFound) {
		t.Fatalf("UPDATE 影响 0 行时 update = %v, 期望 ErrNotFound", err)
	}
	got, err := orm.GetByPK[covItem](ctx, db, ids[0])
	if err != nil {
		t.Fatalf("按主键重查失败: %v", err)
	}
	if got.Title != "行1" {
		t.Errorf("触发器跳过更新后 title 应保持原值, 得到 %q", got.Title)
	}
}

// TestModelAdminDeleteErrorBranches 覆盖 delete 的两条错误分支：
// 主键解析失败 → ErrNotFound；DeleteByPK 的数据库错误透传。
func TestModelAdminDeleteErrorBranches(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[covItem](site, Options{})
	ctx := context.Background()

	if err := ma.delete(ctx, "not-a-number"); !errors.Is(err, orm.ErrNotFound) {
		t.Errorf("非法主键的 delete = %v, 期望 ErrNotFound", err)
	}

	maNoTable := Register[covItemNoTable](site, Options{})
	err := maNoTable.delete(ctx, "1")
	if err == nil {
		t.Fatal("表不存在时 delete 应返回错误")
	}
	if errors.Is(err, orm.ErrNotFound) {
		t.Errorf("数据库错误不应被折叠成 ErrNotFound: %v", err)
	}
}

// TestModelAdminAddActionRunBranches 覆盖 AddAction 生成的 Run 的三条分支：
// 主键非法 → 带主键文本的报错；GetByPK 返回 ErrNotFound → 跳过该主键；
// GetByPK 的其他数据库错误 → 透传。
func TestModelAdminAddActionRunBranches(t *testing.T) {
	db := setupCovTable(t)
	ids := seedCovItems(t, db, 1, 2)
	site := NewSite(db)
	ctx := context.Background()

	ma := Register[covItem](site, Options{})
	var collected []int64
	ma.AddAction("collect", "收集所选", func(_ context.Context, _ *orm.DB, items []covItem) error {
		for _, it := range items {
			collected = append(collected, it.ID)
		}
		return nil
	})

	// 主键非法 → 立即报错，fn 不被调用。
	if _, err := ma.runAction(ctx, "collect", []string{"abc"}); err == nil ||
		!strings.Contains(err.Error(), "非法") || !strings.Contains(err.Error(), `"abc"`) {
		t.Errorf("非法主键应报错并带上主键文本, 得到 %v", err)
	}
	if len(collected) != 0 {
		t.Errorf("主键非法时不应调用 fn, 已收集 %v", collected)
	}

	// 其中一个主键查不到 → 跳过，只把存在的记录交给 fn。
	n, err := ma.runAction(ctx, "collect", []string{strconv.FormatInt(ids[0], 10), "987654"})
	if err != nil {
		t.Fatalf("跳过缺失记录后应成功: %v", err)
	}
	if n != 2 {
		t.Errorf("受影响条数 = %d, 期望提交的主键数 2", n)
	}
	if len(collected) != 1 || collected[0] != ids[0] {
		t.Errorf("fn 收到的记录 = %v, 期望只有 %d", collected, ids[0])
	}

	// GetByPK 的其他错误（表不存在）→ 透传。
	maNoTable := Register[covItemNoTable](site, Options{})
	maNoTable.AddAction("collect", "收集所选", func(_ context.Context, _ *orm.DB, _ []covItemNoTable) error {
		t.Error("数据库出错时不应调用 fn")
		return nil
	})
	if _, err := maNoTable.runAction(ctx, "collect", []string{"1"}); err == nil {
		t.Fatal("表不存在时应返回错误")
	} else if errors.Is(err, orm.ErrNotFound) {
		t.Errorf("数据库错误不应被折叠成 ErrNotFound: %v", err)
	}
}

// TestModelAdminRunActionDeleteSelectedErrorBranches 覆盖 delete_selected 的两条分支：
// 非法主键被跳过（其余照删）；DeleteByPK 的数据库错误透传。
func TestModelAdminRunActionDeleteSelectedErrorBranches(t *testing.T) {
	db := setupCovTable(t)
	ids := seedCovItems(t, db, 1, 2)
	site := NewSite(db)
	ma := Register[covItem](site, Options{})
	ctx := context.Background()

	n, err := ma.runAction(ctx, "delete_selected", []string{"abc", strconv.FormatInt(ids[0], 10)})
	if err != nil {
		t.Fatalf("非法主键应跳过而非报错: %v", err)
	}
	if n != 1 {
		t.Errorf("受影响条数 = %d, 期望 1（非法主键被跳过）", n)
	}
	left, err := orm.NewQuerySet[covItem](db).Count(ctx)
	if err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if left != 1 {
		t.Errorf("删除 1 条后应剩 1 条, 实际 %d", left)
	}

	// DeleteByPK 出错 → 返回已删除条数与错误。
	maNoTable := Register[covItemNoTable](site, Options{})
	n, err = maNoTable.runAction(ctx, "delete_selected", []string{"1"})
	if err == nil {
		t.Fatal("表不存在时 delete_selected 应返回错误")
	}
	if n != 0 {
		t.Errorf("出错时受影响条数 = %d, 期望 0", n)
	}
}

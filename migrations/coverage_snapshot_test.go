package migrations

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// snapshotQueryMatch 是 SnapshotFromDB 各阶段查询在 SQL 里的可识别子串。
const (
	matchColumns       = "information_schema.columns"
	matchConstraints   = "tc.constraint_type = $1"
	matchForeignKeys   = "tc.constraint_type = 'FOREIGN KEY'"
	matchPlainIndexes  = "NOT i.indisprimary AND NOT i.indisunique"
	matchUniqueIndexes = "WHERE i.indisunique AND NOT i.indisprimary"
	matchAutoNow       = "pg_trigger"
)

// gjMigRichSchema 建一套真实表结构：主键、唯一约束、CREATE UNIQUE INDEX 的唯一索引、
// 普通单列索引、被忽略的部分唯一索引与多列索引、外键、默认值、CHECK 约束，
// 以及 auto_now_add / auto_now 两个触发器。
func gjMigRichSchema(t *testing.T, db *orm.DB) {
	t.Helper()
	stmts := []string{
		autoNowFuncSQL,
		`CREATE TABLE gj_mig_owners (
			id bigserial PRIMARY KEY,
			code text NOT NULL UNIQUE
		)`,
		`CREATE TABLE gj_mig_items (
			id bigserial PRIMARY KEY,
			owner_id bigint REFERENCES gj_mig_owners (id),
			email text NOT NULL,
			status text NOT NULL DEFAULT 'draft',
			amount numeric(10,2) DEFAULT 0 CHECK (amount >= 0),
			seq_no bigint,
			created_at timestamptz,
			updated_at timestamptz
		)`,
		`CREATE UNIQUE INDEX gj_mig_items_email_uidx ON gj_mig_items (email)`,
		`CREATE INDEX gj_mig_items_status_idx ON gj_mig_items (status)`,
		`CREATE UNIQUE INDEX gj_mig_items_partial_uidx ON gj_mig_items (status) WHERE status <> 'x'`,
		`CREATE INDEX gj_mig_items_multi_idx ON gj_mig_items (status, seq_no)`,
		createAutoNowTriggerSQL("gj_mig_items", "created_at", false),
		createAutoNowTriggerSQL("gj_mig_items", "updated_at", true),
	}
	for _, sql := range stmts {
		if _, err := db.Pool.Exec(context.Background(), sql); err != nil {
			t.Fatalf("建夹具 SQL 失败: %v\nSQL: %s", err, sql)
		}
	}
	t.Cleanup(func() {
		ctx := context.Background()
		db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_mig_items CASCADE`)
		db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_mig_owners CASCADE`)
		db.Pool.Exec(ctx, `DROP FUNCTION IF EXISTS gj_autonow_set()`)
	})
}

// TestSnapshotFromDBReadsRichSchema 读回真实结构：外键、唯一约束、唯一索引、普通索引、
// 默认值、auto_now 触发器都要落到正确的列上，部分/多列索引必须被忽略。
func TestSnapshotFromDBReadsRichSchema(t *testing.T) {
	db := openTestDB(t)
	resetTestDB(t, db)
	gjMigRichSchema(t, db)

	snap := mustSnapshotFromDB(t, db)
	items, ok := snap.Tables["gj_mig_items"]
	if !ok {
		t.Fatalf("快照缺少 gj_mig_items，实际表: %v", snap.Tables)
	}
	owners, ok := snap.Tables["gj_mig_owners"]
	if !ok {
		t.Fatalf("快照缺少 gj_mig_owners，实际表: %v", snap.Tables)
	}

	// 外键
	if c := items.Columns["owner_id"]; c.FKTable != "gj_mig_owners" || c.FKColumn != "id" {
		t.Errorf("owner_id 外键 = %s.%s，期望 gj_mig_owners.id", c.FKTable, c.FKColumn)
	}
	if c := items.Columns["id"]; c.FKTable != "" || c.FKColumn != "" {
		t.Errorf("非外键列不应带 FK 信息: %+v", c)
	}

	// 唯一：owners.code 来自 UNIQUE 约束，items.email 来自 CREATE UNIQUE INDEX。
	if c := owners.Columns["code"]; !c.Unique {
		t.Errorf("owners.code 应为 UNIQUE：%+v", c)
	}
	if c := items.Columns["email"]; !c.Unique {
		t.Errorf("items.email 应因唯一索引被标记为 UNIQUE：%+v", c)
	}
	// 部分唯一索引只对子集生效，不能把 status 标成 UNIQUE；
	// 多列索引也不能被当成单列索引。
	if c := items.Columns["status"]; c.Unique {
		t.Errorf("部分唯一索引不应把 status 标成 UNIQUE：%+v", c)
	}

	// 普通单列索引：只认单列、非唯一、非部分索引。
	if c := items.Columns["status"]; c.IndexName != "gj_mig_items_status_idx" {
		t.Errorf("status 索引名 = %q，期望 gj_mig_items_status_idx", c.IndexName)
	}
	if c := items.Columns["seq_no"]; c.IndexName != "" {
		t.Errorf("多列索引不应落到 seq_no 上，实际 %q", c.IndexName)
	}

	// 主键与自增
	if c := items.Columns["id"]; !c.PK || !c.Auto || c.Nullable {
		t.Errorf("items.id 应为 PK+Auto 且非空：%+v", c)
	}

	// 默认值（information_schema 的原样文本）
	if c := items.Columns["status"]; c.Default != "'draft'::text" {
		t.Errorf("status 默认值 = %q，期望 'draft'::text", c.Default)
	}

	// auto_now / auto_now_add 触发器：tgtype 的 UPDATE 位区分两者
	if c := items.Columns["created_at"]; !c.AutoNowAdd || c.AutoNow {
		t.Errorf("created_at 应为 auto_now_add（仅 BEFORE INSERT）：%+v", c)
	}
	if c := items.Columns["updated_at"]; !c.AutoNow || c.AutoNowAdd {
		t.Errorf("updated_at 应为 auto_now（BEFORE INSERT OR UPDATE）：%+v", c)
	}
	if c := items.Columns["email"]; c.AutoNow || c.AutoNowAdd {
		t.Errorf("无触发器的列不应带 auto_now 标记：%+v", c)
	}

	// 记录表自身不出现，其他测试表也不应混进来
	if _, ok := snap.Tables[MigrationsTable]; ok {
		t.Errorf("快照不应包含记录表 %s", MigrationsTable)
	}
}

// TestSnapshotFromDBStageQueryErrors 逐个阶段注入 Query 失败：
// 每一步的错误都必须被包装成对应提示并保留原始错误。
func TestSnapshotFromDBStageQueryErrors(t *testing.T) {
	cases := []struct {
		name string
		// replies 是故障之前各阶段的正常（空）回复
		replies []gjMigQueryReply
		fail    gjMigQueryReply
		wantMsg string
	}{
		{
			name:    "读取列信息",
			fail:    gjMigQueryReply{match: matchColumns, queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取列信息失败",
		},
		{
			name:    "读取 PRIMARY KEY 约束",
			replies: []gjMigQueryReply{{match: matchColumns}},
			fail:    gjMigQueryReply{match: matchConstraints, arg0: "PRIMARY KEY", queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取 PRIMARY KEY 约束失败",
		},
		{
			name: "读取 UNIQUE 约束",
			replies: []gjMigQueryReply{
				{match: matchColumns},
				{match: matchConstraints, arg0: "PRIMARY KEY"},
			},
			fail:    gjMigQueryReply{match: matchConstraints, arg0: "UNIQUE", queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取 UNIQUE 约束失败",
		},
		{
			name: "读取唯一索引",
			replies: []gjMigQueryReply{
				{match: matchColumns},
				{match: matchConstraints, arg0: "PRIMARY KEY"},
				{match: matchConstraints, arg0: "UNIQUE"},
			},
			fail:    gjMigQueryReply{match: matchUniqueIndexes, queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取唯一索引失败",
		},
		{
			name: "读取外键",
			replies: []gjMigQueryReply{
				{match: matchColumns},
				{match: matchConstraints},
				{match: matchUniqueIndexes},
			},
			fail:    gjMigQueryReply{match: matchForeignKeys, queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取外键失败",
		},
		{
			name: "读取索引",
			replies: []gjMigQueryReply{
				{match: matchColumns},
				{match: matchConstraints},
				{match: matchUniqueIndexes},
				{match: matchForeignKeys},
			},
			fail:    gjMigQueryReply{match: matchPlainIndexes, queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取索引失败",
		},
		{
			name: "读取 auto_now 触发器",
			replies: []gjMigQueryReply{
				{match: matchColumns},
				{match: matchConstraints},
				{match: matchUniqueIndexes},
				{match: matchForeignKeys},
				{match: matchPlainIndexes},
			},
			fail:    gjMigQueryReply{match: matchAutoNow, queryErr: errors.New("boom")},
			wantMsg: "migrations: 读取 auto_now 触发器失败",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			boom := tc.fail.queryErr
			e := &gjMigFakeExecer{replies: append(append([]gjMigQueryReply{}, tc.replies...), tc.fail)}
			_, err := SnapshotFromDB(context.Background(), e)
			if err == nil {
				t.Fatalf("阶段「%s」的 Query 失败应返回错误", tc.name)
			}
			if !errors.Is(err, boom) {
				t.Errorf("错误未保留原始原因: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("错误 = %q，期望包含 %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

// TestSnapshotFromDBStageReadErrors 注入「扫描失败」与「迭代中途失败」两类读结果错误。
func TestSnapshotFromDBStageReadErrors(t *testing.T) {
	// fault 表示读结果阶段出故障的那一步
	type fault struct {
		reply   gjMigQueryReply
		wantMsg string
	}
	cases := map[string]fault{
		"列信息扫描失败": {
			reply:   gjMigQueryReply{match: matchColumns, rows: [][]any{{"gj_mig_t", "id"}}, scanErr: errors.New("boom")},
			wantMsg: "migrations: 扫描列信息失败",
		},
		"列信息迭代失败": {
			reply:   gjMigQueryReply{match: matchColumns, rows: [][]any{{"gj_mig_t", "id", "bigint", "NO", ""}}, rowsErr: errors.New("boom")},
			wantMsg: "migrations: 读取列信息失败",
		},
		"唯一索引扫描失败": {
			reply:   gjMigQueryReply{match: matchUniqueIndexes, rows: [][]any{{"gj_mig_t", "code"}}, scanErr: errors.New("boom")},
			wantMsg: "migrations: 扫描唯一索引失败",
		},
		"唯一索引迭代失败": {
			reply:   gjMigQueryReply{match: matchUniqueIndexes, rows: [][]any{{"gj_mig_t", "code"}}, rowsErr: errors.New("boom")},
			wantMsg: "migrations: 读取唯一索引失败",
		},
		"外键扫描失败": {
			reply:   gjMigQueryReply{match: matchForeignKeys, rows: [][]any{{"gj_mig_t", "owner_id", "gj_mig_o", "id"}}, scanErr: errors.New("boom")},
			wantMsg: "migrations: 扫描外键失败",
		},
		"普通索引扫描失败": {
			reply:   gjMigQueryReply{match: matchPlainIndexes, rows: [][]any{{"gj_mig_t", "code", "gj_mig_t_code_idx"}}, scanErr: errors.New("boom")},
			wantMsg: "migrations: 扫描索引失败",
		},
		"auto_now 触发器扫描失败": {
			reply:   gjMigQueryReply{match: matchAutoNow, rows: [][]any{{"gj_mig_t", `updated\000`, 17}}, scanErr: errors.New("boom")},
			wantMsg: "migrations: 扫描 auto_now 触发器失败",
		},
		"auto_now 触发器迭代失败": {
			reply:   gjMigQueryReply{match: matchAutoNow, rows: [][]any{{"gj_mig_t", `updated\000`, 17}}, rowsErr: errors.New("boom")},
			wantMsg: "migrations: 读取 auto_now 触发器失败",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			boom := tc.reply.scanErr
			if boom == nil {
				boom = tc.reply.rowsErr
			}
			replies := []gjMigQueryReply{
				{match: matchColumns, rows: [][]any{{"gj_mig_t", "id", "bigint", "NO", ""}}},
				{match: matchConstraints},
				{match: matchUniqueIndexes},
				{match: matchForeignKeys},
				{match: matchPlainIndexes},
				{match: matchAutoNow},
			}
			// 用故障回复替换同 match 的正常回复
			for i := range replies {
				if replies[i].match == tc.reply.match {
					replies[i] = tc.reply
				}
			}
			e := &gjMigFakeExecer{replies: replies}
			_, err := SnapshotFromDB(context.Background(), e)
			if err == nil {
				t.Fatalf("%s 应返回错误", name)
			}
			if !errors.Is(err, boom) {
				t.Errorf("错误未保留原始原因: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("错误 = %q，期望包含 %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

// TestConstraintColumnsReadErrors 覆盖 constraintColumns 的扫描与迭代失败。
func TestConstraintColumnsReadErrors(t *testing.T) {
	scanBoom, rowsBoom := errors.New("scan boom"), errors.New("rows boom")
	e := &gjMigFakeExecer{replies: []gjMigQueryReply{
		{match: matchConstraints, rows: [][]any{{"gj_mig_t", "id"}}, scanErr: scanBoom},
	}}
	_, err := constraintColumns(context.Background(), e, "PRIMARY KEY")
	if !errors.Is(err, scanBoom) || !strings.Contains(err.Error(), "migrations: 扫描 PRIMARY KEY 约束失败") {
		t.Errorf("扫描失败错误 = %v", err)
	}

	e = &gjMigFakeExecer{replies: []gjMigQueryReply{
		{match: matchConstraints, rows: [][]any{{"gj_mig_t", "id"}}, rowsErr: rowsBoom},
	}}
	_, err = constraintColumns(context.Background(), e, "UNIQUE")
	if !errors.Is(err, rowsBoom) || !strings.Contains(err.Error(), "migrations: 读取 UNIQUE 约束失败") {
		t.Errorf("迭代失败错误 = %v", err)
	}

	// 正常路径：表 -> 列集合
	e = &gjMigFakeExecer{replies: []gjMigQueryReply{
		{match: matchConstraints, rows: [][]any{{"gj_mig_t", "id"}, {"gj_mig_t", "code"}}},
	}}
	got, err := constraintColumns(context.Background(), e, "UNIQUE")
	if err != nil {
		t.Fatalf("正常路径不应报错: %v", err)
	}
	if len(got["gj_mig_t"]) != 2 || !got["gj_mig_t"]["id"] || !got["gj_mig_t"]["code"] {
		t.Errorf("约束列读取结果 = %v，期望 gj_mig_t 有 id 与 code", got)
	}
}

// TestUniqueIndexAndFriendsReadErrors 覆盖 uniqueIndexColumns / foreignKeys / plainIndexNames /
// autoNowTriggers 各自的扫描失败分支（这些函数都直接吃 Execer）。
func TestUniqueIndexAndFriendsReadErrors(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("scan boom")

	t.Run("uniqueIndexColumns", func(t *testing.T) {
		e := &gjMigFakeExecer{replies: []gjMigQueryReply{
			{match: matchUniqueIndexes, rows: [][]any{{"gj_mig_t", "code"}}, scanErr: boom},
		}}
		_, err := uniqueIndexColumns(ctx, e)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "migrations: 扫描唯一索引失败") {
			t.Errorf("错误 = %v", err)
		}
	})
	t.Run("foreignKeys", func(t *testing.T) {
		e := &gjMigFakeExecer{replies: []gjMigQueryReply{
			{match: matchForeignKeys, rows: [][]any{{"gj_mig_t", "owner_id", "gj_mig_o", "id"}}, scanErr: boom},
		}}
		_, err := foreignKeys(ctx, e)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "migrations: 扫描外键失败") {
			t.Errorf("错误 = %v", err)
		}
	})
	t.Run("plainIndexNames", func(t *testing.T) {
		e := &gjMigFakeExecer{replies: []gjMigQueryReply{
			{match: matchPlainIndexes, rows: [][]any{{"gj_mig_t", "code", "gj_mig_t_code_idx"}}, scanErr: boom},
		}}
		_, err := plainIndexNames(ctx, e)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "migrations: 扫描索引失败") {
			t.Errorf("错误 = %v", err)
		}
	})
	t.Run("autoNowTriggers", func(t *testing.T) {
		e := &gjMigFakeExecer{replies: []gjMigQueryReply{
			{match: matchAutoNow, rows: [][]any{{"gj_mig_t", `updated\000`, 17}}, scanErr: boom},
		}}
		_, err := autoNowTriggers(ctx, e)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "migrations: 扫描 auto_now 触发器失败") {
			t.Errorf("错误 = %v", err)
		}
	})
}

// TestAutoNowTriggersParsesArgsAndSkipsEmptyColumn 覆盖 tgargs 解析：
// 只取第一个 NUL 分隔的参数当列名；参数为空（取不到列名）的触发器要被跳过。
func TestAutoNowTriggersParsesArgsAndSkipsEmptyColumn(t *testing.T) {
	e := &gjMigFakeExecer{replies: []gjMigQueryReply{
		{match: matchAutoNow, rows: [][]any{
			{"gj_mig_t", `updated_at\000extra`, 17},
			{"gj_mig_t", `created_at\000`, 7},
			{"gj_mig_t", ``, 7},      // 没有参数 -> 跳过
			{"gj_mig_t", `\000x`, 7}, // 第一个参数为空 -> 跳过
		}},
	}}
	got, err := autoNowTriggers(context.Background(), e)
	if err != nil {
		t.Fatalf("autoNowTriggers 失败: %v", err)
	}
	if len(got) != 1 || len(got["gj_mig_t"]) != 2 {
		t.Fatalf("触发器读取结果 = %v，期望只含 gj_mig_t 的两列", got)
	}
	if got["gj_mig_t"]["updated_at"] != 17 || got["gj_mig_t"]["created_at"] != 7 {
		t.Errorf("tgtype 读取结果 = %v", got["gj_mig_t"])
	}
}

// TestSnapshotFromDBIgnoresPhantomRefs 喂进「引用了不存在的表/列」的约束、索引与触发器行：
// 这些都必须是安全的 no-op（真实库里 DROP/重建期间的元数据读取可能看到这种残留）。
func TestSnapshotFromDBIgnoresPhantomRefs(t *testing.T) {
	ctx := context.Background()
	replies := []gjMigQueryReply{
		{
			match: matchColumns,
			rows: [][]any{
				{"gj_mig_a", "id", "bigint", "NO", "nextval('gj_mig_a_id_seq'::regclass)"},
				{"gj_mig_a", "code", "text", "NO", ""},
			},
		},
		{
			match: matchConstraints,
			arg0:  "PRIMARY KEY",
			rows: [][]any{
				{"gj_mig_a", "id"},
				{"gj_mig_ghost", "id"},   // 表不在快照里
				{"gj_mig_a", "ghost_id"}, // 列不在表里
			},
		},
		{
			match: matchConstraints,
			arg0:  "UNIQUE",
			rows: [][]any{
				{"gj_mig_ghost", "code"},  // 表不在快照里
				{"gj_mig_a", "ghost_col"}, // 列不在表里
				{"gj_mig_a", "code"},
			},
		},
		{
			match: matchUniqueIndexes,
			rows:  [][]any{{"gj_mig_a", "code"}},
		},
		{
			match: matchForeignKeys,
			rows: [][]any{
				{"gj_mig_ghost", "id", "gj_mig_a", "id"},   // 表不在快照里
				{"gj_mig_a", "ghost_fk", "gj_mig_a", "id"}, // 列不在表里
				{"gj_mig_a", "id", "gj_mig_a", "code"},
			},
		},
		{
			match: matchPlainIndexes,
			rows: [][]any{
				{"gj_mig_ghost", "code", "gj_mig_ghost_code_idx"}, // 表不在快照里
				{"gj_mig_a", "ghost_idx", "gj_mig_a_ghost_idx"},   // 列不在表里
				{"gj_mig_a", "code", "gj_mig_a_code_idx"},
			},
		},
		{
			match: matchAutoNow,
			rows: [][]any{
				{"gj_mig_ghost", `code\000`, 17}, // 表不在快照里
				{"gj_mig_a", `ghost_ts\000`, 17}, // 列不在表里
				{"gj_mig_a", `code\000`, 7},      // auto_now_add
				{"gj_mig_a", `id\000`, 17},       // auto_now
			},
		},
	}
	snap, err := SnapshotFromDB(ctx, &gjMigFakeExecer{replies: replies})
	if err != nil {
		t.Fatalf("SnapshotFromDB 失败: %v", err)
	}
	if len(snap.Tables) != 1 {
		t.Fatalf("快照只应有 gj_mig_a 一张表，实际 %v", snap.Tables)
	}
	tbl := snap.Tables["gj_mig_a"]
	if len(tbl.Columns) != 2 {
		t.Fatalf("gj_mig_a 只应有两列，实际 %v", tbl.Columns)
	}
	id := tbl.Columns["id"]
	if !id.PK || !id.Auto || id.Nullable {
		t.Errorf("id 应为 PK+Auto 且非空：%+v", id)
	}
	if id.FKTable != "gj_mig_a" || id.FKColumn != "code" {
		t.Errorf("id 的外键 = %s.%s，期望 gj_mig_a.code", id.FKTable, id.FKColumn)
	}
	if id.IndexName != "" || !id.AutoNow || id.AutoNowAdd {
		t.Errorf("id 不应有索引名且应为 auto_now：%+v", id)
	}
	code := tbl.Columns["code"]
	if !code.Unique || code.Nullable {
		t.Errorf("code 应为 UNIQUE 且非空：%+v", code)
	}
	if code.IndexName != "gj_mig_a_code_idx" {
		t.Errorf("code 索引名 = %q，期望 gj_mig_a_code_idx", code.IndexName)
	}
	if code.AutoNow || !code.AutoNowAdd {
		t.Errorf("code 应为 auto_now_add：%+v", code)
	}
}

// TestSnapshotFromDBMergesUniqueIndexIntoEmptyTable 覆盖「索引唯一列落在 uniqueCols 里还没有的表上」：
// uniqueCols[tblName] 为 nil 时必须新建内层 map，否则写入会 panic。
func TestSnapshotFromDBMergesUniqueIndexIntoEmptyTable(t *testing.T) {
	ctx := context.Background()
	replies := []gjMigQueryReply{
		{match: matchColumns, rows: [][]any{{"gj_mig_b", "code", "text", "NO", ""}}},
		{match: matchConstraints}, // 没有 UNIQUE 约束
		{match: matchUniqueIndexes, rows: [][]any{{"gj_mig_b", "code"}}},
		{match: matchForeignKeys},
		{match: matchPlainIndexes},
		{match: matchAutoNow},
	}
	snap, err := SnapshotFromDB(ctx, &gjMigFakeExecer{replies: replies})
	if err != nil {
		t.Fatalf("SnapshotFromDB 失败: %v", err)
	}
	if !snap.Tables["gj_mig_b"].Columns["code"].Unique {
		t.Errorf("唯一索引覆盖的列应标记为 UNIQUE: %+v", snap.Tables["gj_mig_b"].Columns["code"])
	}
}

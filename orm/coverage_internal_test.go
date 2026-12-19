package orm

import (
	"context"
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// covRelAuthor / covRelBook 是包内测试专用的小模型：只用于检查 SQL 生成与元数据，
// 不连数据库（表名由默认规则得到，不会真的建表）。
type covRelAuthor struct {
	ID   int64 `db:"pk;auto"`
	Name string
}

type covRelBook struct {
	ID       int64 `db:"pk;auto"`
	Title    string
	AuthorID int64         `db:"fk=cov_rel_authors.id"`
	Author   *covRelAuthor `db:"-"`
}

// TestTxFrom 覆盖 txFrom 对 nil context 与普通 context 的处理。
func TestTxFrom(t *testing.T) {
	if tx, ok := txFrom(nil); ok || tx != nil {
		t.Errorf("txFrom(nil) 应返回 (nil, false)，得到 (%v, %v)", tx, ok)
	}
	if tx, ok := txFrom(context.Background()); ok || tx != nil {
		t.Errorf("无事务的 ctx 应返回 (nil, false)，得到 (%v, %v)", tx, ok)
	}
}

// TestPkOfWithoutPK 覆盖 pkOf 对没有主键的元数据的兜底返回值。
func TestPkOfWithoutPK(t *testing.T) {
	rv := reflect.ValueOf(covRelBook{})
	if got := pkOf(&Meta{}, rv); got != nil {
		t.Errorf("无主键元数据的 pkOf 应返回 nil，得到 %v", got)
	}
	m := MetaOf[covRelBook]()
	if got := pkOf(m, rv); got != int64(0) {
		t.Errorf("pkOf 应返回主键当前值 0，得到 %v", got)
	}
}

// TestCompileQEdgeKinds 覆盖 compileQ 的空 NOT 与未知条件类型。
func TestCompileQEdgeKinds(t *testing.T) {
	rc := rootCtx(MetaOf[covRelBook]())
	var args []any

	// 空 NOT（正常路径构造不出来，直接给零值 items）
	s, err := compileQ(Q{kind: qNot}, rc, &args)
	if err != nil || s != "TRUE" {
		t.Errorf("空 NOT 应编译成 TRUE，得到 %q err=%v", s, err)
	}
	// 未知 kind
	if _, err := compileQ(Q{kind: qKind(99)}, rc, &args); err == nil {
		t.Error("未知条件类型应报错")
	}
}

// TestScanRowDestValidation 覆盖 scanRow 对非法扫描目标的检查（不需要真实 rows）。
func TestScanRowDestValidation(t *testing.T) {
	m := MetaOf[covRelBook]()

	if err := scanRow(nil, m, nil); err == nil {
		t.Error("nil 目标应报错")
	}
	if err := scanRow(nil, m, covRelBook{}); err == nil {
		t.Error("非指针目标应报错")
	}
	if err := scanRow(nil, m, &covRelAuthor{}); err == nil {
		t.Error("目标类型与模型不符应报错")
	}
}

// TestResolveRelationsEmpty 覆盖 resolveRelations 在没有 SelectRelated 时的短路返回。
func TestResolveRelationsEmpty(t *testing.T) {
	q := &QuerySet[covRelBook]{meta: MetaOf[covRelBook]()}
	rels, err := q.resolveRelations()
	if err != nil || rels != nil {
		t.Errorf("没有关联字段时应返回 (nil, nil)，得到 (%v, %v)", rels, err)
	}
}

// TestJoinedSelectSQLClauses 覆盖 joinedSelectSQL 的 LIMIT / OFFSET / FOR UPDATE 拼接
// （FOR UPDATE 与 LEFT JOIN 组合会被 PG 拒绝，故直接检查生成的 SQL）。
func TestJoinedSelectSQLClauses(t *testing.T) {
	m := MetaOf[covRelBook]()
	q := &QuerySet[covRelBook]{
		meta:    m,
		table:   m.Table,
		related: []string{"Author"},
		limit:   2,
		offset:  1,
		forUpd:  true,
	}
	rels, err := q.resolveRelations()
	if err != nil {
		t.Fatalf("resolveRelations 失败: %v", err)
	}
	sql, _, err := q.joinedSelectSQL(rels)
	if err != nil {
		t.Fatalf("joinedSelectSQL 失败: %v", err)
	}
	for _, want := range []string{"LEFT JOIN", "LIMIT 2", "OFFSET 1", "FOR UPDATE"} {
		if !strings.Contains(sql, want) {
			t.Errorf("生成的 SQL 缺少 %q: %s", want, sql)
		}
	}
}

// TestAggregateResultInt64 覆盖 Int64 对 pgx 各种返回类型的转换。
func TestAggregateResultInt64(t *testing.T) {
	res := &AggregateResult{values: map[string]any{
		"nil":     nil,
		"int64":   int64(7),
		"int32":   int32(3),
		"int":     5,
		"float":   float64(2.9),
		"numOk":   pgtype.Numeric{Int: big.NewInt(42), Valid: true},
		"numBad":  pgtype.Numeric{Valid: false},
		"numFrac": pgtype.Numeric{Int: big.NewInt(5), Exp: -1, Valid: true},
		"i8Ok":    pgtype.Int8{Int64: 9, Valid: true},
		"i8Bad":   pgtype.Int8{Valid: false},
		"i4Ok":    pgtype.Int4{Int32: 4, Valid: true},
		"i4Bad":   pgtype.Int4{Valid: false},
		"f8Ok":    pgtype.Float8{Float64: 2.9, Valid: true},
		"f8Bad":   pgtype.Float8{Valid: false},
		"text":    "not-a-number",
	}}
	cases := map[string]int64{
		"missing": 0,
		"nil":     0,
		"int64":   7,
		"int32":   3,
		"int":     5,
		"float":   2,
		"numOk":   42,
		"numBad":  0,
		"numFrac": 0,
		"i8Ok":    9,
		"i8Bad":   0,
		"i4Ok":    4,
		"i4Bad":   0,
		"f8Ok":    2,
		"f8Bad":   0,
		"text":    0,
	}
	for key, want := range cases {
		if got := res.Int64(key); got != want {
			t.Errorf("Int64(%q) = %d, want %d", key, got, want)
		}
	}
}

// TestAggregateResultFloat64 覆盖 Float64 对 pgx 各种返回类型的转换。
func TestAggregateResultFloat64(t *testing.T) {
	res := &AggregateResult{values: map[string]any{
		"nil":     nil,
		"float":   float64(1.5),
		"int64":   int64(3),
		"int32":   int32(2),
		"numOk":   pgtype.Numeric{Int: big.NewInt(15), Exp: -1, Valid: true},
		"numBad":  pgtype.Numeric{Valid: false},
		"f8Ok":    pgtype.Float8{Float64: 4.25, Valid: true},
		"f8Bad":   pgtype.Float8{Valid: false},
		"i8Ok":    pgtype.Int8{Int64: 6, Valid: true},
		"i8Bad":   pgtype.Int8{Valid: false},
		"boolean": true,
	}}
	cases := map[string]float64{
		"missing": 0,
		"nil":     0,
		"float":   1.5,
		"int64":   3,
		"int32":   2,
		"numOk":   1.5,
		"numBad":  0,
		"f8Ok":    4.25,
		"f8Bad":   0,
		"i8Ok":    6,
		"i8Bad":   0,
		"boolean": 0,
	}
	for key, want := range cases {
		if got := res.Float64(key); got != want {
			t.Errorf("Float64(%q) = %v, want %v", key, got, want)
		}
	}
}

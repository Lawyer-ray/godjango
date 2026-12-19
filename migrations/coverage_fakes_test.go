package migrations

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// gjMigFakeRows 是可编程的 pgx.Rows：按预置的行数据依次吐给 Scan，
// 并可注入 Scan 失败或迭代中途失败（rows.Err()），用来覆盖读结果的错误分支。
type gjMigFakeRows struct {
	rows    [][]any // 每行的列值，按扫描目标顺序排列
	scanErr error   // 非空时 Scan 直接返回它（模拟列类型无法扫描到目标类型）
	err     error   // rows.Err() 的返回值（模拟迭代中途断流）
	i       int
	closed  bool
}

func (r *gjMigFakeRows) Next() bool {
	if r.i >= len(r.rows) {
		r.closed = true
		return false
	}
	r.i++
	return true
}

func (r *gjMigFakeRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if r.i == 0 || r.i > len(r.rows) {
		return errors.New("gjMigFakeRows: 必须先调用 Next 再 Scan")
	}
	row := r.rows[r.i-1]
	if len(row) != len(dest) {
		return fmt.Errorf("gjMigFakeRows: 行有 %d 列，扫描目标 %d 个", len(row), len(dest))
	}
	for j, d := range dest {
		switch p := d.(type) {
		case *string:
			s, ok := row[j].(string)
			if !ok {
				return fmt.Errorf("gjMigFakeRows: 第 %d 列是 %T，无法扫描到 *string", j, row[j])
			}
			*p = s
		case *int:
			n, ok := row[j].(int)
			if !ok {
				return fmt.Errorf("gjMigFakeRows: 第 %d 列是 %T，无法扫描到 *int", j, row[j])
			}
			*p = n
		default:
			return fmt.Errorf("gjMigFakeRows: 不支持的扫描目标 %T", d)
		}
	}
	return nil
}

func (r *gjMigFakeRows) Close()                                       { r.closed = true }
func (r *gjMigFakeRows) Err() error                                   { return r.err }
func (r *gjMigFakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *gjMigFakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *gjMigFakeRows) RawValues() [][]byte                          { return nil }
func (r *gjMigFakeRows) Conn() *pgx.Conn                              { return nil }
func (r *gjMigFakeRows) TypeMap() *pgtype.Map                         { return nil }
func (r *gjMigFakeRows) Values() ([]any, error) {
	return nil, errors.New("gjMigFakeRows: Values 未实现")
}

// gjMigQueryReply 预置一次 Query 的返回：SQL 含 match 才命中，
// 三个错误字段分别模拟「查询本身失败」「扫描失败」「迭代中途失败」。
type gjMigQueryReply struct {
	match    string // SQL 里必须包含的子串
	arg0     string // 非空时还要求 args[0] 等于它（用于区分同类查询的不同参数）
	rows     [][]any
	queryErr error
	scanErr  error
	rowsErr  error
}

// gjMigFakeExecer 按 gjMigQueryReply 匹配分发出 Query；未命中即报错，
// 这样测试里漏配某条查询会直接失败而不是静默通过。
type gjMigFakeExecer struct {
	replies []gjMigQueryReply
	execErr error
	execSQL []string // 记录被执行的 SQL
}

func (e *gjMigFakeExecer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	for _, r := range e.replies {
		if !strings.Contains(sql, r.match) {
			continue
		}
		if r.arg0 != "" {
			if len(args) == 0 {
				continue
			}
			if got, ok := args[0].(string); !ok || got != r.arg0 {
				continue
			}
		}
		if r.queryErr != nil {
			return nil, r.queryErr
		}
		return &gjMigFakeRows{rows: r.rows, scanErr: r.scanErr, err: r.rowsErr}, nil
	}
	return nil, fmt.Errorf("gjMigFakeExecer: SQL 没有预置回复: %s", sql)
}

func (e *gjMigFakeExecer) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	e.execSQL = append(e.execSQL, sql)
	if e.execErr != nil {
		return pgconn.CommandTag{}, e.execErr
	}
	return pgconn.CommandTag{}, nil
}

func (e *gjMigFakeExecer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return gjMigErrRow{err: fmt.Errorf("gjMigFakeExecer: QueryRow 未预置回复: %s", sql)}
}

// gjMigErrRow 是总返回错误的 pgx.Row（占位，满足 orm.Execer）。
type gjMigErrRow struct{ err error }

func (r gjMigErrRow) Scan(dest ...any) error { return r.err }

package orm

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
)

// rowScanner 把一行数据库值扫描进目标 struct。
// 与 Django 的 Model.from_db 对应：按列名匹配字段，支持 NULL、JSONB。
type rowScanner struct {
	meta   *Meta
	values []any // 与 meta.Fields 对齐的扫描目标（scanDest）
	cols   []uint32
}

// scanDest 返回每个字段的扫描目标；NULL 字段用 **T 承载（NULL → nil）。
func scanDest(m *Meta) []any {
	dests := make([]any, len(m.Fields))
	for i, f := range m.Fields {
		ptr := reflect.New(f.Type) // *T
		// 若字段可空，用 **T 承载 NULL（pgx 支持）。
		if f.Nullable {
			dests[i] = reflect.New(reflect.PtrTo(f.Type)).Interface()
		} else {
			dests[i] = ptr.Interface()
		}
	}
	return dests
}

// scanRow 读取一行到 dest（*T）。
func scanRow(rows pgx.Rows, m *Meta, dest any) error {
	target := reflect.ValueOf(dest)
	if target.Kind() != reflect.Ptr || target.IsNil() {
		return fmt.Errorf("orm: Scan 目标必须是非 nil 指针，收到 %T", dest)
	}
	elem := target.Elem()
	if elem.Type() != m.Type {
		return fmt.Errorf("orm: Scan 目标类型 %s 与模型 %s 不符", elem.Type(), m.Type)
	}
	dests := make([]any, len(m.Fields))
	for i, f := range m.Fields {
		fv := elem.FieldByName(f.GoName)
		if f.Nullable {
			dests[i] = reflect.New(reflect.PtrTo(f.Type)).Interface()
		} else {
			dests[i] = reflect.New(f.Type).Interface()
		}
		_ = fv
	}
	if err := rows.Scan(dests...); err != nil {
		return err
	}
	// 把值搬进 struct。
	for i, f := range m.Fields {
		fv := elem.FieldByName(f.GoName)
		if f.Nullable {
			p := reflect.ValueOf(dests[i]).Elem() // *T
			if p.IsNil() {
				fv.Set(reflect.Zero(f.Type))
				continue
			}
			fv.Set(p.Elem())
			continue
		}
		fv.Set(reflect.ValueOf(dests[i]).Elem())
	}
	return nil
}

// scanRows 把全部行扫描成 []T。
func scanRows[T any](rows pgx.Rows, m *Meta) ([]T, error) {
	var out []T
	for rows.Next() {
		var item T
		if err := scanRow(rows, m, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// scanRowsFields 把全部行扫描成 []T，但只扫描 fields 里的列
// （Only/Defer 投影用；未投影的字段保持零值）。
func scanRowsFields[T any](rows pgx.Rows, fields []*Field) ([]T, error) {
	var out []T
	for rows.Next() {
		var item T
		if err := scanRowFields(rows, fields, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// scanRowFields 读取一行到 dest（*T），只扫描 fields 里的列。
func scanRowFields(rows pgx.Rows, fields []*Field, dest any) error {
	elem := reflect.ValueOf(dest).Elem()
	dests := make([]any, len(fields))
	for i, f := range fields {
		if f.Nullable {
			dests[i] = reflect.New(reflect.PtrTo(f.Type)).Interface()
		} else {
			dests[i] = reflect.New(f.Type).Interface()
		}
	}
	if err := rows.Scan(dests...); err != nil {
		return err
	}
	for i, f := range fields {
		fv := elem.FieldByName(f.GoName)
		if f.Nullable {
			p := reflect.ValueOf(dests[i]).Elem()
			if p.IsNil() {
				fv.Set(reflect.Zero(f.Type))
				continue
			}
			fv.Set(p.Elem())
			continue
		}
		fv.Set(reflect.ValueOf(dests[i]).Elem())
	}
	return nil
}

// jsonValue 把字段值转成可存 JSONB 的值。
//
// 关键点：pgx 的 JSONCodec 对 Go string/[]byte 是原样写入（不转义），
// 所以不能直接把字符串丢给 JSONB 列——必须经 json.Marshal 统一处理，
// 否则 `*string` 字段写 `abc` 会报 22P02（非法 JSON），写 `{"a":1}` 则会
// 得到非字符串值。指针只负责判 nil（nil → SQL NULL），其余一律 marshal。
func jsonValue(v any) (any, error) {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil, nil
	}
	b, err := json.Marshal(rv.Interface())
	if err != nil {
		return nil, fmt.Errorf("orm: JSON 序列化失败: %w", err)
	}
	return string(b), nil
}

// queryValues 返回用于 SELECT 的列列表（不带表别名）。
func selectColumns(m *Meta) string {
	cols := make([]string, len(m.Fields))
	for i, f := range m.Fields {
		cols[i] = quoteIdent(f.Column)
	}
	return joinCols(cols)
}

func joinCols(cols []string) string {
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += ", "
		}
		out += c
	}
	return out
}

// queryRowContext 是 pgx QueryRow 的小包装（便于替换/测试）。
func queryRowContext[T any](ctx context.Context, q Execer, sql string, m *Meta, args ...any) (*T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if rows.Next() {
		var item T
		if err := scanRow(rows, m, &item); err != nil {
			return nil, err
		}
		return &item, nil
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, ErrNotFound
}

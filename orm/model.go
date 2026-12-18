package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// SaveMode 表示 Save 的操作模式。
type SaveMode int

const (
	// ModeCreate 只插入。
	ModeCreate SaveMode = iota
	// ModeUpdate 只更新。
	ModeUpdate
	// ModeUpsert 插入或更新（按主键判断）。
	ModeUpsert
)

// insertModel 把模型值插入数据库，回填自增主键与 auto_now 字段。
func insertModel[T any](ctx context.Context, e Execer, m *Meta, item *T) error {
	rv := reflect.ValueOf(item).Elem()
	now := time.Now()
	cols := make([]string, 0, len(m.Fields))
	phs := make([]string, 0, len(m.Fields))
	args := make([]any, 0, len(m.Fields))
	for _, f := range m.Fields {
		fv := rv.FieldByName(f.GoName)
		if f.Auto {
			// 自增列：默认值 0 时交给数据库生成；非 0 时按显式值插入。
			if fv.IsZero() {
				continue
			}
		}
		if f.AutoNowAdd || f.AutoNow {
			if f.Type == timeType {
				fv.Set(reflect.ValueOf(now))
			}
		}
		val, err := fieldToDB(f, fv)
		if err != nil {
			return err
		}
		cols = append(cols, quoteIdent(f.Column))
		args = append(args, val)
		phs = append(phs, fmt.Sprintf("$%d", len(args)))
	}
	sql := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdent(m.Table), strings.Join(cols, ", "), strings.Join(phs, ", "))
	if m.PK != nil && m.PK.Auto {
		sql += fmt.Sprintf(" RETURNING %s", quoteIdent(m.PK.Column))
		var id int64
		if err := e.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			return fmt.Errorf("orm: 插入失败: %w", err)
		}
		setPK(m, rv, id)
	} else {
		if _, err := e.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("orm: 插入失败: %w", err)
		}
	}
	return nil
}

// updateModel 按主键更新一行。
func updateModel[T any](ctx context.Context, e Execer, m *Meta, item *T) (bool, error) {
	rv := reflect.ValueOf(item).Elem()
	pkVal := rv.FieldByName(m.PK.GoName).Interface()
	now := time.Now()
	sets := make([]string, 0, len(m.Fields))
	args := make([]any, 0, len(m.Fields))
	for _, f := range m.Fields {
		if f.PK {
			continue
		}
		fv := rv.FieldByName(f.GoName)
		if f.AutoNow && f.Type == timeType {
			fv.Set(reflect.ValueOf(now))
		}
		val, err := fieldToDB(f, fv)
		if err != nil {
			return false, err
		}
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", quoteIdent(f.Column), len(args)))
	}
	args = append(args, pkVal)
	sql := fmt.Sprintf("UPDATE %s SET %s WHERE %s = $%d", quoteIdent(m.Table), strings.Join(sets, ", "), quoteIdent(m.PK.Column), len(args))
	tag, err := e.Exec(ctx, sql, args...)
	if err != nil {
		return false, fmt.Errorf("orm: 更新失败: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// deleteModel 按主键删除一行。
func deleteModel(ctx context.Context, e Execer, m *Meta, pk any) (bool, error) {
	sql := fmt.Sprintf("DELETE FROM %s WHERE %s = $1", quoteIdent(m.Table), quoteIdent(m.PK.Column))
	tag, err := e.Exec(ctx, sql, pk)
	if err != nil {
		return false, fmt.Errorf("orm: 删除失败: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// fieldToDB 把 Go 字段值转为数据库参数值。
//
// 约定：Nullable 字段的「零值 → SQL NULL」（包括 nil map / nil slice / nil 指针）；
// 这条约定对 KindJSON 同样适用——`db:"json;null"` 的 nil map 必须存 SQL NULL
// 而不是 JSON 的 `null` 字面量，否则 `WHERE col IS NULL` 查不到。
func fieldToDB(f *Field, fv reflect.Value) (any, error) {
	if f.Nullable && fv.IsZero() {
		return nil, nil
	}
	if f.Kind == KindJSON {
		return jsonValue(fv.Interface())
	}
	return fv.Interface(), nil
}

func setPK(m *Meta, rv reflect.Value, id int64) {
	fv := rv.FieldByName(m.PK.GoName)
	switch fv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		fv.SetInt(id)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		fv.SetUint(uint64(id))
	}
}

// Create 插入一条记录（回填自增主键与 auto_now 时间）。
// 用法：orm.Create(ctx, db, &User{Name: "x"})
func Create[T any](ctx context.Context, db *DB, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	db.Register(m)
	return insertModel(ctx, db.Pool, m, item)
}

// CreateWith 在指定 Execer（事务）中插入。
func CreateWith[T any](ctx context.Context, e Execer, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	return insertModel(ctx, e, m, item)
}

// Save 按主键自动选择插入或更新：主键为 0 视为新对象。
func Save[T any](ctx context.Context, db *DB, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	db.Register(m)
	rv := reflect.ValueOf(item).Elem()
	if rv.FieldByName(m.PK.GoName).IsZero() {
		return insertModel(ctx, db.Pool, m, item)
	}
	ok, err := updateModel(ctx, db.Pool, m, item)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// SaveWith 在事务中 Save。
func SaveWith[T any](ctx context.Context, e Execer, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(item).Elem()
	if rv.FieldByName(m.PK.GoName).IsZero() {
		return insertModel(ctx, e, m, item)
	}
	ok, err := updateModel(ctx, e, m, item)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// Delete 按主键删除 item 对应的行。
func Delete[T any](ctx context.Context, db *DB, item *T) (bool, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return false, err
	}
	db.Register(m)
	rv := reflect.ValueOf(item).Elem()
	pk := rv.FieldByName(m.PK.GoName).Interface()
	return deleteModel(ctx, db.Pool, m, pk)
}

// DeleteByPK 按主键值删除。
func DeleteByPK[T any](ctx context.Context, db *DB, pk any) (bool, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return false, err
	}
	db.Register(m)
	return deleteModel(ctx, db.Pool, m, pk)
}

// GetByPK 按主键取一行；不存在返回 ErrNotFound。
func GetByPK[T any](ctx context.Context, db *DB, pk any) (*T, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return nil, err
	}
	db.Register(m)
	sql := fmt.Sprintf("SELECT %s FROM %s AS %s WHERE %s = $1", selectColumns(m), quoteIdent(m.Table), quoteIdent("t"), aliasCol("t", m.PK.Column))
	return queryRowContext[T](ctx, db.Pool, sql, m, pk)
}

// GetByPKWith 在事务中按主键取一行。
func GetByPKWith[T any](ctx context.Context, e Execer, pk any) (*T, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return nil, err
	}
	sql := fmt.Sprintf("SELECT %s FROM %s AS %s WHERE %s = $1", selectColumns(m), quoteIdent(m.Table), quoteIdent("t"), aliasCol("t", m.PK.Column))
	return queryRowContext[T](ctx, e, sql, m, pk)
}

// SelectRelated 预取外键目标：对已返回的 items 按 FK 字段批量查询关联表并回填。
// fkField 是 FK 字段的 Go 名；返回已加载的外键值仍由调用方使用 FKs 映射查询。
func prefetchFK[T any, R any](ctx context.Context, q *QuerySet[T], items []T, fkField string) (map[any]*R, error) {
	f := q.meta.FieldByGoName(fkField)
	if f == nil || f.Kind != KindFK {
		return nil, fmt.Errorf("orm: %s 不是外键字段", fkField)
	}
	ids := make([]any, 0, len(items))
	seen := map[any]bool{}
	rv := reflect.ValueOf(items)
	for i := 0; i < rv.Len(); i++ {
		v := rv.Index(i).FieldByName(fkField).Interface()
		if v == nil {
			continue
		}
		if !seen[v] {
			seen[v] = true
			ids = append(ids, v)
		}
	}
	if len(ids) == 0 {
		return map[any]*R{}, nil
	}
	receivers, err := NewQuerySet[R](q.db).WithExec(q.execer()).Filter(New("id", "IN", ids)).All(ctx)
	if err != nil {
		return nil, err
	}
	metaR, err := MetaOfType(reflect.TypeOf((*R)(nil)).Elem())
	if err != nil {
		return nil, err
	}
	out := make(map[any]*R, len(receivers))
	for i := range receivers {
		r := receivers[i]
		pk := reflect.ValueOf(&r).Elem().FieldByName(metaR.PK.GoName).Interface()
		out[pk] = &receivers[i]
	}
	return out, nil
}

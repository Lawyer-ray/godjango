package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/Lawyer-ray/godjango/signals"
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
	// 只有自增主键等无可插入列时，PG 不接受 `INSERT INTO t () VALUES ()`，
	// 必须用 `DEFAULT VALUES` 语法。
	var sql string
	if len(cols) == 0 {
		sql = fmt.Sprintf("INSERT INTO %s DEFAULT VALUES", quoteIdent(m.Table))
	} else {
		sql = fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdent(m.Table), strings.Join(cols, ", "), strings.Join(phs, ", "))
	}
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
	if len(sets) == 0 {
		// 模型只有主键列：没有可 SET 的字段，改为检查该行是否存在。
		var exists bool
		sql := fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE %s = $1)", quoteIdent(m.Table), quoteIdent(m.PK.Column))
		if err := e.QueryRow(ctx, sql, pkVal).Scan(&exists); err != nil {
			return false, fmt.Errorf("orm: 更新失败: %w", err)
		}
		return exists, nil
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

// pkOf 取模型当前的主键值（用于信号 payload）；主键未回填时返回零值。
func pkOf(m *Meta, rv reflect.Value) any {
	if m.PK == nil {
		return nil
	}
	return rv.FieldByName(m.PK.GoName).Interface()
}

// Create 插入一条记录（回填自增主键与 auto_now 时间）。
// 与 Django 一致：插入前后分别发 PreSave / PostSave（payload: {table, pk}）。
// 用法：orm.Create(ctx, db, &User{Name: "x"})
func Create[T any](ctx context.Context, db *DB, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	db.Register(m)
	signals.EmitPreSave(m.Table, pkOf(m, reflect.ValueOf(item).Elem()))
	if err := insertModel(ctx, db.writeExecer(ctx), m, item); err != nil {
		return err
	}
	signals.EmitPostSave(m.Table, pkOf(m, reflect.ValueOf(item).Elem()))
	return nil
}

// CreateWith 在指定 Execer（事务）中插入。
func CreateWith[T any](ctx context.Context, e Execer, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	signals.EmitPreSave(m.Table, pkOf(m, reflect.ValueOf(item).Elem()))
	if err := insertModel(ctx, e, m, item); err != nil {
		return err
	}
	signals.EmitPostSave(m.Table, pkOf(m, reflect.ValueOf(item).Elem()))
	return nil
}

// Save 按主键自动选择插入或更新：主键为 0 视为新对象。
// 保存前后分别发 PreSave / PostSave。
func Save[T any](ctx context.Context, db *DB, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	db.Register(m)
	rv := reflect.ValueOf(item).Elem()
	signals.EmitPreSave(m.Table, pkOf(m, rv))
	if rv.FieldByName(m.PK.GoName).IsZero() {
		if err := insertModel(ctx, db.writeExecer(ctx), m, item); err != nil {
			return err
		}
		signals.EmitPostSave(m.Table, pkOf(m, rv))
		return nil
	}
	ok, err := updateModel(ctx, db.writeExecer(ctx), m, item)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	signals.EmitPostSave(m.Table, pkOf(m, rv))
	return nil
}

// SaveWith 在事务中 Save。
func SaveWith[T any](ctx context.Context, e Execer, item *T) error {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(item).Elem()
	signals.EmitPreSave(m.Table, pkOf(m, rv))
	if rv.FieldByName(m.PK.GoName).IsZero() {
		if err := insertModel(ctx, e, m, item); err != nil {
			return err
		}
		signals.EmitPostSave(m.Table, pkOf(m, rv))
		return nil
	}
	ok, err := updateModel(ctx, e, m, item)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	signals.EmitPostSave(m.Table, pkOf(m, rv))
	return nil
}

// Delete 按主键删除 item 对应的行。
// 删除前后分别发 PreDelete / PostDelete（仅实际删除了一行时发 PostDelete）。
func Delete[T any](ctx context.Context, db *DB, item *T) (bool, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return false, err
	}
	db.Register(m)
	rv := reflect.ValueOf(item).Elem()
	pk := rv.FieldByName(m.PK.GoName).Interface()
	signals.EmitPreDelete(m.Table, pk)
	ok, err := deleteModel(ctx, db.writeExecer(ctx), m, pk)
	if err != nil {
		return ok, err
	}
	if ok {
		signals.EmitPostDelete(m.Table, pk)
	}
	return ok, nil
}

// DeleteByPK 按主键值删除。
func DeleteByPK[T any](ctx context.Context, db *DB, pk any) (bool, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return false, err
	}
	db.Register(m)
	signals.EmitPreDelete(m.Table, pk)
	ok, err := deleteModel(ctx, db.writeExecer(ctx), m, pk)
	if err != nil {
		return ok, err
	}
	if ok {
		signals.EmitPostDelete(m.Table, pk)
	}
	return ok, nil
}

// GetByPK 按主键取一行；不存在返回 ErrNotFound。
func GetByPK[T any](ctx context.Context, db *DB, pk any) (*T, error) {
	m, err := MetaOfType(reflect.TypeOf((*T)(nil)).Elem())
	if err != nil {
		return nil, err
	}
	db.Register(m)
	sql := fmt.Sprintf("SELECT %s FROM %s AS %s WHERE %s = $1", selectColumns(m), quoteIdent(m.Table), quoteIdent("t"), aliasCol("t", m.PK.Column))
	return queryRowContext[T](ctx, db.readExecer(ctx), sql, m, pk)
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

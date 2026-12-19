package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PrefetchNested 支持多层嵌套的预取（Django prefetch_related 的多级路径）。
//
// fields 是关联字段链，每一层用「<关联字段名>ID」命名约定找外键，
// 找不到时按 fk=table.col 的 FKTable 回退匹配。例如：
//
//	// 预取每本书的 Author，以及每个 Author 的 Country
//	err := orm.PrefetchNested(ctx, db.Pool, books, "Author", "Country")
//
// items 必须是 []T（或 []*T）切片；每一层的关联字段必须是 struct 或 *struct。
// 每层只发一条 IN 查询（与 PrefetchRelated 相同），不会 N+1。
func PrefetchNested(ctx context.Context, e Execer, items any, fields ...string) error {
	if len(fields) == 0 {
		return nil
	}
	rv := reflect.ValueOf(items)
	if rv.Kind() != reflect.Slice {
		return fmt.Errorf("orm: PrefetchNested 的 items 必须是切片，收到 %s", rv.Kind())
	}
	if rv.Len() == 0 {
		return nil
	}
	return prefetchNestedSlice(ctx, e, rv, fields)
}

// prefetchNestedSlice 递归处理一层预取：先预取当前切片中所有元素的 fields[0] 关联，
// 再对取到的关联对象递归处理剩余路径。
func prefetchNestedSlice(ctx context.Context, e Execer, slice reflect.Value, fields []string) error {
	elemType := slice.Type().Elem()
	isPtrElem := elemType.Kind() == reflect.Ptr
	if isPtrElem {
		elemType = elemType.Elem()
	}
	meta, err := MetaOfType(elemType)
	if err != nil {
		return err
	}
	name := fields[0]
	dstField, ok := elemType.FieldByName(name)
	if !ok {
		return fmt.Errorf("orm: 模型 %s 没有关联字段 %q", elemType.Name(), name)
	}
	dstType := dstField.Type
	dstIsPtr := dstType.Kind() == reflect.Ptr
	if dstIsPtr {
		dstType = dstType.Elem()
	}
	if dstType.Kind() != reflect.Struct {
		return fmt.Errorf("orm: 关联字段 %q 必须是 struct 或 *struct", name)
	}
	relMeta, err := MetaOfType(dstType)
	if err != nil {
		return err
	}
	fk, err := resolveFKField(meta, name, relMeta.Table)
	if err != nil {
		return err
	}

	// 收集本层所有元素的外键值（去重）。
	ids := make([]any, 0, slice.Len())
	seen := map[any]bool{}
	getElem := func(i int) reflect.Value {
		v := slice.Index(i)
		if isPtrElem {
			if v.IsNil() {
				return reflect.Value{}
			}
			return v.Elem()
		}
		return v
	}
	for i := 0; i < slice.Len(); i++ {
		el := getElem(i)
		if !el.IsValid() {
			continue
		}
		fkv := el.FieldByName(fk.GoName)
		if !fkv.IsValid() || fkv.IsZero() {
			continue
		}
		key := fkv.Interface()
		if !seen[key] {
			seen[key] = true
			ids = append(ids, key)
		}
	}
	if len(ids) == 0 {
		return nil
	}

	targetField := relMeta.PK
	if fk.FKColumn != "" {
		if f := relMeta.FieldByColumn(fk.FKColumn); f != nil {
			targetField = f
		}
	}
	phs := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		phs = append(phs, fmt.Sprintf("$%d", len(args)))
	}
	sql := fmt.Sprintf("SELECT %s FROM %s AS t WHERE t.%s IN (%s)",
		selectColumns(relMeta), quoteIdent(relMeta.Table), quoteIdent(targetField.Column), strings.Join(phs, ", "))
	rows, err := e.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("orm: PrefetchNested 查询 %s 失败: %w", relMeta.Table, err)
	}
	defer rows.Close()
	// 用反射扫描：scanRowFields 需要具体类型，这里用 reflect 构造一个 []reflect.Value。
	recs, err := scanRowsReflect(rows, relMeta)
	if err != nil {
		return err
	}
	// recs 是 []*T（每个元素是指向新分配 struct 的指针）。
	// 同一关联对象被多个父元素引用时必须共享同一指针，否则递归到下一层时
	// 会改到副本上（指针字段看不出，值字段也靠回写）。
	byKey := make(map[any]reflect.Value, len(recs))
	for _, recPtr := range recs {
		key := recPtr.Elem().FieldByName(targetField.GoName).Interface()
		byKey[key] = recPtr
	}

	// 值类型关联字段（`Author Author2`）存的是副本，递归改的是 *Author2，
	// 所以要记住「父字段 + 指针」，递归完成后再把结果拷回去。
	type valueBackfill struct {
		dstField reflect.Value
		recPtr   reflect.Value
	}
	var backfills []valueBackfill
	var next []reflect.Value // 去重后的 *T
	nextSeen := map[any]bool{}
	for i := 0; i < slice.Len(); i++ {
		el := getElem(i)
		if !el.IsValid() {
			continue
		}
		fkv := el.FieldByName(fk.GoName)
		if !fkv.IsValid() || fkv.IsZero() {
			continue
		}
		recPtr, ok := byKey[fkv.Interface()]
		if !ok {
			continue
		}
		fv := el.FieldByName(name)
		if dstIsPtr {
			fv.Set(recPtr)
		} else {
			fv.Set(recPtr.Elem())
			backfills = append(backfills, valueBackfill{dstField: fv, recPtr: recPtr})
		}
		if !nextSeen[fkv.Interface()] {
			nextSeen[fkv.Interface()] = true
			next = append(next, recPtr)
		}
	}

	if len(fields) > 1 && len(next) > 0 {
		ptrType := reflect.PtrTo(dstType)
		nextSlice := reflect.MakeSlice(reflect.SliceOf(ptrType), len(next), len(next))
		for i, rec := range next {
			nextSlice.Index(i).Set(rec)
		}
		if err := prefetchNestedSlice(ctx, e, nextSlice, fields[1:]); err != nil {
			return err
		}
		for _, bf := range backfills {
			bf.dstField.Set(bf.recPtr.Elem())
		}
	}
	return nil
}

// resolveFKField 找「关联字段 name → 被关联表 relTable」对应的外键字段：
// 先按 <name>ID 精确匹配，再按 FKTable 回退。
func resolveFKField(meta *Meta, name, relTable string) (*Field, error) {
	if f := meta.FieldByGoName(name + "ID"); f != nil && f.Kind == KindFK {
		return f, nil
	}
	for _, f := range meta.Fields {
		if f.Kind == KindFK && f.FKTable == relTable {
			return f, nil
		}
	}
	return nil, fmt.Errorf("orm: 无法为关联 %q 找到指向表 %s 的外键字段", name, relTable)
}

// scanRowsReflect 用反射把全部行扫描成 []reflect.Value，每个元素是指向新分配 struct 的指针（*T）。
// 兼容 NULL 字段（Nullable 用 **T 承载）。
func scanRowsReflect(rows pgx.Rows, m *Meta) ([]reflect.Value, error) {
	var out []reflect.Value
	for rows.Next() {
		v := reflect.New(m.Type) // *T
		dests := make([]any, len(m.Fields))
		for i, f := range m.Fields {
			if f.Nullable {
				dests[i] = reflect.New(reflect.PtrTo(f.Type)).Interface()
			} else {
				dests[i] = reflect.New(f.Type).Interface()
			}
		}
		if err := rows.Scan(dests...); err != nil {
			return nil, err
		}
		elem := v.Elem()
		for i, f := range m.Fields {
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
		out = append(out, v)
	}
	return out, rows.Err()
}

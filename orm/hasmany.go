package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"
)

// PrefetchMany 批量加载一对多反向关系并回填到 T 的切片字段——Django related_name 的等价物。
//
// T 上的目标字段必须是 []R 或 []*R，带 db:"-"（关系字段不落库）。父子关系按 R 的外键自动
// 识别：找 R 中 KindFK 且 FKTable == T 表名、FKColumn == T 主键列的字段（与 Django 的
// 默认 related_name 相同的推断规则）。若结构有歧义，可在字段 tag 用 `many=<child表>.<外键列>`
// 显式指定。
//
// 用法：
//
//	type Author struct {
//	    ID    int64  `db:"pk;auto"`
//	    Name  string
//	    Posts []Post `db:"-"` // 反向：Post 里有 fk=..., gj_authors.id 的字段
//	}
//	err := orm.PrefetchMany(ctx, db.Pool, authors, "Posts")
//
// 每层只发一条 `SELECT ... WHERE fk IN (...)`，无 N+1。
func PrefetchMany(ctx context.Context, e Execer, items any, fieldNames ...string) error {
	if len(fieldNames) == 0 {
		return nil
	}
	rv := reflect.ValueOf(items)
	if rv.Kind() != reflect.Slice {
		return fmt.Errorf("orm: PrefetchMany 的 items 必须是切片，收到 %s", rv.Kind())
	}
	if rv.Len() == 0 {
		return nil
	}
	elemType := rv.Type().Elem()
	isPtrElem := elemType.Kind() == reflect.Ptr
	if isPtrElem {
		elemType = elemType.Elem()
	}
	parentMeta, err := MetaOfType(elemType)
	if err != nil {
		return err
	}
	for _, name := range fieldNames {
		if err := prefetchOneMany(ctx, e, rv, isPtrElem, elemType, parentMeta, name); err != nil {
			return err
		}
	}
	return nil
}

// prefetchOneMany 处理 T → []R 这一条反向关系的加载与回填。
func prefetchOneMany(ctx context.Context, e Execer, slice reflect.Value, isPtrElem bool, elemType reflect.Type, parentMeta *Meta, fieldName string) error {
	sf, ok := elemType.FieldByName(fieldName)
	if !ok {
		return fmt.Errorf("orm: 模型 %s 没有字段 %q", elemType.Name(), fieldName)
	}
	if sf.Type.Kind() != reflect.Slice {
		return fmt.Errorf("orm: PrefetchMany 的目标字段 %q 必须是切片，实际 %s", fieldName, sf.Type)
	}
	childType := sf.Type.Elem()
	isPtrChild := childType.Kind() == reflect.Ptr
	if isPtrChild {
		childType = childType.Elem()
	}
	if childType.Kind() != reflect.Struct {
		return fmt.Errorf("orm: PrefetchMany 的目标字段 %q 切片元素必须是 struct 或 *struct", fieldName)
	}
	childMeta, err := MetaOfType(childType)
	if err != nil {
		return err
	}

	// 找子表外键：tag 里 many=<table>.<col> 显式指定优先，否则按 FKTable==父表名 自动推断。
	fk := resolveManyFK(elemType, fieldName, childMeta, parentMeta)
	if fk == nil {
		return fmt.Errorf("orm: 无法为 %s.%s 找到指向 %s 的子表外键（可用 db:\"-;many=<table>.<col>\" 显式指定）",
			elemType.Name(), fieldName, parentMeta.Table)
	}

	// 收集父主键值（去重）。
	pkField := parentMeta.PK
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
		key := el.FieldByName(pkField.GoName).Interface()
		if !seen[key] {
			seen[key] = true
			ids = append(ids, key)
		}
	}
	if len(ids) == 0 {
		return nil
	}

	phs := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		phs = append(phs, fmt.Sprintf("$%d", len(args)))
	}
	sql := fmt.Sprintf("SELECT %s FROM %s AS t WHERE t.%s IN (%s)",
		selectColumns(childMeta), quoteIdent(childMeta.Table), quoteIdent(fk.Column), strings.Join(phs, ", "))
	rows, err := e.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("orm: PrefetchMany 查询 %s 失败: %w", childMeta.Table, err)
	}
	defer rows.Close()
	recs, err := scanRowsReflect(rows, childMeta)
	if err != nil {
		return err
	}

	// 按外键分组。
	grouped := make(map[any][]reflect.Value, len(ids))
	for _, rec := range recs {
		key := rec.Elem().FieldByName(fk.GoName).Interface()
		grouped[key] = append(grouped[key], rec)
	}

	// 回填到每个父元素的切片字段。
	for i := 0; i < slice.Len(); i++ {
		el := getElem(i)
		if !el.IsValid() {
			continue
		}
		key := el.FieldByName(pkField.GoName).Interface()
		children := grouped[key]
		if isPtrChild {
			out := reflect.MakeSlice(sf.Type, len(children), len(children))
			for j, c := range children {
				out.Index(j).Set(c)
			}
			el.FieldByName(fieldName).Set(out)
		} else {
			out := reflect.MakeSlice(sf.Type, len(children), len(children))
			for j, c := range children {
				out.Index(j).Set(c.Elem())
			}
			el.FieldByName(fieldName).Set(out)
		}
	}
	return nil
}

// resolveManyFK 确定「父 → 子」这条反向关系在子表上的外键列。
// 优先用 tag `many=<table>.<col>` 显式声明；否则自动找 FKTable == 父表名 的 KindFK 字段。
func resolveManyFK(parentType reflect.Type, fieldName string, childMeta *Meta, parentMeta *Meta) *Field {
	sf, _ := parentType.FieldByName(fieldName)
	tag := sf.Tag.Get("db")
	if i := strings.Index(tag, "many="); i >= 0 {
		spec := tag[i+len("many="):]
		if j := strings.IndexByte(spec, ';'); j >= 0 {
			spec = spec[:j]
		}
		col := spec
		if _, c, ok := strings.Cut(spec, "."); ok {
			col = c
		}
		if f := childMeta.FieldByColumn(col); f != nil {
			return f
		}
	}
	for _, f := range childMeta.Fields {
		if f.Kind == KindFK && f.FKTable == parentMeta.Table {
			return f
		}
	}
	// 兜底：任意 KindFK（单外键场景）
	for _, f := range childMeta.Fields {
		if f.Kind == KindFK {
			return f
		}
	}
	return nil
}

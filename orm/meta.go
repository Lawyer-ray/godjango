// Package orm 实现 godjango 的 ORM 内核：用 struct tag 声明模型、用反射得到元数据，
// 用泛型 QuerySet 组合查询条件。
//
// 设计目标是与 Django ORM 的核心语义对齐（详见 docs/DESIGN.md）：
//   - 模型 = 带 `db` tag 的 struct；表名默认 snake_case 复数，可被 TableName() 覆盖
//   - QuerySet 不可变（每次 Filter/OrderBy 返回克隆）
//   - 条件用 Q 组合（AND/OR/NOT）
//   - 事务通过 DB.Transaction 提供，配合 SelectForUpdate
package orm

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"
)

// FieldKind 区分字段类别。
type FieldKind int

const (
	// KindScalar 普通标量列。
	KindScalar FieldKind = iota
	// KindJSON 以 JSONB 存储的列（map/slice/struct）。
	KindJSON
	// KindFK 外键列（存被引用表的主键值）。
	KindFK
)

// Field 是模型一个持久化字段的元数据。
type Field struct {
	GoName     string
	Column     string
	Type       reflect.Type
	Kind       FieldKind
	PK         bool
	Auto       bool // 自增/serial
	Unique     bool
	Nullable   bool
	HasDefault bool
	Default    string
	AutoNowAdd bool // 仅创建时填当前时间
	AutoNow    bool // 每次 Save 填当前时间
	FKTable    string
	FKColumn   string
	Index      bool // 单列普通索引（tag: index）
}

// Meta 是一个模型的反射元数据。
type Meta struct {
	Type   reflect.Type
	Table  string
	Fields []*Field
	PK     *Field
}

// FieldByColumn 按列名找字段。
func (m *Meta) FieldByColumn(col string) *Field {
	for _, f := range m.Fields {
		if f.Column == col {
			return f
		}
	}
	return nil
}

// FieldByGoName 按 Go 字段名找字段。
func (m *Meta) FieldByGoName(name string) *Field {
	for _, f := range m.Fields {
		if f.GoName == name {
			return f
		}
	}
	return nil
}

// LookupField 允许用 Go 字段名或列名引用字段（Django 里两种都常用）。
func (m *Meta) LookupField(name string) *Field {
	if f := m.FieldByColumn(name); f != nil {
		return f
	}
	return m.FieldByGoName(name)
}

var (
	metaCache sync.Map // reflect.Type -> *Meta
)

// MetaOf 返回类型 T 的模型元数据（带缓存）。
func MetaOf[T any]() *Meta {
	t := reflect.TypeOf((*T)(nil)).Elem()
	m, err := MetaOfType(t)
	if err != nil {
		panic(err)
	}
	return m
}

// MetaOfType 按 reflect.Type 构建/读取元数据。
func MetaOfType(t reflect.Type) (*Meta, error) {
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if v, ok := metaCache.Load(t); ok {
		return v.(*Meta), nil
	}
	m, err := buildMeta(t)
	if err != nil {
		return nil, err
	}
	metaCache.Store(t, m)
	return m, nil
}

func buildMeta(t reflect.Type) (*Meta, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("orm: 模型必须是 struct，收到 %s", t.Kind())
	}
	m := &Meta{Type: t, Table: tableNameOf(t)}
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		tag := sf.Tag.Get("db")
		if strings.HasPrefix(tag, "-") {
			continue // 非持久化字段（关系/计算字段）；也兼容 `db:"-;many=..."` 这种组合 tag
		}
		f := &Field{GoName: sf.Name, Column: snakeCase(sf.Name), Type: sf.Type}
		if tag != "" {
			for _, part := range strings.Split(tag, ";") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				switch {
				case part == "pk":
					f.PK = true
				case part == "auto":
					f.Auto = true
				case part == "unique":
					f.Unique = true
				case part == "index":
					f.Index = true
				case part == "null":
					f.Nullable = true
				case part == "json":
					f.Kind = KindJSON
				case part == "auto_now_add":
					f.AutoNowAdd = true
				case part == "auto_now":
					f.AutoNow = true
				case strings.HasPrefix(part, "column="):
					f.Column = strings.TrimPrefix(part, "column=")
				case strings.HasPrefix(part, "default="):
					f.HasDefault = true
					f.Default = strings.TrimPrefix(part, "default=")
				case strings.HasPrefix(part, "fk="):
					f.Kind = KindFK
					spec := strings.TrimPrefix(part, "fk=")
					if tbl, col, ok := strings.Cut(spec, "."); ok {
						f.FKTable, f.FKColumn = tbl, col
					} else {
						f.FKTable, f.FKColumn = spec, "id"
					}
				default:
					return nil, fmt.Errorf("orm: 模型 %s 字段 %s 的 tag %q 无法识别", t.Name(), sf.Name, part)
				}
			}
		}
		if f.Kind == KindJSON && !isJSONType(sf.Type) {
			// JSON 字段类型可以是任意可 json 序列化的类型，不做硬限制。
		}
		m.Fields = append(m.Fields, f)
		if f.PK {
			if m.PK != nil {
				return nil, fmt.Errorf("orm: 模型 %s 有多个主键字段", t.Name())
			}
			m.PK = f
		}
	}
	if len(m.Fields) == 0 {
		return nil, fmt.Errorf("orm: 模型 %s 没有可持久化字段", t.Name())
	}
	if m.PK == nil {
		return nil, fmt.Errorf("orm: 模型 %s 缺少主键字段（tag 需含 pk）", t.Name())
	}
	return m, nil
}

func isJSONType(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Map, reflect.Slice, reflect.Struct:
		return true
	}
	return false
}

// tableNameOf 优先用表实现的 TableName()，否则 default snake_case 复数。
func tableNameOf(t reflect.Type) string {
	if m, ok := reflect.New(t).Interface().(interface{ TableName() string }); ok {
		if name := m.TableName(); name != "" {
			return name
		}
	}
	return pluralize(snakeCase(t.Name()))
}

// snakeCase 把 Go 风格的 CamelCase 转成 snake_case（连续大写缩写保持在一起）。
func snakeCase(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i, r := range rs {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := rs[i-1]
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if unicode.IsLower(prev) || nextLower {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// pluralize 是极简英文复数规则，够模型表名用。
func pluralize(s string) string {
	switch {
	case strings.HasSuffix(s, "y") && len(s) > 1:
		return s[:len(s)-1] + "ies"
	case strings.HasSuffix(s, "s"), strings.HasSuffix(s, "x"), strings.HasSuffix(s, "ch"), strings.HasSuffix(s, "sh"):
		return s + "es"
	default:
		return s + "s"
	}
}

// quoteIdent 用双引号包裹 SQL 标识符并转义内部双引号。
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// QuoteIdent 导出给 testutil 等外部包用于拼 DDL。
func QuoteIdent(s string) string { return quoteIdent(s) }

// timeType 用于判断 time.Time 字段。
var timeType = reflect.TypeOf(time.Time{})

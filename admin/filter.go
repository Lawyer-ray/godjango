package admin

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/Lawyer-ray/godjango/orm"
)

// filterOp 是 ListFilter 支持的操作符（等值不带 URL 后缀）。
type filterOp string

const (
	filterOpEqual    filterOp = "eq"
	filterOpGT       filterOp = "gt"
	filterOpGTE      filterOp = "gte"
	filterOpLT       filterOp = "lt"
	filterOpLTE      filterOp = "lte"
	filterOpNE       filterOp = "ne"
	filterOpContains filterOp = "contains"
	filterOpIsNull   filterOp = "isnull"
	filterOpIn       filterOp = "in"
)

// filterSuffixes 是 URL 后缀与操作符的对应表（顺序决定表单里输入框的展示顺序）。
var filterSuffixes = []struct {
	Suffix string
	Op     filterOp
}{
	{"gt", filterOpGT},
	{"gte", filterOpGTE},
	{"lt", filterOpLT},
	{"lte", filterOpLTE},
	{"ne", filterOpNE},
	{"contains", filterOpContains},
	{"isnull", filterOpIsNull},
	{"in", filterOpIn},
}

// filterSuffixSet 用于判断 URL 后缀是否受支持（未知后缀 → 400）。
var filterSuffixSet = map[string]struct{}{
	"gt": {}, "gte": {}, "lt": {}, "lte": {}, "ne": {},
	"contains": {}, "isnull": {}, "in": {},
}

// filterSQLOps 把比较类操作符映射为 SQL 运算符。
var filterSQLOps = map[filterOp]string{
	filterOpEqual: "=",
	filterOpGT:    ">",
	filterOpGTE:   ">=",
	filterOpLT:    "<",
	filterOpLTE:   "<=",
	filterOpNE:    "<>",
}

// filterCondition 是列表页的一条筛选条件（如 f_views__gt=10）。
type filterCondition struct {
	Column string
	Op     filterOp
	Value  string
}

// applyFilter 按操作符解析筛选值并把条件追加到 QuerySet（多个条件由调用方 AND 组合）。
func (a *ModelAdmin[T]) applyFilter(qs *orm.QuerySet[T], f *orm.Field, op filterOp, raw string) (*orm.QuerySet[T], error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return qs, nil
	}
	switch op {
	case filterOpEqual, filterOpGT, filterOpGTE, filterOpLT, filterOpLTE, filterOpNE:
		val, err := parseInputValue(f, raw)
		if err != nil {
			return nil, &ValidationError{Messages: []string{fmt.Sprintf("筛选字段 %s 的值无效: %v", f.Column, err)}}
		}
		return qs.Filter(orm.New(f.Column, filterSQLOps[op], val)), nil
	case filterOpContains:
		// contains 只支持文本列与 JSON 列（用 ILIKE %v% 做大小写不敏感子串匹配）。
		if f.Kind != orm.KindJSON && f.Type.Kind() != reflect.String {
			return nil, &ValidationError{Messages: []string{fmt.Sprintf("筛选字段 %s 不支持 contains 筛选", f.Column)}}
		}
		return qs.Filter(orm.New(f.Column, "ILIKE", "%"+raw+"%")), nil
	case filterOpIsNull:
		switch strings.ToLower(raw) {
		case "true":
			return qs.Filter(orm.New(f.Column, "IS NULL", nil)), nil
		case "false":
			return qs.Filter(orm.New(f.Column, "IS NOT NULL", nil)), nil
		default:
			return nil, &ValidationError{Messages: []string{
				fmt.Sprintf("筛选字段 %s 的 isnull 值无效: %q（只能是 true 或 false）", f.Column, raw),
			}}
		}
	case filterOpIn:
		parts := strings.Split(raw, ",")
		vals := make([]any, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			val, err := parseInputValue(f, part)
			if err != nil {
				return nil, &ValidationError{Messages: []string{fmt.Sprintf("筛选字段 %s 的值无效: %v", f.Column, err)}}
			}
			vals = append(vals, val)
		}
		if len(vals) == 0 {
			return qs, nil
		}
		return qs.Filter(orm.New(f.Column, "IN", vals)), nil
	}
	return nil, &ValidationError{Messages: []string{fmt.Sprintf("筛选字段 %s 使用了未知操作符 %q", f.Column, op)}}
}

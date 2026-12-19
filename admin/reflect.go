package admin

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/Lawyer-ray/godjango/orm"
)

// timeType 用于识别 time.Time 字段（自动时间列在表单里也按时间文本处理）。
var timeType = reflect.TypeOf(time.Time{})

// formField 描述表单里的一个输入项，控件类型由反射字段类型决定。
type formField struct {
	Name      string // 列名，同时是 input 的 name
	Label     string // 展示标签（Go 字段名）
	InputType string // text / number / checkbox / textarea
	Value     string // 回填值（checkbox 不看这个）
	Checked   bool   // checkbox 是否选中
}

// editableField 判断字段是否出现在表单里：自增列与自动时间列由 ORM/DB 维护；
// 编辑既有记录时主键不可改（主键来自 URL）。
func editableField(f *orm.Field, forUpdate bool) bool {
	if f.Auto || f.AutoNowAdd || f.AutoNow {
		return false
	}
	if forUpdate && f.PK {
		return false
	}
	return true
}

// fieldInputType 把字段类型映射为控件类型：string→text、int/float→number、bool→checkbox、JSON→textarea、其他→text。
func fieldInputType(f *orm.Field) string {
	if f.Kind == orm.KindJSON {
		return "textarea"
	}
	switch f.Type.Kind() {
	case reflect.Bool:
		return "checkbox"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number"
	}
	return "text"
}

// buildFormFields 按字段元数据生成表单字段列表，从 values（列名→文本）回填当前值。
func buildFormFields(m *orm.Meta, values map[string]string, forUpdate bool) []formField {
	out := make([]formField, 0, len(m.Fields))
	for _, f := range m.Fields {
		if !editableField(f, forUpdate) {
			continue
		}
		ff := formField{Name: f.Column, Label: f.GoName, InputType: fieldInputType(f)}
		v, has := values[f.Column]
		if ff.InputType == "checkbox" {
			ff.Checked = has && isTruthy(v)
		} else {
			ff.Value = v
		}
		out = append(out, ff)
	}
	return out
}

// formatDisplay 把字段值转成页面/表单用的文本（JSON 列输出其 JSON 文本）。
func formatDisplay(f *orm.Field, v reflect.Value) string {
	if f.Kind == orm.KindJSON {
		b, err := json.Marshal(v.Interface())
		if err != nil {
			return fmt.Sprint(v.Interface())
		}
		return string(b)
	}
	switch v.Kind() {
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64)
	case reflect.String:
		return v.String()
	}
	if t, ok := v.Interface().(time.Time); ok {
		return t.Format(time.RFC3339)
	}
	return fmt.Sprint(v.Interface())
}

// isTruthy 解析 HTML checkbox 的提交值。
func isTruthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on", "true", "1", "yes":
		return true
	}
	return false
}

// setFormValue 把表单文本写进字段值，并做类型解析与校验（JSON 列会校验 JSON 合法性）。
func setFormValue(f *orm.Field, fv reflect.Value, s string) error {
	if f.Kind == orm.KindJSON {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			fv.Set(reflect.Zero(f.Type))
			return nil
		}
		if !json.Valid([]byte(trimmed)) {
			return fmt.Errorf("字段 %s 不是合法 JSON", f.Column)
		}
		ptr := reflect.New(f.Type)
		if err := json.Unmarshal([]byte(trimmed), ptr.Interface()); err != nil {
			return fmt.Errorf("字段 %s 的 JSON 无法解析: %v", f.Column, err)
		}
		fv.Set(ptr.Elem())
		return nil
	}
	if fv.Type() == timeType {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			fv.Set(reflect.Zero(f.Type))
			return nil
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
			if t, err := time.Parse(layout, trimmed); err == nil {
				fv.Set(reflect.ValueOf(t))
				return nil
			}
		}
		return fmt.Errorf("字段 %s 的时间格式无效: %q", f.Column, s)
	}
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
		return nil
	case reflect.Bool:
		fv.SetBool(isTruthy(s))
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, f.Type.Bits())
		if err != nil {
			return fmt.Errorf("字段 %s 需要整数", f.Column)
		}
		fv.SetInt(n)
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(strings.TrimSpace(s), 10, f.Type.Bits())
		if err != nil {
			return fmt.Errorf("字段 %s 需要非负整数", f.Column)
		}
		fv.SetUint(n)
		return nil
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(strings.TrimSpace(s), f.Type.Bits())
		if err != nil {
			return fmt.Errorf("字段 %s 需要数值", f.Column)
		}
		fv.SetFloat(n)
		return nil
	}
	return fmt.Errorf("字段 %s 的类型 %s 不支持表单编辑", f.Column, f.Type)
}

// parseInputValue 把 URL 里的文本（主键或筛选值）按字段类型转成查询参数值。
func parseInputValue(f *orm.Field, s string) (any, error) {
	switch f.Type.Kind() {
	case reflect.String:
		return s, nil
	case reflect.Bool:
		return strconv.ParseBool(strings.TrimSpace(s))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	case reflect.Float32, reflect.Float64:
		return strconv.ParseFloat(strings.TrimSpace(s), 64)
	}
	return nil, fmt.Errorf("字段 %s 的类型 %s 不支持按值查询", f.Column, f.Type)
}

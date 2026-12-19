package admin

import (
	"errors"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// filterJSONModel 用于覆盖 applyFilter 的 JSON contains 与未知操作符分支（不执行 SQL）。
type filterJSONModel struct {
	ID   int64             `db:"pk;auto"`
	Meta map[string]string `db:"column=meta;json"`
}

func (filterJSONModel) TableName() string { return "gj_admin_filter_json" }

// TestApplyFilterJSONContainsAndUnknownOp 覆盖 JSON 列 contains 放行与未知 filterOp 报错。
func TestApplyFilterJSONContainsAndUnknownOp(t *testing.T) {
	db := setupCovTable(t)
	site := NewSite(db)
	ma := Register[filterJSONModel](site, Options{ListFilter: []string{"meta"}})
	f := ma.info.LookupField("meta")
	qs := orm.NewQuerySet[filterJSONModel](db)

	next, err := ma.applyFilter(qs, f, filterOpContains, "foo")
	if err != nil || next == nil {
		t.Fatalf("JSON 列 contains 应放行: next=%v err=%v", next, err)
	}

	_, err = ma.applyFilter(qs, f, filterOp("bogus"), "foo")
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Error() == "" {
		t.Fatalf("未知操作符应返回 ValidationError, 得到 %v", err)
	}
}

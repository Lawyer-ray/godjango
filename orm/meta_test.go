package orm

import (
	"reflect"
	"testing"
)

func TestSnakeCase(t *testing.T) {
	cases := map[string]string{
		"User":        "user",
		"UserProfile": "user_profile",
		"HTTPServer":  "http_server",
		"ID":          "id",
		"CreatedAt":   "created_at",
		"APIKey":      "api_key",
	}
	for in, want := range cases {
		if got := snakeCase(in); got != want {
			t.Errorf("snakeCase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPluralize(t *testing.T) {
	cases := map[string]string{
		"user":     "users",
		"city":     "cities",
		"category": "categories",
		"box":      "boxes",
		"match":    "matches",
		"dish":     "dishes",
	}
	for in, want := range cases {
		if got := pluralize(in); got != want {
			t.Errorf("pluralize(%q) = %q, want %q", in, got, want)
		}
	}
}

type metaTestUser struct {
	ID        int64          `db:"pk;auto"`
	Name      string         `db:"unique"`
	Email     string
	Age       int
	Meta      map[string]any `db:"json"`
	CreatedAt string         `db:"column=created_at"`
	Internal  string         `db:"-"`
}

func TestBuildMeta(t *testing.T) {
	m, err := MetaOfType(reflect.TypeOf(metaTestUser{}))
	if err != nil {
		t.Fatalf("buildMeta 失败: %v", err)
	}
	if m.Table != "meta_test_users" {
		t.Errorf("表名 = %q, want meta_test_users", m.Table)
	}
	if m.PK == nil || m.PK.GoName != "ID" || !m.PK.Auto {
		t.Errorf("主键元数据不对: %+v", m.PK)
	}
	if m.FieldByGoName("Internal") != nil {
		t.Error("db:- 字段不应出现在元数据里")
	}
	if f := m.FieldByGoName("CreatedAt"); f == nil || f.Column != "created_at" {
		t.Errorf("column= 覆盖失败: %+v", f)
	}
	if f := m.FieldByGoName("Name"); f == nil || !f.Unique {
		t.Errorf("unique tag 未生效: %+v", f)
	}
	if f := m.FieldByGoName("Meta"); f == nil || f.Kind != KindJSON {
		t.Errorf("json tag 未生效: %+v", f)
	}
	if m.LookupField("created_at") == nil || m.LookupField("CreatedAt") == nil {
		t.Error("LookupField 应同时支持列名与 Go 名")
	}
}

func TestBuildMetaNoPK(t *testing.T) {
	type noPK struct{ Name string }
	if _, err := MetaOfType(reflect.TypeOf(noPK{})); err == nil {
		t.Error("缺少 pk 应报错")
	}
}

func TestBuildMetaBadTag(t *testing.T) {
	type badTag struct {
		ID int64 `db:"pk;bogus"`
	}
	if _, err := MetaOfType(reflect.TypeOf(badTag{})); err == nil {
		t.Error("无法识别的 tag 应报错")
	}
}

func TestBuildMetaMultiplePK(t *testing.T) {
	type twoPK struct {
		A int64 `db:"pk"`
		B int64 `db:"pk"`
	}
	if _, err := MetaOfType(reflect.TypeOf(twoPK{})); err == nil {
		t.Error("多个 pk 应报错")
	}
}

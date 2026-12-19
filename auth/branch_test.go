package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestLogoutWithEmptyCookieValue 覆盖 Logout 遇到空值 cookie 时不删除会话（c.Value != "" 的 false 分支）。
func TestLogoutWithEmptyCookieValue(t *testing.T) {
	m := newTestManager()
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.AddCookie(&http.Cookie{Name: testCookieName, Value: ""})
	rec := httptest.NewRecorder()
	m.Logout(rec, req)
	var cleared *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == testCookieName {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("空 cookie 登出仍应下发过期 cookie: %+v", cleared)
	}
}

// TestSetPermissionsSkipsEmptyPerm 覆盖 SetPermissions 忽略空权限字符串（p != "" 的 false 分支）。
func TestSetPermissionsSkipsEmptyPerm(t *testing.T) {
	m := newTestManager()
	m.SetPermissions(3, "", "a.on", "")
	if !m.HasPermission(3, "a.on") {
		t.Fatal("非空权限应保留")
	}
	if m.HasPermission(3, "") {
		t.Fatal("空权限字符串不应写入权限集")
	}
}

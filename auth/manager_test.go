package auth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// testCookieName 是测试里统一使用的会话 cookie 名。
const testCookieName = "gj_session"

// newTestManager 返回一个内存存储、TTL 为 1 小时的 Manager。
func newTestManager() *Manager {
	return NewManager(NewMemoryStore(), testCookieName, time.Hour)
}

// loginCookie 执行一次 Login 并返回响应下发的会话 cookie。
func loginCookie(t *testing.T, m *Manager, userID int64) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	if err := m.Login(rec, req, userID); err != nil {
		t.Fatalf("Login 失败: %v", err)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == testCookieName {
			return c
		}
	}
	t.Fatalf("Login 未下发 cookie %q", testCookieName)
	return nil
}

// requestWithCookie 构造携带会话 cookie 的请求。
func requestWithCookie(c *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	if c != nil {
		req.AddCookie(c)
	}
	return req
}

// TestLoginSetsSessionCookie 覆盖 cookie 属性（HttpOnly / SameSite=Lax / Path=/）与令牌强度。
func TestLoginSetsSessionCookie(t *testing.T) {
	m := newTestManager()
	c := loginCookie(t, m, 42)

	if !c.HttpOnly {
		t.Error("会话 cookie 必须带 HttpOnly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, 期望 Lax", c.SameSite)
	}
	if c.Path != "/" {
		t.Errorf("Path = %q, 期望 \"/\"", c.Path)
	}
	if c.MaxAge <= 0 {
		t.Errorf("MaxAge = %d, 期望正数", c.MaxAge)
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		t.Fatalf("令牌不是 RawURL 编码: %v", err)
	}
	if len(raw) != tokenBytes {
		t.Errorf("令牌熵长度 = %d 字节, 期望 %d", len(raw), tokenBytes)
	}

	// 两次登录必须产生不同令牌。
	if other := loginCookie(t, m, 42); other.Value == c.Value {
		t.Error("两次登录的令牌不应相同")
	}
}

// TestCurrentUserAfterLogin 覆盖 Login 之后 CurrentUser 命中，无 cookie 时不命中。
func TestCurrentUserAfterLogin(t *testing.T) {
	m := newTestManager()
	c := loginCookie(t, m, 1001)

	if _, ok := m.CurrentUser(requestWithCookie(nil)); ok {
		t.Error("无 cookie 的请求不应有当前用户")
	}

	userID, ok := m.CurrentUser(requestWithCookie(c))
	if !ok {
		t.Fatal("Login 后 CurrentUser 应命中")
	}
	if userID != 1001 {
		t.Errorf("userID = %d, 期望 1001", userID)
	}

	// 伪造令牌不命中。
	if _, ok := m.CurrentUser(requestWithCookie(&http.Cookie{Name: testCookieName, Value: "forged"})); ok {
		t.Error("伪造令牌不应命中")
	}
}

// TestRequireAuth 覆盖未登录 401 JSON 与已登录放行。
func TestRequireAuth(t *testing.T) {
	m := newTestManager()
	ok := make(chan struct{}, 1)
	handler := m.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))

	// 未登录：401 + JSON。
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, requestWithCookie(nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录状态码 = %d, 期望 401", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, 期望 JSON", ct)
	}
	select {
	case <-ok:
		t.Fatal("未登录时不应进入 next")
	default:
	}

	// 已登录：放行。
	c := loginCookie(t, m, 5)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusOK {
		t.Fatalf("已登录状态码 = %d, 期望 200", rec.Code)
	}
	select {
	case <-ok:
	default:
		t.Fatal("已登录应进入 next")
	}
}

// TestLogoutInvalidatesSession 覆盖 Logout 后 RequireAuth 返回 401 且 cookie 被置为过期。
func TestLogoutInvalidatesSession(t *testing.T) {
	m := newTestManager()
	c := loginCookie(t, m, 8)
	if _, ok := m.CurrentUser(requestWithCookie(c)); !ok {
		t.Fatal("Logout 前应处于登录态")
	}

	rec := httptest.NewRecorder()
	req := requestWithCookie(c)
	req.Method = http.MethodPost
	m.Logout(rec, req)

	var cleared *http.Cookie
	for _, got := range rec.Result().Cookies() {
		if got.Name == testCookieName {
			cleared = got
		}
	}
	if cleared == nil {
		t.Fatal("Logout 应下发改写后的 cookie")
	}
	if cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Errorf("登出 cookie 应清空且 MaxAge<0, 实际 value=%q maxAge=%d", cleared.Value, cleared.MaxAge)
	}

	// 会话已从存储删除，重放旧 cookie 也应 401。
	handler := m.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Logout 后状态码 = %d, 期望 401", rec.Code)
	}

	// 重复登出幂等。
	m.Logout(httptest.NewRecorder(), requestWithCookie(c))
}

// TestRequirePermission 覆盖有权限放行、无权限 403 JSON、未登录 401。
func TestRequirePermission(t *testing.T) {
	m := newTestManager()
	m.SetPermissions(1, "post.edit", "post.delete")

	allowed := m.RequirePermission("post.edit", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	denied := m.RequirePermission("user.manage", allowed)

	// 有权限：200。
	c := loginCookie(t, m, 1)
	rec := httptest.NewRecorder()
	allowed.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusOK {
		t.Fatalf("有权限状态码 = %d, 期望 200", rec.Code)
	}

	// 无权限：403 + JSON。
	rec = httptest.NewRecorder()
	denied.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("无权限状态码 = %d, 期望 403", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, 期望 JSON", ct)
	}

	// 未登录：401。
	rec = httptest.NewRecorder()
	allowed.ServeHTTP(rec, requestWithCookie(nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录状态码 = %d, 期望 401", rec.Code)
	}
}

// TestSetPermissionsReplacesAndClears 覆盖 SetPermissions 的覆盖语义与空权限清空。
func TestSetPermissionsReplacesAndClears(t *testing.T) {
	m := newTestManager()

	m.SetPermissions(9, "a", "b")
	if !m.HasPermission(9, "a") || !m.HasPermission(9, "b") {
		t.Fatal("SetPermissions 后 a/b 都应存在")
	}
	if m.HasPermission(9, "c") {
		t.Fatal("未授予的 c 不应存在")
	}
	// 其他用户不受影响。
	if m.HasPermission(10, "a") {
		t.Fatal("其他用户不应拥有权限")
	}

	m.SetPermissions(9, "a")
	if m.HasPermission(9, "b") {
		t.Fatal("SetPermissions 应整体替换，b 应被移除")
	}
	if !m.HasPermission(9, "a") {
		t.Fatal("a 应保留")
	}

	m.SetPermissions(9)
	if m.HasPermission(9, "a") {
		t.Fatal("不传权限应清空该用户所有权限")
	}
}

// TestExpiredSessionRejected 覆盖会话过期后 CurrentUser 失效且 RequireAuth 返回 401。
func TestExpiredSessionRejected(t *testing.T) {
	m := NewManager(NewMemoryStore(), testCookieName, 20*time.Millisecond)
	c := loginCookie(t, m, 3)
	if _, ok := m.CurrentUser(requestWithCookie(c)); !ok {
		t.Fatal("TTL 内应处于登录态")
	}

	time.Sleep(40 * time.Millisecond)

	if _, ok := m.CurrentUser(requestWithCookie(c)); ok {
		t.Fatal("过期会话不应命中")
	}
	handler := m.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("过期会话状态码 = %d, 期望 401", rec.Code)
	}
}

// TestNewManagerDefaults 覆盖 nil store / 空 cookieName / 非正 TTL 的默认回退。
func TestNewManagerDefaults(t *testing.T) {
	m := NewManager(nil, "", 0)
	if m.cookieName != DefaultCookieName {
		t.Errorf("cookieName = %q, 期望默认值", m.cookieName)
	}
	if m.ttl != DefaultTTL {
		t.Errorf("ttl = %v, 期望默认值 %v", m.ttl, DefaultTTL)
	}
	if m.store == nil {
		t.Fatal("nil store 应回退到 MemoryStore")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	if err := m.Login(rec, req, 1); err != nil {
		t.Fatalf("默认配置下 Login 失败: %v", err)
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatal("默认配置下应下发会话 cookie")
	}
}

// TestPermissionConcurrentAccess 覆盖 SetPermissions/HasPermission 在 -race 下并发安全（复核盲区 3）。
func TestPermissionConcurrentAccess(t *testing.T) {
	m := NewManager(nil, "", 0)
	var wg sync.WaitGroup
	// 多 goroutine 并发写权限，同时并发读。
	for i := int64(0); i < 8; i++ {
		wg.Add(1)
		go func(uid int64) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				m.SetPermissions(uid, "read", "write")
				_ = m.HasPermission(uid, "read")
				m.SetPermissions(uid)
				_ = m.HasPermission(uid, "write")
			}
		}(i)
	}
	wg.Wait()
}

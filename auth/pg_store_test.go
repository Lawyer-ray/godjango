package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Lawyer-ray/godjango/orm"
	"github.com/Lawyer-ray/godjango/testutil"
)

// authTestDSN 返回 auth 切片测试库连接串：优先环境变量 GODJANGO_TEST_AUTH_DSN，
// 默认连本机 Unix socket 的 godjango_test_auth（与其它切片不共享表）。
func authTestDSN() string {
	return testutil.DSN("GODJANGO_TEST_AUTH_DSN",
		"postgres:///godjango_test_auth?host=/var/run/postgresql")
}

// dropAuthTables 清理 EnsureAuthTables 建出的全部表。
func dropAuthTables(t *testing.T, db *orm.DB) {
	t.Helper()
	ctx := context.Background()
	stmts := []string{
		`DROP TABLE IF EXISTS auth_user_groups CASCADE`,
		`DROP TABLE IF EXISTS auth_users CASCADE`,
		`DROP TABLE IF EXISTS auth_groups CASCADE`,
		`DROP TABLE IF EXISTS auth_permissions CASCADE`,
		`DROP TABLE IF EXISTS auth_sessions CASCADE`,
	}
	for _, s := range stmts {
		if _, err := db.Pool.Exec(ctx, s); err != nil {
			t.Fatalf("清理认证表失败: %v", err)
		}
	}
}

// setupAuthPG 连接 godjango_test_auth、清理并建表，返回 db 与两种 PG 存储。
func setupAuthPG(t *testing.T) (*orm.DB, *PGStore, *PGPermissionStore) {
	t.Helper()
	ctx := context.Background()
	db, err := orm.Open(ctx, authTestDSN())
	if err != nil {
		t.Fatalf("连接 auth 测试库失败: %v", err)
	}
	dropAuthTables(t, db)
	t.Cleanup(func() {
		dropAuthTables(t, db)
		db.Close()
	})
	if err := EnsureAuthTables(ctx, db.Pool); err != nil {
		t.Fatalf("EnsureAuthTables 失败: %v", err)
	}
	return db, NewPGStore(db.Pool), NewPGPermissionStore(db.Pool)
}

// TestEnsureAuthTablesIdempotent 验证建表可重复执行，且所有约定表都已存在。
func TestEnsureAuthTablesIdempotent(t *testing.T) {
	db, _, _ := setupAuthPG(t)
	ctx := context.Background()
	if err := EnsureAuthTables(ctx, db.Pool); err != nil {
		t.Fatalf("重复 EnsureAuthTables 应幂等: %v", err)
	}
	for _, tbl := range []string{TableSessions, TablePermissions, TableUsers, TableGroups, TableUserGroups} {
		var exists bool
		if err := db.Pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil {
			t.Fatalf("查询表 %s 失败: %v", tbl, err)
		}
		if !exists {
			t.Errorf("表 %s 未创建", tbl)
		}
	}
}

// TestPGStoreCreateGetDeleteAndExpiry 覆盖 PGStore 的写入/覆盖、读取、未命中、删除幂等与过期清理。
func TestPGStoreCreateGetDeleteAndExpiry(t *testing.T) {
	db, store, _ := setupAuthPG(t)
	ctx := context.Background()

	want := Session{UserID: 42, ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Create(ctx, "tok-1", want); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	got, ok, err := store.Get(ctx, "tok-1")
	if err != nil || !ok {
		t.Fatalf("Get 失败: ok=%v err=%v", ok, err)
	}
	if got.UserID != want.UserID || !got.ExpiresAt.After(time.Now()) {
		t.Fatalf("Get 结果不符: %+v", got)
	}

	// 未命中：ErrNoRows 折叠为 ok=false。
	if _, ok, err := store.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("未命中会话应返回 false,nil: ok=%v err=%v", ok, err)
	}

	// 同 token 再次 Create 覆盖用户与过期时间。
	if err := store.Create(ctx, "tok-1", Session{UserID: 43, ExpiresAt: time.Now().Add(2 * time.Hour)}); err != nil {
		t.Fatalf("覆盖 Create 失败: %v", err)
	}
	if got, ok, err := store.Get(ctx, "tok-1"); err != nil || !ok || got.UserID != 43 {
		t.Fatalf("覆盖后 Get = (%+v, %v, %v), 期望 user 43", got, ok, err)
	}

	// 删除与会话幂等。
	if err := store.Delete(ctx, "tok-1"); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, ok, err := store.Get(ctx, "tok-1"); err != nil || ok {
		t.Fatalf("删除后仍命中: ok=%v err=%v", ok, err)
	}
	if err := store.Delete(ctx, "tok-1"); err != nil {
		t.Fatalf("重复 Delete 应幂等: %v", err)
	}

	// Get 惰性删除过期会话。
	if err := store.Create(ctx, "stale-get", Session{UserID: 1, ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatalf("写入过期会话失败: %v", err)
	}
	if _, ok, err := store.Get(ctx, "stale-get"); err != nil || ok {
		t.Fatalf("过期会话应未命中: ok=%v err=%v", ok, err)
	}
	if n, err := store.PurgeExpired(ctx); err != nil || n != 0 {
		t.Fatalf("Get 应已清理过期行，PurgeExpired=(%d,%v)", n, err)
	}

	// Create 写入时顺带清扫过期条目。
	if err := store.Create(ctx, "stale-create", Session{UserID: 2, ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatalf("写入过期会话失败: %v", err)
	}
	if err := store.Create(ctx, "fresh", Session{UserID: 3, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("写入新会话失败: %v", err)
	}
	var staleCount int64
	if err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM auth_sessions WHERE token = 'stale-create'`).Scan(&staleCount); err != nil {
		t.Fatalf("查询会话数失败: %v", err)
	}
	if staleCount != 0 {
		t.Errorf("Create 应清扫过期条目，stale-create 仍有 %d 行", staleCount)
	}

	// PurgeExpired 显式清理并返回条数。
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO auth_sessions (token, user_id, expires_at) VALUES ('stale-purge', 5, NOW() - interval '1 hour')`); err != nil {
		t.Fatalf("插入过期会话失败: %v", err)
	}
	if n, err := store.PurgeExpired(ctx); err != nil || n != 1 {
		t.Fatalf("PurgeExpired = (%d,%v), 期望 1", n, err)
	}
	if n, err := store.PurgeExpired(ctx); err != nil || n != 0 {
		t.Fatalf("再次 PurgeExpired = (%d,%v), 期望 0", n, err)
	}
}

// TestPGPermissionStoreSetHasList 覆盖权限的整体替换、去重、清空、查询与列表。
func TestPGPermissionStoreSetHasList(t *testing.T) {
	_, _, ps := setupAuthPG(t)
	ctx := context.Background()

	if err := ps.SetPermissions(ctx, 1, []string{"b", "a", "b"}); err != nil {
		t.Fatalf("SetPermissions 失败: %v", err)
	}
	list, err := ps.ListPermissions(ctx, 1)
	if err != nil {
		t.Fatalf("ListPermissions 失败: %v", err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(list, want) {
		t.Fatalf("ListPermissions = %v, 期望 %v", list, want)
	}
	if ok, err := ps.HasPermission(ctx, 1, "a"); err != nil || !ok {
		t.Errorf("HasPermission(1,a) = (%v,%v), 期望 true", ok, err)
	}
	if ok, err := ps.HasPermission(ctx, 1, "c"); err != nil || ok {
		t.Errorf("HasPermission(1,c) = (%v,%v), 期望 false", ok, err)
	}
	if ok, err := ps.HasPermission(ctx, 2, "a"); err != nil || ok {
		t.Errorf("其他用户不应有权限: (%v,%v)", ok, err)
	}
	if list, err := ps.ListPermissions(ctx, 2); err != nil || len(list) != 0 {
		t.Errorf("无权限用户列表应为空: %v, err=%v", list, err)
	}

	// 整体替换。
	if err := ps.SetPermissions(ctx, 1, []string{"c"}); err != nil {
		t.Fatalf("替换权限失败: %v", err)
	}
	if list, err := ps.ListPermissions(ctx, 1); err != nil || !reflect.DeepEqual(list, []string{"c"}) {
		t.Fatalf("替换后列表 = %v, err=%v", list, err)
	}

	// nil 权限清空。
	if err := ps.SetPermissions(ctx, 1, nil); err != nil {
		t.Fatalf("清空权限失败: %v", err)
	}
	if list, err := ps.ListPermissions(ctx, 1); err != nil || len(list) != 0 {
		t.Fatalf("清空后列表 = %v, err=%v", list, err)
	}
}

// TestManagerWithPGStores 覆盖 Manager 挂接 PGStore/PGPermissionStore 后的
// Login/CurrentUser/Logout、SetPermissions 同步、HasPermission 读 PG 与 RequirePermission。
func TestManagerWithPGStores(t *testing.T) {
	_, pgs, pgp := setupAuthPG(t)
	ctx := context.Background()
	m := NewManager(pgs, testCookieName, time.Hour)
	m.SetPermissionStore(pgp)

	c := loginCookie(t, m, 7)
	uid, ok := m.CurrentUser(requestWithCookie(c))
	if !ok || uid != 7 {
		t.Fatalf("PG 会话 CurrentUser = (%d,%v), 期望 (7,true)", uid, ok)
	}

	// SetPermissions 同步写 PG，且重复权限被去重。
	m.SetPermissions(7, "posts.view", "posts.add", "posts.view")
	list, err := pgp.ListPermissions(ctx, 7)
	if err != nil {
		t.Fatalf("ListPermissions 失败: %v", err)
	}
	if want := []string{"posts.add", "posts.view"}; !reflect.DeepEqual(list, want) {
		t.Fatalf("PG 权限 = %v, 期望 %v", list, want)
	}
	if !m.HasPermission(7, "posts.view") || m.HasPermission(7, "nope") {
		t.Fatalf("HasPermission 读 PG 结果不符")
	}

	// 直接改存储后，Manager 以存储为准。
	if err := pgp.SetPermissions(ctx, 7, []string{"other"}); err != nil {
		t.Fatalf("直接写 PG 权限失败: %v", err)
	}
	if !m.HasPermission(7, "other") || m.HasPermission(7, "posts.view") {
		t.Fatalf("Manager.HasPermission 应从 PG 读取最新权限")
	}

	// RequirePermission 仍走 HasPermission。
	allowed := m.RequirePermission("other", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	denied := m.RequirePermission("missing", allowed)
	rec := httptest.NewRecorder()
	allowed.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusOK {
		t.Fatalf("有权限状态码 = %d, 期望 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	denied.ServeHTTP(rec, requestWithCookie(c))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("无权限状态码 = %d, 期望 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	allowed.ServeHTTP(rec, requestWithCookie(nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录状态码 = %d, 期望 401", rec.Code)
	}

	// Logout 会删掉 PG 会话。
	rec = httptest.NewRecorder()
	req := requestWithCookie(c)
	req.Method = http.MethodPost
	m.Logout(rec, req)
	if _, ok := m.CurrentUser(requestWithCookie(c)); ok {
		t.Fatal("Logout 后 PG 会话应失效")
	}

	// 取消挂接后回到内存缓存行为（内存里仍是 posts.view/posts.add）。
	m.SetPermissionStore(nil)
	if !m.HasPermission(7, "posts.view") || m.HasPermission(7, "other") {
		t.Fatal("取消挂接后应读取内存缓存")
	}
}

// oneRowErrRows 是一个只返回 1 行且 Scan 总是失败的最小 pgx.Rows。
type oneRowErrRows struct {
	pgx.Rows
	served  bool
	scanErr error
}

func (r *oneRowErrRows) Next() bool {
	if r.served {
		return false
	}
	r.served = true
	return true
}
func (r *oneRowErrRows) Scan(...any) error { return r.scanErr }
func (r *oneRowErrRows) Close()            {}
func (r *oneRowErrRows) Err() error        { return nil }

// stubRowsExecer 只实现 Query，返回预置的 pgx.Rows。
type stubRowsExecer struct {
	orm.Execer
	rows pgx.Rows
}

func (s *stubRowsExecer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return s.rows, nil
}

// TestPGPermissionStoreListScanError 覆盖 ListPermissions 扫描行失败的错误分支。
func TestPGPermissionStoreListScanError(t *testing.T) {
	ps := NewPGPermissionStore(&stubRowsExecer{
		rows: &oneRowErrRows{scanErr: errors.New("扫描失败")},
	})
	if _, err := ps.ListPermissions(context.Background(), 1); err == nil ||
		!strings.Contains(err.Error(), "读取 PG 权限失败") {
		t.Fatalf("扫描失败应返回包装错误, 得到 %v", err)
	}
}

// TestPGStoresClosedPoolErrors 覆盖所有 PG 存储方法在连接池已关闭时的错误分支。
func TestPGStoresClosedPoolErrors(t *testing.T) {
	setupAuthPG(t)
	ctx := context.Background()

	broken, err := orm.Open(ctx, authTestDSN())
	if err != nil {
		t.Fatalf("打开临时连接失败: %v", err)
	}
	broken.Close()
	e := broken.Pool

	if err := EnsureAuthTables(ctx, e); err == nil || !strings.Contains(err.Error(), "创建认证表失败") {
		t.Errorf("关闭池下 EnsureAuthTables 应报错, 得到 %v", err)
	}
	store := NewPGStore(e)
	if err := store.Create(ctx, "t", Session{UserID: 1, ExpiresAt: time.Now()}); err == nil ||
		!strings.Contains(err.Error(), "写入 PG 会话失败") {
		t.Errorf("关闭池下 Create 应报错, 得到 %v", err)
	}
	if _, _, err := store.Get(ctx, "t"); err == nil || !strings.Contains(err.Error(), "读取 PG 会话失败") {
		t.Errorf("关闭池下 Get 应报错, 得到 %v", err)
	}
	if err := store.Delete(ctx, "t"); err == nil || !strings.Contains(err.Error(), "删除 PG 会话失败") {
		t.Errorf("关闭池下 Delete 应报错, 得到 %v", err)
	}
	if _, err := store.PurgeExpired(ctx); err == nil || !strings.Contains(err.Error(), "清理过期 PG 会话失败") {
		t.Errorf("关闭池下 PurgeExpired 应报错, 得到 %v", err)
	}

	ps := NewPGPermissionStore(e)
	if err := ps.SetPermissions(ctx, 1, []string{"a"}); err == nil || !strings.Contains(err.Error(), "写入 PG 权限失败") {
		t.Errorf("关闭池下 SetPermissions 应报错, 得到 %v", err)
	}
	if _, err := ps.HasPermission(ctx, 1, "a"); err == nil || !strings.Contains(err.Error(), "读取 PG 权限失败") {
		t.Errorf("关闭池下 HasPermission 应报错, 得到 %v", err)
	}
	if _, err := ps.ListPermissions(ctx, 1); err == nil || !strings.Contains(err.Error(), "列出 PG 权限失败") {
		t.Errorf("关闭池下 ListPermissions 应报错, 得到 %v", err)
	}

	if _, err := CreateUser(ctx, e, "u", "p"); err == nil || !strings.Contains(err.Error(), "创建用户失败") {
		t.Errorf("关闭池下 CreateUser 应报错, 得到 %v", err)
	}
	if _, _, err := VerifyUser(ctx, e, "u", "p"); err == nil || !strings.Contains(err.Error(), "读取用户失败") {
		t.Errorf("关闭池下 VerifyUser 应报错, 得到 %v", err)
	}
}

// TestManagerPermissionStoreErrorFallback 覆盖挂接的权限存储出错时：
// SetPermissionsContext 返回包装错误、HasPermission 退回内存缓存、HasPermissionContext 返回错误。
func TestManagerPermissionStoreErrorFallback(t *testing.T) {
	setupAuthPG(t)
	ctx := context.Background()
	broken, err := orm.Open(ctx, authTestDSN())
	if err != nil {
		t.Fatalf("打开临时连接失败: %v", err)
	}
	broken.Close()

	m := NewManager(NewMemoryStore(), testCookieName, time.Hour)
	m.SetPermissionStore(NewPGPermissionStore(broken.Pool))

	err = m.SetPermissionsContext(ctx, 3, "cached")
	if err == nil || !strings.Contains(err.Error(), "写入权限存储失败") {
		t.Fatalf("存储失败时 SetPermissionsContext 应报错, 得到 %v", err)
	}
	if _, err := m.HasPermissionContext(ctx, 3, "cached"); err == nil ||
		!strings.Contains(err.Error(), "读取权限存储失败") {
		t.Fatalf("HasPermissionContext 应返回存储错误, 得到 %v", err)
	}
	if !m.HasPermission(3, "cached") {
		t.Fatal("存储出错时 HasPermission 应回退到内存缓存")
	}
	if m.HasPermission(3, "missing") {
		t.Fatal("回退缓存也不应命中未授予的权限")
	}
	// SetPermissions（无错误返回版本）同样不应 panic。
	m.SetPermissions(3)
	if m.HasPermission(3, "cached") {
		t.Fatal("清空权限后不应再命中")
	}
}

// TestCreateUserAndVerifyUser 覆盖最小用户模型助手的成功与各类失败分支。
func TestCreateUserAndVerifyUser(t *testing.T) {
	db, _, _ := setupAuthPG(t)
	ctx := context.Background()
	e := db.Pool

	id, err := CreateUser(ctx, e, "alice", "secret")
	if err != nil || id <= 0 {
		t.Fatalf("CreateUser = (%d,%v)", id, err)
	}
	gotID, ok, err := VerifyUser(ctx, e, "alice", "secret")
	if err != nil || !ok || gotID != id {
		t.Fatalf("VerifyUser 正确口令 = (%d,%v,%v)", gotID, ok, err)
	}
	if _, ok, err := VerifyUser(ctx, e, "alice", "wrong"); err != nil || ok {
		t.Fatalf("错误口令应返回 false,nil: ok=%v err=%v", ok, err)
	}
	if _, ok, err := VerifyUser(ctx, e, "nobody", "x"); err != nil || ok {
		t.Fatalf("不存在用户应返回 false,nil: ok=%v err=%v", ok, err)
	}
	if _, err := CreateUser(ctx, e, "alice", "again"); err == nil {
		t.Fatal("重复用户名应报错")
	}

	// 停用用户：口令正确也不通过。
	if _, err := e.Exec(ctx, `UPDATE auth_users SET is_active = false WHERE id = $1`, id); err != nil {
		t.Fatalf("停用用户失败: %v", err)
	}
	if _, ok, err := VerifyUser(ctx, e, "alice", "secret"); err != nil || ok {
		t.Fatalf("停用用户不应通过: ok=%v err=%v", ok, err)
	}

	// 损坏的散列：返回错误。
	badID, err := CreateUser(ctx, e, "bob", "pw")
	if err != nil {
		t.Fatalf("CreateUser bob 失败: %v", err)
	}
	if _, err := e.Exec(ctx, `UPDATE auth_users SET password_hash = 'bad-hash' WHERE id = $1`, badID); err != nil {
		t.Fatalf("写入损坏散列失败: %v", err)
	}
	if _, _, err := VerifyUser(ctx, e, "bob", "pw"); err == nil {
		t.Fatal("损坏散列应返回错误")
	}

	// 组与用户组关联表可用（最小用户/组模型）。
	var groupID int64
	if err := e.QueryRow(ctx, `INSERT INTO auth_groups (name) VALUES ('staff') RETURNING id`).Scan(&groupID); err != nil {
		t.Fatalf("插入 auth_groups 失败: %v", err)
	}
	if _, err := e.Exec(ctx, `INSERT INTO auth_user_groups (user_id, group_id) VALUES ($1, $2)`, id, groupID); err != nil {
		t.Fatalf("插入 auth_user_groups 失败: %v", err)
	}

	// HashPassword 失败时 CreateUser 直接返回错误。
	withFailingRand(t)
	if _, err := CreateUser(ctx, e, "carol", "pw"); err == nil {
		t.Fatal("熵源失败时 CreateUser 应报错")
	}
}

package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// failingReader 是一个总是返回错误的 io.Reader，用于模拟 crypto/rand 失败。
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("熵源不可用") }

// failingStore 是一个可注入错误的 Store 实现，用于覆盖 Manager 的错误分支。
type failingStore struct {
	createErr error
	getSess   Session
	getOK     bool
	getErr    error
}

func (s *failingStore) Create(context.Context, string, Session) error { return s.createErr }
func (s *failingStore) Get(context.Context, string) (Session, bool, error) {
	return s.getSess, s.getOK, s.getErr
}
func (s *failingStore) Delete(context.Context, string) error { return nil }

// withFailingRand 临时替换本包的 randReader 为失败读取器，并在测试结束时恢复。
// 不替换全局 crypto/rand.Reader：pgx 建连（SCRAM）等并发使用方会因此 fatal。
func withFailingRand(t *testing.T) {
	t.Helper()
	orig := randReader
	randReader = failingReader{}
	t.Cleanup(func() { randReader = orig })
}

// TestLoginReturnsGenerateTokenError 覆盖 Login 在生成令牌失败时返回错误且不写 cookie。
func TestLoginReturnsGenerateTokenError(t *testing.T) {
	m := newTestManager()
	withFailingRand(t)

	rec := httptest.NewRecorder()
	err := m.Login(rec, httptest.NewRequest(http.MethodPost, "/login", nil), 7)
	if err == nil {
		t.Fatal("rand 失败时 Login 应返回错误")
	}
	if !strings.Contains(err.Error(), "生成会话令牌失败") {
		t.Errorf("错误信息 = %q, 期望包含「生成会话令牌失败」", err.Error())
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("令牌生成失败时不应下发 cookie")
	}
}

// TestLoginReturnsStoreCreateError 覆盖 Login 在 Store.Create 失败时返回包装错误且不写 cookie。
func TestLoginReturnsStoreCreateError(t *testing.T) {
	boom := errors.New("存储已满")
	m := NewManager(&failingStore{createErr: boom}, testCookieName, time.Hour)

	rec := httptest.NewRecorder()
	err := m.Login(rec, httptest.NewRequest(http.MethodPost, "/login", nil), 7)
	if err == nil {
		t.Fatal("Store.Create 失败时 Login 应返回错误")
	}
	if !errors.Is(err, boom) {
		t.Errorf("Login 错误应包装原始错误（errors.Is），实际 %v", err)
	}
	if !strings.Contains(err.Error(), "写入会话失败") {
		t.Errorf("错误信息 = %q, 期望包含「写入会话失败」", err.Error())
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("写入会话失败时不应下发 cookie")
	}
}

// TestCurrentUserRejectsExpiredFromCustomStore 覆盖自定义 Store 返回已过期会话时的二次检查。
func TestCurrentUserRejectsExpiredFromCustomStore(t *testing.T) {
	expired := Session{UserID: 99, ExpiresAt: time.Now().Add(-time.Minute)}
	m := NewManager(&failingStore{getSess: expired, getOK: true}, testCookieName, time.Hour)

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.AddCookie(&http.Cookie{Name: testCookieName, Value: "any"})
	if uid, ok := m.CurrentUser(req); ok {
		t.Fatalf("已过期的自定义 Store 会话不应命中，得到 uid=%d", uid)
	}
}

// TestSetPermissionsOnZeroValueManager 覆盖 perms map 为 nil 的零值 Manager 仍可安全设置权限。
func TestSetPermissionsOnZeroValueManager(t *testing.T) {
	var m Manager
	m.SetPermissions(1, "x")
	if !m.HasPermission(1, "x") {
		t.Fatal("零值 Manager 设置权限后应能命中")
	}
}

// TestGenerateTokenReturnsRandError 覆盖 generateToken 在 rand.Read 失败时的错误路径。
func TestGenerateTokenReturnsRandError(t *testing.T) {
	withFailingRand(t)
	tok, err := generateToken()
	if err == nil {
		t.Fatalf("rand 失败时 generateToken 应返回错误，得到令牌 %q", tok)
	}
	if tok != "" {
		t.Errorf("出错时应返回空令牌，实际 %q", tok)
	}
	if !strings.Contains(err.Error(), "生成会话令牌失败") {
		t.Errorf("错误信息 = %q, 期望包含「生成会话令牌失败」", err.Error())
	}
}

// TestHashPasswordReturnsRandError 覆盖 HashPassword 在 salt 读取失败时的错误路径。
func TestHashPasswordReturnsRandError(t *testing.T) {
	withFailingRand(t)
	encoded, err := HashPassword("pw")
	if err == nil {
		t.Fatalf("rand 失败时 HashPassword 应返回错误，得到 %q", encoded)
	}
	if encoded != "" {
		t.Errorf("出错时应返回空串，实际 %q", encoded)
	}
	if !strings.Contains(err.Error(), "生成 salt 失败") {
		t.Errorf("错误信息 = %q, 期望包含「生成 salt 失败」", err.Error())
	}
}

// TestVerifyPasswordRejectsBadHashEncoding 覆盖散列段 base64 解码失败与长度越界（>255 字节）。
func TestVerifyPasswordRejectsBadHashEncoding(t *testing.T) {
	goodSalt := base64.RawStdEncoding.EncodeToString(make([]byte, minSaltLen))
	cases := map[string]string{
		"散列非法 base64": "argon2id$1$65536$4$" + goodSalt + "$!!!not-base64!!!",
		"散列过短":        "argon2id$1$65536$4$" + goodSalt + "$YWJj",
		"散列超过255字节": "argon2id$1$65536$4$" + goodSalt + "$" +
			base64.RawStdEncoding.EncodeToString(make([]byte, 256)),
	}
	for name, encoded := range cases {
		ok, err := VerifyPassword("anything", encoded)
		if ok {
			t.Errorf("%s: 不应校验通过", name)
		}
		if err == nil {
			t.Errorf("%s: 应返回错误", name)
		}
	}
}

// TestMemoryStoreZeroValueCreateInitializesMap 覆盖零值 MemoryStore（sessions 为 nil）的 Create 路径。
func TestMemoryStoreZeroValueCreateInitializesMap(t *testing.T) {
	var store MemoryStore
	ctx := context.Background()
	want := Session{UserID: 5, ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Create(ctx, "tok", want); err != nil {
		t.Fatalf("零值 MemoryStore Create 失败: %v", err)
	}
	got, ok, err := store.Get(ctx, "tok")
	if err != nil || !ok {
		t.Fatalf("Create 后应命中: ok=%v err=%v", ok, err)
	}
	if got.UserID != want.UserID {
		t.Errorf("UserID = %d, 期望 %d", got.UserID, want.UserID)
	}
}

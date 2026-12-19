package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// 会话 cookie 与权限表的默认值。
const (
	// DefaultCookieName 是未指定 cookie 名时使用的会话 cookie 名。
	DefaultCookieName = "gj_session"
	// DefaultTTL 是未指定 TTL（<=0）时使用的会话有效期。
	DefaultTTL = 24 * time.Hour
	// tokenBytes 是会话令牌的熵大小（32 字节 = 256 bit）。
	tokenBytes = 32
)

// Manager 负责会话 cookie 的签发/校验与用户权限判定。
// 除 Store 与权限表外不持有其他状态，可被多个请求并发使用。
type Manager struct {
	store      Store
	cookieName string
	ttl        time.Duration

	permMu    sync.RWMutex
	perms     map[int64]map[string]struct{}
	permStore PermissionStore
}

// NewManager 构造会话管理器。store 为 nil 时回退到空的 MemoryStore；
// cookieName 为空时用 DefaultCookieName；ttl <= 0 时用 DefaultTTL。
func NewManager(store Store, cookieName string, ttl time.Duration) *Manager {
	if store == nil {
		store = NewMemoryStore()
	}
	if cookieName == "" {
		cookieName = DefaultCookieName
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Manager{
		store:      store,
		cookieName: cookieName,
		ttl:        ttl,
		perms:      make(map[int64]map[string]struct{}),
	}
}

// Login 为 userID 新建会话并写入会话 cookie。
// 令牌是 32 字节随机数据的 URL 安全 base64 编码；cookie 带 HttpOnly、
// SameSite=Lax、Path=/，请求走 TLS 时附带 Secure。
func (m *Manager) Login(w http.ResponseWriter, r *http.Request, userID int64) error {
	token, err := generateToken()
	if err != nil {
		return err
	}
	expires := time.Now().Add(m.ttl)
	if err := m.store.Create(r.Context(), token, Session{UserID: userID, ExpiresAt: expires}); err != nil {
		return fmt.Errorf("auth: 写入会话失败: %w", err)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.cookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(m.ttl / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
	})
	return nil
}

// Logout 删除请求携带的会话，并通过 MaxAge<0 的 cookie 让浏览器立即丢弃令牌。
// 会话不存在时同样下发过期 cookie，因此重复登出是幂等的。
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(m.cookieName); err == nil && c.Value != "" {
		_ = m.store.Delete(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.cookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
	})
}

// CurrentUser 返回请求所属的已登录用户 ID；无 cookie、会话不存在或已过期时返回 false。
func (m *Manager) CurrentUser(r *http.Request) (int64, bool) {
	c, err := r.Cookie(m.cookieName)
	if err != nil || c.Value == "" {
		return 0, false
	}
	s, ok, err := m.store.Get(r.Context(), c.Value)
	if err != nil || !ok {
		return 0, false
	}
	// Store 实现通常已过滤过期条目，这里再判一次以保护自定义 Store。
	if s.Expired(time.Now()) {
		return 0, false
	}
	return s.UserID, true
}

// RequireAuth 包装 next：未登录直接返回 401 JSON，不进入 next。
func (m *Manager) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := m.CurrentUser(r); !ok {
			writeErrorJSON(w, http.StatusUnauthorized, "未登录")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// SetPermissionStore 挂接权限持久化存储：挂接后 SetPermissions 会同步写入存储，
// HasPermission 以存储为准（存储出错时退回内存缓存）。ps 为 nil 表示只用内存缓存。
func (m *Manager) SetPermissionStore(ps PermissionStore) {
	m.permMu.Lock()
	defer m.permMu.Unlock()
	m.permStore = ps
}

// SetPermissions 整体替换 userID 的权限集合；不传权限即清空该用户权限。
// 挂接了 PermissionStore 时同步写入存储（存储错误被忽略；需感知错误请用 SetPermissionsContext）。
func (m *Manager) SetPermissions(userID int64, perms ...string) {
	_ = m.SetPermissionsContext(context.Background(), userID, perms...)
}

// SetPermissionsContext 与 SetPermissions 相同，但把权限同步写入已挂接的 PermissionStore
// 并返回存储错误。内存缓存始终会先更新，供存储不可用时回退。
func (m *Manager) SetPermissionsContext(ctx context.Context, userID int64, perms ...string) error {
	set := make(map[string]struct{}, len(perms))
	cleaned := make([]string, 0, len(perms))
	for _, p := range perms {
		if p == "" {
			continue
		}
		if _, dup := set[p]; dup {
			continue
		}
		set[p] = struct{}{}
		cleaned = append(cleaned, p)
	}
	m.permMu.Lock()
	if m.perms == nil {
		m.perms = make(map[int64]map[string]struct{})
	}
	if len(set) == 0 {
		delete(m.perms, userID)
	} else {
		m.perms[userID] = set
	}
	ps := m.permStore
	m.permMu.Unlock()
	if ps == nil {
		return nil
	}
	if err := ps.SetPermissions(ctx, userID, cleaned); err != nil {
		return fmt.Errorf("auth: 写入权限存储失败: %w", err)
	}
	return nil
}

// HasPermission 报告 userID 是否拥有 perm。
// 挂接了 PermissionStore 时以存储为准；存储出错时退回内存缓存。
func (m *Manager) HasPermission(userID int64, perm string) bool {
	ok, err := m.HasPermissionContext(context.Background(), userID, perm)
	if err == nil {
		return ok
	}
	m.permMu.RLock()
	defer m.permMu.RUnlock()
	_, cached := m.perms[userID][perm]
	return cached
}

// HasPermissionContext 查询 userID 是否拥有 perm：挂接了 PermissionStore 时读存储，
// 否则读内存缓存；存储错误会返回给调用方。
func (m *Manager) HasPermissionContext(ctx context.Context, userID int64, perm string) (bool, error) {
	m.permMu.RLock()
	ps := m.permStore
	m.permMu.RUnlock()
	if ps == nil {
		m.permMu.RLock()
		defer m.permMu.RUnlock()
		_, ok := m.perms[userID][perm]
		return ok, nil
	}
	ok, err := ps.HasPermission(ctx, userID, perm)
	if err != nil {
		return false, fmt.Errorf("auth: 读取权限存储失败: %w", err)
	}
	return ok, nil
}

// RequirePermission 包装 next：未登录返回 401 JSON，已登录但缺少 perm 返回 403 JSON。
func (m *Manager) RequirePermission(perm string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID, ok := m.CurrentUser(r)
		if !ok {
			writeErrorJSON(w, http.StatusUnauthorized, "未登录")
			return
		}
		if !m.HasPermission(userID, perm) {
			writeErrorJSON(w, http.StatusForbidden, "无权限: "+perm)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// generateToken 生成会话令牌：32 字节随机数据的 RawURL 编码。
func generateToken() (string, error) {
	buf := make([]byte, tokenBytes)
	// 用 io.ReadFull(rand.Reader) 而不是 crypto/rand.Read：后者在 Go 1.24+ 里读取
	// 失败会直接 fatal，错误分支不可达也不可测；io.ReadFull 保留可传播的错误。
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("auth: 生成会话令牌失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// writeErrorJSON 写出统一格式的错误响应：{"error": "..."}。
func writeErrorJSON(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

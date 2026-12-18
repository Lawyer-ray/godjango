package auth

import (
	"context"
	"sync"
	"time"
)

// Session 是一次登录会话的服务端记录：会话只保存 UserID 与过期时间，
// 令牌本身只存在于 cookie 中，由 Store 作为键索引。
type Session struct {
	UserID    int64
	ExpiresAt time.Time
}

// Expired 报告会话在 now 时刻是否已过期。
func (s Session) Expired(now time.Time) bool {
	return !s.ExpiresAt.After(now)
}

// Store 抽象会话存储。Get 未命中时返回 (Session{}, false, nil)；
// 过期会话由实现方视为未命中。
type Store interface {
	Create(ctx context.Context, token string, s Session) error
	Get(ctx context.Context, token string) (Session, bool, error)
	Delete(ctx context.Context, token string) error
}

// MemoryStore 是基于 map 的进程内会话存储，可被多个请求 goroutine 并发使用。
// 过期条目在读取时惰性丢弃，并在每次写入时顺带清扫，因此无需后台 goroutine。
type MemoryStore struct {
	mu       sync.Mutex
	sessions map[string]Session
}

// NewMemoryStore 创建一个空的 MemoryStore。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{sessions: make(map[string]Session)}
}

// Create 写入会话，并清扫已过期条目。
func (m *MemoryStore) Create(ctx context.Context, token string, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions == nil {
		m.sessions = make(map[string]Session)
	}
	m.sweepLocked(time.Now())
	m.sessions[token] = s
	return nil
}

// Get 读取会话；未命中或已过期都返回 ok=false，过期条目会被立即删除。
func (m *MemoryStore) Get(ctx context.Context, token string) (Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[token]
	if !ok {
		return Session{}, false, nil
	}
	if s.Expired(time.Now()) {
		delete(m.sessions, token)
		return Session{}, false, nil
	}
	return s, true, nil
}

// Delete 删除会话（不存在时视为成功，便于登出幂等）。
func (m *MemoryStore) Delete(ctx context.Context, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, token)
	return nil
}

// PurgeExpired 主动清扫所有已过期会话，返回被删除的条目数。
func (m *MemoryStore) PurgeExpired() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sweepLocked(time.Now())
}

// Len 返回当前存储的会话数（含尚未被清扫的过期条目）。
func (m *MemoryStore) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

// sweepLocked 删除所有在 now 之前过期的会话；调用方必须持有 m.mu。
func (m *MemoryStore) sweepLocked(now time.Time) int {
	removed := 0
	for token, s := range m.sessions {
		if s.Expired(now) {
			delete(m.sessions, token)
			removed++
		}
	}
	return removed
}

package auth

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestMemoryStoreCRUD 覆盖会话的写入、读取、删除的完整往返。
func TestMemoryStoreCRUD(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	want := Session{UserID: 7, ExpiresAt: time.Now().Add(time.Hour)}

	if err := store.Create(ctx, "tok-1", want); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	got, ok, err := store.Get(ctx, "tok-1")
	if err != nil || !ok {
		t.Fatalf("Get 失败: ok=%v err=%v", ok, err)
	}
	if got.UserID != want.UserID || !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Fatalf("Get 结果不符: %+v != %+v", got, want)
	}

	if err := store.Delete(ctx, "tok-1"); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, ok, err := store.Get(ctx, "tok-1"); err != nil || ok {
		t.Fatalf("删除后仍命中: ok=%v err=%v", ok, err)
	}
	// 删除不存在的 token 应保持幂等。
	if err := store.Delete(ctx, "missing"); err != nil {
		t.Fatalf("删除不存在的会话不应报错: %v", err)
	}
}

// TestMemoryStoreDropsExpiredOnGet 确认过期会话读取时视为未命中并被清除。
func TestMemoryStoreDropsExpiredOnGet(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	if err := store.Create(ctx, "stale", Session{UserID: 1, ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if _, ok, err := store.Get(ctx, "stale"); err != nil || ok {
		t.Fatalf("过期会话应未命中: ok=%v err=%v", ok, err)
	}
	if n := store.Len(); n != 0 {
		t.Fatalf("过期会话应被清除，剩余 %d 条", n)
	}
}

// TestMemoryStorePurgeExpired 确认写入时的清扫与显式 PurgeExpired 都会回收过期条目。
func TestMemoryStorePurgeExpired(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	if err := store.Create(ctx, "stale", Session{UserID: 1, ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if n := store.PurgeExpired(); n != 1 {
		t.Fatalf("PurgeExpired 应删除 1 条，实际 %d", n)
	}

	// 写入时顺带清扫：先放入过期条目，再写入有效会话，过期条目应消失。
	if err := store.Create(ctx, "stale-2", Session{UserID: 2, ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if err := store.Create(ctx, "fresh", Session{UserID: 3, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if n := store.Len(); n != 1 {
		t.Fatalf("写入应清扫过期条目，剩余 %d 条", n)
	}
}

// TestMemoryStoreConcurrentAccess 在 -race 下检验存储的并发安全。
func TestMemoryStoreConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	const workers = 16

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			token := "tok-" + strconv.Itoa(i)
			for j := 0; j < 50; j++ {
				if err := store.Create(ctx, token, Session{UserID: int64(i), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
					t.Errorf("Create 失败: %v", err)
					return
				}
				if _, _, err := store.Get(ctx, token); err != nil {
					t.Errorf("Get 失败: %v", err)
					return
				}
				_ = store.PurgeExpired()
			}
			if err := store.Delete(ctx, token); err != nil {
				t.Errorf("Delete 失败: %v", err)
			}
		}(i)
	}
	wg.Wait()
}

package signals

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// TestConnectAndSend 覆盖最基本的订阅—发送往返与 payload 透传。
func TestConnectAndSend(t *testing.T) {
	bus := New()
	var got any

	bus.Connect("demo", func(payload any) { got = payload })
	bus.Send("demo", "hello")

	if got != "hello" {
		t.Fatalf("payload = %v, 期望 hello", got)
	}
	// 未订阅的事件应为空操作。
	bus.Send("nobody-listens", nil)
}

// TestEmitPostSavePayload 确认 EmitPostSave 通过 Default 总线发送 PostSave，
// 且 payload 带 table 与 pk 两个键。
func TestEmitPostSavePayload(t *testing.T) {
	type snapshot struct {
		payload any
	}
	done := make(chan snapshot, 1)

	unsubscribe := Connect(PostSave, func(payload any) {
		done <- snapshot{payload: payload}
	})
	t.Cleanup(unsubscribe)

	EmitPostSave("gj_users", int64(77))

	select {
	case got := <-done:
		m, ok := got.payload.(map[string]any)
		if !ok {
			t.Fatalf("PostSave payload 类型 = %T, 期望 map[string]any", got.payload)
		}
		if m["table"] != "gj_users" {
			t.Errorf("table = %v, 期望 gj_users", m["table"])
		}
		if m["pk"] != any(int64(77)) {
			t.Errorf("pk = %v, 期望 77", m["pk"])
		}
	default:
		t.Fatal("EmitPostSave 未触发监听者")
	}
}

// TestEventConstantsDistinct 保证四个生命周期事件名互不相同且非空。
func TestEventConstantsDistinct(t *testing.T) {
	names := []string{PreSave, PostSave, PreDelete, PostDelete}
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" {
			t.Fatal("事件名不应为空")
		}
		if seen[n] {
			t.Fatalf("事件名 %q 重复", n)
		}
		seen[n] = true
	}
}

// TestMultipleListeners 覆盖同一事件上的多个监听者都会被调用，且互不干扰。
func TestMultipleListeners(t *testing.T) {
	bus := New()
	var mu sync.Mutex
	var order []string
	record := func(name string) func(any) {
		return func(any) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, name)
		}
	}

	bus.Connect(PreDelete, record("first"))
	bus.Connect(PreDelete, record("second"))
	bus.Connect(PreDelete, record("third"))
	if n := bus.Count(PreDelete); n != 3 {
		t.Fatalf("订阅者数量 = %d, 期望 3", n)
	}

	bus.Send(PreDelete, "gj_posts")

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 3 {
		t.Fatalf("触发次数 = %d, 期望 3 (%v)", len(order), order)
	}
	// 按注册顺序调用。
	if order[0] != "first" || order[1] != "second" || order[2] != "third" {
		t.Fatalf("调用顺序 = %v, 期望注册顺序", order)
	}
}

// TestUnsubscribe 覆盖退订后不再触发、退订幂等、以及不影响其他订阅者。
func TestUnsubscribe(t *testing.T) {
	bus := New()
	var removedCalls, keptCalls int

	removed := bus.Connect(PostDelete, func(any) { removedCalls++ })
	kept := bus.Connect(PostDelete, func(any) { keptCalls++ })
	defer kept()

	bus.Send(PostDelete, 1)
	if removedCalls != 1 || keptCalls != 1 {
		t.Fatalf("退订前调用次数 = %d/%d, 期望 1/1", removedCalls, keptCalls)
	}

	removed()
	removed() // 幂等：重复退订不应 panic 或影响其他订阅者

	bus.Send(PostDelete, 2)
	if removedCalls != 1 {
		t.Errorf("退订后仍被调用, 次数 = %d", removedCalls)
	}
	if keptCalls != 2 {
		t.Errorf("其他订阅者应继续收到事件, 次数 = %d", keptCalls)
	}
	if n := bus.Count(PostDelete); n != 1 {
		t.Errorf("剩余订阅者 = %d, 期望 1", n)
	}

	// 全部退订后事件键应被清理。
	kept()
	if n := bus.Count(PostDelete); n != 0 {
		t.Errorf("全部退订后订阅者 = %d, 期望 0", n)
	}
	bus.Send(PostDelete, 3)
}

// TestUnsubscribeInsideHandler 确认回调内退订/订阅不会死锁（回调在锁外执行）。
func TestUnsubscribeInsideHandler(t *testing.T) {
	bus := New()
	var once func()
	once = bus.Connect(PreSave, func(any) {
		once()
	})
	bus.Connect(PostSave, func(any) {})

	done := make(chan struct{})
	go func() {
		bus.Send(PreSave, nil)
		close(done)
	}()
	<-done
	if n := bus.Count(PreSave); n != 0 {
		t.Fatalf("回调内退订后订阅者 = %d, 期望 0", n)
	}
}

// TestConcurrentSendAndConnect 在 -race 下检验并发 Send/Connect/unsubscribe 的安全性。
func TestConcurrentSendAndConnect(t *testing.T) {
	bus := New()
	const (
		senders   = 12
		perSender = 200
		listeners = 4
	)

	var received atomic.Int64
	for i := 0; i < listeners; i++ {
		unsub := bus.Connect(PostSave, func(any) { received.Add(1) })
		defer unsub()
	}

	var wg sync.WaitGroup
	// 并发发送。
	for i := 0; i < senders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < perSender; j++ {
				bus.Send(PostSave, fmt.Sprintf("%d-%d", i, j))
			}
		}(i)
	}
	// 并发订阅/退订，制造与 Send 的竞争。
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				unsub := bus.Connect(PostSave, func(any) {})
				unsub()
			}
		}()
	}
	wg.Wait()

	// 固定绑定的 listeners 个监听者应收到全部事件（临时订阅者已在各自的退订中摘除）。
	want := int64(senders * perSender * listeners)
	if got := received.Load(); got != want {
		t.Fatalf("监听次数 = %d, 期望 %d", got, want)
	}
}

// Package signals 提供进程内事件总线：模型层在生命周期节点发送事件，
// 业务代码通过 Connect 注册回调，实现与 ORM 解耦的副作用（缓存失效、审计、任务入队等）。
package signals

import (
	"log"
	"sync"
)

// 事件名常量。取值与 Django signals 的语义对齐：保存/删除的前后各一个事件。
const (
	// PreSave 在写入数据库之前发送。
	PreSave = "pre_save"
	// PostSave 在写入数据库之后发送，payload 含 table 与 pk。
	PostSave = "post_save"
	// PreDelete 在删除之前发送。
	PreDelete = "pre_delete"
	// PostDelete 在删除之后发送，payload 含 table 与 pk。
	PostDelete = "post_delete"
)

// Bus 是并发安全的事件总线：Connect/Send 可用多个 goroutine 同时调用，
// 回调本身在锁外执行，因此回调里可以安全地再次 Connect 或 unsubscribe。
type Bus struct {
	mu      sync.RWMutex
	entries map[string][]entry
	seq     uint64 // 单调递增的订阅 ID，用于 unsubscribe 精确摘除
}

// entry 是一次订阅：fn 与它的唯一 ID。
type entry struct {
	id uint64
	fn func(payload any)
}

// New 创建一个空的事件总线。
func New() *Bus {
	return &Bus{entries: make(map[string][]entry)}
}

// Default 是包级默认总线，供包级 Connect/Send 使用。
var Default = New()

// Connect 为 event 注册回调 fn，返回的 unsubscribe 用于摘除本次订阅。
// 返回的闭包是幂等的：重复调用只摘除一次，且可在 Send 回调内部调用。
func (b *Bus) Connect(event string, fn func(payload any)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	b.mu.Lock()
	if b.entries == nil {
		b.entries = make(map[string][]entry)
	}
	b.seq++
	id := b.seq
	b.entries[event] = append(b.entries[event], entry{id: id, fn: fn})
	b.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() { b.remove(event, id) })
	}
}

// Send 把 payload 广播给 event 的所有订阅者；无订阅者时为空操作。
// 先复制订阅快照再回调，避免回调阻塞持锁导致死锁。
// 单个回调 panic 会被 recover 并记日志，不会影响后续订阅者。
func (b *Bus) Send(event string, payload any) {
	b.mu.RLock()
	list := b.entries[event]
	handlers := make([]func(payload any), len(list))
	for i, e := range list {
		handlers[i] = e.fn
	}
	b.mu.RUnlock()

	for _, fn := range handlers {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("signals: %s 订阅者 panic: %v", event, r)
				}
			}()
			fn(payload)
		}()
	}
}

// remove 按订阅 ID 摘除回调，并在该事件无订阅者时清理键。
func (b *Bus) remove(event string, id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	list := b.entries[event]
	for i, e := range list {
		if e.id == id {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(b.entries, event)
		return
	}
	b.entries[event] = list
}

// Count 返回 event 当前的订阅者数量。
func (b *Bus) Count(event string) int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.entries[event])
}

// Connect 在 Default 总线上注册回调。
func Connect(event string, fn func(payload any)) (unsubscribe func()) {
	return Default.Connect(event, fn)
}

// Send 在 Default 总线上发送事件。
func Send(event string, payload any) {
	Default.Send(event, payload)
}

// 四个事件统一用 map[string]any{"table": table, "pk": pk} 作 payload。
func payloadOf(table string, pk any) map[string]any {
	return map[string]any{"table": table, "pk": pk}
}

// EmitPreSave 在 Default 总线上发送 PreSave 事件。
func EmitPreSave(table string, pk any) { Send(PreSave, payloadOf(table, pk)) }

// EmitPostSave 在 Default 总线上发送 PostSave 事件。
func EmitPostSave(table string, pk any) { Send(PostSave, payloadOf(table, pk)) }

// EmitPreDelete 在 Default 总线上发送 PreDelete 事件。
func EmitPreDelete(table string, pk any) { Send(PreDelete, payloadOf(table, pk)) }

// EmitPostDelete 在 Default 总线上发送 PostDelete 事件。
func EmitPostDelete(table string, pk any) { Send(PostDelete, payloadOf(table, pk)) }

// Package sse 实现 godjango 的 SSE（Server-Sent Events）长连接：
// Broker 负责向多个订阅者广播事件，Handler 提供标准 SSE 端点，
// PublishHandler 提供把 JSON 事件广播出去的 POST 端点。
package sse

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 默认心跳与重连间隔；Options 里对应字段留空（<=0）时使用这两个值。
const (
	defaultHeartbeat = 15 * time.Second
	defaultRetry     = 3 * time.Second
	// subscriberBuffer 是单个订阅者的事件缓冲长度。缓冲满说明该订阅者消费过慢，
	// Publish 会丢弃这条事件而不是阻塞广播方（有界队列，丢弃策略）。
	subscriberBuffer = 64
	// writeTimeout 是单次写入 + flush 的写超时，避免慢客户端把 Handler 永久卡住。
	writeTimeout = 10 * time.Second
)

// Event 是推送给浏览器的一条 SSE 事件。
// Data 会广播给所有订阅者，调用方广播后不应再修改它。
type Event struct {
	ID   string
	Name string
	Data []byte
}

// subscriber 是 Broker 内部的一个订阅者句柄。
type subscriber struct {
	events chan Event
}

// Broker 管理订阅者集合并广播事件；请用 NewBroker 创建，零值不可用。
type Broker struct {
	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	closed bool
	// drops 记录因订阅者缓冲满而被丢弃的事件数（慢消费者策略的观测量）。
	drops uint64
}

// NewBroker 创建一个可用的 Broker。
func NewBroker() *Broker {
	return &Broker{subs: make(map[*subscriber]struct{})}
}

// Subscribe 注册一个订阅者，返回只读事件通道与幂等的取消函数。
// 取消函数可重复调用：只有第一次会从 Broker 移除订阅者并关闭通道；
// Broker 已 Close 时返回一个已关闭的通道和空操作的取消函数。
func (b *Broker) Subscribe() (<-chan Event, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()

	sub := &subscriber{events: make(chan Event, subscriberBuffer)}
	if b.closed {
		close(sub.events)
		return sub.events, func() {}
	}
	b.subs[sub] = struct{}{}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if _, ok := b.subs[sub]; ok {
				delete(b.subs, sub)
				close(sub.events)
			}
		})
	}
	return sub.events, cancel
}

// Publish 向所有订阅者广播事件。发送是非阻塞的：某个订阅者缓冲已满时，
// 这条事件对它会被丢弃（慢消费者不会拖住广播方，也不影响其它订阅者）。
// Broker 已 Close 后调用是空操作。
func (b *Broker) Publish(ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.subs {
		select {
		case sub.events <- ev:
		default:
			// 缓冲已满：按丢弃策略处理，保持 Publish 非阻塞。
			b.drops++
		}
	}
}

// Drops 返回因慢消费者而丢弃的事件总数（诊断用）。
func (b *Broker) Drops() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.drops
}

// SubscriberCount 返回当前订阅者数量。
func (b *Broker) SubscriberCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Close 关闭所有订阅者的通道并拒绝后续订阅；可重复调用。
func (b *Broker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for sub := range b.subs {
		delete(b.subs, sub)
		close(sub.events)
	}
}

// Options 控制 SSE 端点的心跳与重连间隔；字段 <=0 时使用默认值
// （Heartbeat 15s，Retry 3s）。
type Options struct {
	Heartbeat time.Duration
	Retry     time.Duration
}

// withDefaults 把未设置的字段填成默认值。
func (o Options) withDefaults() Options {
	if o.Heartbeat <= 0 {
		o.Heartbeat = defaultHeartbeat
	}
	if o.Retry <= 0 {
		o.Retry = defaultRetry
	}
	return o
}

// Handler 返回标准 SSE 端点：先写响应头与 retry 帧，随后推送事件与心跳，
// 客户端断开（r.Context().Done()）时退订并返回。请求头 Last-Event-ID 按设计忽略
// （服务端不做断点续传）。
func (b *Broker) Handler(opts Options) http.Handler {
	opts = opts.withDefaults()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "sse: 响应对象不支持 flush", http.StatusInternalServerError)
			return
		}

		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("Connection", "keep-alive")
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		// 发首帧前先订阅，保证客户端看到响应头时已经能收到事件。
		events, cancel := b.Subscribe()
		defer cancel()

		rc := http.NewResponseController(w)
		write := func(payload string) error {
			if err := rc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil &&
				!errors.Is(err, http.ErrNotSupported) {
				return err
			}
			if _, err := io.WriteString(w, payload); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}

		// 首帧声明浏览器重连间隔（retry 单位为毫秒）。
		if err := write(fmt.Sprintf("retry: %d\n\n", opts.Retry.Milliseconds())); err != nil {
			return
		}

		heartbeat := time.NewTicker(opts.Heartbeat)
		defer heartbeat.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-heartbeat.C:
				if err := write(": ping\n\n"); err != nil {
					return
				}
			case ev, ok := <-events:
				if !ok {
					// Broker 已关闭：结束这条流。
					return
				}
				if err := write(formatEvent(ev)); err != nil {
					return
				}
			}
		}
	})
}

// singleLine 剔除 CR/LF 等控制换行：SSE 帧是行协议，Name/ID 里插换行会把
// 事件伪造或拆坏（PublishHandler 的输入来自 HTTP 请求体，不可信）。
func singleLine(s string) string {
	r := strings.NewReplacer("\r", " ", "\n", " ")
	return r.Replace(s)
}

// formatEvent 把 Event 编码成 SSE 帧；多行 Data 会拆成多个 data: 字段。
func formatEvent(ev Event) string {
	var sb strings.Builder
	if ev.ID != "" {
		sb.WriteString("id: ")
		sb.WriteString(singleLine(ev.ID))
		sb.WriteByte('\n')
	}
	if ev.Name != "" {
		sb.WriteString("event: ")
		sb.WriteString(singleLine(ev.Name))
		sb.WriteByte('\n')
	}
	for _, line := range strings.Split(string(ev.Data), "\n") {
		sb.WriteString("data: ")
		sb.WriteString(strings.TrimSuffix(line, "\r"))
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
	return sb.String()
}

// PublishHandler 接收 POST JSON {"name": "...", "data": "..."}，转成 Event 广播并返回 202。
// 请求体上限 1 MiB，防止恶意超大 payload 占满内存。
func (b *Broker) PublishHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "sse: 只支持 POST", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var payload struct {
			Name string `json:"name"`
			Data string `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "sse: 请求体不是合法 JSON", http.StatusBadRequest)
			return
		}
		b.Publish(Event{Name: payload.Name, Data: []byte(payload.Data)})
		w.WriteHeader(http.StatusAccepted)
	})
}

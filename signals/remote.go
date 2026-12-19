// 跨进程 signals：基于 PostgreSQL LISTEN/NOTIFY 的轻量传输（不引入新依赖）。
//
// 单进程内用 Bus 已经够；多进程（web worker / qcluster / broker 各自一个进程）里
// 想广播事件，就用 PGTransport：
//
//	t, err := signals.NewPGTransport(ctx, dsn, "godjango_events")
//	go t.Listen(ctx, signals.Default)              // 别的进程发的事件注入本地总线
//	t.Emit(ctx, signals.Default, signals.PostSave, map[string]any{"table": "x"})
//	// Emit = 本地 Bus.Send + 跨进程 NOTIFY；监听端会跳过自己发出的（origin 去重）
package signals

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 一条跨进程消息在 NOTIFY payload 里的 JSON 形态。
type remoteMessage struct {
	Origin  string          `json:"o"`
	Event   string          `json:"e"`
	Payload json.RawMessage `json:"p,omitempty"`
}

// maxNotifyPayload 是 PG NOTIFY payload 的硬上限（8000 字节），超过会报错。
const maxNotifyPayload = 8000

// PGTransport 是跨进程事件传输：发送走 pgxpool，监听占一条专用连接。
type PGTransport struct {
	channel string
	origin  string
	pool    *pgxpool.Pool
	conn    *pgx.Conn
	closed  bool
}

// NewPGTransport 连接 PostgreSQL 并准备 LISTEN/NOTIFY。
// channel 为空时用 "godjango_events"；同一 channel 上的所有进程互相收事件。
func NewPGTransport(ctx context.Context, dsn, channel string) (*PGTransport, error) {
	if channel == "" {
		channel = "godjango_events"
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("signals: 创建发送连接池失败: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("signals: PG ping 失败: %w", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("signals: 建立监听连接失败: %w", err)
	}
	// 监听程序自己发的事件要跳过，否则同一事件会在本进程被处理两次。
	// origin 用 16 字节随机数（进程级唯一）。
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		conn.Close(ctx)
		pool.Close()
		return nil, fmt.Errorf("signals: 生成 origin 失败: %w", err)
	}
	t := &PGTransport{
		channel: channel,
		origin:  base64.RawURLEncoding.EncodeToString(buf),
		pool:    pool,
		conn:    conn,
	}
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		conn.Close(ctx)
		pool.Close()
		return nil, fmt.Errorf("signals: LISTEN %s 失败: %w", channel, err)
	}
	return t, nil
}

// Notify 只发跨进程事件（不碰本地 Bus）。
func (t *PGTransport) Notify(ctx context.Context, event string, payload any) error {
	if t.closed {
		return fmt.Errorf("signals: PGTransport 已关闭")
	}
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("signals: 序列化事件 payload 失败: %w", err)
		}
		raw = b
	}
	msg, err := json.Marshal(remoteMessage{Origin: t.origin, Event: event, Payload: raw})
	if err != nil {
		return fmt.Errorf("signals: 序列化跨进程消息失败: %w", err)
	}
	if len(msg) > maxNotifyPayload {
		return fmt.Errorf("signals: 跨进程事件 %q 过大（%d 字节 > %d）", event, len(msg), maxNotifyPayload)
	}
	if _, err := t.pool.Exec(ctx, "SELECT pg_notify($1, $2)", t.channel, string(msg)); err != nil {
		return fmt.Errorf("signals: pg_notify 失败: %w", err)
	}
	return nil
}

// Emit 同时发本地 Bus 与跨进程 NOTIFY。监听端会按 origin 跳过本进程发出的那条。
func (t *PGTransport) Emit(ctx context.Context, bus *Bus, event string, payload any) error {
	bus.Send(event, payload)
	return t.Notify(ctx, event, payload)
}

// Listen 阻塞循环：收到别的进程发的事件就 bus.Send 到本地总线。
// ctx 取消时返回 nil；监听连接断开时返回错误（调用方决定是否重连）。
func (t *PGTransport) Listen(ctx context.Context, bus *Bus) error {
	if t.closed {
		return fmt.Errorf("signals: PGTransport 已关闭")
	}
	for {
		n, err := t.conn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("signals: 等待通知失败: %w", err)
		}
		if n == nil || n.Payload == "" {
			continue
		}
		var msg remoteMessage
		if err := json.Unmarshal([]byte(n.Payload), &msg); err != nil {
			continue // 非法 payload 忽略，不打断监听循环
		}
		if msg.Origin == t.origin {
			continue // 自己发的，本地 Emit 已经处理过了
		}
		var payload any
		if len(msg.Payload) > 0 {
			if err := json.Unmarshal(msg.Payload, &payload); err != nil {
				payload = string(msg.Payload)
			}
		}
		bus.Send(msg.Event, payload)
	}
}

// Close 关闭连接池与监听连接（幂等）。
func (t *PGTransport) Close(ctx context.Context) error {
	if t.closed {
		return nil
	}
	t.closed = true
	var first error
	if t.conn != nil {
		// 用短超时关连接：ctx 可能是被取消的那个
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if err := t.conn.Close(cctx); err != nil && first == nil {
			first = err
		}
		cancel()
	}
	if t.pool != nil {
		t.pool.Close()
	}
	return first
}

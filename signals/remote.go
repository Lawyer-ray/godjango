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
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 一条跨进程消息在 NOTIFY payload 里的 JSON 形态。
type remoteMessage struct {
	Origin  string          `json:"o"`
	Event   string          `json:"e"`
	Payload json.RawMessage `json:"p,omitempty"`
	// Ref 是大 payload 落表后的行号（gj_signal_outbox.id）；>0 时监听端按它取正文。
	Ref int64 `json:"r,omitempty"`
}

// maxNotifyPayload 是 PG NOTIFY payload 的硬上限（8000 字节）；超过时改走
// gj_signal_outbox 表 + 小引用 NOTIFY（见 saveLarge）。
const maxNotifyPayload = 8000

// signalOutboxTable 存超长跨进程事件的正文（监听端取走后删除）。
const signalOutboxTable = "gj_signal_outbox"

// ensureOutboxSQL 幂等建表。
const ensureOutboxSQL = `CREATE TABLE IF NOT EXISTS gj_signal_outbox (
	id bigserial PRIMARY KEY,
	event text NOT NULL,
	payload jsonb NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now()
)`

// randReader 是随机数来源；默认 crypto/rand.Reader，测试可替换（只影响本包，
// 不动全局 crypto/rand.Reader，避免干扰 pgx/SCRAM 等其它并发使用方）。
var randReader io.Reader = rand.Reader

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
	// 用 io.ReadFull(rand.Reader) 而不是 crypto/rand.Read：后者在 Go 1.24+ 里读取
	// 失败会直接 fatal，错误分支不可达也不可测；io.ReadFull 保留可传播的错误。
	if _, err := io.ReadFull(randReader, buf); err != nil {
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
	// 大 payload 落表回退需要这张表；幂等创建，失败不影响小 payload 路径。
	if _, err := pool.Exec(ctx, ensureOutboxSQL); err != nil {
		pool.Close()
		conn.Close(ctx)
		return nil, fmt.Errorf("signals: 创建 %s 表失败: %w", signalOutboxTable, err)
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
	msg := marshalMessage(remoteMessage{Origin: t.origin, Event: event, Payload: raw})
	if len(msg) > maxNotifyPayload {
		// 超 8000 字节：正文存 gj_signal_outbox，NOTIFY 只带行号（小引用）。
		body := raw
		if len(body) == 0 {
			body = json.RawMessage("null")
		}
		var id int64
		if err := t.pool.QueryRow(ctx,
			"INSERT INTO "+signalOutboxTable+" (event, payload) VALUES ($1, $2::jsonb) RETURNING id",
			event, string(body)).Scan(&id); err != nil {
			return fmt.Errorf("signals: 大 payload 落表失败: %w", err)
		}
		msg = marshalMessage(remoteMessage{Origin: t.origin, Event: event, Ref: id})
	}
	if _, err := t.pool.Exec(ctx, "SELECT pg_notify($1, $2)", t.channel, string(msg)); err != nil {
		return fmt.Errorf("signals: pg_notify 失败: %w", err)
	}
	return nil
}

// marshalMessage 把 remoteMessage 序列化为 JSON。Payload（若有）只来自
// json.Marshal 的输出，Origin/Event 是普通字符串，Ref 是整数，因此序列化不会失败。
func marshalMessage(m remoteMessage) []byte {
	b, _ := json.Marshal(m)
	return b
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
		if msg.Ref > 0 {
			// 大 payload：按引用取正文并删除（一次性消费）。
			var body []byte
			if err := t.pool.QueryRow(ctx,
				"SELECT payload FROM "+signalOutboxTable+" WHERE id = $1", msg.Ref).Scan(&body); err != nil {
				continue // 正文已被取走或已清理：忽略这条
			}
			_, _ = t.pool.Exec(ctx, "DELETE FROM "+signalOutboxTable+" WHERE id = $1", msg.Ref)
			msg.Payload = body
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

// CleanupOutbox 删除超过 olderThan 还没被取走的大事件（监听端崩溃时的兜底清理）。
// 返回删除条数。
func (t *PGTransport) CleanupOutbox(ctx context.Context, olderThan time.Duration) (int64, error) {
	tag, err := t.pool.Exec(ctx,
		"DELETE FROM "+signalOutboxTable+" WHERE created_at < now() - ($1::double precision * interval '1 second')",
		olderThan.Seconds())
	if err != nil {
		return 0, fmt.Errorf("signals: 清理 %s 失败: %w", signalOutboxTable, err)
	}
	return tag.RowsAffected(), nil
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

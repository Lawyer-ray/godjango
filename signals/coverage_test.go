package signals

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// covDSN 返回测试库连接串（与 testutil.TestDSN 相同的默认值，环境变量可覆盖）。
// 内部测试包不能 import testutil（orm 依赖 signals 会造成循环），故在本地读取。
func covDSN() string {
	if v := os.Getenv("GODJANGO_TEST_DSN"); v != "" {
		return v
	}
	return "postgres:///godjango_test?host=/var/run/postgresql"
}

// failingReader 总是返回错误，用于模拟 crypto/rand 失败。
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("熵源不可用") }

// withFailingRand 临时替换本包的 randReader 为失败读取器并在测试结束恢复。
// 不替换全局 crypto/rand.Reader：pgx 建连（SCRAM 密码认证）会因此 fatal。
func withFailingRand(t *testing.T) {
	t.Helper()
	orig := randReader
	randReader = failingReader{}
	t.Cleanup(func() { randReader = orig })
}

// dsnWithOption 在连接串上附加一个运行时参数（options）。
// 注意：不能用 url.Values.Encode()——它把空格编成 '+'，而 pgx 不把 '+' 还原成空格，
// PostgreSQL 会报 unrecognized configuration parameter；这里用 %20。
func dsnWithOption(t *testing.T, dsn, option string) string {
	t.Helper()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	escaped := url.QueryEscape(option)
	escaped = strings.ReplaceAll(escaped, "+", "%20")
	return dsn + sep + "options=" + escaped
}

// TestBusZeroValueConnectSend 覆盖零值 Bus（entries 为 nil）的 Connect/Send 与 nil 回调。
func TestBusZeroValueConnectSend(t *testing.T) {
	var bus Bus
	noop := bus.Connect("e", nil)
	noop() // nil 回调返回的空操作闭包应可安全调用
	bus.Send("e", 1)
	if bus.Count("e") != 0 {
		t.Fatalf("nil 回调不应注册订阅者，实际 %d", bus.Count("e"))
	}

	got := make(chan any, 1)
	bus.Connect("e", func(p any) { got <- p })
	bus.Send("e", "zero")
	select {
	case p := <-got:
		if p != "zero" {
			t.Fatalf("payload = %v, 期望 zero", p)
		}
	default:
		t.Fatal("零值 Bus 应能分发事件")
	}
}

// TestBusSendRecoversPanicAndContinues 覆盖单个回调 panic 被 recover 后继续调用后续订阅者。
func TestBusSendRecoversPanicAndContinues(t *testing.T) {
	bus := New()
	called := false
	bus.Connect("boom", func(any) { panic("订阅者崩了") })
	bus.Connect("boom", func(any) { called = true })

	bus.Send("boom", nil)
	if !called {
		t.Fatal("panic 之后的订阅者仍应被调用")
	}
}

// TestEmitPreSavePreDeletePostDelete 覆盖四个 Emit* 包的其余三个在 Default 总线上的分发。
func TestEmitPreSavePreDeletePostDelete(t *testing.T) {
	type ev struct {
		event   string
		payload map[string]any
	}
	var got []ev
	for _, event := range []string{PreSave, PreDelete, PostDelete} {
		event := event
		unsub := Default.Connect(event, func(p any) {
			m, _ := p.(map[string]any)
			got = append(got, ev{event: event, payload: m})
		})
		t.Cleanup(unsub)
	}

	EmitPreSave("t1", 1)
	EmitPreDelete("t2", 2)
	EmitPostDelete("t3", 3)

	if len(got) != 3 {
		t.Fatalf("收到 %d 个事件, 期望 3", len(got))
	}
	for i, want := range []ev{
		{PreSave, map[string]any{"table": "t1", "pk": 1}},
		{PreDelete, map[string]any{"table": "t2", "pk": 2}},
		{PostDelete, map[string]any{"table": "t3", "pk": 3}},
	} {
		if got[i].event != want.event {
			t.Errorf("第 %d 个事件名 = %q, 期望 %q", i, got[i].event, want.event)
		}
		if got[i].payload["table"] != want.payload["table"] || got[i].payload["pk"] != want.payload["pk"] {
			t.Errorf("第 %d 个 payload = %v, 期望 %v", i, got[i].payload, want.payload)
		}
	}
}

// TestNewPGTransportDefaultChannel 覆盖 channel 为空时回退到 godjango_events。
func TestNewPGTransportDefaultChannel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)
	if tr.channel != "godjango_events" {
		t.Fatalf("channel = %q, 期望 godjango_events", tr.channel)
	}
	if tr.origin == "" {
		t.Fatal("origin 不应为空")
	}
}

// TestNewPGTransportErrorPaths 覆盖连接串非法、ping 失败、LISTEN 失败、建 outbox 表失败与 rand 失败。
func TestNewPGTransportErrorPaths(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("非法 DSN", func(t *testing.T) {
		if _, err := NewPGTransport(ctx, "postgres://%zz", "c"); err == nil || !strings.Contains(err.Error(), "创建发送连接池失败") {
			t.Fatalf("期望创建连接池失败错误, 得到 %v", err)
		}
	})

	t.Run("ping 失败", func(t *testing.T) {
		u, err := url.Parse(covDSN())
		if err != nil {
			t.Fatalf("解析 DSN 失败: %v", err)
		}
		q := u.Query()
		q.Set("port", "1")
		u.RawQuery = q.Encode()
		if _, err := NewPGTransport(ctx, u.String(), "c"); err == nil || !strings.Contains(err.Error(), "PG ping 失败") {
			t.Fatalf("期望 ping 失败错误, 得到 %v", err)
		}
	})

	t.Run("LISTEN 失败", func(t *testing.T) {
		if _, err := NewPGTransport(ctx, covDSN(), "bad\xff\xfe"); err == nil || !strings.Contains(err.Error(), "LISTEN") {
			t.Fatalf("期望 LISTEN 失败错误, 得到 %v", err)
		}
	})

	t.Run("建 outbox 表失败", func(t *testing.T) {
		// default_transaction_read_only=on 时连接/LISTEN 都能成功，但建表会被拒。
		ro := dsnWithOption(t, covDSN(), "-c default_transaction_read_only=on")
		if _, err := NewPGTransport(ctx, ro, "gj_cov_ro_chan"); err == nil || !strings.Contains(err.Error(), "创建 gj_signal_outbox 表失败") {
			t.Fatalf("期望建表失败错误, 得到 %v", err)
		}
	})

	t.Run("rand 失败", func(t *testing.T) {
		withFailingRand(t)
		if _, err := NewPGTransport(ctx, covDSN(), "gj_cov_rand"); err == nil || !strings.Contains(err.Error(), "生成 origin 失败") {
			t.Fatalf("期望生成 origin 失败错误, 得到 %v", err)
		}
	})
}

// TestNewPGTransportListenerConnectFails 用连接限额=1 的角色让连接池 ping 成功、
// 但监听连接建立失败（too many connections），覆盖 pgx.Connect 失败分支。
func TestNewPGTransportListenerConnectFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, covDSN())
	if err != nil {
		t.Fatalf("连接管理库失败: %v", err)
	}
	defer admin.Close()

	const role = "gj_cov_connlimit_role"
	const pw = "gj_cov_connlimit_pw"
	_, _ = admin.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN PASSWORD '"+pw+"' CONNECTION LIMIT 1"); err != nil {
		t.Fatalf("创建限额角色失败: %v", err)
	}
	defer func() {
		_, _ = admin.Exec(context.Background(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '"+role+"'")
		_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	}()

	// 角色限额 1，走 TCP + 密码认证（Unix socket 是 peer 认证，不认识新建角色）；
	// pool_max_conns=1 让池里常驻一条连接，监听连接必然超限。
	u, err := url.Parse(covDSN())
	if err != nil {
		t.Fatalf("解析 DSN 失败: %v", err)
	}
	q := u.Query()
	q.Del("host") // 去掉 Unix socket 的 host 参数，改用 TCP
	q.Set("sslmode", "disable")
	q.Set("pool_max_conns", "1")
	u.Scheme = "postgres"
	u.User = url.UserPassword(role, pw)
	u.Host = "localhost:5432"
	u.Path = "/godjango_test"
	u.RawQuery = q.Encode()
	dsn := u.String()

	tr, err := NewPGTransport(ctx, dsn, "gj_cov_limit_chan")
	if err == nil {
		tr.Close(ctx)
		t.Fatal("期望监听连接建立失败，但 NewPGTransport 成功了")
	}
	if !strings.Contains(err.Error(), "建立监听连接失败") {
		t.Fatalf("期望建立监听连接失败错误, 得到 %v", err)
	}
}

// TestNotifyMarshalPayloadError 覆盖 payload 不可 JSON 序列化时 Notify 返回错误。
func TestNotifyMarshalPayloadError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_marshal")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)

	err = tr.Notify(ctx, "ev", func() {})
	if err == nil || !strings.Contains(err.Error(), "序列化事件 payload 失败") {
		t.Fatalf("期望序列化 payload 失败错误, 得到 %v", err)
	}
}

// TestNotifyHugeEventNameNilPayload 覆盖 payload 为 nil 且事件名本身超 8000 字节：
// 正文以 null 落 outbox，但引用消息仍超 PG NOTIFY 8000 字节上限，最终返回 pg_notify 错误。
// 这是已知边界（事件名应是短常量，不是数据），本测试锁定行为并覆盖 null 正文分支。
func TestNotifyHugeEventNameNilPayload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_huge_name")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)

	event := strings.Repeat("e", 7990)
	err = tr.Notify(ctx, event, nil)
	if err == nil || !strings.Contains(err.Error(), "pg_notify 失败") {
		t.Fatalf("超长事件名最终应返回 pg_notify 失败，得到 %v", err)
	}

	var payload string
	if err := tr.pool.QueryRow(ctx, "SELECT payload::text FROM gj_signal_outbox WHERE event = $1", event).Scan(&payload); err != nil {
		t.Fatalf("outbox 应有该事件的正文: %v", err)
	}
	if payload != "null" {
		t.Errorf("outbox 正文 = %q, 期望 null", payload)
	}
	if _, err := tr.CleanupOutbox(ctx, 0); err != nil {
		t.Fatalf("CleanupOutbox 失败: %v", err)
	}
}

// TestNotifyAndCleanupErrorsOnClosedPool 覆盖连接池已关闭时 Notify（小/大 payload）与 CleanupOutbox 的错误分支。
func TestNotifyAndCleanupErrorsOnClosedPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_closedpool")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)
	tr.pool.Close()

	if err := tr.Notify(ctx, "ev", nil); err == nil || !strings.Contains(err.Error(), "pg_notify 失败") {
		t.Errorf("小 payload 期望 pg_notify 失败, 得到 %v", err)
	}
	big := map[string]string{"k": strings.Repeat("x", 9000)}
	if err := tr.Notify(ctx, "ev", big); err == nil || !strings.Contains(err.Error(), "大 payload 落表失败") {
		t.Errorf("大 payload 期望落表失败, 得到 %v", err)
	}
	if _, err := tr.CleanupOutbox(ctx, time.Second); err == nil || !strings.Contains(err.Error(), "清理 gj_signal_outbox 失败") {
		t.Errorf("CleanupOutbox 期望失败, 得到 %v", err)
	}
}

// TestListenAfterCloseReturnsError 覆盖 Close 后 Listen 直接报错。
func TestListenAfterCloseReturnsError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_listen_closed")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	if err := tr.Close(ctx); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	if err := tr.Listen(ctx, New()); err == nil || !strings.Contains(err.Error(), "已关闭") {
		t.Fatalf("Close 后 Listen 应报错, 得到 %v", err)
	}
}

// TestListenSkipsBadMessagesAndDecodesPayloads 覆盖 Listen 循环中的各种跳过/回退分支：
// 空 payload、非法 JSON、自己发的（origin 相同）、引用行缺失、内层 payload 非法（1e1000 → 字符串）；
// 最后一条合法事件证明循环未被中断。
func TestListenSkipsBadMessagesAndDecodesPayloads(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_listen_skip")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)

	bus := New()
	overflow := make(chan any, 1)
	final := make(chan any, 1)
	bus.Connect("overflow", func(p any) { overflow <- p })
	bus.Connect("final", func(p any) { final <- p })

	lctx, lcancel := context.WithCancel(ctx)
	defer lcancel()
	listenDone := make(chan error, 1)
	go func() { listenDone <- tr.Listen(lctx, bus) }()

	self := `{"o":"` + tr.origin + `","e":"self","p":1}`
	missingRef := `{"o":"other","e":"readmissing","r":999999999}`
	overflowMsg := `{"o":"other","e":"overflow","p":1e1000}`
	finalMsg := `{"o":"other","e":"final","p":{"k":1}}`
	if _, err := tr.pool.Exec(ctx,
		"SELECT pg_notify($1,''), pg_notify($1,$2), pg_notify($1,$3), pg_notify($1,$4), pg_notify($1,$5), pg_notify($1,$6)",
		tr.channel, "not-json", self, missingRef, overflowMsg, finalMsg); err != nil {
		t.Fatalf("发测试通知失败: %v", err)
	}

	select {
	case p := <-overflow:
		s, ok := p.(string)
		if !ok || s != "1e1000" {
			t.Errorf("overflow payload = %#v, 期望字符串 1e1000", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到 overflow 事件")
	}
	select {
	case p := <-final:
		m, ok := p.(map[string]any)
		if !ok || m["k"] != float64(1) {
			t.Errorf("final payload = %#v, 期望 {\"k\":1}", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到 final 事件（跳过分支可能打断了监听循环）")
	}

	lcancel()
	select {
	case err := <-listenDone:
		if err != nil {
			t.Fatalf("ctx 取消后 Listen 应返回 nil, 得到 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Listen 未退出")
	}
}

// TestListenReturnsErrorWhenConnectionTerminated 覆盖等待通知时连接被服务端终止的报错分支。
func TestListenReturnsErrorWhenConnectionTerminated(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_listen_term")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)

	pid := tr.conn.PgConn().PID()
	listenErr := make(chan error, 1)
	go func() { listenErr <- tr.Listen(ctx, New()) }()
	time.Sleep(50 * time.Millisecond)

	if _, err := tr.pool.Exec(ctx, "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatalf("终止监听连接失败: %v", err)
	}
	select {
	case err := <-listenErr:
		if err == nil || !strings.Contains(err.Error(), "等待通知失败") {
			t.Fatalf("期望等待通知失败错误, 得到 %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Listen 未在连接终止后返回")
	}
}

// TestCloseReturnsConnCloseError 覆盖监听连接底层网络已断开时 Close 返回该错误的路径。
func TestCloseReturnsConnCloseError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_close_err")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	if err := tr.conn.PgConn().Conn().Close(); err != nil {
		t.Fatalf("关闭底层连接失败: %v", err)
	}
	if err := tr.Close(ctx); err == nil {
		t.Fatal("底层连接已断开时 Close 应返回错误")
	}
}

// TestCloseWithoutConnOrPool 覆盖 Close 在 conn/pool 为 nil 时不 panic。
func TestCloseWithoutConnOrPool(t *testing.T) {
	tr := &PGTransport{}
	if err := tr.Close(context.Background()); err != nil {
		t.Fatalf("空 transport Close 应返回 nil, 得到 %v", err)
	}
}

// TestListenHandlesMessageWithoutPayload 覆盖 Listen 收到没有 p 字段的远端消息时
// 跳过 JSON 解码、把 nil payload 发给本地 Bus（len(msg.Payload) > 0 的 false 分支）。
func TestListenHandlesMessageWithoutPayload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	tr, err := NewPGTransport(ctx, covDSN(), "gj_cov_listen_nopayload")
	if err != nil {
		t.Fatalf("NewPGTransport 失败: %v", err)
	}
	defer tr.Close(ctx)

	bus := New()
	got := make(chan any, 1)
	sawNil := make(chan bool, 1)
	bus.Connect("nopayload", func(p any) {
		sawNil <- p == nil
		got <- p
	})

	lctx, lcancel := context.WithCancel(ctx)
	defer lcancel()
	listenDone := make(chan error, 1)
	go func() { listenDone <- tr.Listen(lctx, bus) }()

	noPayload := `{"o":"other","e":"nopayload"}`
	if _, err := tr.pool.Exec(ctx, "SELECT pg_notify($1,$2)", tr.channel, noPayload); err != nil {
		t.Fatalf("发测试通知失败: %v", err)
	}

	select {
	case isNil := <-sawNil:
		if !isNil {
			t.Errorf("无 payload 的消息应把 nil 传给订阅者")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到 nopayload 事件")
	}

	lcancel()
	select {
	case err := <-listenDone:
		if err != nil {
			t.Fatalf("ctx 取消后 Listen 应返回 nil, 得到 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Listen 未退出")
	}
}

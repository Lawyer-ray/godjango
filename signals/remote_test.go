package signals_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"godjango/signals"
	"godjango/testutil"
)

// TestPGTransportCrossProcess 模拟两个进程：t2 发出的事件要能经 PG NOTIFY
// 传到 t1 的监听循环里，并注入 t1 的本地 Bus（且 t2 自己的本地 Bus 也收到一份）。
func TestPGTransportCrossProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dsn := testutil.TestDSN()

	t1, err := signals.NewPGTransport(ctx, dsn, "gj_sig_test_events")
	if err != nil {
		t.Fatalf("创建 t1 失败: %v", err)
	}
	defer t1.Close(ctx)
	t2, err := signals.NewPGTransport(ctx, dsn, "gj_sig_test_events")
	if err != nil {
		t.Fatalf("创建 t2 失败: %v", err)
	}
	defer t2.Close(ctx)

	bus1 := signals.New()
	bus2 := signals.New()

	// t1 起监听循环
	listenErr := make(chan error, 1)
	go func() { listenErr <- t1.Listen(ctx, bus1) }()

	// t1 侧注册回调
	got := make(chan any, 1)
	unsub := bus1.Connect(signals.PostSave, func(payload any) { got <- payload })
	defer unsub()
	// t2 侧也注册，验证 Emit 会先走本地 Bus
	gotLocal := make(chan any, 1)
	unsub2 := bus2.Connect(signals.PostSave, func(payload any) { gotLocal <- payload })
	defer unsub2()

	// 稍等一下确保 LISTEN 已生效（NewPGTransport 里已 LISTEN；这里只留一点调度余量）
	time.Sleep(50 * time.Millisecond)

	payload := map[string]any{"table": "gj_demo_posts", "pk": float64(7)}
	if err := t2.Emit(ctx, bus2, signals.PostSave, payload); err != nil {
		t.Fatalf("Emit 失败: %v", err)
	}

	// t2 本地应立刻收到
	select {
	case p := <-gotLocal:
		m, ok := p.(map[string]any)
		if !ok || m["table"] != "gj_demo_posts" {
			t.Errorf("t2 本地 Bus 收到的 payload 不对: %#v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("t2 本地 Bus 未收到事件")
	}

	// t1 经 PG 应收到
	select {
	case p := <-got:
		m, ok := p.(map[string]any)
		if !ok || m["table"] != "gj_demo_posts" || m["pk"] != float64(7) {
			t.Errorf("t1 跨进程收到的 payload 不对: %#v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("t1 未通过 PG NOTIFY 收到事件")
	}

	// 收尾：取消 ctx 让 Listen 退出
	cancel()
	select {
	case err := <-listenErr:
		if err != nil {
			t.Errorf("Listen 在 ctx 取消后应返回 nil，得到: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("Listen 未在 ctx 取消后退出")
	}
}

// TestPGTransportPayloadTooLarge 验证超过 PG NOTIFY 8000 字节上限的 payload 会报错。
func TestPGTransportPayloadTooLarge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := signals.NewPGTransport(ctx, testutil.TestDSN(), "gj_sig_test_big")
	if err != nil {
		t.Fatalf("创建 transport 失败: %v", err)
	}
	defer tr.Close(ctx)

	big := strings.Repeat("x", 9000)
	if err := tr.Notify(ctx, signals.PostSave, map[string]any{"table": big}); err == nil {
		t.Error("超过 8000 字节的 payload 应报错")
	} else if !strings.Contains(err.Error(), "过大") {
		t.Errorf("错误信息应提到过大: %v", err)
	}
}

// TestPGTransportAfterClose 验证 Close 幂等且关闭后 Notify 报错。
func TestPGTransportAfterClose(t *testing.T) {
	ctx := context.Background()
	tr, err := signals.NewPGTransport(ctx, testutil.TestDSN(), "gj_sig_test_close")
	if err != nil {
		t.Fatalf("创建 transport 失败: %v", err)
	}
	if err := tr.Close(ctx); err != nil {
		t.Fatalf("首次 Close 失败: %v", err)
	}
	if err := tr.Close(ctx); err != nil {
		t.Fatalf("重复 Close 应幂等: %v", err)
	}
	if err := tr.Notify(ctx, signals.PostSave, nil); err == nil {
		t.Error("Close 后 Notify 应报错")
	}
}

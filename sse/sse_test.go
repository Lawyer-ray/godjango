package sse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestServer 起一个挂了 /events 与 /publish 的 httptest 服务。
func newTestServer(t *testing.T, broker *Broker, opts Options) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/events", broker.Handler(opts))
	mux.Handle("/publish", broker.PublishHandler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// openStream 打开一条 SSE 流，返回响应；客户端上下文带 3 秒超时，避免测试卡死。
func openStream(t *testing.T, url string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatalf("构造 SSE 请求失败: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("建立 SSE 连接失败: %v", err)
	}
	t.Cleanup(func() {
		resp.Body.Close()
		cancel()
	})
	return resp, cancel
}

// postPublish 向 PublishHandler 发一条事件。
func postPublish(t *testing.T, url, name, data string) *http.Response {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name, "data": data})
	if err != nil {
		t.Fatalf("编码请求体失败: %v", err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s 失败: %v", url, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// waitFor 在 2 秒内轮询 cond，直到成立或超时。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// TestHandlerDeliversPublishedEventToTwoSubscribers 验证两个 HTTP 订阅者都能收到 Publish 的事件。
func TestHandlerDeliversPublishedEventToTwoSubscribers(t *testing.T) {
	broker := NewBroker()
	ts := newTestServer(t, broker, Options{Heartbeat: time.Second})

	type received struct {
		name string
		data string
	}
	got := make(chan received, 2)
	for i := 0; i < 2; i++ {
		resp, _ := openStream(t, ts.URL+"/events")
		go func(body io.Reader) {
			sc := bufio.NewScanner(body)
			var name string
			for sc.Scan() {
				line := sc.Text()
				switch {
				case strings.HasPrefix(line, "event: "):
					name = strings.TrimPrefix(line, "event: ")
				case strings.HasPrefix(line, "data: "):
					got <- received{name: name, data: strings.TrimPrefix(line, "data: ")}
					return
				}
			}
			got <- received{}
		}(resp.Body)
	}

	waitFor(t, "两个订阅者注册完成", func() bool { return broker.SubscriberCount() == 2 })
	resp := postPublish(t, ts.URL+"/publish", "greeting", "你好")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("PublishHandler 状态码 = %d, 期望 202", resp.StatusCode)
	}

	for i := 0; i < 2; i++ {
		r := <-got
		if r.name != "greeting" || r.data != "你好" {
			t.Fatalf("订阅者 %d 收到 %+v, 期望 greeting/你好", i, r)
		}
	}
}

// TestSubscriberCountDropsToZeroAfterDisconnect 验证客户端断开后订阅者被移除。
func TestSubscriberCountDropsToZeroAfterDisconnect(t *testing.T) {
	broker := NewBroker()
	ts := newTestServer(t, broker, Options{Heartbeat: 10 * time.Millisecond})

	resp, cancel := openStream(t, ts.URL+"/events")
	waitFor(t, "订阅者注册", func() bool { return broker.SubscriberCount() == 1 })

	// 模拟浏览器断开：取消请求上下文并关闭响应体。
	cancel()
	resp.Body.Close()

	waitFor(t, "断开后订阅者归零", func() bool { return broker.SubscriberCount() == 0 })
}

// TestHandlerHeartbeatAndHeaders 验证响应头与心跳帧（Heartbeat 10ms）。
func TestHandlerHeartbeatAndHeaders(t *testing.T) {
	broker := NewBroker()
	ts := newTestServer(t, broker, Options{Heartbeat: 10 * time.Millisecond})

	resp, _ := openStream(t, ts.URL+"/events")
	wantHeaders := map[string]string{
		"Content-Type":      "text/event-stream",
		"Cache-Control":     "no-cache",
		"Connection":        "keep-alive",
		"X-Accel-Buffering": "no",
	}
	for k, want := range wantHeaders {
		if v := resp.Header.Get(k); v != want {
			t.Fatalf("响应头 %s = %q, 期望 %q", k, v, want)
		}
	}

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if sc.Text() == ": ping" {
			return
		}
	}
	t.Fatalf("未在心跳间隔内读到 ': ping'（err=%v）", sc.Err())
}

// TestPublishHandlerStatusCodes 验证 PublishHandler 的 202 / 400 / 405 行为。
func TestPublishHandlerStatusCodes(t *testing.T) {
	broker := NewBroker()
	ts := newTestServer(t, broker, Options{})

	events, cancel := broker.Subscribe()
	defer cancel()

	resp := postPublish(t, ts.URL+"/publish", "notice", "hello")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST 状态码 = %d, 期望 202", resp.StatusCode)
	}
	select {
	case ev := <-events:
		if ev.Name != "notice" || string(ev.Data) != "hello" {
			t.Fatalf("收到事件 %+v, 期望 notice/hello", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("订阅者未在 1s 内收到广播事件")
	}

	bad, err := http.Post(ts.URL+"/publish", "application/json", strings.NewReader("not json"))
	if err != nil {
		t.Fatalf("POST 非法 JSON 失败: %v", err)
	}
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法 JSON 状态码 = %d, 期望 400", bad.StatusCode)
	}

	getResp, err := http.Get(ts.URL + "/publish")
	if err != nil {
		t.Fatalf("GET /publish 失败: %v", err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET 状态码 = %d, 期望 405", getResp.StatusCode)
	}
}

// TestSubscribeCancelIdempotentAndSlowConsumerDrop 验证退订幂等、通道关闭，以及慢消费者丢弃策略。
func TestSubscribeCancelIdempotentAndSlowConsumerDrop(t *testing.T) {
	broker := NewBroker()
	events, cancel := broker.Subscribe()
	if broker.SubscriberCount() != 1 {
		t.Fatalf("订阅者数 = %d, 期望 1", broker.SubscriberCount())
	}

	cancel()
	cancel() // 幂等：第二次调用不应 panic
	if _, ok := <-events; ok {
		t.Fatal("取消后事件通道应已关闭")
	}
	if broker.SubscriberCount() != 0 {
		t.Fatalf("取消后订阅者数 = %d, 期望 0", broker.SubscriberCount())
	}

	// 慢消费者：不读通道，广播超过缓冲条数，Publish 不能阻塞，只保留 subscriberBuffer 条。
	slow, cancelSlow := broker.Subscribe()
	defer cancelSlow()
	for i := 0; i < subscriberBuffer+10; i++ {
		broker.Publish(Event{Data: []byte("x")})
	}
	got := 0
drain:
	for {
		select {
		case <-slow:
			got++
		default:
			break drain
		}
	}
	if got != subscriberBuffer {
		t.Fatalf("慢消费者保留 %d 条, 期望 %d 条", got, subscriberBuffer)
	}
}

// TestBrokerClose 验证 Close 关闭所有通道、可重复调用，且之后的订阅/Publish 安全。
func TestBrokerClose(t *testing.T) {
	broker := NewBroker()
	events, cancel := broker.Subscribe()

	broker.Close()
	broker.Close()

	if _, ok := <-events; ok {
		t.Fatal("Close 后订阅通道应已关闭")
	}
	cancel() // 幂等
	broker.Publish(Event{Data: []byte("x")})

	closed, cancel2 := broker.Subscribe()
	if _, ok := <-closed; ok {
		t.Fatal("Close 后新订阅应返回已关闭通道")
	}
	cancel2()
	if broker.SubscriberCount() != 0 {
		t.Fatalf("Close 后订阅者数 = %d, 期望 0", broker.SubscriberCount())
	}
}

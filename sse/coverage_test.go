package sse

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// nonFlusherWriter 实现 http.ResponseWriter 但不实现 http.Flusher，
// 用于覆盖 Handler 对不支持 flush 的响应对象的 500 分支。
type nonFlusherWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *nonFlusherWriter) Header() http.Header         { return w.header }
func (w *nonFlusherWriter) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *nonFlusherWriter) WriteHeader(code int)        { w.code = code }

// scriptedWriter 是可编程的响应写入器：支持 Flush，可指定写多少次后开始失败，
// 并可注入 SetWriteDeadline 的错误（非 ErrNotSupported）。
type scriptedWriter struct {
	mu          sync.Mutex
	header      http.Header
	code        int
	body        bytes.Buffer
	failAfter   int   // 允许成功写入的次数；<0 表示不失败
	writeErr    error // 写入失败时返回的错误
	deadlineErr error // 非 nil 时 SetWriteDeadline 返回该错误
	writes      int
	flushes     int
}

func newScriptedWriter(failAfter int, writeErr error) *scriptedWriter {
	return &scriptedWriter{header: make(http.Header), failAfter: failAfter, writeErr: writeErr}
}

func (w *scriptedWriter) Header() http.Header { return w.header }
func (w *scriptedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failAfter >= 0 && w.writes >= w.failAfter {
		return 0, w.writeErr
	}
	w.writes++
	return w.body.Write(p)
}
func (w *scriptedWriter) WriteHeader(code int) { w.code = code }
func (w *scriptedWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushes++
}
func (w *scriptedWriter) SetWriteDeadline(time.Time) error { return w.deadlineErr }

func (w *scriptedWriter) bodyString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

// runHandlerAsync 启动 Handler 并在返回的 done 通道上报告它何时返回。
func runHandlerAsync(b *Broker, opts Options, w http.ResponseWriter) (cancel context.CancelFunc, done <-chan struct{}) {
	ctx, cancelFn := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	doneCh := make(chan struct{})
	go func() {
		b.Handler(opts).ServeHTTP(w, req)
		close(doneCh)
	}()
	return cancelFn, doneCh
}

// waitDone 等待 done 关闭，超时则判失败。
func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Handler 未按预期返回: %s", what)
	}
}

// TestHandlerRejectsNonFlusher 覆盖响应对象不支持 http.Flusher 时返回 500。
func TestHandlerRejectsNonFlusher(t *testing.T) {
	broker := NewBroker()
	w := &nonFlusherWriter{header: make(http.Header)}
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	broker.Handler(Options{}).ServeHTTP(w, req)

	if w.code != http.StatusInternalServerError {
		t.Fatalf("状态码 = %d, 期望 500", w.code)
	}
	if !strings.Contains(w.body.String(), "不支持 flush") {
		t.Errorf("错误响应 = %q, 期望包含「不支持 flush」", w.body.String())
	}
	if broker.SubscriberCount() != 0 {
		t.Errorf("拒绝连接时不应留下订阅者，实际 %d", broker.SubscriberCount())
	}
}

// TestHandlerReturnsOnSetWriteDeadlineError 覆盖 SetWriteDeadline 返回非 ErrNotSupported 错误时直接退出。
func TestHandlerReturnsOnSetWriteDeadlineError(t *testing.T) {
	broker := NewBroker()
	w := newScriptedWriter(1, errors.New("写入失败"))
	w.deadlineErr = errors.New("不支持设置超时")

	cancel, done := runHandlerAsync(broker, Options{}, w)
	defer cancel()
	waitDone(t, done, "SetWriteDeadline 错误")

	if w.bodyString() != "" {
		t.Errorf("写超时设置失败后不应写出任何帧，实际 %q", w.bodyString())
	}
}

// TestHandlerReturnsWhenRetryFrameWriteFails 覆盖首帧 retry 写入失败时 Handler 直接返回。
func TestHandlerReturnsWhenRetryFrameWriteFails(t *testing.T) {
	broker := NewBroker()
	w := newScriptedWriter(0, errors.New("连接已断开"))

	cancel, done := runHandlerAsync(broker, Options{}, w)
	defer cancel()
	waitDone(t, done, "retry 首帧写入失败")

	if w.writes != 0 {
		t.Errorf("writes = %d, 期望 0（首帧即失败）", w.writes)
	}
}

// TestHandlerReturnsWhenHeartbeatWriteFails 覆盖心跳写入失败时 Handler 退出。
func TestHandlerReturnsWhenHeartbeatWriteFails(t *testing.T) {
	broker := NewBroker()
	// 第 1 次写（retry 首帧）成功，第 2 次写（心跳）失败。
	w := newScriptedWriter(1, errors.New("断开"))

	cancel, done := runHandlerAsync(broker, Options{Heartbeat: 5 * time.Millisecond, Retry: time.Second}, w)
	defer cancel()
	waitDone(t, done, "心跳写入失败")

	if got := w.bodyString(); !strings.HasPrefix(got, "retry: 1000\n\n") {
		t.Errorf("首帧 = %q, 期望 retry: 1000", got)
	}
}

// TestHandlerReturnsWhenBrokerClosed 覆盖订阅通道被 Close 关闭后 Handler 结束 SSE 流。
func TestHandlerReturnsWhenBrokerClosed(t *testing.T) {
	broker := NewBroker()
	w := newScriptedWriter(-1, nil)

	cancel, done := runHandlerAsync(broker, Options{Heartbeat: time.Hour, Retry: 10 * time.Millisecond}, w)
	defer cancel()
	waitFor(t, "订阅者注册", func() bool { return broker.SubscriberCount() == 1 })
	broker.Close()
	waitDone(t, done, "Broker 关闭后结束流")

	if got := w.bodyString(); !strings.HasPrefix(got, "retry: 10\n\n") {
		t.Errorf("首帧 = %q, 期望 retry: 10", got)
	}
}

// TestHandlerReturnsWhenEventWriteFails 覆盖推送事件时写入失败，Handler 退出且不泄漏订阅者。
func TestHandlerReturnsWhenEventWriteFails(t *testing.T) {
	broker := NewBroker()
	// 第 1 次写（retry 首帧）成功，第 2 次写（事件帧）失败；心跳拉长避免干扰。
	w := newScriptedWriter(1, errors.New("写事件失败"))

	cancel, done := runHandlerAsync(broker, Options{Heartbeat: time.Hour, Retry: time.Second}, w)
	defer cancel()
	waitFor(t, "订阅者注册", func() bool { return broker.SubscriberCount() == 1 })
	broker.Publish(Event{Name: "boom", Data: []byte("x")})
	waitDone(t, done, "事件写入失败")

	waitFor(t, "退订完成", func() bool { return broker.SubscriberCount() == 0 })
}

// TestDropsCountsSlowConsumerDiscards 覆盖 Drops 诊断计数：慢消费者丢弃的事件数可读。
func TestDropsCountsSlowConsumerDiscards(t *testing.T) {
	broker := NewBroker()
	defer broker.Close()
	if got := broker.Drops(); got != 0 {
		t.Fatalf("初始 Drops = %d, 期望 0", got)
	}

	_, cancel := broker.Subscribe()
	defer cancel()
	const total = subscriberBuffer + 10
	for i := 0; i < total; i++ {
		broker.Publish(Event{Data: []byte("x")})
	}
	if got := broker.Drops(); got != 10 {
		t.Fatalf("Drops = %d, 期望 10（缓冲满后的丢弃）", got)
	}

	// 缓冲仍满，再广播一条丢弃数继续累加。
	broker.Publish(Event{Data: []byte("y")})
	if got := broker.Drops(); got != 11 {
		t.Fatalf("Drops = %d, 期望 11", got)
	}
}

// TestFormatEventIncludesIDAndSanitizesLines 覆盖 id 字段、CR/LF 清洗与多行 data 编码。
func TestFormatEventIncludesIDAndSanitizesLines(t *testing.T) {
	got := formatEvent(Event{
		ID:   "42\r\nid: forged",
		Name: "up\ndate",
		Data: []byte("line1\r\nline2"),
	})
	want := "id: 42  id: forged\n" +
		"event: up date\n" +
		"data: line1\n" +
		"data: line2\n" +
		"\n"
	if got != want {
		t.Fatalf("formatEvent =\n%q\n期望\n%q", got, want)
	}
}

package sse

import (
	"testing"
)

// BenchmarkPublish 测单订阅者下的事件广播吞吐。
func BenchmarkPublish(b *testing.B) {
	br := NewBroker()
	defer br.Close()
	ch, cancel := br.Subscribe()
	defer cancel()
	// 消费端：后台一直读到通道关闭，避免 64 缓冲满后丢弃。
	go func() {
		for range ch {
		}
	}()
	ev := Event{Name: "bench", Data: []byte(`{"hello":"world"}`)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		br.Publish(ev)
	}
}

// BenchmarkSubscribeCancel 测订阅/退订的注册成本。
func BenchmarkSubscribeCancel(b *testing.B) {
	br := NewBroker()
	defer br.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, cancel := br.Subscribe()
		cancel()
	}
}

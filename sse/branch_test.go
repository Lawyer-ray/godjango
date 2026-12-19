package sse

import "testing"

// TestFormatEventWithoutName 覆盖 formatEvent 在 Name 为空时不写 event 行（ev.Name != "" 的 false 分支）。
func TestFormatEventWithoutName(t *testing.T) {
	got := formatEvent(Event{ID: "1", Data: []byte("hello")})
	want := "id: 1\ndata: hello\n\n"
	if got != want {
		t.Fatalf("formatEvent = %q, 期望 %q", got, want)
	}
}

// 命令 ssebench 在本机随机空闲端口起一个 SSE 服务，再用 N 个并发 HTTP 客户端
// 连上 /events，每个客户端读到首个事件（或心跳）后断开，最后输出连接成功数、
// 错误数与首包延迟分位数（p50/p95/p99，单位毫秒）。
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Lawyer-ray/godjango/sse"
)

func main() {
	n := flag.Int("n", 1000, "并发客户端数量")
	publish := flag.Bool("publish", false, "服务端持续广播事件，客户端等待首个事件（data 行）而不是心跳")
	heartbeat := flag.Duration("heartbeat", 50*time.Millisecond, "服务端心跳间隔")
	timeout := flag.Duration("timeout", 10*time.Second, "单个客户端超时")
	flag.Parse()

	broker := sse.NewBroker()
	defer broker.Close()

	mux := http.NewServeMux()
	mux.Handle("/events", broker.Handler(sse.Options{Heartbeat: *heartbeat, Retry: time.Second}))
	mux.Handle("/publish", broker.PublishHandler())

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ssebench: 监听失败: %v\n", err)
		os.Exit(1)
	}
	// 不设 WriteTimeout：SSE 是长连接，写超时由 sse.Handler() 的写截止时间控制。
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	// -publish：服务端周期广播事件，让客户端能测到“事件路径”的首包延迟。
	pubCtx, stopPublish := context.WithCancel(context.Background())
	defer stopPublish()
	if *publish {
		go func() {
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-pubCtx.Done():
					return
				case <-ticker.C:
					broker.Publish(sse.Event{Name: "bench", Data: []byte("tick")})
				}
			}
		}()
	}

	eventsURL := "http://" + ln.Addr().String() + "/events"

	// 每个客户端独占一条连接，不复用：1000 并发时约 1000 个 TCP 连接。
	transport := &http.Transport{
		MaxIdleConns:        *n,
		MaxIdleConnsPerHost: *n,
		DisableKeepAlives:   true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	// latencies[i] < 0 表示第 i 个客户端失败（分位数只统计成功样本）。
	latencies := make([]time.Duration, *n)
	var errCount atomic.Int64
	var errMu sync.Mutex
	firstErr := ""

	var wg sync.WaitGroup
	for i := 0; i < *n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			start := time.Now()
			if err := probeOnce(client, eventsURL, *timeout, *publish); err != nil {
				latencies[idx] = -1
				errCount.Add(1)
				errMu.Lock()
				if firstErr == "" {
					firstErr = err.Error()
				}
				errMu.Unlock()
				return
			}
			latencies[idx] = time.Since(start)
		}(i)
	}
	wg.Wait()

	ok := make([]time.Duration, 0, *n)
	for _, d := range latencies {
		if d >= 0 {
			ok = append(ok, d)
		}
	}
	sort.Slice(ok, func(i, j int) bool { return ok[i] < ok[j] })

	failures := errCount.Load()
	fmt.Printf("connections=%d errors=%d p50_ms=%.2f p95_ms=%.2f p99_ms=%.2f\n",
		len(ok), failures,
		toMillis(percentile(ok, 50)), toMillis(percentile(ok, 95)), toMillis(percentile(ok, 99)))
	if failures > 0 {
		fmt.Fprintf(os.Stderr, "ssebench: %d 个客户端失败，首个错误: %s\n", failures, firstErr)
		os.Exit(1)
	}
}

// probeOnce 建立一条 SSE 连接，读到首个事件（或心跳）后立刻断开。
// wantEvent 为 true 时只认 data: 行（-publish 模式），否则任意非协议行（心跳）即算成功。
func probeOnce(client *http.Client, url string, timeout time.Duration, wantEvent bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("状态码 %d", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				return fmt.Errorf("连接在收到数据前关闭")
			}
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" || strings.HasPrefix(line, "retry:") {
			continue
		}
		if wantEvent {
			// -publish 模式：跳过 event/id/心跳等协议行，只等事件正文。
			if strings.HasPrefix(line, "data:") {
				return nil
			}
			continue
		}
		// 非 -publish 模式：读到心跳（": ping"）即证明长连接可用。
		return nil
	}
}

// percentile 返回已升序排序的样本中的 p 分位（p 取 0..100）。
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// toMillis 把时长转成毫秒值。
func toMillis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

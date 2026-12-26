package main

import (
	"fast-https/cmd"
	initialization "fast-https/init"
	"fast-https/runtime/server"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestGoroutineStability 在隔离的测试进程中启动真实服务，验证 1000 次
// 新连接请求结束后处理协程能够回落。默认跳过，避免普通全量测试做长稳压测。
func TestGoroutineStability(t *testing.T) {
	if os.Getenv("FASTHTTPS_PERF_LONG_RUN") != "1" {
		t.Skip("set FASTHTTPS_PERF_LONG_RUN=1 to run the 1000-request stability test")
	}
	fixture, err := newRuntimeFixture()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fixture.Close)
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(fixture.Dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	initialization.InitSystem()
	cmd.RegisterHandlers()
	cmd.RegisterServices()
	srv := server.ServerInit()
	done := make(chan struct{})
	go func() {
		srv.Run()
		close(done)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			srv.SigHandler(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Error("服务未在长稳测试清理期限内退出")
			}
		})
	}
	t.Cleanup(stop)
	if err := waitForHTTP(fixture.URL+"/index.html", 20*time.Second); err != nil {
		t.Fatal(err)
	}

	// 基线包含监听、缓存管理等正常常驻协程；比较的是请求前后的差值，
	// 不是在服务完全停止后与运行中的基线比较。
	runtime.GC()
	time.Sleep(200 * time.Millisecond)
	before := runtime.NumGoroutine()
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Timeout: 10 * time.Second, Transport: transport}
	for i := 0; i < 1000; i++ {
		path := "/index.html"
		if i%2 == 1 {
			path = "/api/health"
		}
		resp, err := client.Get(fixture.URL + path)
		if err != nil {
			t.Fatalf("请求 %d: %v", i, err)
		}
		_, copyErr := io.Copy(io.Discard, resp.Body)
		closeErr := resp.Body.Close()
		if copyErr != nil || closeErr != nil {
			t.Fatalf("请求 %d 读取响应失败：copy=%v close=%v", i, copyErr, closeErr)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("请求 %d 状态码 = %d", i, resp.StatusCode)
		}
	}
	transport.CloseIdleConnections()
	// httptest 上游与被测服务同在一个测试进程；关闭其空闲连接，
	// 避免上游等待请求的 goroutine 被误算成 fast-https 的泄漏。
	fixture.upstream.CloseClientConnections()

	after, err := waitGoroutineBaseline(before, 5, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("1000 次请求完成：goroutine 基线 %d，结束后 %d", before, after)
}

func waitGoroutineBaseline(baseline, tolerance int, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	stableSamples := 0
	last := 0
	for time.Now().Before(deadline) {
		runtime.GC()
		last = runtime.NumGoroutine()
		if delta := last - baseline; delta >= -tolerance && delta <= tolerance {
			stableSamples++
			if stableSamples == 3 {
				return last, nil
			}
		} else {
			stableSamples = 0
		}
		time.Sleep(200 * time.Millisecond)
	}
	return last, fmt.Errorf("goroutine 未回落到基线 %d ± %d，最后采样为 %d", baseline, tolerance, last)
}

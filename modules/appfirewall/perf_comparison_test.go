package appfirewall_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/modules/appfirewall"
	"fast-https/modules/static"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"
)

// TestWAFHTTPPerfComparison 在同一台机器、相同并发与请求量下对比：
// (1) WAF 关闭、(2) WAF 开启 6 类核心检测器、(3) WAF 开启全部 13 类检测器。
// 仅在设置 FAST_HTTPS_PERF=1 时运行，避免拉长常规 go test 耗时。
func TestWAFHTTPPerfComparison(t *testing.T) {
	if os.Getenv("FAST_HTTPS_PERF") != "1" {
		t.Skip("set FAST_HTTPS_PERF=1 to run HTTP concurrency performance comparison")
	}

	staticRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticRoot, "index.html"), []byte("<html><body>ok</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	static.Register()
	core.SetServices(core.Services{
		RejectWAF: func(cfg *listener.ListenCfg, ev *core.Event) bool {
			return !appfirewall.Allowed(cfg, ev)
		},
	})
	t.Cleanup(func() {
		core.SetServices(core.Services{})
		appfirewall.ShutdownWAF()
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	lis := &listener.Listener{
		Port: "0",
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {{
				ID:          1,
				Path:        "^/",
				PathRe:      regexp.MustCompile("^/"),
				Type:        config.LOCAL,
				StaticRoot:  staticRoot,
				StaticIndex: []string{"index.html"},
			}},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go events.HandleEvent(lis, conn, ctx)
		}
	}()

	scenarios := []struct {
		name string
		cfg  *config.Fast_Https
	}{
		{"waf_disabled", &config.Fast_Https{}},
		{"waf_6_detectors", &config.Fast_Https{
			Waf: &config.WAFConfig{
				Mode:      "enforce",
				Detectors: []string{"sqli", "xss", "lfi", "cmdi", "xxe", "ssrf"},
			},
		}},
		{"waf_13_detectors", &config.Fast_Https{
			Waf: &config.WAFConfig{
				Mode:      "enforce",
				Detectors: config.WAFDetectorNames(),
			},
		}},
	}

	const (
		concurrency = 16
		perWorker   = 600
		totalReqs   = concurrency * perWorker
	)
	url := "http://" + ln.Addr().String() + "/index.html?page=1&lang=zh"

	for _, sc := range scenarios {
		if err := appfirewall.BuildWAF(sc.cfg); err != nil {
			t.Fatal(err)
		}
		client := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        concurrency * 2,
				MaxIdleConnsPerHost: concurrency * 2,
			},
		}
		// 预热
		for i := 0; i < 200; i++ {
			r, err := client.Get(url)
			if err == nil {
				_, _ = io.Copy(io.Discard, r.Body)
				r.Body.Close()
			}
		}

		latencies := make([]time.Duration, totalReqs)
		var errs atomic.Int64
		start := time.Now()
		var wg sync.WaitGroup
		for w := 0; w < concurrency; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				base := wid * perWorker
				for i := 0; i < perWorker; i++ {
					t0 := time.Now()
					resp, err := client.Get(url)
					d := time.Since(t0)
					latencies[base+i] = d
					if err != nil {
						errs.Add(1)
						continue
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						errs.Add(1)
					}
				}
			}(w)
		}
		wg.Wait()
		elapsed := time.Since(start)
		client.CloseIdleConnections()

		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		var sum time.Duration
		for _, d := range latencies {
			sum += d
		}
		avg := sum / time.Duration(len(latencies))
		p50 := latencies[len(latencies)*50/100]
		p95 := latencies[len(latencies)*95/100]
		p99 := latencies[len(latencies)*99/100]
		qps := float64(totalReqs) / elapsed.Seconds()

		fmt.Printf("PERF scenario=%s concurrency=%d reqs=%d elapsed=%v qps=%.1f avg=%v p50=%v p95=%v p99=%v errors=%d\n",
			sc.name, concurrency, totalReqs, elapsed.Round(time.Millisecond), qps, avg, p50, p95, p99, errs.Load())
	}
}

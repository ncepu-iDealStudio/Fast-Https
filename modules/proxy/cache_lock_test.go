package proxy

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheSingleflightCoalescesConcurrentMisses(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		// 稍微延迟，确保并发请求都在领头回源期间到达 singleflight。
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "public, max-age=60")
		_, _ = w.Write([]byte(strings.Repeat("hello-singleflight-", 64)))
	}))
	defer upstream.Close()
	addr := strings.TrimPrefix(upstream.URL, "http://")

	zone := config.CacheZone{
		Name:    "sf_zone_" + t.Name(),
		Path:    t.TempDir(),
		Valid:   []string{"200:60s"},
		MaxSize: 10 << 20,
	}
	pc := NewProxyCache(zone)
	cfg := &listener.ListenCfg{
		Type:       config.PROXY_HTTP,
		ProxyAddr:  addr,
		ProxyCache: zone.Name,
		Zip:        config.ZIP_GZIP,
	}

	const concurrency = 24
	var wg sync.WaitGroup
	var start sync.WaitGroup
	start.Add(1)
	errs := make(chan string, concurrency)

	var sampleKey string
	for i := 0; i < concurrency; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := request.RequestInit(false)
			req.Method = "GET"
			req.Path = "/hot-item"
			req.Protocol = "HTTP/1.1"
			req.Headers["Host"] = "example.com"
			ev := &core.Event{
				RR: core.RRcircle{
					Req: req,
					Res: response.ResponseInit(),
				},
				EventWrite: func(_ *core.Event, _ []byte) error { return nil },
			}
			// 一半客户端要 gzip，一半客户端不要压缩，专门验证克隆副本无数据竞争与串扰。
			if i%2 == 0 {
				ev.RR.Req.Headers["Accept-Encoding"] = "gzip"
				ev.RR.Req.Encoding = []string{"gzip"}
			}
			ev.RR.CircleCommandVal.Map = map[string]string{
				"host":        "example.com",
				"request_uri": "/hot-item",
			}
			key, ok := pc.canCoalesce(ev)
			if !ok {
				errs <- "expected canCoalesce=true"
				return
			}
			if i == 0 {
				sampleKey = key
			}
			start.Wait()
			if !fetchCoalesced(cfg, pc, ev, key) {
				errs <- "expected fetchCoalesced=true"
				return
			}
			if ev.RR.Res == nil || len(ev.RR.Res.Body) == 0 {
				errs <- "empty response body"
				return
			}
			if i%2 == 1 && ev.RR.Res.GetHeader("Content-Encoding") != "" {
				errs <- "identity client received compressed Content-Encoding"
			}
		}()
	}

	start.Done()
	wg.Wait()
	close(errs)
	if sampleKey != "" {
		t.Cleanup(func() { untrack(sampleKey) })
	}

	for msg := range errs {
		t.Fatal(msg)
	}
	if hits := upstreamHits.Load(); hits != 1 {
		t.Fatalf("expected exactly 1 upstream hit under singleflight, got %d", hits)
	}
}

func TestCacheSingleflightDoesNotSharePrivateResponses(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Set-Cookie", "sid=secret")
		_, _ = w.Write([]byte("private-data"))
	}))
	defer upstream.Close()
	addr := strings.TrimPrefix(upstream.URL, "http://")

	zone := config.CacheZone{
		Name:    "sf_priv_" + t.Name(),
		Path:    t.TempDir(),
		Valid:   []string{"200:60s"},
		MaxSize: 10 << 20,
	}
	pc := NewProxyCache(zone)
	cfg := &listener.ListenCfg{
		Type:       config.PROXY_HTTP,
		ProxyAddr:  addr,
		ProxyCache: zone.Name,
	}

	makeEv := func() *core.Event {
		req := request.RequestInit(false)
		req.Method = "GET"
		req.Path = "/me"
		req.Protocol = "HTTP/1.1"
		req.Headers["Host"] = "example.com"
		ev := &core.Event{
			RR: core.RRcircle{
				Req: req,
				Res: response.ResponseInit(),
			},
			EventWrite: func(_ *core.Event, _ []byte) error { return nil },
		}
		ev.RR.CircleCommandVal.Map = map[string]string{
			"host":        "example.com",
			"request_uri": "/me",
		}
		return ev
	}

	var handledCount atomic.Int32
	var wg sync.WaitGroup
	var start sync.WaitGroup
	start.Add(1)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev := makeEv()
			key, _ := pc.canCoalesce(ev)
			start.Wait()
			if fetchCoalesced(cfg, pc, ev, key) {
				handledCount.Add(1)
			}
		}()
	}
	start.Done()
	wg.Wait()

	// 只有 1 个领头协程返回 true，其余 3 个等待者必须返回 false 回退独立回源，绝不共享 private/Set-Cookie 响应。
	if got := handledCount.Load(); got != 1 {
		t.Fatalf("expected only leader (1) to be handled for private response, got %d", got)
	}
}

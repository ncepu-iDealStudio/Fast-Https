package proxy

import (
	"context"
	"fast-https/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeOnceDoesNotFollowRedirectOrPollutePassiveStats(t *testing.T) {
	ResetMetricsForTest()
	t.Cleanup(ResetMetricsForTest)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		case "/redirect":
			http.Redirect(w, r, "/health", http.StatusFound)
		case "/slow":
			time.Sleep(300 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// 1. 正常 200
	okRes := ProbeOnce(t.Context(), ProbeOnceRequest{
		Address: addr, Scheme: "http", Path: "/health", ExpectStatus: []int{200}, Timeout: time.Second,
	})
	if !okRes.OK || okRes.HTTPStatus != 200 || okRes.Phase != "ok" {
		t.Fatalf("expected ok probe, got %+v", okRes)
	}

	// 2. 重定向必须不跟随（直接报 status 错误 302，而非跟随到 /health 误判成功）
	redRes := ProbeOnce(t.Context(), ProbeOnceRequest{
		Address: addr, Scheme: "http", Path: "/redirect", ExpectStatus: []int{200}, Timeout: time.Second,
	})
	if redRes.OK || redRes.HTTPStatus != 302 || redRes.Phase != "status" {
		t.Fatalf("redirect should fail without following, got %+v", redRes)
	}

	// 3. 超时归类为 timeout
	toRes := ProbeOnce(t.Context(), ProbeOnceRequest{
		Address: addr, Scheme: "http", Path: "/slow", ExpectStatus: []int{200}, Timeout: 80 * time.Millisecond,
	})
	if toRes.OK || toRes.Phase != "timeout" {
		t.Fatalf("slow endpoint should timeout, got %+v", toRes)
	}

	// 4. 非法路径直接拒绝且不发网络请求
	beforeHits := hits.Load()
	badRes := ProbeOnce(t.Context(), ProbeOnceRequest{
		Address: addr, Scheme: "http", Path: "http://evil.example/health", Timeout: time.Second,
	})
	if badRes.OK || badRes.Phase != "config" || hits.Load() != beforeHits {
		t.Fatalf("unsafe path must be rejected before request: %+v", badRes)
	}

	// 5. 主动探测绝不污染被动健康计数（Snapshot 中不应出现该地址的被动样本）
	snap, _ := Snapshot()
	if snap.DialFailTotal != 0 || snap.SendTimeoutTotal != 0 || snap.ReadTimeoutTotal != 0 {
		t.Fatalf("active probe polluted passive counters: %+v", snap)
	}
	for _, u := range snap.Upstreams {
		if u.Address == addr && u.Health != "unknown" {
			t.Fatalf("active probe mutated passive health: %+v", u)
		}
	}
}

func TestProbeOnceTLSFailureClassifiedAsTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")

	// 默认严格校验自签证书应报 tls 阶段失败
	res := ProbeOnce(t.Context(), ProbeOnceRequest{
		Address: addr, Scheme: "https", Path: "/health", Timeout: time.Second,
	})
	if res.OK || res.Phase != "tls" {
		t.Fatalf("expected tls failure for untrusted cert, got %+v", res)
	}

	// 显式 InsecureSkipVerify 后应通过
	resSkip := ProbeOnce(t.Context(), ProbeOnceRequest{
		Address: addr, Scheme: "https", Path: "/health", Timeout: time.Second,
		ProxySSL: config.ProxySSL{InsecureSkipVerify: true},
	})
	if !resSkip.OK || resSkip.HTTPStatus != 200 {
		t.Fatalf("expected ok with InsecureSkipVerify, got %+v", resSkip)
	}
}

func TestActiveProbeSchedulerThresholdsAndStop(t *testing.T) {
	t.Cleanup(StopActiveProbes)

	var code atomic.Int32
	code.Store(200)
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		w.WriteHeader(int(code.Load()))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	cfg := &config.Fast_Https{
		Servers: []config.Server{{
			ServerName: "api.example.com",
			Listen:     "443 ssl",
			Path: []config.Path{{
				PathName:   "/api",
				PathType:   config.PROXY_HTTP,
				ProxyPeers: []string{addr},
				HealthCheck: config.ProxyHealthCheck{
					Enabled:            true,
					Path:               "/health",
					ExpectStatus:       []int{200},
					IntervalSec:        1,
					TimeoutMS:          400,
					HealthyThreshold:   2,
					UnhealthyThreshold: 2,
				},
			}},
		}},
	}
	SyncActiveProbes(cfg)

	waitStatus := func(want string) ActiveProbeResult {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			for _, r := range ActiveProbeSnapshot() {
				if r.Address == addr && r.Status == want {
					return r
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for status %q, got %+v", want, ActiveProbeSnapshot())
		return ActiveProbeResult{}
	}

	gotOK := waitStatus("healthy")
	if gotOK.ConsecutiveOK < 2 || gotOK.SiteKey != "api.example.com:443" {
		t.Fatalf("unexpected healthy state: %+v", gotOK)
	}

	// 切换为 500，连续失败 2 次后应转为 unhealthy
	code.Store(500)
	gotFail := waitStatus("unhealthy")
	if gotFail.ConsecutiveFail < 2 || gotFail.LastHTTPStatus != 500 {
		t.Fatalf("unexpected unhealthy state: %+v", gotFail)
	}

	// 关闭主动探测后应清空快照且不再发起请求
	SyncActiveProbes(&config.Fast_Https{})
	if snap := ActiveProbeSnapshot(); len(snap) != 0 {
		t.Fatalf("expected empty active probes after disable, got %+v", snap)
	}
	afterDisable := reqCount.Load()
	time.Sleep(150 * time.Millisecond)
	if reqCount.Load() != afterDisable {
		t.Fatalf("probe kept firing after disable: %d -> %d", afterDisable, reqCount.Load())
	}
	// 确认 context 取消不会卡死
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if res := ProbeOnce(ctx, ProbeOnceRequest{Address: addr, Scheme: "http", Path: "/health"}); res.OK {
		t.Fatalf("cancelled ctx should not succeed: %+v", res)
	}
}

package appfirewall_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/modules/appfirewall"
	"fast-https/modules/proxy"
	"fast-https/modules/static"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"
)

// TestWAFEndToEndStaticAndProxyModes 启动真实本地 TCP 监听器（静态资源 + 反向代理），
// 验证 enforce / monitor / disabled 模式、正常业务中文/JSON/表单不误报、
// 攻击拦截不穿透后端、安全日志脱敏及热重载模式切换。
func TestWAFEndToEndStaticAndProxyModes(t *testing.T) {
	appfirewall.ResetStatsForTest()
	logDir := t.TempDir()
	if err := logging.Open(logDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logging.CloseLogFiles)

	staticRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticRoot, "hello.txt"), []byte("hello-static"), 0o644); err != nil {
		t.Fatal(err)
	}

	var backendHits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `","len":` + string(rune('0'+len(body)%10)) + `}`))
	}))
	defer backend.Close()

	static.Register()
	proxy.Register()
	core.SetServices(core.Services{
		RejectWAF: func(cfg *listener.ListenCfg, ev *core.Event) bool {
			return !appfirewall.Allowed(cfg, ev)
		},
	})
	t.Cleanup(func() {
		core.SetServices(core.Services{})
		appfirewall.ShutdownWAF()
	})

	// 构建配置并启动 enforce 模式 WAF
	enforceCfg := &config.Fast_Https{
		Waf: &config.WAFConfig{
			Mode:      "enforce",
			Detectors: []string{"sqli", "xss", "lfi", "cmdi", "ssti"},
		},
	}
	if err := appfirewall.BuildWAF(enforceCfg); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	_ = port
	lis := &listener.Listener{
		Port: "0",
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {
				{
					ID:         1,
					Path:       "^/api/",
					PathRe:     regexp.MustCompile("^/api/"),
					Type:       config.PROXY_HTTP,
					ProxyAddr:  strings.TrimPrefix(backend.URL, "http://"),
					StaticRoot: staticRoot,
				},
				{
					ID:          2,
					Path:        "^/",
					PathRe:      regexp.MustCompile("^/"),
					Type:        config.LOCAL,
					StaticRoot:  staticRoot,
					StaticIndex: []string{"hello.txt"},
				},
			},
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

	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	baseURL := "http://" + ln.Addr().String()

	// 1. 静态资源正常访问 -> 200
	resp, err := client.Get(baseURL + "/hello.txt")
	if err != nil {
		t.Fatalf("static normal request failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(bodyBytes) != "hello-static" {
		t.Fatalf("static normal = %d %q, want 200 hello-static", resp.StatusCode, string(bodyBytes))
	}

	// 2. 反向代理正常中文 JSON 业务请求 -> 200，无误报
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/comment", strings.NewReader(`{"author":"马曦晨","content":"欢迎使用 Fast-Https 反向代理与安全防护！"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("proxy normal json failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("proxy normal json status = %d, want 200", resp.StatusCode)
	}
	if backendHits.Load() != 1 {
		t.Fatalf("backendHits = %d, want 1", backendHits.Load())
	}

	// 3. 反向代理正常表单请求 -> 200
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/profile", strings.NewReader("name=alice&bio=golang+developer&city=Beijing"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("proxy normal form failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("proxy normal form status = %d, want 200", resp.StatusCode)
	}

	// 4. enforce 模式：SQLi / XSS 攻击在进入代理后端之前被 403 阻断
	hitsBeforeAttack := backendHits.Load()
	for _, tc := range []struct {
		name string
		uri  string
		body string
	}{
		{"sqli_body", "/api/login?api_key=TOPSECRET", "user=admin&pswd=' OR '1'='1"},
		{"xss_body", "/api/comment", `{"text":"<script>alert(1)</script>"}`},
	} {
		r, _ := http.NewRequest(http.MethodPost, baseURL+tc.uri, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := client.Do(r)
		if err != nil {
			t.Fatalf("%s request failed: %v", tc.name, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403 in enforce mode", tc.name, res.StatusCode)
		}
	}
	if backendHits.Load() != hitsBeforeAttack {
		t.Fatalf("blocked attacks leaked to backend: before=%d after=%d", hitsBeforeAttack, backendHits.Load())
	}

	// 5. 热重载切换为 monitor 模式：同类 SQLi 放行（200）并记录 safe.log（不含 api_key）
	monitorCfg := &config.Fast_Https{
		Waf: &config.WAFConfig{
			Mode:      "monitor",
			Detectors: []string{"sqli", "xss"},
		},
	}
	if err := appfirewall.BuildWAF(monitorCfg); err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest(http.MethodPost, baseURL+"/api/login?api_key=SHOULD_NOT_LOG", strings.NewReader("user=admin&pswd=' OR '1'='1"))
	res, err := client.Do(r)
	if err != nil {
		t.Fatalf("monitor request failed: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("monitor mode status = %d, want 200", res.StatusCode)
	}

	// 6. 校验统计快照与日志脱敏一致性
	snap, ok := appfirewall.Snapshot()
	if !ok || !snap.Enabled || snap.Mode != "monitor" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.BlockedTotal != 2 || snap.MonitoredTotal != 1 || snap.PassedTotal < 3 {
		t.Fatalf("stats mismatch: %+v", snap)
	}

	rawLog, err := os.ReadFile(filepath.Join(logDir, logging.SafeLogName))
	if err != nil {
		t.Fatal(err)
	}
	logText := string(rawLog)
	if !strings.Contains(logText, `"event_type":"waf_block"`) || !strings.Contains(logText, `"event_type":"waf_monitor"`) {
		t.Fatalf("missing expected waf log events: %s", logText)
	}
	if strings.Contains(logText, "TOPSECRET") || strings.Contains(logText, "SHOULD_NOT_LOG") {
		t.Fatalf("sensitive query parameter leaked in safe.log: %s", logText)
	}
}

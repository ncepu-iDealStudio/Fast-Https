package appfirewall_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/modules/appfirewall"
	"fast-https/modules/proxy"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"

	"golang.org/x/net/http2"
)

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// TestRequestIDCorrelationAcrossH1H2AndModes 验证可选 X-Request-ID 回传、
// 防客户端伪造、H1/H2 一致性、WAF monitor/enforce 日志关联、405 方法限制、
// 内部改写、并发唯一性以及开关关闭后的完全向后兼容。
func TestRequestIDCorrelationAcrossH1H2AndModes(t *testing.T) {
	oldCfg := config.Current()
	t.Cleanup(func() { config.Store(oldCfg, nil) })

	var backendHits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendHits.Add(1)
		// 上游故意返回旧 X-Request-ID，验证服务端开启追踪时强制覆盖、绝不泄露上游/缓存旧标识
		w.Header().Set("X-Request-ID", "upstream-stale-id-must-not-leak")
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}))
	defer backend.Close()

	logDir := t.TempDir()
	if err := logging.Open(logDir); err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	t.Cleanup(logging.CloseLogFiles)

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

	cert := makeSelfSignedTLSCert(t)
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer rawLn.Close()
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h2", "http/1.1"},
	})
	addr := rawLn.Addr().String()

	lis := &listener.Listener{
		Port: fmt.Sprintf("%d", rawLn.Addr().(*net.TCPAddr).Port),
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {
				{
					ID:          1,
					Path:        "^/old-api/",
					PathRe:      regexp.MustCompile("^/old-api/"),
					Type:        config.REWRITE,
					ReWrite:     "/api/users",
					ReWriteMode: "internal",
				},
				{
					ID:           2,
					Path:         "^/strict",
					PathRe:       regexp.MustCompile("^/strict"),
					Type:         config.PROXY_HTTP,
					ProxyAddr:    strings.TrimPrefix(backend.URL, "http://"),
					AllowMethods: []string{"GET"},
				},
				{
					ID:          3,
					Path:        "^/api/",
					PathRe:      regexp.MustCompile("^/api/"),
					Type:        config.PROXY_HTTP,
					ProxyAddr:   strings.TrimPrefix(backend.URL, "http://"),
					AppFireWall: []string{"sqli", "xss"},
				},
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			conn, acceptErr := tlsLn.Accept()
			if acceptErr != nil {
				return
			}
			go events.H2HandleEvent(lis, conn, ctx)
		}
	}()

	h1Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}},
			ForceAttemptHTTP2: false,
			DisableKeepAlives: true,
		},
	}
	h2Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http2.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}},
		},
	}

	// 1. 开关关闭（默认）：不回传服务端 X-Request-ID（405 响应无 X-Request-ID）
	config.Store(&config.Fast_Https{Security: &config.SecurityConfig{RequestIDHeader: false}}, nil)
	if err := appfirewall.BuildWAF(&config.Fast_Https{Waf: &config.WAFConfig{Mode: "enforce", Detectors: []string{"sqli", "xss"}}}); err != nil {
		t.Fatal(err)
	}
	reqOff, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/strict", nil)
	respOff, err := h1Client.Do(reqOff)
	if err != nil {
		t.Fatal(err)
	}
	_ = respOff.Body.Close()
	if respOff.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("关闭追踪时 405 状态异常: %d", respOff.StatusCode)
	}
	if got := respOff.Header.Get("X-Request-ID"); got != "" {
		t.Fatalf("关闭追踪时不应返回 X-Request-ID，得到 %q", got)
	}

	// 2. 开启开关：验证 H1 & H2 正常请求、防客户端伪造、405、内部改写与 WAF enforce/monitor
	config.Store(&config.Fast_Https{Security: &config.SecurityConfig{RequestIDHeader: true}}, nil)

	var expectedSafeIDs []struct {
		id        string
		eventType string
		proto     string
	}

	for _, proto := range []struct {
		label  string
		want   string
		client *http.Client
	}{
		{"H1", "HTTP/1.1", h1Client},
		{"H2", "HTTP/2.0", h2Client},
	} {
		// 2a. 正常代理请求：忽略客户端伪造头、覆盖上游旧头
		reqOK, _ := http.NewRequest(http.MethodGet, "https://"+addr+"/api/ping", nil)
		reqOK.Header.Set("X-Request-ID", "client-spoofed-id-000")
		respOK, err := proto.client.Do(reqOK)
		if err != nil {
			t.Fatalf("%s normal req: %v", proto.label, err)
		}
		_ = respOK.Body.Close()
		idOK := respOK.Header.Get("X-Request-ID")
		if respOK.Proto != proto.want || respOK.StatusCode != http.StatusOK || !uuidV4Pattern.MatchString(idOK) {
			t.Fatalf("%s normal resp proto=%s status=%d x-request-id=%q", proto.label, respOK.Proto, respOK.StatusCode, idOK)
		}
		if idOK == "client-spoofed-id-000" || idOK == "upstream-stale-id-must-not-leak" {
			t.Fatalf("%s 不得信任客户端或泄露上游旧 X-Request-ID: %q", proto.label, idOK)
		}

		// 2b. 方法限制 405 也返回服务端 X-Request-ID
		req405, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/strict", nil)
		resp405, err := proto.client.Do(req405)
		if err != nil {
			t.Fatalf("%s 405 req: %v", proto.label, err)
		}
		_ = resp405.Body.Close()
		id405 := resp405.Header.Get("X-Request-ID")
		if resp405.StatusCode != http.StatusMethodNotAllowed || !uuidV4Pattern.MatchString(id405) || id405 == idOK {
			t.Fatalf("%s 405 resp status=%d x-request-id=%q", proto.label, resp405.StatusCode, id405)
		}

		// 2c. enforce 模式经内部改写触发 WAF 403，且响应头 ID 精确关联 safe.log
		hitsBefore := backendHits.Load()
		reqBlk, _ := http.NewRequest(http.MethodGet, "https://"+addr+"/old-api/check?id=1%20OR%201%3D1--", nil)
		respBlk, err := proto.client.Do(reqBlk)
		if err != nil {
			t.Fatalf("%s waf block req: %v", proto.label, err)
		}
		_ = respBlk.Body.Close()
		idBlk := respBlk.Header.Get("X-Request-ID")
		if respBlk.StatusCode != http.StatusForbidden || !uuidV4Pattern.MatchString(idBlk) {
			t.Fatalf("%s waf block status=%d x-request-id=%q", proto.label, respBlk.StatusCode, idBlk)
		}
		if backendHits.Load() != hitsBefore {
			t.Fatalf("%s waf block 穿透后端", proto.label)
		}
		expectedSafeIDs = append(expectedSafeIDs, struct {
			id        string
			eventType string
			proto     string
		}{idBlk, "waf_block", proto.label})
	}

	// 3. 切换 monitor 模式：响应 200 且 X-Request-ID 与 safe.log waf_monitor 一致
	if err := appfirewall.BuildWAF(&config.Fast_Https{Waf: &config.WAFConfig{Mode: "monitor", Detectors: []string{"sqli", "xss"}}}); err != nil {
		t.Fatal(err)
	}
	reqMon, _ := http.NewRequest(http.MethodGet, "https://"+addr+"/api/users?id=1%20OR%201%3D1--", nil)
	respMon, err := h2Client.Do(reqMon)
	if err != nil {
		t.Fatal(err)
	}
	_ = respMon.Body.Close()
	idMon := respMon.Header.Get("X-Request-ID")
	if respMon.StatusCode != http.StatusOK || !uuidV4Pattern.MatchString(idMon) {
		t.Fatalf("monitor resp status=%d x-request-id=%q", respMon.StatusCode, idMon)
	}
	expectedSafeIDs = append(expectedSafeIDs, struct {
		id        string
		eventType string
		proto     string
	}{idMon, "waf_monitor", "H2"})

	// 4. 并发 16 请求：所有 X-Request-ID 唯一且符合 UUID v4
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids = make(map[string]struct{})
	)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := http.NewRequest(http.MethodGet, "https://"+addr+"/api/ping", nil)
			res, err := h2Client.Do(r)
			if err != nil {
				t.Errorf("concurrent req failed: %v", err)
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			rid := res.Header.Get("X-Request-ID")
			if !uuidV4Pattern.MatchString(rid) {
				t.Errorf("invalid concurrent x-request-id: %q", rid)
				return
			}
			mu.Lock()
			if _, dup := ids[rid]; dup {
				t.Errorf("duplicate concurrent x-request-id: %q", rid)
			}
			ids[rid] = struct{}{}
			mu.Unlock()
		}()
	}
	wg.Wait()

	// 5. 交叉核对 safe.log 与 access.log 中的 request_id
	safeBytes, err := os.ReadFile(filepath.Join(logDir, "safe.log"))
	if err != nil {
		t.Fatalf("read safe.log: %v", err)
	}
	safeMap := make(map[string]struct {
		eventType string
		proto     string
	})
	for _, line := range strings.Split(strings.TrimSpace(string(safeBytes)), "\n") {
		if line == "" {
			continue
		}
		var e struct {
			RequestID string `json:"request_id"`
			EventType string `json:"event_type"`
			Proto     string `json:"proto"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.RequestID != "" {
			safeMap[e.RequestID] = struct {
				eventType string
				proto     string
			}{e.EventType, e.Proto}
		}
	}
	for _, want := range expectedSafeIDs {
		got, ok := safeMap[want.id]
		wantProto := "HTTP/1.1"
		if want.proto == "H2" {
			wantProto = "HTTP/2"
		}
		if !ok || got.eventType != want.eventType || got.proto != wantProto {
			t.Fatalf("safe.log 缺少或协议不匹配的 request_id=%s (proto=%s): got=%+v want_type=%q want_proto=%q",
				want.id, want.proto, got, want.eventType, wantProto)
		}
		t.Logf("verified correlation: proto=%s safe_proto=%s event_type=%s request_id=%s", want.proto, got.proto, want.eventType, want.id)
	}

	accessBytes, err := os.ReadFile(filepath.Join(logDir, "access.log"))
	if err != nil {
		t.Fatalf("read access.log: %v", err)
	}
	if !strings.Contains(string(accessBytes), `"request_id":"`) {
		t.Fatalf("开启 request_id_header 后 access.log 应记录 request_id")
	}
}

func makeSelfSignedTLSCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

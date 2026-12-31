package proxy_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"fast-https/config"
	"fast-https/core"
	"fast-https/modules/proxy"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"
)

// startLiveProxyListener 在随机端口启动真实的 HTTP/1.1 或 HTTPS+HTTP/2 反向代理监听。
func startLiveProxyListener(t *testing.T, useH2 bool, configure func(*config.Path)) (addr string, tlsClientCfg *tls.Config) {
	t.Helper()
	proxy.Register()

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	origSnap := *config.Current()

	loc := config.Path{
		PathName: "/",
		PathType: config.PROXY_HTTP,
		Zip:      config.ZIP_GZIP_BR,
	}
	configure(&loc)

	listenSpec := fmt.Sprintf("%d", port)
	var certFile, keyFile string
	if useH2 {
		listenSpec = fmt.Sprintf("%d ssl h2", port)
		var pool *x509.CertPool
		certFile, keyFile, pool = generateSelfSignedCert(t)
		tlsClientCfg = &tls.Config{
			RootCAs:    pool,
			ServerName: "stream.test",
			NextProtos: []string{"h2"},
		}
	}

	cfg := config.Current()
	cfg.Proxy.PreserveHost = true
	cfg.Proxy.UpstreamTimeout = 20
	cfg.Servers = []config.Server{{
		Listen:            listenSpec,
		ServerName:        "stream.test",
		SSLCertificate:    certFile,
		SSLCertificateKey: keyFile,
		Path:              []config.Path{loc},
	}}

	listeners := listener.ListenWithCfg()
	if len(listeners) != 1 || listeners[0].Lfd == nil {
		t.Fatalf("ListenWithCfg failed, got %d listeners", len(listeners))
	}
	l := listeners[0]
	ctx, cancel := context.WithCancel(context.Background())
	l.Ctx = ctx
	l.Cancel = cancel

	done := make(chan struct{})
	var handlerWG sync.WaitGroup
	go func() {
		defer close(done)
		for {
			conn, aerr := l.Lfd.Accept()
			if aerr != nil {
				return
			}
			handlerWG.Add(1)
			if useH2 {
				go func(c net.Conn) {
					defer handlerWG.Done()
					events.H2HandleEvent(l, c, ctx)
				}(conn)
			} else {
				go func(c net.Conn) {
					defer handlerWG.Done()
					events.HandleEvent(l, c, ctx)
				}(conn)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = l.Lfd.Close()
		<-done
		handlerWG.Wait()
		*config.Current() = origSnap
	})

	return fmt.Sprintf("127.0.0.1:%d", port), tlsClientCfg
}

func generateSelfSignedCert(t *testing.T) (certPath, keyPath string, pool *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "stream.test"},
		DNSNames:     []string{"stream.test", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	return certPath, keyPath, pool
}

// TestProxySSEUnbufferedIncrementalH1AndKeepAlive 验证 HTTP/1.1 下 text/event-stream
// 无需等待整段响应结束即可逐帧实时推送，不触发在线压缩，且正常结束后客户端与上游连接均可复用。
func TestProxySSEUnbufferedIncrementalH1AndKeepAlive(t *testing.T) {
	firstDelivered := make(chan struct{})
	releaseSecond := make(chan struct{})
	var upstreamConns atomic.Int32

	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()

	go func() {
		for {
			c, err := upLn.Accept()
			if err != nil {
				return
			}
			upstreamConns.Add(1)
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					req, rerr := http.ReadRequest(br)
					if rerr != nil {
						return
					}
					_, _ = io.Copy(io.Discard, req.Body)
					_ = req.Body.Close()
					if req.URL.Path == "/events" {
						_, _ = io.WriteString(conn,
							"HTTP/1.1 200 OK\r\n"+
								"Content-Type: text/event-stream; charset=utf-8\r\n"+
								"Cache-Control: no-cache\r\n"+
								"Transfer-Encoding: chunked\r\n\r\n")
						chunk1 := "event: delta\ndata: hello\n\n"
						_, _ = fmt.Fprintf(conn, "%x\r\n%s\r\n", len(chunk1), chunk1)
						<-releaseSecond
						chunk2 := "event: done\ndata: [DONE]\n\n"
						_, _ = fmt.Fprintf(conn, "%x\r\n%s\r\n0\r\n\r\n", len(chunk2), chunk2)
						continue
					}
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\n\r\nok")
				}
			}(c)
		}
	}()

	upHost := upLn.Addr().String()
	proxyAddr, _ := startLiveProxyListener(t, false, func(p *config.Path) {
		p.ProxyData = upHost
		p.ProxyPeers = []string{upHost}
	})

	tr := &http.Transport{MaxIdleConnsPerHost: 1}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}

	req, _ := http.NewRequest("GET", "http://"+proxyAddr+"/events", nil)
	req.Host = "stream.test"
	req.Header.Set("Accept-Encoding", "gzip, br")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	defer resp.Body.Close()

	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE stream must not be whole-body compressed, got Content-Encoding=%q", got)
	}

	reader := bufio.NewReader(resp.Body)
	var firstLines []string
	go func() {
		for {
			line, rerr := reader.ReadString('\n')
			if rerr != nil {
				return
			}
			firstLines = append(firstLines, line)
			if line == "\n" {
				close(firstDelivered)
				return
			}
		}
	}()

	select {
	case <-firstDelivered:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("first SSE event was buffered instead of streamed immediately before upstream EOF")
	}
	if got := strings.Join(firstLines, ""); !strings.Contains(got, "data: hello") {
		t.Fatalf("unexpected first SSE frame: %q", got)
	}

	close(releaseSecond)
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read remaining SSE stream: %v", err)
	}
	if !strings.Contains(string(rest), "data: [DONE]") {
		t.Fatalf("missing second SSE frame: %q", string(rest))
	}

	// 同一个连接上再发一次普通请求，验证客户端 keep-alive 与上游连接池均健康复用。
	req2, _ := http.NewRequest("GET", "http://"+proxyAddr+"/ping", nil)
	req2.Host = "stream.test"
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("follow-up GET /ping failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if string(body2) != "ok" {
		t.Fatalf("follow-up body = %q, want ok", string(body2))
	}
	if got := upstreamConns.Load(); got != 1 {
		t.Fatalf("expected clean SSE stream to return upstream conn to pool (1 conn), got %d dials", got)
	}
}

// TestProxySSEUnbufferedIncrementalH2 验证 HTTP/2 下 SSE 响应每帧立即 Flush 到客户端。
func TestProxySSEUnbufferedIncrementalH2(t *testing.T) {
	releaseSecond := make(chan struct{})
	firstDelivered := make(chan struct{})

	upSrv := http.NewServeMux()
	upSrv.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: h2-first\n\n")
		fl.Flush()
		<-releaseSecond
		_, _ = io.WriteString(w, "data: h2-second\n\n")
		fl.Flush()
	})
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()
	srv := &http.Server{Handler: upSrv}
	defer srv.Close()
	go func() { _ = srv.Serve(upLn) }()

	upHost := upLn.Addr().String()
	proxyAddr, tlsCfg := startLiveProxyListener(t, true, func(p *config.Path) {
		p.ProxyData = upHost
		p.ProxyPeers = []string{upHost}
	})

	h2Tr := &http2.Transport{TLSClientConfig: tlsCfg}
	defer h2Tr.CloseIdleConnections()
	client := &http.Client{Transport: h2Tr, Timeout: 5 * time.Second}

	resp, err := client.Get("https://" + proxyAddr + "/sse")
	if err != nil {
		t.Fatalf("H2 GET /sse: %v", err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2, got %s", resp.Proto)
	}

	br := bufio.NewReader(resp.Body)
	var first string
	go func() {
		line, rerr := br.ReadString('\n')
		if rerr == nil {
			first = line
			_, _ = br.ReadString('\n')
			close(firstDelivered)
		}
	}()

	select {
	case <-firstDelivered:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("H2 SSE first frame did not flush before second frame")
	}
	if strings.TrimSpace(first) != "data: h2-first" {
		t.Fatalf("first H2 frame = %q", first)
	}
	close(releaseSecond)
	rest, err := io.ReadAll(br)
	if err != nil {
		t.Fatalf("read H2 rest: %v", err)
	}
	if !strings.Contains(string(rest), "data: h2-second") {
		t.Fatalf("missing second H2 frame: %q", string(rest))
	}
}

// TestProxyBufferingDisabledAndReadIdleTimeout 验证：
// 1. proxy_buffering=false 对非 SSE（如 application/x-ndjson）同样实时流式透传；
// 2. proxy_read_timeout 按相邻读操作空闲时间生效：总耗时超过单次超时但持续产出的流正常完成；
// 3. 上游中途静默超过 proxy_read_timeout 时中断连接且绝不发送伪造终止块 "0\r\n\r\n"。
func TestProxyBufferingDisabledAndReadIdleTimeout(t *testing.T) {
	upSrv := http.NewServeMux()
	upSrv.HandleFunc("/active-stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		// proxy_read_timeout = 1s；共发 4 块、间隔 350ms，总耗时 ~1.4s > 1s，但单次空闲 < 1s。
		for i := 0; i < 4; i++ {
			if i > 0 {
				time.Sleep(350 * time.Millisecond)
			}
			_, _ = fmt.Fprintf(w, "{\"seq\":%d}\n", i)
			fl.Flush()
		}
	})
	upSrv.HandleFunc("/stalled-stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: start\n\n")
		fl.Flush()
		// 静默超过 1s 触发 proxy_read_timeout。
		select {
		case <-r.Context().Done():
		case <-time.After(2200 * time.Millisecond):
		}
	})

	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()
	srv := &http.Server{Handler: upSrv}
	defer srv.Close()
	go func() { _ = srv.Serve(upLn) }()

	upHost := upLn.Addr().String()
	proxyAddr, _ := startLiveProxyListener(t, false, func(p *config.Path) {
		p.ProxyData = upHost
		p.ProxyPeers = []string{upHost}
		p.ProxyReadTimeout = 1
		p.ProxyBufferingDisabled = true
	})

	client := &http.Client{Timeout: 6 * time.Second}

	// 1. 持续输出超过 1s 总时长应完整成功。
	resp, err := client.Get("http://" + proxyAddr + "/active-stream")
	if err != nil {
		t.Fatalf("GET /active-stream: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("active stream should succeed across >1s total duration: %v", err)
	}
	if strings.Count(string(body), `"seq":`) != 4 {
		t.Fatalf("active stream body = %q", string(body))
	}

	// 2. 中途静默超过 1s 必须触发流截断错误（客户端必须观测到非 nil 读错误，不能当成正常 0\r\n\r\n 完成）。
	start := time.Now()
	respStall, err := client.Get("http://" + proxyAddr + "/stalled-stream")
	if err != nil {
		t.Fatalf("GET /stalled-stream headers: %v", err)
	}
	partial, rerr := io.ReadAll(respStall.Body)
	_ = respStall.Body.Close()
	elapsed := time.Since(start)
	if !strings.Contains(string(partial), "data: start") {
		t.Fatalf("expected initial chunk before stall timeout, got %q", string(partial))
	}
	if rerr == nil {
		t.Fatal("stalled chunked stream must NOT end with clean 0\\r\\n\\r\\n EOF on upstream read timeout")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected 1s location proxy_read_timeout, took %v", elapsed)
	}
}

// TestProxyChunkedStreamRejectsOverflowAndForbiddenTrailers 验证流式 chunked 解码器对
// 64 位长度溢出与非法 trailer 首部（如 Content-Length）严格报错断连，不触发 panic 或连接污染。
func TestProxyChunkedStreamRejectsOverflowAndForbiddenTrailers(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{
			name:    "uint64 chunk size overflow",
			payload: fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x0\r\ndata: x\r\n0\r\n\r\n", uint64(math.MaxUint64)),
		},
		{
			name:    "forbidden trailer Content-Length",
			payload: "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n6\r\ndata:1\r\n0\r\nContent-Length: 99\r\n\r\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upLn, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer upLn.Close()
			go func() {
				c, aerr := upLn.Accept()
				if aerr != nil {
					return
				}
				defer c.Close()
				br := bufio.NewReader(c)
				_, _ = http.ReadRequest(br)
				_, _ = io.WriteString(c, tc.payload)
			}()

			upHost := upLn.Addr().String()
			proxyAddr, _ := startLiveProxyListener(t, false, func(p *config.Path) {
				p.ProxyData = upHost
				p.ProxyPeers = []string{upHost}
			})

			client := &http.Client{Timeout: 3 * time.Second}
			resp, err := client.Get("http://" + proxyAddr + "/bad")
			if err != nil {
				return
			}
			_, rerr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if rerr == nil {
				t.Fatalf("expected broken chunked stream error for %s, got nil", tc.name)
			}
		})
	}
}

// TestProxyClientDisconnectClosesUpstreamStream 验证客户端中途断开 SSE 连接时，
// 反向代理立即关闭上游连接，避免泄漏后台推理流或脏连接入池。
func TestProxyClientDisconnectClosesUpstreamStream(t *testing.T) {
	upstreamClosed := make(chan struct{})
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()

	go func() {
		c, aerr := upLn.Accept()
		if aerr != nil {
			return
		}
		defer c.Close()
		defer close(upstreamClosed)
		br := bufio.NewReader(c)
		if _, rerr := http.ReadRequest(br); rerr != nil {
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
		for i := 0; i < 50; i++ {
			chunk := fmt.Sprintf("data: tick-%d\n\n", i)
			if _, werr := fmt.Fprintf(c, "%x\r\n%s\r\n", len(chunk), chunk); werr != nil {
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
	}()

	upHost := upLn.Addr().String()
	proxyAddr, _ := startLiveProxyListener(t, false, func(p *config.Path) {
		p.ProxyData = upHost
		p.ProxyPeers = []string{upHost}
	})

	conn, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET /stream HTTP/1.1\r\nHost: stream.test\r\n\r\n")
	buf := make([]byte, 256)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := conn.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "200 OK") {
		t.Fatalf("initial read failed: n=%d err=%v data=%q", n, err, string(buf[:n]))
	}
	// 客户端主动挂断。
	_ = conn.Close()

	select {
	case <-upstreamClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected upstream SSE connection to close promptly after client disconnect")
	}

	_ = core.READ_BODY_BUF_LEN
}

package events

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/filters"
	"fast-https/runtime/listener"
	"fast-https/runtime/response"
)

// S-12b：keep-alive 连接建立后，若客户端被封禁，同一连接上的第 2 个请求必须被拦截。
func TestKeepAliveRechecksConnFilterPerRequest(t *testing.T) {
	var banned atomic.Bool
	var connChecks atomic.Int32
	var handlerHits atomic.Int32

	core.RegisterHandler(99,
		func(*listener.ListenCfg, *core.Event) bool { return true },
		func(_ *listener.ListenCfg, ev *core.Event) {
			handlerHits.Add(1)
			ev.RR.Res = response.ResponseInit()
			ev.RR.Res.FirstLine = "HTTP/1.1 200 OK"
			ev.RR.Res.SetHeader("Content-Length", "2")
			ev.RR.Res.SetHeader("Connection", "keep-alive")
			ev.RR.Res.Body = []byte("ok")
			ev.Reuse = true
			_ = ev.EventWrite(ev, nil)
		},
		nil,
	)
	defer core.SetServices(core.Services{})

	core.SetServices(core.Services{
		RejectConn: func(ev *core.Event) bool {
			connChecks.Add(1)
			if banned.Load() {
				ev.RR.Res = response.DefaultBlackBan()
				ev.WriteResponseClose(nil)
				return true
			}
			return false
		},
	})

	lis := &listener.Listener{
		Port: "80",
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {{ID: 1, Path: "/", PathRe: regexp.MustCompile("^/"), Type: 99}},
		},
	}

	serverConn, clientConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		HandleEvent(lis, serverConn, ctx)
	}()

	// 第 1 个请求：正常放行
	_, err := clientConn.Write([]byte("GET / HTTP/1.1\r\nHost: a.local\r\nConnection: keep-alive\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := clientConn.Read(buf)
	if err != nil {
		t.Fatalf("read first response: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "200 OK") {
		t.Fatalf("first response = %q, want 200 OK", string(buf[:n]))
	}

	// 动态封禁该客户端，然后在同一 keep-alive 连接发第 2 个请求
	banned.Store(true)
	_, err = clientConn.Write([]byte("GET / HTTP/1.1\r\nHost: a.local\r\nConnection: keep-alive\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err = clientConn.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("read second response: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "403") {
		t.Fatalf("second response after ban = %q, want 403", string(buf[:n]))
	}
	if handlerHits.Load() != 1 {
		t.Fatalf("handlerHits = %d, want 1 (second request must be blocked before handler)", handlerHits.Load())
	}
	if connChecks.Load() < 2 {
		t.Fatalf("connChecks = %d, want >= 2", connChecks.Load())
	}
	_ = clientConn.Close()
	<-done
}

// S-12b：HTTP/2 单连接多路复用，第 2 个流必须复检 ConnFilter。
func TestH2RechecksConnFilterOnSubsequentStreams(t *testing.T) {
	var banned atomic.Bool
	var handlerHits atomic.Int32

	core.RegisterHandler(98,
		func(*listener.ListenCfg, *core.Event) bool { return true },
		func(_ *listener.ListenCfg, ev *core.Event) {
			handlerHits.Add(1)
			ev.RR.Res = response.ResponseInit()
			ev.RR.Res.FirstLine = "HTTP/1.1 200 OK"
			ev.RR.Res.Body = []byte("ok")
			_ = ev.EventWrite(ev, nil)
		},
		nil,
	)
	defer core.SetServices(core.Services{})

	core.SetServices(core.Services{
		RejectConn: func(ev *core.Event) bool {
			if banned.Load() {
				ev.RR.Res = response.DefaultBlackBan()
				ev.WriteResponseClose(nil)
				return true
			}
			return false
		},
	})

	lis := &listener.Listener{
		Port: "443",
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {{ID: 1, Path: "/", PathRe: regexp.MustCompile("^/"), Type: 98}},
		},
	}
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	h := &h2Handler{
		lis:  lis,
		conn: serverConn,
		fif:  filters.NewFilter(),
	}

	// 第 1 个流正常放行
	r1 := httptest.NewRequest(http.MethodGet, "https://a.local/", nil)
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, r1)
	if w1.Code != http.StatusOK {
		t.Fatalf("stream 1 status = %d, want 200", w1.Code)
	}

	// 封禁后第 2 个流被拦截
	banned.Store(true)
	r2 := httptest.NewRequest(http.MethodGet, "https://a.local/", nil)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("stream 2 after ban status = %d, want 403", w2.Code)
	}
	if handlerHits.Load() != 1 {
		t.Fatalf("handlerHits = %d, want 1", handlerHits.Load())
	}
}

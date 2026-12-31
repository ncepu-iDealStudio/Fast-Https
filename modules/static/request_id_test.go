package static

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
)

func TestStaticDirectWriteEmitsRequestIDWhenEnabled(t *testing.T) {
	oldCfg := config.Current()
	t.Cleanup(func() { config.Store(oldCfg, nil) })

	root := t.TempDir()
	filePath := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(filePath, []byte("static-body"), 0o644); err != nil {
		t.Fatal(err)
	}

	loc := &listener.ListenCfg{
		Type:       config.LOCAL,
		Path:       "/",
		StaticRoot: root,
		Zip:        config.ZIP_NONE,
	}

	run := func(enabled bool, reqID string, extraHeaders map[string]string) *http.Response {
		config.Store(&config.Fast_Https{Security: &config.SecurityConfig{RequestIDHeader: enabled}}, nil)
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()

		ev := core.NewEvent(&listener.Listener{}, c1)
		ev.RequestID = reqID
		ev.RR.Req = request.RequestInit(false)
		ev.RR.Req.Method = "GET"
		ev.RR.Req.Path = "/hello.txt"
		ev.RR.Req.Protocol = "HTTP/1.1"
		for k, v := range extraHeaders {
			ev.RR.Req.Headers[k] = v
		}
		ev.RR.ReqBuf = make([]byte, 4096)
		ev.RR.Res = response.ResponseInit()

		done := make(chan struct{})
		go func() {
			defer close(done)
			if code := getResBytes(&dynlog.DynLogger{}, loc, filePath, "close", ev); code != 1 {
				t.Errorf("getResBytes=%d want 1", code)
			}
			_ = c1.Close()
		}()

		resp, err := http.ReadResponse(bufio.NewReader(c2), nil)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-done
		return resp
	}

	// 1. 开启开关：HTTP/1.1 静态直写 200 必须返回服务端 X-Request-ID
	respOn := run(true, "11111111-2222-4333-8444-555555555555", nil)
	etag := respOn.Header.Get("ETag")
	_ = respOn.Body.Close()
	if respOn.StatusCode != http.StatusOK {
		t.Fatalf("static status=%d want 200", respOn.StatusCode)
	}
	if got := respOn.Header.Get("X-Request-ID"); got != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("开启追踪时静态 200 直写响应缺少 X-Request-ID: got=%q", got)
	}

	// 2. 开启开关：HTTP/1.1 静态 304 无正文直写同样必须返回服务端 X-Request-ID
	resp304 := run(true, "22222222-3333-4444-8555-666666666666", map[string]string{"If-None-Match": etag})
	_ = resp304.Body.Close()
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("static 304 status=%d want 304", resp304.StatusCode)
	}
	if got := resp304.Header.Get("X-Request-ID"); got != "22222222-3333-4444-8555-666666666666" {
		t.Fatalf("开启追踪时静态 304 直写响应缺少 X-Request-ID: got=%q", got)
	}

	// 3. 关闭开关：保持兼容，不输出 X-Request-ID
	respOff := run(false, "11111111-2222-4333-8444-555555555555", nil)
	_ = respOff.Body.Close()
	if got := respOff.Header.Get("X-Request-ID"); got != "" {
		t.Fatalf("关闭追踪时静态直写不应返回 X-Request-ID: got=%q", got)
	}
}

package rewrite

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
)

func runRewrite(t *testing.T, method string, cfg *listener.ListenCfg) string {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	ev := core.NewEvent(&listener.Listener{}, server)
	ev.EventWrite = func(ev *core.Event, _ []byte) error {
		ev.Conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_, err := ev.Conn.Write(ev.ResponseBytes())
		return err
	}
	ev.RR.Req = request.RequestInit(false)
	ev.RR.Req.Method = method
	ev.RR.Res = response.ResponseInit()

	done := make(chan string, 1)
	go func() {
		buf, _ := io.ReadAll(client)
		done <- string(buf)
	}()

	ReWriteEvent(cfg, ev)

	select {
	case got := <-done:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("redirect response never arrived")
		return ""
	}
}

func TestReWriteEventStatusCodesAndMethodDefaults(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		status     int
		wantStatus string
	}{
		{"default_get_is_302", "GET", 0, "HTTP/1.1 302 Found"},
		{"default_head_is_302", "HEAD", 0, "HTTP/1.1 302 Found"},
		{"default_post_is_307", "POST", 0, "HTTP/1.1 307 Temporary Redirect"},
		{"default_put_is_307", "PUT", 0, "HTTP/1.1 307 Temporary Redirect"},
		{"explicit_301", "GET", 301, "HTTP/1.1 301 Moved Permanently"},
		{"explicit_302", "POST", 302, "HTTP/1.1 302 Found"},
		{"explicit_307", "POST", 307, "HTTP/1.1 307 Temporary Redirect"},
		{"explicit_308", "POST", 308, "HTTP/1.1 308 Permanent Redirect"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := runRewrite(t, tc.method, &listener.ListenCfg{
				ReWrite:       "https://example.com/",
				ReWriteStatus: tc.status,
			})
			if !strings.HasPrefix(got, tc.wantStatus+"\r\n") {
				t.Fatalf("got status line from %q, want prefix %q", got, tc.wantStatus)
			}
			if !strings.Contains(got, "Location: https://example.com/") {
				t.Fatalf("missing Location header in %q", got)
			}
		})
	}
}

func TestReWriteFilterAlwaysPasses(t *testing.T) {
	if !ReWriteFilter(&listener.ListenCfg{}, nil) {
		t.Fatal("rewrite filter must always pass")
	}
}

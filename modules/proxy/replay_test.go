package proxy

import (
	"fast-https/config"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

type timeoutConn struct{ net.Conn }

func (timeoutConn) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }
func TestPostNotReplayed(t *testing.T) {
	for _, proto := range []string{"HTTP/1.0", "HTTP/1.1"} {
		for _, method := range []string{"POST", "PATCH", "GET"} {
			writes := 0
			var peers []string
			for i := 0; i < 2; i++ {
				a, b := net.Pipe()
				t.Cleanup(func() { a.Close(); b.Close() })
				addr := fmt.Sprintf("%s%c%d.test:8080", method, proto[len(proto)-1], i)
				peers = append(peers, addr)
				p := &Proxy{ProxyAddr: addr, ProxyType: int(config.PROXY_HTTP), ProxyConn: timeoutConn{a}, Close: a.Close, Write: func(data []byte) (int, error) { writes++; return len(data), nil }, Read: func([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }}
				upstreamPool().put(upstreamPoolKey(addr, p.ProxyType, p.ProxySSL), p)
			}
			ev := newProxyEvent(t)
			raw := fmt.Sprintf("%s / %s\r\nHost: example.test\r\n\r\n", method, proto)
			if err := ev.RR.Req.ParseHeader([]byte(raw)); err != request.RequestOk {
				t.Fatalf("%s %s rejected before proxy: %v", proto, method, err)
			}
			ProxyEvent(&listener.ListenCfg{Type: config.PROXY_HTTP, ProxyAddr: peers[0], ProxyPeers: peers}, ev)
			want := 1
			if method == "GET" {
				want = 2
			}
			if writes != want {
				t.Errorf("%s %s writes=%d want %d", proto, method, writes, want)
			}
		}
	}
}
func TestNoFallbackToDrained(t *testing.T) {
	file := filepath.Join(t.TempDir(), "drained.json")
	t.Setenv("FASTHTTPS_UPSTREAM_DRAIN_FILE", file)
	for _, raw := range []string{`{"addresses":["only.test:8080"]}`, `{bad`, `{}`} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		addr := "only.test:8080"
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		p := &Proxy{ProxyAddr: addr, ProxyConn: a, Close: a.Close, Write: func([]byte) (int, error) { t.Error("drained upstream used"); return 0, os.ErrDeadlineExceeded }}
		upstreamPool().put(upstreamPoolKey(addr, p.ProxyType, p.ProxySSL), p)
		ev := newProxyEvent(t)
		ev.RR.Req.Method = "GET"
		ev.RR.Req.Path = "/"
		ev.RR.Req.Protocol = "HTTP/1.1"
		ProxyEvent(&listener.ListenCfg{Type: config.PROXY_HTTP, ProxyAddr: addr}, ev)
	}
}

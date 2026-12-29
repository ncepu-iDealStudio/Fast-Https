package servicecmd

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"io"
	"net"
	"testing"
	"time"
)

// TestHandleListenEntersTCPProxyBranch 回归 Issue #47：
// 配置 listen "<port> tcp" 时，监听器构造出的 LisType 必须为 listener.LisTypeTCP(2)，
// 且 handleListen 能正常进入 ProxyEventTcp 完成双向 TCP 转发（不再因与 config.PROXY_TCP(3) 混用而跳过）。
func TestHandleListenEntersTCPProxyBranch(t *testing.T) {
	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upstreamLn.Close()

	go func() {
		conn, err := upstreamLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		_, _ = conn.Write([]byte("pong:" + string(buf)))
	}()

	origServers := config.Current().Servers
	t.Cleanup(func() { config.Current().Servers = origServers })
	config.Current().Servers = []config.Server{{
		Listen:     "19090 tcp",
		ServerName: "tcp.example",
		Path: []config.Path{{
			PathName:  "/",
			PathType:  config.PROXY_TCP,
			ProxyData: upstreamLn.Addr().String(),
		}},
	}}

	var listeners []*listener.Listener
	listener.SortByPort(&listeners)
	if len(listeners) != 1 {
		t.Fatalf("expected 1 listener, got %d", len(listeners))
	}
	if listeners[0].LisType != listener.LisTypeTCP {
		t.Fatalf("LisType = %d, want LisTypeTCP(%d)", listeners[0].LisType, listener.LisTypeTCP)
	}
	listeners[0].Cfg = []listener.ListenCfg{{
		Type:      config.PROXY_TCP,
		ProxyAddr: upstreamLn.Addr().String(),
	}}

	serverSide, clientSide := net.Pipe()
	defer clientSide.Close()

	ev := core.NewEvent(listeners[0], serverSide)
	done := make(chan bool, 1)
	go func() {
		done <- handleListen(ev)
	}()

	_ = clientSide.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := clientSide.Write([]byte("ping")); err != nil {
		t.Fatalf("client write: %v", err)
	}
	reply := make([]byte, 9)
	if _, err := io.ReadFull(clientSide, reply); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(reply) != "pong:ping" {
		t.Fatalf("got %q, want pong:ping", string(reply))
	}
	_ = clientSide.Close()

	select {
	case handled := <-done:
		if !handled {
			t.Fatal("handleListen returned false for TCP listener")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handleListen did not finish after client closed")
	}
}

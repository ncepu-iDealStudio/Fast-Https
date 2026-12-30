package core

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// TestRelayTunnelPropagatesHalfClose 验证客户端 CloseWrite 后，上游仍能完整发回响应。
func TestRelayTunnelPropagatesHalfClose(t *testing.T) {
	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamLn.Close()

	go func() {
		conn, err := upstreamLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// 上游一直读到客户端 EOF，再把收到的全部数据加前缀回写并关闭。
		req, err := io.ReadAll(conn)
		if err != nil {
			return
		}
		_, _ = conn.Write(append([]byte("reply:"), req...))
	}()

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()

	statsCh := make(chan TunnelStats, 1)
	go func() {
		clientConn, err := proxyLn.Accept()
		if err != nil {
			return
		}
		upConn, err := net.Dial("tcp", upstreamLn.Addr().String())
		if err != nil {
			_ = clientConn.Close()
			return
		}
		stats := RelayTunnel("test_half_close", clientConn, upConn, func() {
			_ = upConn.Close()
			_ = clientConn.Close()
		})
		statsCh <- stats
	}()

	client, err := net.Dial("tcp", proxyLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))

	if _, err := client.Write([]byte("hello-half-close")); err != nil {
		t.Fatal(err)
	}
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	got, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("read reply after half-close failed: %v", err)
	}
	if string(got) != "reply:hello-half-close" {
		t.Fatalf("got %q, want %q", string(got), "reply:hello-half-close")
	}

	select {
	case stats := <-statsCh:
		if stats.ClientToUpstream != int64(len("hello-half-close")) {
			t.Fatalf("ClientToUpstream = %d, want %d", stats.ClientToUpstream, len("hello-half-close"))
		}
		if stats.UpstreamToClient != int64(len("reply:hello-half-close")) {
			t.Fatalf("UpstreamToClient = %d, want %d", stats.UpstreamToClient, len("reply:hello-half-close"))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RelayTunnel did not finish after symmetric half-close")
	}
}

type errorReadConn struct {
	net.Conn
	readErr error
}

func (c *errorReadConn) Read(b []byte) (int, error) {
	return 0, c.readErr
}

// TestRelayTunnelAbortsPeerOnNonEOFError 验证一侧发生非 EOF 错误时，另一侧阻塞读会被立即打断退出。
func TestRelayTunnelAbortsPeerOnNonEOFError(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c2.Close()
	u1, u2 := net.Pipe()
	defer u2.Close()

	// upstream->client 方向立即返回非 EOF 错误，client->upstream 原本会阻塞在 c1.Read。
	badUpstream := &errorReadConn{Conn: u1, readErr: errors.New("injected reset")}

	done := make(chan struct{})
	go func() {
		defer close(done)
		RelayTunnel("test_abort", c1, badUpstream, func() {
			_ = u1.Close()
			_ = c1.Close()
		})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RelayTunnel hung waiting for peer goroutine on non-EOF error")
	}
}

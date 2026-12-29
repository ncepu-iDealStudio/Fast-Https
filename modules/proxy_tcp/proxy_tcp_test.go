package proxy_tcp

import (
	"context"
	"fast-https/core"
	"fast-https/runtime/listener"
	"net"
	"testing"
	"time"
)

func TestProxyEventTcpRespectsCanceledContextOnDial(t *testing.T) {
	// PRX-001: 上游不可达或 ctx 已取消时应快速退出并关闭客户端连接，不阻塞在 OS TCP 超时。
	c1, c2 := net.Pipe()
	defer c2.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ev := &core.Event{
		Conn:    c1,
		LisInfo: &listener.Listener{Ctx: ctx},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		ProxyEventTcp(ev, "192.0.2.1:80")
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ProxyEventTcp did not abort promptly on canceled context")
	}
}

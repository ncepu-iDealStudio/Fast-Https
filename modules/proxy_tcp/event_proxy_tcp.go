// Package proxy_tcp 把原始 TCP 连接转发到配置的上游。
package proxy_tcp

import (
	"context"
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"net"
	"time"
)

const defaultTCPDialTimeout = 5 * time.Second

func tcpDialTimeout() time.Duration {
	if d := config.Current().Proxy.UpstreamTimeoutDuration(); d > 0 {
		return d
	}
	return defaultTCPDialTimeout
}

// ProxyEventTcp 把原始 TCP 连接转发到配置的上游。
func ProxyEventTcp(ev *core.Event, proxyaddr string) {
	ctx := context.Background()
	if ev != nil && ev.LisInfo != nil && ev.LisInfo.Ctx != nil {
		ctx = ev.LisInfo.Ctx
	}
	dialer := &net.Dialer{Timeout: tcpDialTimeout()}
	conn2, err := dialer.DialContext(ctx, "tcp", proxyaddr)
	if err != nil {
		// 建连失败必须返回，否则下面 conn2 就是空指针解引用
		logging.PrintErr("Can't connect to "+proxyaddr, err.Error())
		if ev != nil {
			ev.Close()
		}
		return
	}

	core.RelayTunnel("tcp_proxy", ev.Conn, conn2, func() {
		_ = conn2.Close()
		ev.Close()
	})
}

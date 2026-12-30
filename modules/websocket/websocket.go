// Package websocket 升级 HTTP 连接并把 WebSocket 帧转发到上游。
package websocket

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/modules/proxy"
	"net"
)

func resolveUpstreamConn(ev *core.Event) (*proxy.Proxy, net.Conn, bool) {
	if ev == nil {
		return nil, nil, false
	}
	p, ok := (ev.RR.CircleData).(*proxy.Proxy)
	if !ok || p == nil || (p.ProxyConn == nil && p.ProxyTlsConn == nil) {
		return nil, nil, false
	}
	upstreamConn := p.ProxyConn
	if p.ProxyType == config.PROXY_HTTPS && p.ProxyTlsConn != nil {
		upstreamConn = p.ProxyTlsConn
	}
	return p, upstreamConn, true
}

// WebSocketHandler 接管升级后的 WebSocket 连接，通过共享双向隧道中继帧数据。
func WebSocketHandler(ev *core.Event) {
	p, upstreamConn, ok := resolveUpstreamConn(ev)
	if !ok {
		// 断言失败或上游连接未初始化时必须返回，否则下面就是空指针解引用
		logging.PrintErr("--proxy can not convert circle data to *Proxy")
		if ev != nil {
			ev.Close()
		}
		return
	}

	core.RelayTunnel("websocket", ev.Conn, upstreamConn, func() {
		if p.Close != nil {
			_ = p.Close()
		} else if upstreamConn != nil {
			_ = upstreamConn.Close()
		}
		ev.Close()
	})
}

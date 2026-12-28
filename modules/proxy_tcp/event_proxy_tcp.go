// Package proxy_tcp 把原始 TCP 连接转发到配置的上游。
package proxy_tcp

import (
	"context"
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"io"
	"net"
	"sync"
	"time"
)

const defaultTCPDialTimeout = 5 * time.Second

func tcpDialTimeout() time.Duration {
	if d := config.Current().Proxy.UpstreamTimeoutDuration(); d > 0 {
		return d
	}
	return defaultTCPDialTimeout
}

func writeFull(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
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
		ev.Close()
		return
	}
	var wg sync.WaitGroup
	defer func() {
		_ = conn2.Close()
		ev.Close()
		wg.Wait()
	}()

	// 双向共享同一份空闲状态：任意方向有数据都算活动。
	// 读循环只设 SetReadDeadline，避免单向流持续写出时被另一侧的统一 SetDeadline 误杀。
	idle := core.NewTunnelIdle()

	wg.Add(1)
	go func() {
		defer wg.Done()
		buffer := make([]byte, 4096)
		for {
			_ = ev.Conn.SetReadDeadline(idle.Deadline())
			n, err := ev.Conn.Read(buffer)
			if err != nil {
				if err == io.EOF {
					if cw, ok := conn2.(interface{ CloseWrite() error }); ok {
						_ = cw.CloseWrite()
					}
					break
				} else if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
					if idle.Expired() {
						logging.ConsoleLog.Debug().Msg("tcp_proxy: idle tunnel closed")
						ev.Close()
						_ = conn2.Close()
						return
					}
					continue
				} else {
					logging.PrintWarn("[1]tcp_proxy: Proxy read error ", err.Error())
					_ = conn2.Close()
					return
				}
			}
			idle.Touch()

			_ = conn2.SetWriteDeadline(time.Now().Add(config.Current().Limit.WriteTimeoutDuration()))
			err = writeFull(conn2, buffer[:n])
			if err != nil {
				if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
					ev.Close()
					_ = conn2.Close()
					return
				} else {
					_ = conn2.Close()
					logging.PrintWarn("tcp_proxy: Proxy Write error ", err.Error())
					break
				}
			}
		}
	}()

	buffer := make([]byte, 4096)
	for {

		_ = conn2.SetReadDeadline(idle.Deadline())
		n, err := conn2.Read(buffer)
		if err != nil {
			if err == io.EOF {
				break
			} else if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
				if idle.Expired() {
					logging.ConsoleLog.Debug().Msg("tcp_proxy: idle tunnel closed")
					ev.Close()
					_ = conn2.Close()
					return
				}
				continue
			} else {
				logging.PrintWarn("tcp_proxy: Proxy read error ", err.Error())
				_ = conn2.Close()
				return
			}

		}
		idle.Touch()

		_ = ev.Conn.SetWriteDeadline(time.Now().Add(config.Current().Limit.WriteTimeoutDuration()))
		err = writeFull(ev.Conn, buffer[:n])
		if err != nil {

			if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
				_ = conn2.Close()
				return
			} else {
				logging.PrintWarn("tcp_proxy: Proxy Write error ", err.Error())
				_ = conn2.Close()
				break
			}
		}
	}
}

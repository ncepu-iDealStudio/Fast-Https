package core

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"fast-https/config"
	"fast-https/infra/logging"
)

const tunnelBufferSize = 32 * 1024

var tunnelBufferPool = sync.Pool{
	New: func() any {
		buf := make([]byte, tunnelBufferSize)
		return &buf
	},
}

// TunnelIdle 跟踪一条双向隧道（websocket / tcp proxy）的最后活动时间。
//
// 两条转发协程共享同一个实例：任意方向读到数据都会 Touch。某次读超时后
// 用 Expired 判断是「真的空闲」还是「另一个方向仍在传数据」——后者只重新
// 挂 deadline，不关闭连接。timeout 为 0 表示不启用空闲断开。
type TunnelIdle struct {
	timeout time.Duration
	last    atomic.Int64
}

// NewTunnelIdle 按当前配置创建空闲跟踪器；0 表示不启用。
func NewTunnelIdle() *TunnelIdle {
	t := &TunnelIdle{timeout: config.Current().Proxy.TunnelIdleTimeoutDuration()}
	t.Touch()
	return t
}

// Enabled 报告是否配置了空闲断开。
func (t *TunnelIdle) Enabled() bool { return t != nil && t.timeout > 0 }

// Touch 记录一次任意方向的数据活动。
func (t *TunnelIdle) Touch() {
	if t != nil {
		t.last.Store(time.Now().UnixNano())
	}
}

// Deadline 返回本次读应设置的 deadline；未启用时返回零值（不设 deadline）。
func (t *TunnelIdle) Deadline() time.Time {
	if !t.Enabled() {
		return time.Time{}
	}
	return time.Now().Add(t.timeout)
}

// Expired 报告自最后一次活动起是否已超过空闲上限。
func (t *TunnelIdle) Expired() bool {
	if !t.Enabled() {
		return false
	}
	return time.Since(time.Unix(0, t.last.Load())) >= t.timeout
}

// TunnelStats 记录单条双向隧道的转发字节数与持续时长。
type TunnelStats struct {
	ClientToUpstream int64
	UpstreamToClient int64
	Duration         time.Duration
}

type closeWriter interface {
	CloseWrite() error
}

// WriteFull 循环写完整个切片，避免底层连接短写导致隧道帧数据丢失。
func WriteFull(w io.Writer, data []byte) error {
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

// RelayTunnel 在 clientConn 与 upstreamConn 之间执行全双工数据转发。
//
// 行为契约：
//   - 使用 32 KiB 池化缓冲减少系统调用与内存分配；
//   - 任一方向收到 io.EOF 时，若对端支持 CloseWrite 则传播半关闭并等待反向通道收尾；
//     若对端不支持半关闭（如 net.Pipe / TLS 连接）则主动中止两端防止反向永久阻塞；
//   - 任一方向遇到非 EOF 错误或共享空闲超时，立即打断两端阻塞读写并关闭连接，
//     避免另一方向协程与 FD 泄漏。
func RelayTunnel(tag string, clientConn, upstreamConn net.Conn, closeBoth func()) TunnelStats {
	start := time.Now()
	idle := NewTunnelIdle()

	var aborted atomic.Bool
	var abortOnce sync.Once
	abort := func() {
		abortOnce.Do(func() {
			aborted.Store(true)
			now := time.Now()
			if clientConn != nil {
				_ = clientConn.SetDeadline(now)
			}
			if upstreamConn != nil {
				_ = upstreamConn.SetDeadline(now)
			}
			if closeBoth != nil {
				closeBoth()
			}
		})
	}
	defer abort()

	var c2u, u2c int64
	var wg sync.WaitGroup
	wg.Add(2)

	relayOne := func(src, dst net.Conn, dir string, counter *int64) {
		defer wg.Done()
		bufPtr := tunnelBufferPool.Get().(*[]byte)
		defer tunnelBufferPool.Put(bufPtr)
		buf := *bufPtr

		for {
			if err := src.SetReadDeadline(idle.Deadline()); err != nil {
				if !aborted.Load() {
					logging.ConsoleLog.Debug().Err(err).Str("tunnel", tag).Str("dir", dir).Msg("set read deadline failed")
				}
				abort()
				return
			}
			n, err := src.Read(buf)
			if n > 0 {
				idle.Touch()
				writeTimeout := config.Current().Limit.WriteTimeoutDuration()
				if writeTimeout > 0 {
					if wdlErr := dst.SetWriteDeadline(time.Now().Add(writeTimeout)); wdlErr != nil {
						if !aborted.Load() {
							logging.ConsoleLog.Debug().Err(wdlErr).Str("tunnel", tag).Str("dir", dir).Msg("set write deadline failed")
						}
						abort()
						return
					}
				}
				if werr := WriteFull(dst, buf[:n]); werr != nil {
					if !aborted.Load() && !errors.Is(werr, net.ErrClosed) {
						logging.PrintWarn(tag+": proxy write error ", werr.Error())
					}
					abort()
					return
				}
				*counter += int64(n)
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if cw, ok := dst.(closeWriter); ok {
						if cwErr := cw.CloseWrite(); cwErr != nil {
							abort()
						}
					} else {
						abort()
					}
					return
				}
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() {
					if idle.Expired() {
						logging.ConsoleLog.Debug().Str("tunnel", tag).Msg("idle tunnel closed")
						abort()
						return
					}
					continue
				}
				if !aborted.Load() && !errors.Is(err, net.ErrClosed) {
					logging.PrintWarn(tag+": proxy read error ", err.Error())
				}
				abort()
				return
			}
		}
	}

	go relayOne(clientConn, upstreamConn, "client->upstream", &c2u)
	go relayOne(upstreamConn, clientConn, "upstream->client", &u2c)

	wg.Wait()

	stats := TunnelStats{
		ClientToUpstream: c2u,
		UpstreamToClient: u2c,
		Duration:         time.Since(start),
	}
	logging.ConsoleLog.Debug().
		Str("tunnel", tag).
		Int64("bytes_in", stats.ClientToUpstream).
		Int64("bytes_out", stats.UpstreamToClient).
		Dur("duration", stats.Duration).
		Msg("tunnel closed")
	return stats
}

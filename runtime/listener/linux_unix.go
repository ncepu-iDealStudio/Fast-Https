//go:build linux && amd64

package listener

import (
	"fast-https/infra/logging"
	"syscall"

	"golang.org/x/sys/unix"
)

var ReuseCallBack func(network, address string, c syscall.RawConn) error

func init() {
	ReuseCallBack = func(_, addr string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) {
			if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
				logging.ConsoleLog.Warn().Err(err).Str("addr", addr).Msg("listener: failed to set SO_REUSEADDR")
			}
			if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, unix.SO_REUSEPORT, 1); err != nil {
				logging.ConsoleLog.Warn().Err(err).Str("addr", addr).Msg("listener: failed to set SO_REUSEPORT; degrading gracefully")
			}
		})
	}

}

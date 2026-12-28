//go:build windows

package procctl

import (
	"errors"

	"golang.org/x/sys/windows"
)

// 259 即 STILL_ACTIVE，进程已退出但 PID 尚未回收时也能区分出来。
const stillActive = 259

// Running 判断 pid 对应的进程是否真的还在跑。
// 只调 OpenProcess 是不够的：进程退出后只要还有别的进程持有它的句柄
// （例如托盘拉起的子进程），PID 就仍然可以被 OpenProcess 打开，
// 于是 stop 会以为服务还在、白等到超时。这里再查一次退出码。
// 遇到 ERROR_ACCESS_DENIED 说明进程由更高权限账户运行（与 Unix EPERM 语义一致），
// 必须判为存活，绝不能误判为死进程而删除活跃 PID 文件。
func Running(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(handle)

	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return false
	}
	return code == stillActive
}

func processImagePath(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

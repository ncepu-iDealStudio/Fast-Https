//go:build windows

package view

import (
	"os/exec"
	"syscall"
)

// Windows 进程创建标志：让服务进程彻底脱离桌面端。
//
// CREATE_NEW_PROCESS_GROUP (0x00000200)：独立进程组，Ctrl 事件不会波及
// CREATE_NO_WINDOW         (0x08000000)：不分配控制台窗口
// DETACHED_PROCESS         (0x00000008)：不继承父进程控制台
//
// Monitor 和 Server 启动命令共用此设置。Server 的后台守护由 CLI 负责。
const (
	createNewProcessGroup = 0x00000200
	createNoWindow        = 0x08000000
	detachedProcess       = 0x00000008
)

func setDetached(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags = createNewProcessGroup | createNoWindow | detachedProcess
	cmd.SysProcAttr.HideWindow = true
}

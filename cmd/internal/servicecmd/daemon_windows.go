//go:build windows

package servicecmd

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"fast-https/infra/logging"
	"golang.org/x/sys/windows"
)

const (
	daemonEnv      = "FASTHTTPS_DAEMON"
	daemonReadyEnv = "FASTHTTPS_DAEMON_READY_HANDLE"
	daemonStopEnv  = "FASTHTTPS_DAEMON_STOP_HANDLE"
)

var (
	daemonReady      windows.Handle
	daemonSupervisor *os.Process
)

// Daemonize 只重新执行本应用。启动器等待首个 Server 就绪，守护进程
// 等待其实际子进程退出。Server 不继承停止事件，不能阻塞 stop。
func Daemonize() (pid int, isParent bool, err error) {
	role := os.Getenv(daemonEnv)
	if role == "1" {
		logging.SetConsoleEcho(false)
		daemonReady, err = inheritedEvent(daemonReadyEnv)
		return 0, err != nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, true, err
	}
	spawn := func(role string, ready, stop windows.Handle, output *os.File) (*os.Process, error) {
		command := exec.Command(exe, os.Args[1:]...)
		command.Env = append(os.Environ(), daemonEnv+"="+role,
			fmt.Sprintf("%s=%d", daemonReadyEnv, ready), fmt.Sprintf("%s=%d", daemonStopEnv, stop))
		handles := []syscall.Handle{syscall.Handle(ready)}
		if stop != 0 {
			handles = append(handles, syscall.Handle(stop))
		}
		command.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags:              windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
			AdditionalInheritedHandles: handles,
		}
		if output != nil {
			command.Stdout, command.Stderr = output, output
		}
		if err := command.Start(); err != nil {
			return nil, err
		}
		return command.Process, nil
	}

	if role == "supervisor" {
		stop, err := inheritedEvent(daemonStopEnv)
		if err != nil {
			return 0, true, err
		}
		defer windows.CloseHandle(stop)
		ready, err := inheritedEvent(daemonReadyEnv)
		if err != nil {
			return 0, true, err
		}
		return 0, true, supervise(stop, ready, func(event windows.Handle) (*os.Process, error) {
			return spawn("1", event, 0, os.Stdout)
		})
	}

	base, err := stopEventBaseName()
	if err != nil {
		return 0, true, err
	}
	stop, err := newEventWithFallback(base)
	if err != nil {
		return 0, true, fmt.Errorf("cannot acquire server supervision: %w", err)
	}
	defer windows.CloseHandle(stop)
	ready, err := newEvent(nil)
	if err != nil {
		return 0, true, err
	}
	logFile, err := OpenDaemonLog()
	if err != nil {
		logging.ConsoleLog.Warn().Msgf("open %s failed: %v", DaemonLogPath(), err)
	} else {
		defer logFile.Close()
	}
	daemonSupervisor, err = spawn("supervisor", ready, stop, logFile)
	if err != nil {
		windows.CloseHandle(ready)
		return 0, true, err
	}
	daemonReady = ready
	return daemonSupervisor.Pid, true, nil
}

func inheritedEvent(key string) (windows.Handle, error) {
	n, err := strconv.ParseUint(os.Getenv(key), 10, strconv.IntSize)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("missing inherited event %s", key)
	}
	return windows.Handle(n), nil
}

// NotifyDaemonReady 仅在 Server 完成监听后触发。
func NotifyDaemonReady() {
	if daemonReady != 0 {
		if err := windows.SetEvent(daemonReady); err != nil {
			logging.ConsoleLog.Warn().Msgf("daemon ready: %v", err)
		}
		windows.CloseHandle(daemonReady)
		daemonReady = 0
	}
}

func WaitDaemonStarted(pid int, timeout time.Duration) error {
	defer windows.CloseHandle(daemonReady)
	defer daemonSupervisor.Release()
	result, err := waitEventOrExit(daemonReady, daemonSupervisor, uint32(timeout.Milliseconds()))
	if err != nil {
		return err
	}
	switch result {
	case windows.WAIT_OBJECT_0:
		return nil
	case uint32(windows.WAIT_TIMEOUT):
		logging.ConsoleLog.Warn().Msgf("fast-https (supervisor %d) did not report ready in %s, check %s",
			pid, timeout, DaemonLogPath())
		return nil
	default:
		return fmt.Errorf("fast-https failed to start (supervisor %d exited), see %s:\n%s",
			pid, DaemonLogPath(), TailFile(DaemonLogPath(), 20))
	}
}

// 前台实例和旧版本仍按 PID 停止。
func SignalStopProcess(process *os.Process) error { return process.Kill() }

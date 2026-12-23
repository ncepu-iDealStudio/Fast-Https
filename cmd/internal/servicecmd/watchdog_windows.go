//go:build windows

package servicecmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"fast-https/cmd/internal/procctl"
	"fast-https/config"
	"golang.org/x/sys/windows"
)

const (
	restartDelay  = 2 * time.Second
	restartWindow = time.Minute
	restartLimit  = 3
)

// 同一目录即同一组 PID、配置和控制命令。按目录标识命名，避免盘符
// 大小写、短路径和目录联接导致另一个 stop 找不到正在等待的守护进程。
func stopEventName() (*uint16, error) {
	dir, err := os.Open(filepath.Dir(config.PID_FILE))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &info); err != nil {
		return nil, err
	}
	return windows.UTF16PtrFromString(fmt.Sprintf("Global\\FastHttps.Stop.%08x.%08x%08x",
		info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow))
}

func newEvent(name *uint16) (windows.Handle, error) {
	sa := windows.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(sa))
	h, err := windows.CreateEvent(&sa, 1, 0, name)
	if err != nil && h != 0 { // ERROR_ALREADY_EXISTS 也会返回一个有效句柄。
		windows.CloseHandle(h)
		return 0, err
	}
	return h, err
}

// StopSupervised 不依赖可被改写或复用的 PID。先发送停止意图，再等
// 守护进程释放事件，确保紧接着的 start 不会与上一轮并行。
func StopSupervised() (bool, error) {
	name, err := stopEventName()
	if err != nil {
		return false, err
	}
	deadline := time.Now().Add(7 * time.Second)
	signaled := false
	for {
		h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return signaled, nil
		}
		if err != nil {
			return signaled, err
		}
		if !signaled {
			err = windows.SetEvent(h)
		}
		windows.CloseHandle(h)
		if err != nil {
			return true, err
		}
		signaled = true
		if time.Now().After(deadline) {
			return true, errors.New("timed out waiting for server supervisor to stop")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitEventOrExit(event windows.Handle, p *os.Process, timeout uint32) (uint32, error) {
	var result uint32
	var waitErr error
	err := p.WithHandle(func(handle uintptr) {
		result, waitErr = windows.WaitForMultipleObjects([]windows.Handle{event, windows.Handle(handle)}, false, timeout)
	})
	return result, errors.Join(err, waitErr)
}

type restartHistory []time.Time

func (history *restartHistory) allow(now time.Time) bool {
	for len(*history) > 0 && now.Sub((*history)[0]) >= restartWindow {
		*history = (*history)[1:]
	}
	if len(*history) >= restartLimit {
		return false
	}
	*history = append(*history, now)
	return true
}

func supervise(stop, ready windows.Handle, start func(windows.Handle) (*os.Process, error)) error {
	var history restartHistory
	for {
		restart, err := watchServer(stop, ready, start)
		windows.CloseHandle(ready)
		if err != nil || !restart {
			return err
		}
		if !history.allow(time.Now()) {
			return fmt.Errorf("watchdog: restart limit reached (%d in %s), manual start required", restartLimit, restartWindow)
		}
		fmt.Fprintf(os.Stderr, "watchdog: restarting in %s (%d/%d)\n", restartDelay, len(history), restartLimit)
		result, err := windows.WaitForSingleObject(stop, uint32(restartDelay.Milliseconds()))
		if err != nil || result == windows.WAIT_OBJECT_0 {
			return err
		}
		// 每次尝试都有独立的就绪事件，启动期间失败不能沿用上一轮成功记录。
		ready, err = newEvent(nil)
		if err != nil {
			return err
		}
	}
}

func watchServer(stop, ready windows.Handle, start func(windows.Handle) (*os.Process, error)) (bool, error) {
	if result, err := windows.WaitForSingleObject(stop, 0); err != nil || result == windows.WAIT_OBJECT_0 {
		return false, err
	}
	p, err := start(ready)
	if err != nil {
		return false, err
	}
	result, err := waitEventOrExit(stop, p, windows.INFINITE)
	if err != nil {
		return false, err
	}
	stopped := result == windows.WAIT_OBJECT_0
	if stopped {
		if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return false, err
		}
	}
	state, err := p.Wait()
	if err != nil {
		return false, err
	}
	if pid, err := procctl.ReadPid(config.PID_FILE); err == nil && pid == p.Pid {
		_ = os.Remove(config.PID_FILE)
	}
	if stopped || state.Success() {
		return false, nil
	}
	result, err = windows.WaitForSingleObject(ready, 0)
	if err != nil {
		return false, err
	}
	if result != windows.WAIT_OBJECT_0 {
		return false, fmt.Errorf("watchdog: server %d failed before ready (%s)", p.Pid, state)
	}
	fmt.Fprintf(os.Stderr, "watchdog: server %d exited unexpectedly (%s)\n", p.Pid, state)
	return true, nil
}

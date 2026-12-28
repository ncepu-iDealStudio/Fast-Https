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
func stopEventBaseName() (string, error) {
	dir, err := os.Open(filepath.Dir(config.PID_FILE))
	if err != nil {
		return "", err
	}
	defer dir.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("FastHttps.Stop.%08x.%08x%08x",
		info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func stopEventName() (*uint16, error) {
	base, err := stopEventBaseName()
	if err != nil {
		return nil, err
	}
	return windows.UTF16PtrFromString("Global\\" + base)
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

// newEventWithFallback 优先使用 Global\，普通用户无 SeCreateGlobalPrivilege 时降级到 Local\。
func newEventWithFallback(base string) (windows.Handle, error) {
	gName, err := windows.UTF16PtrFromString("Global\\" + base)
	if err != nil {
		return 0, err
	}
	h, err := newEvent(gName)
	if err == nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return h, err
	}
	lName, err := windows.UTF16PtrFromString("Local\\" + base)
	if err != nil {
		return 0, err
	}
	return newEvent(lName)
}

// StopSupervised 不依赖可被改写或复用的 PID。先发送停止意图，再等
// 守护进程释放事件，确保紧接着的 start 不会与上一轮并行。
func StopSupervised() (bool, error) {
	base, err := stopEventBaseName()
	if err != nil {
		return false, err
	}
	gName, err := windows.UTF16PtrFromString("Global\\" + base)
	if err != nil {
		return false, err
	}
	lName, err := windows.UTF16PtrFromString("Local\\" + base)
	if err != nil {
		return false, err
	}
	names := []*uint16{gName, lName}
	deadline := time.Now().Add(7 * time.Second)
	signaled := false
	for {
		var h windows.Handle
		var openErr error
		for _, candidate := range names {
			h, openErr = windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, candidate)
			if openErr == nil {
				break
			}
			if !errors.Is(openErr, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(openErr, windows.ERROR_ACCESS_DENIED) {
				return signaled, openErr
			}
		}
		if h == 0 {
			return signaled, nil
		}
		if !signaled {
			openErr = windows.SetEvent(h)
		}
		windows.CloseHandle(h)
		if openErr != nil {
			return true, openErr
		}
		signaled = true
		if time.Now().After(deadline) {
			return true, errors.New("timed out waiting for server supervisor to stop")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitEventOrExit(event windows.Handle, p *os.Process, timeout uint32, extra ...windows.Handle) (uint32, error) {
	var result uint32
	var waitErr error
	err := p.WithHandle(func(handle uintptr) {
		handles := append([]windows.Handle{event, windows.Handle(handle)}, extra...)
		result, waitErr = windows.WaitForMultipleObjects(handles, false, timeout)
	})
	return result, errors.Join(err, waitErr)
}

// 每个子进程独立的请求事件。只接受针对当前 PID 和创建时间的请求，
// 守护进程不读取命令和目标 PID，始终只操作自己持有句柄的子进程。
func hangRequestEvent(p *os.Process) (windows.Handle, error) {
	var created, exit, kernel, user windows.Filetime
	var queryErr error
	err := p.WithHandle(func(handle uintptr) {
		queryErr = windows.GetProcessTimes(windows.Handle(handle), &created, &exit, &kernel, &user)
	})
	if err != nil || queryErr != nil {
		return 0, errors.Join(err, queryErr)
	}
	return newEventWithFallback(fmt.Sprintf("FastHttps.Hang.%d:%d", p.Pid, created.Nanoseconds()))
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
		restart, err := history.watchServer(stop, ready, start)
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

func (history restartHistory) watchServer(stop, ready windows.Handle, start func(windows.Handle) (*os.Process, error)) (bool, error) {
	if result, err := windows.WaitForSingleObject(stop, 0); err != nil || result == windows.WAIT_OBJECT_0 {
		return false, err
	}
	p, err := start(ready)
	if err != nil {
		return false, err
	}
	// 就绪前不提供卡死重启入口。停止事件排在首位，优先于重启请求。
	result, err := waitEventOrExit(stop, p, windows.INFINITE, ready)
	// 崩溃重启次数已用完时，必须先等到有额度再开放请求。不能杀掉
	// 仍在运行的进程后才发现本轮无法启动替代实例。
	if err == nil && result == windows.WAIT_OBJECT_0+2 && len(history) >= restartLimit {
		if left := time.Until(history[0].Add(restartWindow)); left > 0 {
			result, err = waitEventOrExit(stop, p, uint32(left.Milliseconds()+1))
			if result == uint32(windows.WAIT_TIMEOUT) {
				result = windows.WAIT_OBJECT_0 + 2
			}
		}
	}
	if err == nil && result == windows.WAIT_OBJECT_0+2 {
		var events []windows.Handle
		if request, eventErr := hangRequestEvent(p); eventErr == nil {
			defer windows.CloseHandle(request)
			events = append(events, request)
		} else {
			fmt.Fprintf(os.Stderr, "watchdog: hang recovery unavailable: %v\n", eventErr)
		}
		result, err = waitEventOrExit(stop, p, windows.INFINITE, events...)
	}
	if err != nil {
		return false, err
	}
	stopped := result == windows.WAIT_OBJECT_0
	requested := result == windows.WAIT_OBJECT_0+2
	if stopped || requested {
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
	if requested {
		fmt.Fprintf(os.Stderr, "watchdog: hang restart requested for server %d\n", p.Pid)
	} else {
		fmt.Fprintf(os.Stderr, "watchdog: server %d exited unexpectedly (%s)\n", p.Pid, state)
	}
	return true, nil
}

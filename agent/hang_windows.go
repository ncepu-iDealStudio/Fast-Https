//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// 只向已经就绪的本目录守护进程发送事件，不按外部文件中的 PID 杀进程。
func openHangEvent(instance string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString("Global\\FastHttps.Hang." + instance)
	if err != nil {
		return 0, err
	}
	return windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
}

func resolveWindowsPidFile(cfg Config) string {
	if v := strings.TrimSpace(cfg.PidFile); v != "" {
		return v
	}
	if _, err := os.Stat("fast-https.pid"); err == nil {
		return "fast-https.pid"
	}
	if dir := filepath.Dir(strings.TrimSpace(cfg.FastHTTPSBin)); dir != "" && dir != "." {
		candidate := filepath.Join(dir, "fast-https.pid")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "fast-https.pid"
}

func currentManager(ctx context.Context, cfg Config, pid int) ManagerStatus {
	if !cfg.AutoRestartHang {
		return ManagerStatus{Scope: cfg.ManagerScope}
	}
	m := ManagerStatus{Scope: "windows"}
	var record struct{ PID int }
	raw, err := os.ReadFile(resolveWindowsPidFile(cfg))
	if ctx.Err() != nil || err != nil || json.Unmarshal(raw, &record) != nil || record.PID != pid || pid <= 0 || uint64(pid) > 1<<32-1 {
		return m
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return m
	}
	defer windows.CloseHandle(h)
	var created, exit, kernel, user windows.Filetime
	var code uint32
	if windows.GetProcessTimes(h, &created, &exit, &kernel, &user) != nil || windows.GetExitCodeProcess(h, &code) != nil || code != 259 {
		return m
	}
	bin, err := exec.LookPath(cfg.FastHTTPSBin)
	if err != nil {
		return m
	}
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return m
	}
	actual, err := os.Stat(windows.UTF16ToString(buf[:n]))
	want, statErr := os.Stat(bin)
	if err != nil || statErr != nil || !os.SameFile(actual, want) {
		return m
	}
	instance := fmt.Sprintf("%d:%d", pid, created.Nanoseconds())
	event, err := openHangEvent(instance)
	if err != nil {
		return m
	}
	windows.CloseHandle(event)
	return ManagerStatus{Scope: "windows", Available: true, Active: "active", Sub: "running", Result: "success", PID: pid, Instance: instance}
}

func requestHangRestart(ctx context.Context, m ManagerStatus) error {
	if m.Scope != "windows" || !m.Available || m.Instance == "" {
		return errors.New("watchdog unavailable")
	}
	h, err := openHangEvent(m.Instance)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := ctx.Err(); err != nil {
		return err
	}
	return windows.SetEvent(h)
}

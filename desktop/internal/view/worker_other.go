//go:build !windows

package view

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"strings"
)

func processStamp(pid int, path string) (string, error) {
	base := fmt.Sprintf("/proc/%d/", pid)
	exe, err := os.Readlink(base + "exe")
	if err != nil || exe != path {
		return "", fmt.Errorf("process identity unavailable")
	}
	data, err := os.ReadFile(base + "stat")
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data)[strings.LastIndex(string(data), ")")+1:])
	if len(fields) < 20 {
		return "", fmt.Errorf("process identity unavailable")
	}
	return fields[19], nil
}
func lockSession(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

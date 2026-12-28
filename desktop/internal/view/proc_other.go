//go:build !windows

package view

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type ProcessInfo struct {
	Pid  uint32
	Path string
}

func processPresent(pid int) bool {
	return pid > 0 && unix.Kill(pid, 0) != unix.ESRCH
}

func processImagePath(pid uint32) string {
	path, _ := os.Readlink(filepath.Join("/proc", strconv.FormatUint(uint64(pid), 10), "exe"))
	return strings.TrimSuffix(path, " (deleted)")
}

func GetProcessesByName(name string) []ProcessInfo {
	var result []ProcessInfo
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, e := strconv.Atoi(d.Name())
		if e != nil || pid <= 0 {
			continue
		}
		path, e := os.Readlink(filepath.Join("/proc", d.Name(), "exe"))
		if e == nil && filepath.Base(path) == name {
			result = append(result, ProcessInfo{uint32(pid), path})
		}
	}
	return result
}

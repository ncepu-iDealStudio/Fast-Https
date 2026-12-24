package main

import (
	"encoding/binary"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// Linux /proc/PID/stat 使用 USER_HZ。读内核提供的 AT_CLKTCK，避免假设其为 100。
var clockTicks = func() float64 {
	b, _ := os.ReadFile("/proc/self/auxv")
	const word = strconv.IntSize / 8
	read := func(b []byte) uint64 {
		if word == 4 {
			return uint64(binary.NativeEndian.Uint32(b))
		}
		return binary.NativeEndian.Uint64(b)
	}
	for len(b) >= 2*word {
		if read(b) == 17 {
			if v := read(b[word:]); v > 0 {
				return float64(v)
			}
		}
		b = b[2*word:]
	}
	return 100
}()

func readSystem() (cpuTimes, *Capacity) {
	stat, _ := os.ReadFile("/proc/stat")
	mem, _ := os.ReadFile("/proc/meminfo")
	return linuxCPU(string(stat)), linuxMemory(string(mem))
}
func readVolume(path string) (uint64, *Capacity) {
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Stat(path, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || unix.Statfs(path, &fs) != nil {
		return 0, nil
	}
	unit := fs.Frsize
	if unit <= 0 {
		unit = fs.Bsize
	}
	if unit <= 0 {
		return 0, nil
	}
	return uint64(st.Dev), capacity(fs.Blocks*uint64(unit), fs.Bavail*uint64(unit))
}

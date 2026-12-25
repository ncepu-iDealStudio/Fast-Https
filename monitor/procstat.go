package main

import (
	"strconv"
	"strings"
)

func linuxCPU(text string) cpuTimes {
	line, _, _ := strings.Cut(text, "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTimes{}
	}
	var c cpuTimes
	// guest 与 guest_nice 已包含在 user、nice 中。iowait 与 idle 一并排除。
	for i, v := range fields[1:min(9, len(fields))] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return cpuTimes{}
		}
		c.Total += n
		if i == 3 || i == 4 {
			c.Idle += n
		}
	}
	return c
}
func linuxMemory(text string) *Capacity {
	var total, available *uint64
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "kB" || (f[0] != "MemTotal:" && f[0] != "MemAvailable:") {
			continue
		}
		v, err := strconv.ParseUint(f[1], 10, 54)
		if err != nil {
			return nil
		}
		if f[0] == "MemTotal:" {
			total = ptr(v * 1024)
		} else {
			available = ptr(v * 1024)
		}
	}
	if total == nil || available == nil {
		return nil
	}
	return capacity(*total, *available)
}

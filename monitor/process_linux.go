package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func observeProcess(pid int) (ProcessSample, error) {
	var p ProcessSample
	if pid <= 0 {
		return p, fmt.Errorf("invalid pid")
	}
	// 打开目录后相对它读取，PID 复用时不会跨到另一个 /proc 目录。
	root, err := os.OpenRoot("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return p, err
	}
	defer root.Close()
	raw, err := root.ReadFile("stat")
	if err != nil {
		return p, err
	}
	// comm 可包含右括号，最后一个右括号后从第 3 列 state 开始。
	end := strings.LastIndexByte(string(raw), ')')
	fields := strings.Fields(string(raw[end+1:]))
	if end < 0 || len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return p, fmt.Errorf("invalid process state")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return p, err
	}
	p = ProcessSample{State: "alive", PID: pid, Identity: fmt.Sprintf("%d:%d", pid, start)}
	user, e1 := strconv.ParseUint(fields[11], 10, 64)
	kernel, e2 := strconv.ParseUint(fields[12], 10, 64)
	if e1 == nil && e2 == nil && clockTicks > 0 {
		p.cpuSeconds = ptr((float64(user) + float64(kernel)) / clockTicks)
	}
	status, err := root.ReadFile("status")
	if err != nil {
		return p, nil
	}
	for _, line := range strings.Split(string(status), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) == 3 && f[2] == "kB" {
			if n, err := strconv.ParseUint(f[1], 10, 54); err == nil {
				size := n * 1024
				p.MemoryBytes = &size
				p.Source = "linux_vm_rss"
			}
		}
		break
	}
	return p, nil
}

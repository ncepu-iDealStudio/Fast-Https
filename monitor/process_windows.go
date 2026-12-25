package main

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var processMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// PROCESS_MEMORY_COUNTERS uses SIZE_T for all fields after PageFaultCount.
type memoryCounters struct {
	Size, Faults               uint32
	PeakWorkingSet, WorkingSet uintptr
	QuotasAndPagefile          [6]uintptr
}

func observeProcess(pid int) (ProcessSample, error) {
	var p ProcessSample
	if pid <= 0 || uint64(pid) > 1<<32-1 {
		return p, fmt.Errorf("invalid pid")
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return p, err
	}
	defer windows.CloseHandle(h)
	var created, exit, kernel, user windows.Filetime
	if err = windows.GetProcessTimes(h, &created, &exit, &kernel, &user); err != nil {
		return p, err
	}
	p = ProcessSample{State: "alive", PID: pid, Identity: fmt.Sprintf("%d:%d", pid, created.Nanoseconds())}
	p.cpuSeconds = ptr((float64(ticks(user)) + float64(ticks(kernel))) / 1e7)
	var m memoryCounters
	m.Size = uint32(unsafe.Sizeof(m))
	if processMemoryInfo.Find() == nil {
		if ok, _, _ := processMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.Size)); ok != 0 {
			size := uint64(m.WorkingSet)
			p.MemoryBytes = &size
			p.Source = "windows_working_set"
		}
	}
	var code uint32
	if err = windows.GetExitCodeProcess(h, &code); err != nil {
		return ProcessSample{}, err
	}
	if code != stillActive {
		return ProcessSample{}, fmt.Errorf("process exited")
	}
	return p, nil
}

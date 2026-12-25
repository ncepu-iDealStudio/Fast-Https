package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32Resources = windows.NewLazySystemDLL("kernel32.dll")
	getSystemTimes    = kernel32Resources.NewProc("GetSystemTimes")
	memoryStatus      = kernel32Resources.NewProc("GlobalMemoryStatusEx")
)

func ticks(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }

func readSystem() (cpuTimes, *Capacity) {
	var idle, kernel, user windows.Filetime
	var cpu cpuTimes
	if ok, _, _ := getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok != 0 {
		// GetSystemTimes 的 kernel 时间已包含 idle。
		cpu = cpuTimes{ticks(kernel) + ticks(user), ticks(idle)}
	}
	var m struct {
		Length, Load     uint32
		Total, Available uint64
		Other            [5]uint64
	}
	m.Length = uint32(unsafe.Sizeof(m))
	if ok, _, _ := memoryStatus.Call(uintptr(unsafe.Pointer(&m))); ok == 0 {
		return cpu, nil
	}
	return cpu, capacity(m.Total, m.Available)
}

func readVolume(path string) (uint64, *Capacity) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return 0, nil
	}
	p, err := windows.UTF16PtrFromString(path)
	var free, total uint64
	if err != nil || windows.GetDiskFreeSpaceEx(p, &free, &total, nil) != nil {
		return 0, nil
	}
	return uint64(info.VolumeSerialNumber), capacity(total, free)
}

package main

import "golang.org/x/sys/windows"

func historyFreeBytes(dir string) (uint64, bool) {
	path, err := windows.UTF16PtrFromString(dir)
	var free uint64
	if err != nil || windows.GetDiskFreeSpaceEx(path, &free, nil, nil) != nil {
		return 0, false
	}
	return free, true
}

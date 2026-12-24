package main

import "golang.org/x/sys/unix"

func historyFreeBytes(dir string) (uint64, bool) {
	var fs unix.Statfs_t
	if unix.Statfs(dir, &fs) != nil {
		return 0, false
	}
	unit := fs.Frsize
	if unit <= 0 {
		unit = fs.Bsize
	}
	if unit <= 0 {
		return 0, false
	}
	return fs.Bavail * uint64(unit), true
}

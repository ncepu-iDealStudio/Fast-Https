//go:build !windows

package proxy

import (
	"golang.org/x/sys/unix"
	"os"
)

func tryDrainLock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

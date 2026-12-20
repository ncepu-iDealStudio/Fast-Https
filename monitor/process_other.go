//go:build !linux && !windows

package main

import "errors"

func observeProcess(pid int) (ProcessSample, error) {
	return ProcessSample{}, errors.New("process sampling unavailable")
}

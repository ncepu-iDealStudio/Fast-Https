//go:build !linux && !windows

package main

func readSystem() (cpuTimes, *Capacity)     { return cpuTimes{}, nil }
func readVolume(string) (uint64, *Capacity) { return 0, nil }

//go:build !windows && !linux

package main

func historyFreeBytes(string) (uint64, bool) { return 0, false }

//go:build !windows

package main

import (
	"context"
	"errors"
	"runtime"
)

func currentManager(ctx context.Context, cfg Config, _ int) ManagerStatus {
	return readManager(ctx, cfg.ManagerScope, nil)
}

func requestHangRestart(ctx context.Context, m ManagerStatus) error {
	if runtime.GOOS != "linux" {
		return errors.New("systemd unavailable")
	}
	return tryRestartSystemd(ctx, m, execRunner)
}

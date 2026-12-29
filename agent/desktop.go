package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type desktopProfile struct {
	Protocol                       int
	MonitorDir, StateDir, PidFile  string
	Local, Model, Alerts, Recovery bool
}

func desktopInfo(c Config) desktopProfile {
	return desktopProfile{Protocol: 1, MonitorDir: c.MonitorDir, StateDir: c.StateDir, PidFile: c.PidFile, Local: c.RuntimeURL == localRuntime, Model: !c.ModelDisabled && (c.ModelURL != "" || c.ModelExternalURL != ""), Alerts: c.AlertChannel != "" && c.AlertChannel != "off", Recovery: c.AutoRestartHang}
}

// 桌面首次接入固定只读。即使文件或环境已配置端点，也不能发送说明改写请求。
func restrictDesktop(c *Config) {
	c.desktopSession = true
	c.AutoRestartHang = false
	c.AutoRateLimit = false
	c.AutoRevokeRateLimit = false
	c.AllowManualAdjustment = false
	c.ModelAnalysis = false
	c.ModelDisabled = true
	c.ModelURL, c.ModelExternalURL, c.ModelKey, c.ModelExternalKey = "", "", "", ""
	c.AlertChannel = "off"
	c.FastHTTPSBin = filepath.Join(".", "fast-https")
	if exe, err := filepath.Abs(c.FastHTTPSBin); err == nil {
		c.FastHTTPSBin = exe
	}
}

// 桌面请求协作退出。随机会话名只对应本次启动，PID 被复用时不向其他进程发信号。
func watchDesktopStop(ctx context.Context, cancel context.CancelFunc, session string) {
	if session == "" {
		return
	}
	if len(session) != 32 || strings.Trim(session, "0123456789abcdef") != "" {
		cancel()
		return
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := os.Stat(filepath.Join("state", "desktop", session+".stop")); err == nil {
				cancel()
				return
			}
		}
	}
}

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDesktopProfileIsReadOnly(t *testing.T) {
	cfg := defaultConfig()
	cfg.ModelKey = "undisclosed"
	cfg.ModelURL = "https://example.invalid"
	cfg.ModelExternalURL = cfg.ModelURL
	cfg.AlertChannel = "feishu"
	cfg.AutoRestartHang = true
	raw, _ := json.Marshal(desktopInfo(cfg))
	if strings.Contains(string(raw), "undisclosed") || strings.Contains(string(raw), "invalid") {
		t.Fatal("private settings exposed")
	}
	restrictDesktop(&cfg)
	if cfg.models() != nil || cfg.AutoRestartHang || cfg.AlertChannel != "off" || cfg.ModelAnalysis {
		t.Fatal("side effects still possible")
	}
}

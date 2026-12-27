package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDesktopSettingsPreviewAndCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "monitor.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	original := `{"timeout":"2s","interval":"5s","port_probe":false,"custom":{"value":12345678901234567890}}`
	os.WriteFile(path, []byte(original), 0600)
	s, err := editSettings(path, 3, "true", false, "")
	if err != nil || s.IntervalMS != 5000 || s.NextMS != 3000 || !s.NextAuto || s.Auto {
		t.Fatal(s, err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != original {
		t.Fatal("preview wrote config")
	}
	if _, err := editSettings(path, 1, "true", true, s.Revision); err == nil {
		t.Fatal("timeout conflict")
	}
	if _, err := editSettings(path, 3, "true", true, "wrong"); err == nil {
		t.Fatal("stale confirmation")
	}
	if _, err := editSettings(path, 3, "true", true, s.Revision); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil || cfg.Interval.D() != 3*time.Second || cfg.PortProbe {
		t.Fatal(cfg, err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "12345678901234567890") {
		t.Fatal("unrelated field changed")
	}
	after, err := editSettings(path, 0, "", false, "")
	if err != nil || !after.Auto {
		t.Fatal(after, err)
	}
}
func TestSettingsMissingAndInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.json")
	s, err := editSettings(path, 0, "", false, "")
	if err != nil || s.Auto || s.IntervalMS != 5000 {
		t.Fatal(s, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created during inspection")
	}
	os.WriteFile(path, []byte("null"), 0600)
	if _, err := editSettings(path, 2, "true", true, s.Revision); err == nil {
		t.Fatal("invalid config accepted")
	}
}

func TestKeepFractionalSamplingInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.json")
	if err := os.WriteFile(path, []byte(`{"interval":"500ms","timeout":"200ms"}`), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := editSettings(path, 0, "true", false, "")
	if err != nil || before.NextMS != 500 {
		t.Fatal(before, err)
	}
	after, err := editSettings(path, 0, "true", true, before.Revision)
	if err != nil || after.IntervalMS != 500 || !after.Auto {
		t.Fatal(after, err)
	}
}

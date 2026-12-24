package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLatestMetricsWithoutEvent(t *testing.T) {
	cfg := defaultConfig()
	cfg.StateDir = t.TempDir()
	cfg.MonitorDir = t.TempDir()
	path := filepath.Join(cfg.MonitorDir, "latest.json")
	at := time.Now().UTC().Format(time.RFC3339Nano)
	raw := fmt.Sprintf(`{"schema_version":"1","sampled_at":"%s","interval_ms":1000,"collection":"ok","server":{"pid":121,"state":"running","started_at":"start"},"requests":{"total":25},"rates":{"qps":12.5,"window_seconds":2}}`, at)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runCycle(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var text string
	var count int
	if err := st.db.QueryRow("SELECT sample,(SELECT COUNT(*) FROM agent_task) FROM agent_observation WHERE id=1").Scan(&text, &count); err != nil || count != 0 || !strings.Contains(text, "12.5") {
		t.Fatalf("%v tasks=%d sample=%s", err, count, text)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":"1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runCycle(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow("SELECT COUNT(*) FROM agent_observation").Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid data retained, rows=%d %v", count, err)
	}
}

func TestUnreadableMetricsDoesNotBlockEvents(t *testing.T) {
	cfg := defaultConfig()
	cfg.StateDir = t.TempDir()
	cfg.MonitorDir = t.TempDir()
	cfg.FastHTTPSBin = filepath.Join(t.TempDir(), "missing")
	cfg.RuntimeURL = "http://127.0.0.1:0/runtime"
	if err := os.Mkdir(filepath.Join(cfg.MonitorDir, "latest.json"), 0700); err != nil {
		t.Fatal(err)
	}
	writeEvents(t, cfg.MonitorDir, `{"time":"2026-11-10T01:00:00Z","type":"collect_error","severity":"error","message":"one","event_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`+"\n")
	if err := runCycle(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n, err := st.TaskCount(); n != 1 || err != nil {
		t.Fatalf("tasks=%d error=%v", n, err)
	}
}

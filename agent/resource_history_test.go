package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func historyFixture(t *testing.T, dir string, at time.Time) {
	t.Helper()
	body := fmt.Sprintf(`{"schema_version":"1","sampled_at":%q,"interval_ms":1000,"collection":"ok","server":{"pid":7,"state":"running","started_at":"2026-01-01T00:00:00Z"},"requests":{"total":10},"rates":{"qps":1.25},"process":{"state":"alive","identity":"7:123","pid":7,"cpu_cores":0.25,"sampled_at":%q},"system":{"sampled_at":%q,"memory":{"used_ratio":0.8}},"secret":"sensitive-data"}`, at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestHistoryPersistenceAndIsolation(t *testing.T) {
	cfg := defaultConfig()
	cfg.StateDir = t.TempDir()
	cfg.MonitorDir = t.TempDir()
	stamp := time.Now().UTC()
	historyFixture(t, cfg.MonitorDir, stamp)
	for range 2 {
		if err := runCycle(t.Context(), cfg, false); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(cfg.StateDir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	var raw string
	if err = db.QueryRow("SELECT count(*),sample FROM points").Scan(&n, &raw); err != nil || n != 1 || strings.Contains(raw, "sensitive-data") || !strings.Contains(raw, "1.25") || !strings.Contains(raw, "0.25") || !strings.Contains(raw, "0.8") {
		t.Fatalf("%v %d %s", err, n, raw)
	}
	if _, err = db.Exec("INSERT INTO points VALUES(?,?)", stamp.Add(-8*24*time.Hour).UnixNano(), raw); err != nil {
		t.Fatal(err)
	}
	historyFixture(t, cfg.MonitorDir, stamp.Add(time.Millisecond))
	if err = runCycle(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT count(*) FROM points").Scan(&n); err != nil || n != 2 {
		t.Fatalf("prune %d %v", n, err)
	}
}
func TestHistoryFailureKeepsLatest(t *testing.T) {
	cfg := defaultConfig()
	cfg.StateDir = t.TempDir()
	cfg.MonitorDir = t.TempDir()
	if err := os.Mkdir(filepath.Join(cfg.StateDir, "metrics.db"), 0700); err != nil {
		t.Fatal(err)
	}
	historyFixture(t, cfg.MonitorDir, time.Now().UTC())
	if err := runCycle(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err = st.db.QueryRow("SELECT count(*) FROM agent_observation").Scan(&n); err != nil || n != 1 {
		t.Fatalf("lost latest %d %v", n, err)
	}
}

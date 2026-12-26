package cmd

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentMetricsFreshStaleAndInvalid(t *testing.T) {
	dir := t.TempDir()
	read := func() map[string]any {
		out, _, code := runCLI(t, "agent", "metrics", "--state-dir", dir, "--json")
		if code != 0 || strings.Contains(out, "hidden-key") {
			t.Fatalf("code=%d %s", code, out)
		}
		return decodeOneDocument(t, out)["data"].(map[string]any)
	}
	if d := read(); d["monitor_status"] != "unknown" {
		t.Fatal(d)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE agent_observation(id INTEGER PRIMARY KEY,sample TEXT)"); err != nil {
		t.Fatal(err)
	}
	put := func(at time.Time, collection string) {
		sample := fmt.Sprintf(`{"schema_version":"1","sampled_at":"%s","interval_ms":5000,"collection":"%s","triage":{"classification":"normal","action":"observe","reason":"ok","blocked_reason":"read-only","unrecognized":"hidden-key"},"server":{"pid":123,"started_at":"start","state":"running","key":"hidden-key"},"requests":{"total":4},"rates":{"qps":2,"window_seconds":2},"process":{"state":"alive","memory_bytes":2048}}`, at.UTC().Format(time.RFC3339Nano), collection)
		sample = strings.Replace(sample, `"qps":2`, `"qps":2,"completed_responses":102,"latency":{"samples":100,"p50_le_ms":1,"p95_le_ms":25,"max_finite_ms":5000,"secret":"hidden-key"}`, 1)
		sample = strings.TrimSuffix(sample, "}") + `,"recovery":{"dry_run":true,"unit":"fast-https.service","decision":"wait","reason":"manager_busy","manager":{"available":true,"scope":"system","active_state":"activating","sub_state":"auto-restart","result":"signal","exec_main_status":9,"restarts":3,"secret":"hidden-key"}}}`
		if _, err := db.Exec("INSERT OR REPLACE INTO agent_observation VALUES(1,?)", sample); err != nil {
			t.Fatal(err)
		}
	}
	put(time.Now(), "ok")
	d := read()
	if d["recovery"] == nil || d["recovery"].(map[string]any)["reason"] != "manager_busy" {
		t.Errorf("missing recovery: %v", d)
	}
	out, _, code := runCLI(t, "agent", "metrics", "--state-dir", dir)
	rates := d["rates"].(map[string]any)
	if rates["completed_responses"] != float64(102) || rates["latency"] == nil || rates["latency"].(map[string]any)["p95_le_ms"] != float64(25) || !strings.Contains(out, "P95 <= 25 ms") || !strings.Contains(out, "P99 > 5000 ms") {
		t.Fatalf("window latency missing %v %s", rates, out)
	}
	if code != 0 || !strings.Contains(out, "manager_busy") || !strings.Contains(out, "auto-restart") || !strings.Contains(out, "dry-run") {
		t.Errorf("metrics: %s", out)
	}
	if d["triage"] == nil || d["triage"].(map[string]any)["classification"] != "normal" {
		t.Fatalf("missing triage: %v", d)
	}
	if d["monitor_status"] != "fresh" || d["agent_status"] != "unknown" || d["service_state"] != "running" || d["rates"].(map[string]any)["qps"] != float64(2) || d["process"].(map[string]any)["memory_bytes"] != float64(2048) {
		t.Fatal(d)
	}
	put(time.Now().Add(-16*time.Second), "ok")
	if d = read(); d["recovery"] != nil || d["triage"] != nil || d["monitor_status"] != "stale" || d["service_state"] != "unknown" || d["rates"] != nil || d["process"] != nil {
		t.Fatal(d)
	}
	put(time.Now(), "unreachable")
	if d = read(); d["monitor_status"] != "fresh" || d["service_state"] != "unknown" || d["rates"] != nil || d["process"] == nil {
		t.Fatal(d)
	}
	put(time.Now().Add(time.Hour), "ok")
	if d = read(); d["service_state"] != "unknown" || d["rates"] != nil {
		t.Fatal(d)
	}
}

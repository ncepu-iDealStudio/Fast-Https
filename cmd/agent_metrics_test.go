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

func TestAgentMetricsSiteFilterStrict(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE agent_observation(id INTEGER PRIMARY KEY,sample TEXT)"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sample := fmt.Sprintf(`{"schema_version":"1","sampled_at":%q,"interval_ms":5000,"collection":"ok","server":{"pid":7,"started_at":"start","state":"running"},"requests":{"total":200},"rates":{"qps":20,"window_seconds":10,"completed_responses":200,"responses_5xx":6,"http_5xx_ratio":0.03},"sites":{"config_generation":2,"sites":[{"site_key":"web.example.com:443","server_name":"web.example.com","port":"443","requests_total":100,"qps":10},{"site_key":"api.example.com:443","server_name":"api.example.com","port":"443","requests_total":60,"qps":6,"completed_responses":60,"responses_5xx":6,"http_5xx_ratio":0.1}]}}`, now)
	if _, err := db.Exec("INSERT INTO agent_observation VALUES(1,?)", sample); err != nil {
		t.Fatal(err)
	}

	out, _, code := runCLI(t, "agent", "metrics", "--state-dir", dir, "--site", "api.example.com:443", "--json")
	if code != 0 {
		t.Fatalf("code=%d %s", code, out)
	}
	data := decodeOneDocument(t, out)["data"].(map[string]any)
	sites := data["sites"].(map[string]any)["sites"].([]any)
	if len(sites) != 1 || sites[0].(map[string]any)["site_key"] != "api.example.com:443" {
		t.Fatalf("expected only api site, got %+v", sites)
	}

	outMiss, _, codeMiss := runCLI(t, "agent", "metrics", "--state-dir", dir, "--site", "missing.example.com:443", "--json")
	if codeMiss != 0 {
		t.Fatalf("code=%d %s", codeMiss, outMiss)
	}
	missSites := decodeOneDocument(t, outMiss)["data"].(map[string]any)["sites"].(map[string]any)["sites"].([]any)
	if len(missSites) != 0 {
		t.Fatalf("missing site must return empty list, got %+v", missSites)
	}
}

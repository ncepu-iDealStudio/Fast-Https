package cmd

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTuningCompareCommand(t *testing.T) {
	dir := t.TempDir()
	call := func(flags ...string) (string, int) {
		args := append([]string{"agent", "tuning", "compare", "--state-dir", dir, "--json"}, flags...)
		out, _, code := runCLI(t, args...)
		return out, code
	}
	for _, args := range [][]string{{"--windows", "2"}, {"--windows", "101"}, {"--until", "invalid"}} {
		if _, code := call(args...); code != 2 {
			t.Fatal("invalid flag accepted")
		}
	}
	if out, code := call(); code != 0 || !strings.Contains(out, "insufficient_samples") {
		t.Fatalf("%d %s", code, out)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	for i := 0; i < 8; i++ {
		raw := `{"instance":"8:111","interval_ms":1000,"runtime_ok":true,"config_generation":0,"rate_limit":100,"burst":20,"window_seconds":1,"completed_responses":50,"rate_rejected":1,"http_5xx_ratio":0,"p95_le_ms":5}`
		if i == 7 {
			raw = strings.Replace(raw, "8:111", "9:222", 1)
		}
		if _, err = db.Exec("INSERT INTO points VALUES(?,?)", now.Add(time.Duration(i)*time.Second).UnixNano(), raw); err != nil {
			t.Fatal(err)
		}
	}
	if out, code := call("--windows", "3", "--until", now.Add(time.Second*6).Format(time.RFC3339Nano)); code != 0 || !strings.Contains(out, `"status":"compared"`) {
		t.Fatalf("%d %s", code, out)
	}
	if out, code := call("--windows", "3"); code != 0 || !strings.Contains(out, `"status":"discontinuous"`) {
		t.Fatalf("%d %s", code, out)
	}
}

func TestAgentTuningReadOnly(t *testing.T) {
	dir := t.TempDir()
	read := func() map[string]any {
		out, _, code := runCLI(t, "agent", "tuning", "--state-dir", dir, "--json")
		if code != 0 || strings.Contains(out, "secret-value") {
			t.Fatalf("%d %s", code, out)
		}
		return decodeOneDocument(t, out)["data"].(map[string]any)
	}
	if d := read(); d["status"] != "unavailable" {
		t.Fatal(d)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = db.Exec("CREATE TABLE agent_observation(id INTEGER PRIMARY KEY,sample TEXT); CREATE TABLE agent_heartbeat(id INTEGER PRIMARY KEY,heartbeat_at TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO agent_heartbeat VALUES(1,?)", now); err != nil {
		t.Fatal(err)
	}
	sample := fmt.Sprintf(`{"schema_version":"1","sampled_at":%[1]q,"interval_ms":5000,"collection":"ok","triage":{"at":%[1]q,"classification":"overload_sustained"},"overload":{"state":"sustained","pressure_streak":3,"confirm_windows":3,"making_progress":true},"server":{"pid":17,"started_at":%[2]q,"state":"running","config_generation":0},"process":{"pid":17,"state":"alive","identity":"17:123","sampled_at":%[1]q,"cpu_cores":1.2},"upstream":{},"admission_windows":3,"admission":{"rate":100,"burst":40,"rejected_total":3,"secret":"secret-value"},"requests":{"total":500},"connections":{"active":42},"rates":{"window_seconds":5,"completed_responses":100,"qps":22,"rate_rejected":2,"http_5xx_ratio":0.1,"latency":{"samples":100,"p95_le_ms":250}}}`, now, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano))
	if _, err = db.Exec("INSERT INTO agent_observation VALUES(1,?)", sample); err != nil {
		t.Fatal(err)
	}
	d := read()
	if d["status"] != "review" || d["read_only"] != true || d["config_generation"] != float64(0) {
		t.Fatal(d)
	}
	rec := d["proposal"].(map[string]any)
	if rec["current"] != float64(100) || rec["proposed"] != float64(90) || rec["risk"] == "" || rec["rollback"] == "" {
		t.Fatal(rec)
	}
	var after string
	if err = db.QueryRow("SELECT sample FROM agent_observation").Scan(&after); err != nil || after != sample {
		t.Fatal("observation changed")
	}
	trial := strings.NewReplacer(`"active":42`, `"active":300`, `"rate":100`, `"rate":0`, `"rate_rejected":2`, `"rate_rejected":0`).Replace(sample)
	if _, err = db.Exec("UPDATE agent_observation SET sample=?", trial); err != nil {
		t.Fatal(err)
	}
	proposal := read()["proposal"].(map[string]any)
	if proposal["target"] != "load_test.connections" || proposal["current"] != float64(300) || proposal["proposed"] != float64(270) {
		t.Fatal(proposal)
	}
	out, _, exit := runCLI(t, "agent", "metrics", "--json", "--state-dir", dir)
	if exit != 0 || !strings.Contains(out, `"target":"load_test.connections"`) || strings.Contains(out, "secret-value") {
		t.Fatalf("desktop metrics %d %s", exit, out)
	}
	for _, pair := range [][2]string{
		{`"upstream":{}`, `"upstream":null`},
		{`"upstream":{}`, `"upstream":{"unknown":1}`},
		{`"admission_windows":3`, `"admission_windows":1`},
		{"overload_sustained", "normal"},
		{"overload_sustained", "planned_stop"},
		{"overload_sustained", "upstream_failure"},
		{`"pressure_streak":3`, `"pressure_streak":0`},
		{`"rate":100`, `"rate":0`},
		{`"rate_rejected":2`, `"rate_rejected":null`},
		{`"config_generation":0`, `"config_generation":null`},
		{`"identity":"17:123"`, `"identity":"99:123"`},
		{now, time.Now().Add(-time.Minute).Format(time.RFC3339Nano)},
	} {
		if _, err = db.Exec("UPDATE agent_observation SET sample=?", strings.ReplaceAll(sample, pair[0], pair[1])); err != nil {
			t.Fatal(err)
		}
		if d := read(); d["proposal"] != nil {
			t.Fatalf("unsafe for %v %+v", pair, d)
		}
	}
}

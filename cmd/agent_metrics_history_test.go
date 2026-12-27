package cmd

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fast-https/management/agentview"
)

// 监控中心以最旧样本的原始 RFC3339Nano 时间作为下一页的闭区间上界。
func TestHistoryDesktopPageBoundary(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Add(123 * time.Nanosecond)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 1001; i++ {
		if _, err := tx.Exec("INSERT INTO points VALUES(?,?)", base.Add(time.Duration(i)*time.Second).UnixNano(), `{"interval_ms":1000,"instance":"1:1","runtime_ok":true,"qps":0}`); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	read := func(end time.Time) agentview.MetricHistory {
		t.Helper()
		out, _, code := runCLI(t, "agent", "metrics", "history", "--state-dir", dir, "--json", "--since", base.Format(time.RFC3339Nano), "--until", end.Format(time.RFC3339Nano), "--limit", "1000")
		var env struct{ Data agentview.MetricHistory }
		if code != 0 || json.Unmarshal([]byte(out), &env) != nil {
			t.Fatalf("history exit %d", code)
		}
		return env.Data
	}
	p := read(base.Add(1000 * time.Second))
	if !p.HasMore || len(p.Samples) != 1000 || !p.Samples[0].At.Equal(base.Add(time.Second)) {
		t.Fatal("unexpected latest page")
	}
	older := read(p.Samples[0].At)
	if older.HasMore || len(older.Samples) != 2 || !older.Samples[0].At.Equal(base) || !older.Samples[1].At.Equal(p.Samples[0].At) {
		t.Fatal("lost inclusive boundary")
	}
}

func TestAgentMetricsHistoryQuery(t *testing.T) {
	dir := t.TempDir()
	query := func(flags ...string) (string, int) {
		out, _, code := runCLI(t, append([]string{"agent", "metrics", "history", "--json", "--state-dir", dir}, flags...)...)
		return out, code
	}
	if out, code := query("--since", "2026-01-01T00:00:00Z"); code != 0 || !strings.Contains(out, "samples") {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "metrics.db")); !os.IsNotExist(err) {
		t.Fatal("read created database")
	}
	for _, flags := range [][]string{{"--since", "bad"}, {"--limit", "0"}, {"--limit", "1001"}, {"--granularity", "bad"}, {"--since", "2026-01-02T00:00:00Z", "--until", "2026-01-01T00:00:00Z"}} {
		if out, code := query(flags...); code != 2 {
			t.Fatalf("%v exit=%d %s", flags, code, out)
		}
	}
}

func TestAgentMetricsHistorySiteFlag(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL);
		CREATE TABLE site_rollups_1m(bucket_ns INTEGER NOT NULL,site_key TEXT NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,site_key,instance));
	`); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	if _, err := db.Exec("INSERT INTO site_rollups_1m VALUES(?,?,?,?)", base.UnixNano(), "api.example.com:443", "1:1", `{"interval_ms":60000,"runtime_ok":true,"instance":"1:1","qps":6,"p95_le_ms":50,"http_5xx_ratio":0.1}`); err != nil {
		t.Fatal(err)
	}
	out, _, code := runCLI(t, "agent", "metrics", "history", "--state-dir", dir, "--granularity", "1m", "--site", "api.example.com:443", "--json")
	if code != 0 {
		t.Fatalf("code=%d %s", code, out)
	}
	var env struct{ Data agentview.MetricHistory }
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data.Site != "api.example.com:443" || env.Data.Granularity != "1m" || len(env.Data.Samples) != 1 || env.Data.Samples[0].QPS == nil || *env.Data.Samples[0].QPS != 6 {
		t.Fatalf("unexpected site history: %+v", env.Data)
	}
}

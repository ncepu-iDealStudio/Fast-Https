package agentview

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestEvaluateEffectComparisonDetectsSiteRegression(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE points(at_ns INTEGER PRIMARY KEY, sample TEXT NOT NULL);
CREATE TABLE site_points(at_ns INTEGER NOT NULL, site_key TEXT NOT NULL, sample TEXT NOT NULL, PRIMARY KEY(at_ns, site_key));`); err != nil {
		t.Fatal(err)
	}

	appliedAt := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	inst := "100@2026-12-27T10:00:00Z"

	insertPoint := func(at time.Time, qps, p95, cpu float64, completed, rej uint64) {
		raw, _ := json.Marshal(map[string]any{
			"interval_ms": 5000, "instance": inst, "runtime_ok": true,
			"window_seconds": 5.0, "qps": qps, "completed_responses": completed,
			"responses_5xx": 0, "rejected_delta": rej, "p95_le_ms": p95, "cpu_busy_ratio": cpu,
		})
		if _, err := db.Exec(`INSERT INTO points(at_ns, sample) VALUES(?, ?)`, at.UnixNano(), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	insertSite := func(at time.Time, site string, qps, p95 float64, completed, rej uint64) {
		raw, _ := json.Marshal(map[string]any{
			"interval_ms": 5000, "instance": inst, "runtime_ok": true,
			"window_seconds": 5.0, "qps": qps, "completed_responses": completed,
			"responses_5xx": 0, "rejected_delta": rej, "p95_le_ms": p95,
		})
		if _, err := db.Exec(`INSERT INTO site_points(at_ns, site_key, sample) VALUES(?, ?, ?)`, at.UnixNano(), site, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	// 9E 验收核心回放：「API 延迟下降、管理后台拒绝量上升、整机 CPU 下降」
	// 调整前 60 秒（每 5 秒一条）
	for i := 1; i <= 12; i++ {
		ts := appliedAt.Add(-time.Duration(i*5) * time.Second)
		insertPoint(ts, 40, 620, 0.88, 200, 1)
		insertSite(ts, "api.example.com:443", 30, 620, 150, 1)
		insertSite(ts, "admin.example.com:8443", 10, 40, 50, 0)
	}
	// 调整后 60 秒：整机 CPU 从 88% 降到 62%，API P95 从 620ms 降到 140ms，但管理后台拒绝量暴涨！
	for i := 0; i < 12; i++ {
		ts := appliedAt.Add(time.Duration(i*5) * time.Second)
		insertPoint(ts, 38, 140, 0.62, 180, 12)
		insertSite(ts, "api.example.com:443", 28, 140, 140, 1)
		insertSite(ts, "admin.example.com:8443", 10, 50, 40, 11)
	}

	adj := AdjustmentItem{
		AdjustmentID:  "adj_site_reg",
		InstanceID:    inst,
		AffectedSites: []string{"api.example.com:443", "admin.example.com:8443"},
		AppliedAt:     appliedAt.Format(time.RFC3339),
		ObserveUntil:  appliedAt.Add(15 * time.Minute).Format(time.RFC3339),
	}
	cmp := EvaluateEffectComparison(dir, adj, appliedAt.Add(60*time.Second))
	if !cmp.Comparable {
		t.Fatalf("expected comparable comparison, got %+v", cmp)
	}
	if cmp.Verdict != "site_regression" {
		t.Fatalf("verdict = %q, want site_regression (must not declare improved solely from CPU drop)", cmp.Verdict)
	}
	if !slices.Contains(cmp.RegressedSites, "admin.example.com:8443") {
		t.Fatalf("expected admin.example.com:8443 in RegressedSites, got %v", cmp.RegressedSites)
	}
	if len(cmp.SiteComparisons) != 2 {
		t.Fatalf("expected 2 site comparisons, got %d", len(cmp.SiteComparisons))
	}
}

func TestAdjustmentPolicyReadWriteDefaultsReadOnly(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "agent.json")
	pol, err := ReadAdjustmentPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if pol.AllowManualAdjustment {
		t.Fatal("default policy must be read-only (allow_manual_adjustment=false)")
	}
	saved, err := SaveAdjustmentPolicy(cfg, true)
	if err != nil || !saved.AllowManualAdjustment || saved.ConfigSource != "file" {
		t.Fatalf("save policy failed: %+v err=%v", saved, err)
	}
	reverted, err := SaveAdjustmentPolicy(cfg, false)
	if err != nil || reverted.AllowManualAdjustment {
		t.Fatalf("revert policy failed: %+v err=%v", reverted, err)
	}
}

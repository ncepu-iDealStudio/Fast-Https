package main

import (
	"database/sql"
	"encoding/json"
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

func TestHistoryRollupsMergeHistogramAndRecomputeRates(t *testing.T) {
	dir := t.TempDir()
	db, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	base := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Minute)
	var b historyBudget
	// 样本 1：10s 窗口，100 请求，100 完成响应，1 个 5xx（1%），直方图 99 条 <=10ms, 1 条 <=500ms（P95=10ms）
	w1, req1, comp1, err1, lat1 := 10.0, uint64(100), uint64(100), uint64(1), uint64(100)
	in1, out1 := uint64(10000), uint64(20000)
	p10, mf := 10.0, 500.0
	r1 := historyRecord{
		at: base.Add(5 * time.Second).UnixNano(),
		point: historyPoint{
			Interval: 5000, Instance: "100:1", RuntimeOK: true,
			WindowSeconds: &w1, RequestsDelta: &req1, Completed: &comp1, Responses5xx: &err1,
			InBytesDelta: &in1, OutBytesDelta: &out1,
			P95MS: &p10, MaxFiniteMS: &mf, LatencySamples: &lat1,
			LatencyBounds: []float64{10, 100, 500},
			LatencyCounts: []uint64{99, 99, 100, 100},
		},
	}
	// 样本 2：10s 窗口，10 请求，10 完成响应，9 个 5xx（90%），直方图 0 条 <=10ms, 10 条 <=500ms（P95=500ms）
	// 合并后总计 110 完成响应、10 个 5xx（10/110=9.09%，而非 (1%+90%)/2=45.5%）；
	// 合并后直方图 <=10ms 有 99 条，ceil(0.95*110)=105 > 99 -> 合并 P95 必须为 500ms（而非 (10+500)/2=255ms）。
	w2, req2, comp2, err2, lat2 := 10.0, uint64(10), uint64(10), uint64(9), uint64(10)
	in2, out2 := uint64(2000), uint64(4000)
	p500 := 500.0
	r2 := historyRecord{
		at: base.Add(15 * time.Second).UnixNano(),
		point: historyPoint{
			Interval: 5000, Instance: "100:1", RuntimeOK: true,
			WindowSeconds: &w2, RequestsDelta: &req2, Completed: &comp2, Responses5xx: &err2,
			InBytesDelta: &in2, OutBytesDelta: &out2,
			P95MS: &p500, MaxFiniteMS: &mf, LatencySamples: &lat2,
			LatencyBounds: []float64{10, 100, 500},
			LatencyCounts: []uint64{0, 0, 10, 10},
		},
	}
	now := base.Add(time.Minute)
	if err := b.write(db, r1, now); err != nil {
		t.Fatal(err)
	}
	if err := b.write(db, r2, now); err != nil {
		t.Fatal(err)
	}

	var raw string
	if err := db.QueryRow("SELECT sample FROM rollups_1m WHERE instance='100:1'").Scan(&raw); err != nil {
		t.Fatalf("read 1m rollup: %v", err)
	}
	var got historyPoint
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.SampleCount != 2 {
		t.Fatalf("SampleCount = %d, want 2", got.SampleCount)
	}
	if got.QPS == nil || *got.QPS != 5.5 {
		t.Fatalf("QPS = %v, want 5.5 (110/20)", got.QPS)
	}
	wantErr := 10.0 / 110.0
	if got.ErrorRatio == nil || *got.ErrorRatio < wantErr-0.001 || *got.ErrorRatio > wantErr+0.001 {
		t.Fatalf("ErrorRatio = %v, want %.4f (10/110)", got.ErrorRatio, wantErr)
	}
	if got.P95MS == nil || *got.P95MS != 500 {
		t.Fatalf("merged P95 = %v, want 500", got.P95MS)
	}
	if got.InBPS == nil || *got.InBPS != 600 || got.OutBPS == nil || *got.OutBPS != 1200 {
		t.Fatalf("InBPS/OutBPS = %v/%v, want 600/1200", got.InBPS, got.OutBPS)
	}
	// 小时汇总表也应有同一实例记录
	var n1h int
	if err := db.QueryRow("SELECT count(*) FROM rollups_1h WHERE instance='100:1'").Scan(&n1h); err != nil || n1h != 1 {
		t.Fatalf("rollups_1h count = %d err=%v, want 1", n1h, err)
	}
}

func TestHistorySitePersistenceAndRollups(t *testing.T) {
	dir := t.TempDir()
	db, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	base := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Minute)
	var b historyBudget
	w1, req1, comp1, err1, lat1 := 10.0, uint64(60), uint64(60), uint64(6), uint64(60)
	p50, mf := 50.0, 500.0
	w2, req2, comp2, err2, lat2 := 10.0, uint64(40), uint64(40), uint64(0), uint64(40)
	p10 := 10.0
	r1 := historyRecord{
		at:    base.Add(5 * time.Second).UnixNano(),
		point: historyPoint{Interval: 5000, Instance: "7@2026-01-01T00:00:00Z", RuntimeOK: true},
		sites: []siteHistoryRecord{{
			siteKey: "api.example.com:443",
			point: historyPoint{
				Interval: 5000, Instance: "7@2026-01-01T00:00:00Z", RuntimeOK: true,
				WindowSeconds: &w1, RequestsDelta: &req1, Completed: &comp1, Responses5xx: &err1,
				P95MS: &p50, MaxFiniteMS: &mf, LatencySamples: &lat1,
				LatencyBounds: []float64{10, 50, 500},
				LatencyCounts: []uint64{10, 58, 60, 60},
			},
		}},
	}
	r2 := historyRecord{
		at:    base.Add(15 * time.Second).UnixNano(),
		point: historyPoint{Interval: 5000, Instance: "7@2026-01-01T00:00:00Z", RuntimeOK: true},
		sites: []siteHistoryRecord{{
			siteKey: "api.example.com:443",
			point: historyPoint{
				Interval: 5000, Instance: "7@2026-01-01T00:00:00Z", RuntimeOK: true,
				WindowSeconds: &w2, RequestsDelta: &req2, Completed: &comp2, Responses5xx: &err2,
				P95MS: &p10, MaxFiniteMS: &mf, LatencySamples: &lat2,
				LatencyBounds: []float64{10, 50, 500},
				LatencyCounts: []uint64{39, 40, 40, 40},
			},
		}},
	}
	now := base.Add(time.Minute)
	if err := b.write(db, r1, now); err != nil {
		t.Fatal(err)
	}
	if err := b.write(db, r2, now); err != nil {
		t.Fatal(err)
	}

	var nRaw int
	if err := db.QueryRow("SELECT count(*) FROM site_points WHERE site_key='api.example.com:443'").Scan(&nRaw); err != nil || nRaw != 2 {
		t.Fatalf("site_points count = %d err=%v, want 2", nRaw, err)
	}
	var raw1m string
	if err := db.QueryRow("SELECT sample FROM site_rollups_1m WHERE site_key='api.example.com:443'").Scan(&raw1m); err != nil {
		t.Fatalf("read site_rollups_1m: %v", err)
	}
	var got historyPoint
	if err := json.Unmarshal([]byte(raw1m), &got); err != nil {
		t.Fatal(err)
	}
	// 合计 100 请求 / 20 秒 = 5 QPS；6 / 100 = 6% 5xx；<=10ms 共 49 条，<=50ms 共 98 条 -> P95 = 50ms
	if got.QPS == nil || *got.QPS != 5 || got.ErrorRatio == nil || *got.ErrorRatio != 0.06 || got.P95MS == nil || *got.P95MS != 50 {
		t.Fatalf("site 1m rollup unexpected: %+v", got)
	}
	var n1h int
	if err := db.QueryRow("SELECT count(*) FROM site_rollups_1h WHERE site_key='api.example.com:443'").Scan(&n1h); err != nil || n1h != 1 {
		t.Fatalf("site_rollups_1h count = %d err=%v, want 1", n1h, err)
	}
}

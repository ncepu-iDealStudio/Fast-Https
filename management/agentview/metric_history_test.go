package agentview

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoryRangeAndGaps(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent #1")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Minute)
	at := func(i int) time.Time { return start.Add(time.Duration(i) * time.Second) }
	for _, r := range []struct {
		i  int
		id string
		ok bool
	}{{0, "1:1", true}, {1, "1:1", true}, {4, "1:1", true}, {5, "1:1", false}, {6, "1:2", true}, {7, "1:3", true}} {
		raw := fmt.Sprintf(`{"interval_ms":1000,"instance":%q,"runtime_ok":%t,"cpu_busy_ratio":0.25,"cpu_cores":0.8,"qps":10,"gc_pause_ratio":0.01,"memory_bytes":123}`, r.id, r.ok)
		if _, err = db.Exec("INSERT INTO points VALUES(?,?)", at(r.i).UnixNano(), raw); err != nil {
			t.Fatal(err)
		}
	}
	h, err := ReadMetricHistory(dir, at(1), at(7), 100)
	if err != nil || len(h.Samples) != 5 || h.Gaps != 1 || h.RuntimeSamples != 4 || h.ProcessSamples != 5 || h.SystemSamples != 4 || !h.Samples[1].Gap || h.Samples[4].Segment != 5 {
		t.Fatalf("history=%+v %v", h, err)
	}
	if p := h.Samples[1]; p.CPU != nil || p.HostCPU != nil || p.QPS != nil || p.GCPause != nil || p.RSS == nil {
		t.Fatal("gap should keep only gauges")
	}
	h, err = ReadMetricHistory(dir, at(1), at(6), 2)
	if err != nil || !h.HasMore || len(h.Samples) != 2 || !h.Samples[0].At.Equal(at(5)) {
		t.Fatalf("page=%+v %v", h, err)
	}
}

func TestReadMetricHistoryEmptyDBFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "metrics.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h, err := ReadMetricHistory(dir, time.Time{}, time.Time{}, 10)
	if err != nil || len(h.Samples) != 0 {
		t.Fatalf("empty db should return empty history without error: h=%+v err=%v", h, err)
	}
}

func TestHistoryOldSchemaClockReversalAndRecovery(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Minute)
	// 写入顺序发生回拨。旧记录缺少实例和速率，不能画成一条连续的零值曲线。
	for _, n := range []int{0, 3, 1, 2, 7, 8} {
		raw := `{"interval_ms":1000,"runtime_ok":true,"instance":"2:1","qps":4}`
		if n == 0 {
			raw = `{"interval_ms":1000,"runtime_ok":true}`
		}
		if n == 2 {
			raw = `{"interval_ms":1000,"runtime_ok":false,"instance":"2:1"}`
		}
		if _, err := db.Exec("INSERT INTO points VALUES(?,?)", start.Add(time.Duration(n)*time.Second).UnixNano(), raw); err != nil {
			t.Fatal(err)
		}
	}
	h, err := ReadMetricHistory(dir, start, start.Add(time.Minute), 100)
	if err != nil || len(h.Samples) != 6 {
		t.Fatal(err)
	}
	p := h.Samples
	if p[0].QPS != nil || p[0].Segment == p[1].Segment || !p[1].At.Before(p[2].At) || p[2].RuntimeOK || p[3].Segment == p[2].Segment || h.Gaps != 1 || !p[4].Gap || p[4].QPS != nil || p[5].QPS == nil {
		t.Fatalf("bad recovery: %+v", h)
	}
}

func TestReadMetricHistoryRollupGranularities(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL);
		CREATE TABLE rollups_1m(bucket_ns INTEGER NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,instance));
		CREATE TABLE rollups_1h(bucket_ns INTEGER NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,instance));
	`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Hour)
	old1h := now.Add(-15 * 24 * time.Hour)
	if _, err := db.Exec("INSERT INTO rollups_1h VALUES(?,?,?)", old1h.UnixNano(), "9:1", `{"interval_ms":3600000,"runtime_ok":true,"instance":"9:1","qps":12.5,"p95_le_ms":25,"sample_count":720}`); err != nil {
		t.Fatal(err)
	}
	h, err := ReadMetricHistoryQuery(dir, MetricHistoryQuery{
		Since:       now.Add(-20 * 24 * time.Hour),
		Until:       now,
		Limit:       100,
		Granularity: "1h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if h.Granularity != "1h" || len(h.Samples) != 1 || h.Samples[0].QPS == nil || *h.Samples[0].QPS != 12.5 || h.Samples[0].P95MS == nil || *h.Samples[0].P95MS != 25 {
		t.Fatalf("1h rollup query unexpected: %+v", h)
	}
	if h.EarliestAt == nil || !h.EarliestAt.Equal(old1h) {
		t.Fatalf("EarliestAt = %v, want %v", h.EarliestAt, old1h)
	}
	if _, err := ReadMetricHistoryQuery(dir, MetricHistoryQuery{Limit: 10, Granularity: "invalid"}); err != ErrFilter {
		t.Fatalf("invalid granularity err = %v, want ErrFilter", err)
	}
}

func TestReadMetricHistorySiteFilterStrict(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL);
		CREATE TABLE site_points(at_ns INTEGER NOT NULL,site_key TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(at_ns,site_key));
		CREATE TABLE site_rollups_1m(bucket_ns INTEGER NOT NULL,site_key TEXT NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,site_key,instance));
	`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	if _, err := db.Exec("INSERT INTO points VALUES(?,?)", now.UnixNano(), `{"interval_ms":5000,"runtime_ok":true,"instance":"1:1","qps":99}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO site_points VALUES(?,?,?)", now.UnixNano(), "api.example.com:443", `{"interval_ms":5000,"runtime_ok":true,"instance":"1:1","qps":6,"http_5xx_ratio":0.1,"p95_le_ms":50}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO site_rollups_1m VALUES(?,?,?,?)", now.UnixNano(), "api.example.com:443", "1:1", `{"interval_ms":60000,"runtime_ok":true,"instance":"1:1","qps":6,"http_5xx_ratio":0.1,"p95_le_ms":50,"sample_count":12}`); err != nil {
		t.Fatal(err)
	}

	h, err := ReadMetricHistoryQuery(dir, MetricHistoryQuery{
		Since:       now.Add(-time.Hour),
		Until:       now.Add(time.Minute),
		Limit:       100,
		Granularity: "1m",
		Site:        "api.example.com:443",
	})
	if err != nil {
		t.Fatal(err)
	}
	if h.Site != "api.example.com:443" || len(h.Samples) != 1 || h.Samples[0].QPS == nil || *h.Samples[0].QPS != 6 {
		t.Fatalf("site history unexpected: %+v", h)
	}
	// 不存在的站点必须返回空样本，绝不回退为实例总览（points 里有 qps=99）。
	miss, err := ReadMetricHistoryQuery(dir, MetricHistoryQuery{
		Since:       now.Add(-time.Hour),
		Until:       now.Add(time.Minute),
		Limit:       100,
		Granularity: "raw",
		Site:        "missing.example.com:443",
	})
	if err != nil {
		t.Fatal(err)
	}
	if miss.Site != "missing.example.com:443" || len(miss.Samples) != 0 {
		t.Fatalf("missing site must return empty samples, got %+v", miss)
	}
}

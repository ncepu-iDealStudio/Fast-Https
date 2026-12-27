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

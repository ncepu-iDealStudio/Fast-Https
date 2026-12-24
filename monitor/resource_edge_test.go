package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVolumeProbeBounded(t *testing.T) {
	var p volumeProbe
	release := make(chan struct{})
	defer close(release)
	blocked := func(string) (uint64, *Capacity) { <-release; return 1, capacity(100, 2) }
	if p.sample("a", "b", blocked) != nil {
		t.Fatal("unexpected timeout result")
	}
	pending := p.pending
	if pending == nil || p.sample("a", "b", blocked) != nil || pending != p.pending {
		t.Fatal("additional probes while blocked")
	}
}

func TestOldSystemLayout(t *testing.T) {
	f := filepath.Join(t.TempDir(), "monitor.json")
	if err := os.WriteFile(f, []byte(`{"dir":"/var/log/fast-https/monitor"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(f)
	if err != nil || cfg.LogDir != "/var/log/fast-https" || cfg.AgentStateDir != "/var/lib/fast-https/agent" {
		t.Fatalf("layout %+v %v", cfg, err)
	}
}

func TestOptionalGoStats(t *testing.T) {
	for _, field := range []string{`"unsupported"`, `{}`, `{"goroutines":7}`} {
		body := strings.Replace(snapshotBody(1, "start", 1), "{", `{"go_runtime":`+field+",", 1)
		srv := snapshotServer(t, func() string { return body })
		c := Collector{URL: srv.URL, Timeout: time.Second}
		o := c.Collect(t.Context(), time.Now())
		if o.Kind != CollectOK || (o.Snapshot.Go != nil) != strings.Contains(field, "goroutines") {
			t.Fatalf("optional field %s %v", field, o)
		}
	}
}

func TestProcCounters(t *testing.T) {
	if c := linuxCPU("cpu  20 2 8 60 3 2 1 4 5 2\ncpu0 1 2"); c.Total != 100 || c.Idle != 63 {
		t.Fatal(c)
	}
	if linuxCPU("cpu 1 a 3 4").Total != 0 || linuxMemory("MemTotal: 100 kB\nMemFree: 30 kB") != nil {
		t.Fatal("bad proc data")
	}
	if m := linuxMemory("MemTotal: 100 kB\nMemAvailable: 25 kB"); m == nil || m.Available != 25600 || m.UsedRatio != .75 {
		t.Fatal(m)
	}
}

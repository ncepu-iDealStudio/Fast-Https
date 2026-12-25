package agentview

import (
	"fmt"
	"testing"
	"time"
)

func TestIndependentResourceAge(t *testing.T) {
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	old := now.Add(-time.Minute).Format(time.RFC3339Nano)
	sample := func(kind, sysAt, goAt string) Metrics {
		raw := fmt.Sprintf(`{"schema_version":"1","sampled_at":%q,"interval_ms":1000,"collection":%q,"server":{"pid":1,"state":"running","started_at":"start"},"requests":{"total":0},"system":{"sampled_at":%q,"cpu_busy_ratio":0.25},"go_runtime":{"goroutines":7},"go_last_success_at":%q,"process":{"state":"alive","cpu_cores":1.5,"sampled_at":%q}}`, stamp, kind, sysAt, goAt, sysAt)
		return decodeMetrics([]byte(raw), Metrics{}, now)
	}
	m := sample("timeout", stamp, old)
	if m.System == nil || m.Process == nil || *m.Process.CPUCores != 1.5 || m.Go != nil || m.LastGo != old {
		t.Fatalf("outage %+v", m)
	}
	m = sample("ok", old, stamp)
	if m.System != nil || m.Process != nil || m.Go == nil || *m.Go.Goroutines != 7 {
		t.Fatalf("stale host %+v", m)
	}
	m = sample("ok", stamp, old)
	if m.System == nil || m.Go != nil {
		t.Fatalf("stale runtime %+v", m)
	}
	later := now.Add(2500 * time.Millisecond).Format(time.RFC3339Nano)
	raw := fmt.Sprintf(`{"schema_version":"1","sampled_at":%q,"interval_ms":1000,"collection":"timeout","system":{"sampled_at":%q},"process":{"sampled_at":%q},"triage":{},"recovery":{"unit":"fast-https.exe"}}`, stamp, later, later)
	m = decodeMetrics([]byte(raw), Metrics{}, now.Add(3100*time.Millisecond))
	if m.MonitorStatus != "stale" || m.System == nil || m.Process == nil || m.Triage != nil || m.Recovery != nil {
		t.Fatalf("independent clocks %+v", m)
	}
}

func TestOverloadViewFreshAndStale(t *testing.T) {
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	raw := fmt.Sprintf(`{"schema_version":"1","sampled_at":%q,"interval_ms":1000,"collection":"ok","server":{"pid":1,"state":"running","started_at":"start"},"requests":{"total":10},"overload":{"state":"sustained","reason":"sustained_resource_and_quality_degradation","disk_low":true,"disk_role":"logs+state"}}`, stamp)
	fresh := decodeMetrics([]byte(raw), Metrics{}, now.Add(500*time.Millisecond))
	if fresh.Overload == nil || fresh.Overload.State != "sustained" || !fresh.Overload.DiskLow {
		t.Fatalf("expected overload in fresh metrics: %+v", fresh)
	}
	stale := decodeMetrics([]byte(raw), Metrics{}, now.Add(4*time.Second))
	if stale.MonitorStatus != "stale" || stale.Overload != nil {
		t.Fatalf("stale metrics should hide overload: %+v", stale)
	}
}

package agentview

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCompareTrialWindows(t *testing.T) {
	var points []HistorySample
	for i := 0; i < 7; i++ {
		var p HistorySample
		raw := `{"instance":"1:2","runtime_ok":true,"interval_ms":1000,"config_generation":1,"rate_limit":100,"burst":30,"window_seconds":1,"completed_responses":100,"rate_rejected":2,"http_5xx_ratio":0.1,"p95_le_ms":250}`
		if i >= 3 {
			raw = `{"instance":"1:2","runtime_ok":true,"interval_ms":1000,"config_generation":2,"rate_limit":90,"burst":30,"window_seconds":1,"completed_responses":80,"rate_rejected":12,"http_5xx_ratio":0.05,"p95_le_ms":100}`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		p.At = time.Unix(1700000000+int64(i), 0)
		points = append(points, p)
	}
	points[3].RateRejected = nil
	cmp := CompareTrial(points, 3)
	if cmp.Status != "compared" || cmp.Before.Throughput != 100 || cmp.After.Throughput != 80 || cmp.After.RejectedPerSecond != 12 || cmp.Before.MaxP95 != 250 || cmp.After.ErrorRatio != 0.05 {
		t.Fatalf("comparison %+v", cmp)
	}
	for _, alter := range []func(*HistorySample){
		func(p *HistorySample) { p.Gap = true }, func(p *HistorySample) { p.Instance = "2:5" }, func(p *HistorySample) { p.RuntimeOK = false }, func(p *HistorySample) { p.RateRejected = nil }, func(p *HistorySample) { p.P95 = nil }, func(p *HistorySample) { p.Generation = nil }, func(p *HistorySample) { p.RateLimit = points[0].RateLimit },
	} {
		bad := append([]HistorySample(nil), points...)
		alter(&bad[5])
		if c := CompareTrial(bad, 3); c.Status == "compared" || c.After != nil || c.Before != nil {
			t.Fatal(c)
		}
	}
	if c := CompareTrial(points[1:], 3); c.Status != "insufficient_samples" {
		t.Fatal(c)
	}
}

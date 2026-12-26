package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTrialHistoryFields(t *testing.T) {
	s := &liveSample{Collection: "ok", At: time.Now(), Interval: 1000, source: []byte(`{"server":{"config_generation":0},"admission":{"rate":100,"burst":20,"ip":"secret"},"rates":{"rate_rejected":0,"completed_responses":50,"latency":{"p95_le_ms":250},"window_seconds":1}}`)}
	record, ok := summarize(s)
	if !ok {
		t.Fatal("not archived")
	}
	raw, err := json.Marshal(record.point)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil || v["p95_le_ms"] != float64(250) || v["rate_rejected"] != float64(0) || v["config_generation"] != float64(0) || v["burst"] != float64(20) || v["rate_limit"] != float64(100) || v["ip"] != nil || v["completed_responses"] != float64(50) || v["window_seconds"] != float64(1) {
		t.Fatal(string(raw))
	}
}

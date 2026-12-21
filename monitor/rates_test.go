package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func histSample(t *testing.T, count, fast, mid, slow uint64) *Histogram {
	t.Helper()
	var h Histogram
	raw := fmt.Sprintf(`{"unit":"ms","count":%d,"buckets":[{"le":1,"count":%d},{"le":5,"count":%d},{"le":50,"count":%d},{"le":"+Inf","count":%d}]}`, count, fast, mid, slow, count)
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		t.Fatal(err)
	}
	return &h
}

func TestWindowLatencyUsesBucketDeltas(t *testing.T) {
	a := Snapshot{Server: ServerInfo{PID: 10, StartedAt: "s"}, ObservedAt: "2026-12-01T01:02:03Z", Duration: histSample(t, 10000, 10000, 10000, 10000)}
	b := a
	b.ObservedAt = "2026-12-01T01:02:04Z"
	b.Duration = histSample(t, 10100, 10050, 10095, 10098)
	b.Responses2xx = 96
	b.Responses5xx = 3
	r := deriveRates(a, b, time.Second)
	if r == nil || r.Completed != 99 || r.Latency == nil {
		t.Fatal(r)
	}
	h := r.Latency
	if h.Samples != 100 || h.P50 == nil || *h.P50 != 1 || h.P95 == nil || *h.P95 != 5 || h.P99 != nil || h.MaxFiniteMS != 50 {
		t.Fatal(h)
	}
	b.Duration = histSample(t, 10001, 10000, 10000, 10001)
	if p := deriveRates(a, b, time.Second).Latency; p == nil || p.P99 == nil || *p.P99 != 50 {
		t.Fatal(p)
	}
}

func TestWindowLatencyRejectsInconsistentBuckets(t *testing.T) {
	for _, tc := range []string{"missing", "zero", "reset", "shrinking", "delta", "schema", "unit", "infinite", "total", "order", "wrong_type"} {
		t.Run(tc, func(t *testing.T) {
			a := histSample(t, 10, 4, 6, 8)
			b := histSample(t, 16, 7, 10, 14)
			switch tc {
			case "missing":
				b = nil
			case "zero":
				b = a
			case "reset":
				b = histSample(t, 1, 1, 1, 1)
			case "shrinking":
				*b.Buckets[0].Count = 2
			case "delta":
				*b.Buckets[0].Count = 9
			case "schema":
				b.Buckets[1].Le = 6.0
			case "unit":
				b.Unit = "s"
			case "infinite":
				b.Buckets[3].Le = "Inf"
			case "total":
				*b.Count++
			case "order":
				a.Buckets[1].Le = 1.0
				b.Buckets[1].Le = 1.0
			case "wrong_type":
				b.Buckets[1].Le = []int{5}
			}
			if h := deriveLatency(a, b); h != nil {
				t.Fatal(h)
			}
		})
	}
}

func TestWindowLatencyRequiresExplicitCounts(t *testing.T) {
	for _, raw := range []string{
		`{"unit":"ms","count":100,"buckets":[{"le":1},{"le":5,"count":100},{"le":50,"count":100},{"le":"+Inf","count":100}]}`,
		`{"unit":"ms","count":100,"buckets":[{"le":1,"count":null},{"le":5,"count":100},{"le":50,"count":100},{"le":"+Inf","count":100}]}`,
		`{"unit":"ms","buckets":[{"le":1,"count":0},{"le":5,"count":0},{"le":50,"count":0},{"le":"+Inf","count":0}]}`,
	} {
		var a Histogram
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			t.Fatal(err)
		}
		if v := deriveLatency(&a, histSample(t, 200, 100, 200, 200)); v != nil {
			t.Errorf("missing counter produced %+v", v)
		}
	}
}

func TestRateWindow(t *testing.T) {
	a := Snapshot{Server: ServerInfo{PID: 12, StartedAt: "a"}, ObservedAt: "2026-12-01T01:02:03Z", Traffic: &Traffic{30, 60}}
	b := a
	b.ObservedAt = "2026-12-01T01:02:06Z"
	b.Requests.Total = 45
	b.Responses2xx = 18
	b.Responses5xx = 2
	b.Traffic = &Traffic{60, 120}
	r := deriveRates(a, b, 3*time.Second)
	if r == nil || r.QPS != 15 || r.InBPS == nil || *r.InBPS != 10 || r.OutBPS == nil || *r.OutBPS != 20 || r.ErrorRatio == nil || *r.ErrorRatio != 0.1 {
		t.Fatalf("rates %+v", r)
	}
	b.Traffic = nil
	b.Responses2xx = 0
	b.Responses5xx = 0
	r = deriveRates(a, b, 3*time.Second)
	if r == nil || r.InBPS != nil || r.OutBPS != nil || r.ErrorRatio != nil || r.QPS != 15 {
		t.Fatalf("missing bytes or no responses %+v", r)
	}
}

func TestRateResetOnGap(t *testing.T) {
	a := Snapshot{Server: ServerInfo{PID: 12, StartedAt: "a"}, ObservedAt: "2026-12-01T01:02:03Z", Requests: RequestsInfo{Total: 4}, Traffic: &Traffic{30, 60}}
	for _, change := range []func(*Snapshot){
		func(b *Snapshot) { b.Server.PID++ }, func(b *Snapshot) { b.Server.StartedAt = "b" },
		func(b *Snapshot) { b.ObservedAt = a.ObservedAt }, func(b *Snapshot) { b.ObservedAt = "2026-12-01T01:03:00Z" },
		func(b *Snapshot) { b.ObservedAt = "2026-12-01T01:02:01Z" },
		func(b *Snapshot) { b.Requests.Total-- }, func(b *Snapshot) { b.Traffic = &Traffic{0, 61} },
	} {
		b := a
		b.ObservedAt = "2026-12-01T01:02:06Z"
		change(&b)
		if r := deriveRates(a, b, 3*time.Second); r != nil {
			t.Errorf("invalid rates %+v for %+v", r, b)
		}
	}
}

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

func TestDeriveSiteRatesThreeSitesReconciliation(t *testing.T) {
	// 3 个站点：web(100 req, 0 5xx), api(60 req, 6 5xx -> 10%), static(40 req, 0 5xx, 30/40 cache hit -> 75%)
	// 总体 200 req, 6 5xx -> 3% 5xx；站点窗口增量之和与总览一致。
	a := Snapshot{
		Server:     ServerInfo{PID: 42, StartedAt: "2026-12-01T00:00:00Z"},
		ObservedAt: "2026-12-01T01:02:00Z",
		Sites: &SitesSnapshot{
			ConfigGeneration: 1,
			Sites: []SiteSnapshot{
				{SiteKey: "web.example.com:443", ServerName: "web.example.com", Port: "443", Duration: histSample(t, 0, 0, 0, 0)},
				{SiteKey: "api.example.com:443", ServerName: "api.example.com", Port: "443", Upstreams: []string{"127.0.0.1:9000"}, Duration: histSample(t, 0, 0, 0, 0)},
				{SiteKey: "static.example.com:443", ServerName: "static.example.com", Port: "443", Duration: histSample(t, 0, 0, 0, 0)},
			},
			Unattributed: SiteSnapshot{SiteKey: "_unattributed"},
		},
	}
	b := Snapshot{
		Server:       ServerInfo{PID: 42, StartedAt: "2026-12-01T00:00:00Z"},
		ObservedAt:   "2026-12-01T01:02:10Z",
		Requests:     RequestsInfo{Total: 205},
		Responses2xx: 194,
		Responses5xx: 6,
		Sites: &SitesSnapshot{
			ConfigGeneration: 1,
			Sites: []SiteSnapshot{
				{SiteKey: "web.example.com:443", ServerName: "web.example.com", Port: "443", Requests: 100, Responses2xx: 100, Duration: histSample(t, 100, 90, 98, 100)},
				{SiteKey: "api.example.com:443", ServerName: "api.example.com", Port: "443", Upstreams: []string{"127.0.0.1:9000"}, Requests: 60, Responses2xx: 54, Responses5xx: 6, Duration: histSample(t, 60, 10, 50, 59)},
				{SiteKey: "static.example.com:443", ServerName: "static.example.com", Port: "443", Requests: 40, Responses2xx: 40, CacheHits: 30, CacheLookups: 40, Duration: histSample(t, 40, 39, 40, 40)},
			},
			Unattributed: SiteSnapshot{SiteKey: "_unattributed", Requests: 5, Responses4xx: 5, Rejected: 5},
		},
	}
	overall := deriveRates(a, b, 5*time.Second)
	sites := deriveSiteRates(a, b, 5*time.Second)
	if overall == nil || sites == nil || len(sites.Sites) != 3 {
		t.Fatalf("overall=%+v sites=%+v", overall, sites)
	}
	if overall.ErrorRatio == nil || *overall.ErrorRatio < 0.029 || *overall.ErrorRatio > 0.031 {
		t.Fatalf("overall 5xx ratio = %v, want 0.03", overall.ErrorRatio)
	}
	byKey := map[string]SiteRates{}
	var sumReq uint64
	for _, s := range sites.Sites {
		byKey[s.SiteKey] = s
		sumReq += s.RequestsDelta
	}
	if sumReq != 200 {
		t.Fatalf("sum site requests = %d, want 200", sumReq)
	}
	api := byKey["api.example.com:443"]
	if api.QPS == nil || *api.QPS != 6 || api.Responses5xx != 6 || api.Completed != 60 || api.ErrorRatio == nil || *api.ErrorRatio != 0.1 {
		t.Fatalf("api rates unexpected: %+v", api)
	}
	if api.Latency == nil || api.Latency.P95 == nil || *api.Latency.P95 != 50 {
		t.Fatalf("api latency unexpected: %+v", api.Latency)
	}
	st := byKey["static.example.com:443"]
	if st.CacheHitRatio == nil || *st.CacheHitRatio != 0.75 {
		t.Fatalf("static cache hit ratio = %v, want 0.75", st.CacheHitRatio)
	}
	if sites.Unattributed == nil || sites.Unattributed.RejectedDelta != 5 {
		t.Fatalf("unattributed unexpected: %+v", sites.Unattributed)
	}
	// 实例重启（PID 变化）必须清空窗口速率，不得出现负差值。
	c := b
	c.Server.PID = 99
	resetSites := deriveSiteRates(b, c, 5*time.Second)
	if resetSites == nil || resetSites.Sites[0].QPS != nil {
		t.Fatalf("instance restart should not emit window QPS: %+v", resetSites)
	}
}

package main

import (
	"testing"
	"time"
)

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

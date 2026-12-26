package main

import (
	"strings"
	"testing"
	"time"
)

func TestAdmissionWindows(t *testing.T) {
	body := snapshotBody(17, "start", 30)
	get := func(extra string) Snapshot {
		srv := snapshotServer(t, func() string { return strings.Replace(body, "{", "{"+extra+",", 1) })
		col := Collector{URL: srv.URL, Timeout: time.Second}
		o := col.Collect(t.Context(), time.Now())
		if o.Kind != CollectOK {
			t.Fatal(o.Kind)
		}
		return o.Snapshot
	}
	for _, bad := range []string{`"admission":"unknown"`, `"admission":{"rate":0}`, `"admission":{"rate":-1,"burst":2,"rejected_total":0}`} {
		if get(bad).Admission != nil {
			t.Fatal(bad)
		}
	}
	body = strings.Replace(body, `"state":"running"`, `"state":"running","config_generation":"future-format"`, 1)
	a := get(`"admission":{"rate":100,"burst":40,"rejected_total":3}`)
	if a.Server.Generation != nil {
		t.Fatal("unknown generation")
	}
	b := get(`"admission":{"rate":100,"burst":40,"rejected_total":5}`)
	if a.Admission == nil || b.Admission == nil {
		t.Fatal("missing admission counters")
	}
	a.Server.Generation = ptr(uint64(0))
	b.Server.Generation = ptr(uint64(0))
	a.ObservedAt = "2026-12-20T12:00:00Z"
	b.ObservedAt = "2026-12-20T12:00:01Z"
	r := deriveRates(a, b, time.Second)
	if r == nil || r.RateRejected == nil || *r.RateRejected != 2 {
		t.Fatalf("%+v", r)
	}
	runner := Runner{cfg: DefaultConfig()}
	runner.cfg.Interval = Duration(time.Second)
	run := func(s Snapshot) Latest { return runner.latest(Observation{Kind: CollectOK, Snapshot: s}) }
	run(a)
	if l := run(b); l.AdmissionWindows != 1 {
		t.Fatal("no stable window")
	}
	b.Server.Generation = ptr(uint64(1))
	b.ObservedAt = "2026-12-20T12:00:02Z"
	if l := run(b); l.AdmissionWindows != 0 {
		t.Fatal("reload reused old windows")
	}
	b.Server.Generation = ptr(uint64(0))
	b.ObservedAt = "2026-12-20T12:00:01Z"
	for _, mutate := range []func(*Snapshot){
		func(s *Snapshot) { s.Server.Generation = ptr(uint64(1)) },
		func(s *Snapshot) { s.Server.Generation = nil },
		func(s *Snapshot) { s.Admission = nil },
		func(s *Snapshot) { s.Admission.Rate++ },
		func(s *Snapshot) { s.Admission.Rejected = 1 },
		func(s *Snapshot) { s.ObservedAt = "2026-12-20T12:00:02Z" },
	} {
		next := b
		copy := *b.Admission
		next.Admission = &copy
		mutate(&next)
		if r := deriveRates(a, next, time.Second); r == nil || r.RateRejected != nil {
			t.Fatalf("bad window %+v", r)
		}
	}
}

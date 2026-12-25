package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestIncidentCorrelation(t *testing.T) {
	e := newTestEngine(t, nil)
	at := ruleBaseTime
	fail := func() []Event { at = at.Add(time.Second); return e.Observe(failObservation(at, FailUnreachable)) }
	ok := func(pid int) []Event {
		at = at.Add(time.Second)
		return e.Observe(okObservation(at, pid, "s", 10, 0, 0))
	}
	first := fail()[0]
	fail()
	down := fail()[0]
	if first.Type != EventCollectError || down.Type != EventUnreachable || first.IncidentID == "" || first.IncidentID != down.IncidentID {
		t.Fatalf("different incidents %+v %+v", first, down)
	}
	if countType(ok(1), EventRecovered) != 0 {
		t.Fatal("one sample prematurely closed outage")
	}
	fail()
	ok(1)
	if countType(ok(2), EventRecovered) != 0 {
		t.Fatal("combined two instances")
	}
	good := ok(2)
	if len(good) != 1 || good[0].Type != EventRecovered || good[0].IncidentID != down.IncidentID {
		t.Fatalf("wrong recovery: %+v", good)
	}
	fail()
	fail()
	if next := fail(); countType(next, EventUnreachable) != 1 || next[len(next)-1].IncidentID == down.IncidentID {
		t.Fatal("incident id reused")
	}
}

func TestLocalHealthProbe(t *testing.T) {
	for _, tc := range []struct {
		code       int
		body, want string
	}{{200, "fast-https-ok", "healthy"}, {200, "other", "invalid"}, {302, "", "invalid"}, {500, "", "invalid"}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/fast-https-health.txt" || r.Method != "GET" {
				t.Errorf("unexpected probe %s", r.URL)
				return
			}
			w.Header().Set("Location", "http://127.0.0.1:9088/runtime")
			w.WriteHeader(tc.code)
			w.Write([]byte(tc.body))
		}))
		u, _ := url.Parse(srv.URL)
		port, _ := strconv.Atoi(u.Port())
		got := probeHealth(context.Background(), port, time.Second)
		srv.Close()
		if got != tc.want {
			t.Errorf("got %s want %s", got, tc.want)
		}
		if got := probeHealth(context.Background(), port, time.Second); got != "failed" {
			t.Fatal(got)
		}
	}
	cfg := DefaultConfig()
	cfg.HealthPort = 9088
	if cfg.Validate() == nil {
		t.Fatal("management endpoint accepted")
	}
	cfg.HealthPort = 0
	cfg.ServiceIntent = "mistyped"
	if cfg.Validate() == nil {
		t.Fatal("bad intent accepted")
	}
}

func TestNoRecoveryWithFailedProbe(t *testing.T) {
	e := newTestEngine(t, nil)
	for i := 0; i < 3; i++ {
		e.Observe(failObservation(ruleBaseTime.Add(time.Duration(i)*time.Second), FailUnreachable))
	}
	for i, probe := range []string{"healthy", "failed", "healthy", "healthy"} {
		o := okObservation(ruleBaseTime.Add(time.Duration(i+3)*time.Second), 10, "start", 1, 0, 0)
		o.Probe = probe
		if (countType(e.Observe(o), EventRecovered) == 1) != (i == 3) {
			t.Fatalf("sample %d", i)
		}
	}
}

func TestNoProbeDuringNormalTraffic(t *testing.T) {
	h := newHarness(t)
	var calls atomic.Int32
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.Write([]byte("fast-https-ok")) }))
	defer health.Close()
	u, _ := url.Parse(health.URL)
	h.runner.cfg.HealthPort, _ = strconv.Atoi(u.Port())
	h.pointAt(snapshotServer(t, func() string { return snapshotBody(1, "start", 0) }).URL)
	h.observe()
	if calls.Load() != 0 {
		t.Error("probe contributes to idle traffic")
	}
	h.clock.Advance(time.Second)
	h.pointAt(deadURL(t))
	o, _ := h.observe()
	if o.Probe != "healthy" || calls.Load() != 1 {
		t.Fatal(o.Probe, calls.Load())
	}
}

func TestResumeFromMaintenanceRechecksOutage(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Dir = t.TempDir()
	cfg.ServiceIntent = "maintenance"
	r := NewRunner(cfg, nil, nil)
	for i := range 3 {
		o := failObservation(ruleBaseTime.Add(time.Duration(i)*time.Second), FailUnreachable)
		r.engine.Observe(o)
		if err := r.sink.WriteStatus(r.statusOf(o)); err != nil {
			t.Fatal(err)
		}
	}
	cfg.ServiceIntent = "running"
	next := NewRunner(cfg, nil, nil)
	for i := range 3 {
		events := next.engine.Observe(failObservation(ruleBaseTime.Add(time.Duration(i+4)*time.Second), FailUnreachable))
		if i == 2 && countType(events, EventUnreachable) != 1 {
			t.Fatal("outage silently carried over from maintenance")
		}
	}
}

func TestExpiredAndDrainedUpstreamEvidence(t *testing.T) {
	var u UpstreamInfo
	if err := json.Unmarshal([]byte(`{"upstreams":[{"health":"unknown","last_http_status":500},{"health":"healthy","last_http_status":502,"drained":true},{"health":"unhealthy","drained":true}]}`), &u); err != nil {
		t.Fatal(err)
	}
	s := u.summary()
	if s.HTTP5xx != 0 || s.Drained != 2 || s.Unhealthy != 0 || s.Unknown != 1 {
		t.Fatalf("%+v", s)
	}
}

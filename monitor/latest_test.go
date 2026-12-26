package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLatestMetricsWithoutEvent(t *testing.T) {
	h := newHarness(t)
	h.runner.cfg.Interval = Duration(time.Second)
	i := 0
	srv := snapshotServer(t, func() string {
		i++
		raw := strings.Replace(snapshotBody(121, "start", uint64(i*11)), "10:00:00", fmt.Sprintf("10:00:%02d", i-1), 1)
		return strings.TrimSuffix(raw, "}") + `,"upstream":{"upstreams":[{"health":"unhealthy","address":"secret.example"},{"health":"unknown"},{"health":"healthy","last_http_status":500}]}}`
	})
	h.pointAt(srv.URL)
	read := func() Latest {
		raw, err := os.ReadFile(filepath.Join(h.dir, "latest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var v Latest
		if err = json.Unmarshal(raw, &v); err != nil || strings.Contains(string(raw), "secret.example") {
			t.Fatalf("%v %s", err, raw)
		}
		return v
	}
	h.observe()
	if v := read(); v.Rates != nil || v.Collection != "ok" {
		t.Fatalf("%+v", v)
	}
	h.clock.Advance(time.Second)
	_, events := h.observe()
	v := read()
	if len(events) != 0 || v.Rates == nil || v.Rates.QPS != 11 || v.Upstream == nil || v.Upstream.Unhealthy != 1 || v.Upstream.Unknown != 1 || v.Upstream.HTTP5xx != 1 {
		t.Fatalf("%+v events %v", v, events)
	}
	srv.Close()
	h.clock.Advance(time.Second)
	h.observe()
	f := read()
	if f.Collection != "unreachable" || f.LastSuccess != v.LastSuccess || f.Rates != nil || f.Requests != nil {
		t.Fatalf("failed round reused old metrics %+v", f)
	}
	h.pointAt(snapshotServer(t, func() string { return strings.Replace(snapshotBody(121, "start", 300), "10:00:00", "10:00:02", 1) }).URL)
	h.observe()
	if read().Rates != nil {
		t.Fatal("computed across collection failure")
	}
}

func TestBadSampleDoesNotLookHealthy(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(snapshotBody(12, "start", 22), `"total":22`, `"other":22`, 1),
		strings.Replace(snapshotBody(12, "start", 22), "2026-11-08T10:00:00", "2025-11-08T10:00:00", 1),
		snapshotBody(12, "start", 22),
	} {
		h := newHarness(t)
		body := snapshotBody(12, "start", 12)
		h.pointAt(snapshotServer(t, func() string { return body }).URL)
		if o, _ := h.observe(); o.Kind != CollectOK {
			t.Fatalf("first sample %v", o.Err)
		}
		last := h.runner.lastSuccess
		h.clock.Advance(time.Second)
		body = bad
		o, _ := h.observe()
		if o.Kind == CollectOK || last != h.runner.lastSuccess || h.runner.previous.Server.PID != 0 {
			t.Errorf("bad sample accepted %s", bad)
		}
	}
}

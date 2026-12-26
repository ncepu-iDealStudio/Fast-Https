package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIncidentClassification(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		intent                           ServiceIntent
		collection, process, probe, want string
	}{
		{"running", "ok", "alive", "", "normal"},
		{"maintenance", "unreachable", "absent", "", "planned_stop"},
		{"stopped", "unreachable", "unknown", "", "planned_stop"},
		{"unknown", "unreachable", "absent", "", "unavailable_unknown"},
		{"running", "unreachable", "absent", "", "process_missing"},
		{"running", "bad_json", "alive", "failed", "monitor_fault"},
		{"running", "unreachable", "alive", "healthy", "management_unavailable"},
		{"running", "unreachable", "alive", "failed", "hang_suspected"},
		{"running", "unreachable", "alive", "invalid", "probe_invalid"},
		{"running", "unreachable", "alive", "", "unavailable_unknown"},
	} {
		var h []Observation
		for i := 0; i < 3; i++ {
			h = append(h, Observation{At: now.Add(time.Duration(i) * time.Second), Collection: tc.collection, Process: tc.process, Probe: tc.probe, Instance: "a"})
		}
		d := evaluateIncident(h, tc.intent)
		if d.Classification != tc.want || d.BlockedReason == "" || d.Action == "restart" || d.At != h[2].At {
			t.Errorf("%+v got %+v", tc, d)
		}
		if tc.want == "hang_suspected" {
			if evaluateIncident(h[:2], tc.intent).Classification == tc.want {
				t.Error("premature hang")
			}
			h[2].Instance = "b"
			if evaluateIncident(h, tc.intent).Classification == tc.want {
				t.Error("mixed two processes")
			}
		}
	}
}

func TestTrendEvidence(t *testing.T) {
	var h []Observation
	for i := range 3 {
		mem := uint64(100 + i)
		h = append(h, Observation{At: time.Now().Add(time.Duration(i) * time.Second), Process: "alive", Collection: "ok", Instance: "a", Memory: &mem})
	}
	if d := evaluateIncident(h, "running"); d.Classification != "memory_rising" || d.Action != "observe" {
		t.Fatal(d)
	}
	h[2].Memory = nil
	for _, tc := range []struct{ raw, want string }{
		{`{"unknown":3}`, "normal"}, {`{"unhealthy":1,"healthy":2}`, "upstream_failure"}, {`{"unhealthy":2}`, "all_upstreams_unhealthy"}, {`{"healthy":2,"last_http_5xx":1}`, "upstream_http_error"},
	} {
		for i := range h {
			h[i].Upstream = nil
			if err := json.Unmarshal([]byte(tc.raw), &h[i].Upstream); err != nil {
				t.Fatal(err)
			}
		}
		if d := evaluateIncident(h, "running"); d.Classification != tc.want {
			t.Errorf("%s: %+v", tc.raw, d)
		}
	}
}

func TestIncidentCorrelation(t *testing.T) {
	for _, intent := range []string{"running", "maintenance"} {
		dir := t.TempDir()
		st := mustStore(t, dir)
		defer st.Close()
		incident := strings.Repeat("f", 32)
		start := time.Now().UTC().Truncate(time.Second)
		for i, kind := range []string{"collect_error", "unreachable", "recovered"} {
			n := 1 + 2*i
			var history []map[string]any
			for j := 0; j < n && j < 3; j++ {
				history = append(history, map[string]any{"at": start.Add(time.Duration(j) * time.Second), "collection": "unreachable", "process": "alive", "instance": "pid1", "probe": "healthy"})
			}
			at := start.Add(time.Duration(n-1) * time.Second)
			input, _ := json.Marshal(map[string]any{"type": kind, "time": at, "incident_id": incident, "evidence": map[string]any{"intent": intent, "interval_ms": 1000, "history": history}})
			ev, err := parseLine(string(input))
			if err != nil {
				t.Fatal(err)
			}
			id := eventID(ev)
			if _, err = st.InsertEvent(ev, id, at); err != nil {
				t.Fatal(err)
			}
			if err = st.saveContext("t_"+id, `{"runtime":"unavailable"}`, at); err != nil {
				t.Fatal(err)
			}
			if _, err = DiagnosePending(dir, at, nil); err != nil {
				t.Fatal(err)
			}
			var count int
			if err = st.db.QueryRow("SELECT count(*) FROM agent_task WHERE status IN ('ESCALATED','WAITING_HUMAN','WAITING_APPROVAL')").Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := 0
			if i == 1 && intent == "running" {
				want = 1
			}
			if count != want {
				t.Errorf("%s after %s: %d open want %d", intent, kind, count, want)
			}
		}
		var alerts, approvals int
		if err := st.db.QueryRow("SELECT count(*),(SELECT count(*) FROM agent_approval) FROM agent_audit WHERE kind='escalation'").Scan(&alerts, &approvals); err != nil {
			t.Fatal(err)
		}
		if approvals != 0 || alerts > 1 || (intent == "maintenance" && alerts != 0) {
			t.Fatalf("alerts=%d approvals=%d", alerts, approvals)
		}
	}
}

func TestLiveTriage(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	data, _ := json.Marshal(map[string]any{"schema_version": "1", "sampled_at": now, "collection": "unreachable", "interval_ms": 1000, "evidence": map[string]any{"interval_ms": 1000, "intent": "running", "history": []map[string]any{{"at": now, "collection": "unreachable", "process": "absent"}}}})
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	raw, _, err := readObservation(dir)
	if err != nil || !strings.Contains(string(raw), `"classification":"observing"`) {
		t.Fatalf("%v %s", err, raw)
	}
}

func TestEvidenceTiming(t *testing.T) {
	at := time.Now().UTC()
	e := incidentEvidence{Interval: 1000, History: []Observation{{At: at.Add(-5 * time.Second), Collection: "unreachable"}, {At: at, Collection: "unreachable"}}}
	if e.evaluate(at) != nil {
		t.Fatal("gap accepted")
	}
	e.History = e.History[1:]
	if e.evaluate(at.Add(time.Minute)) != nil {
		t.Fatal("mismatched event accepted")
	}
	e.History[0].Collection = "ok"
	e.Recovering = true
	if d := e.evaluate(at); d == nil || d.Classification != "recovering" {
		t.Fatal(d)
	}
}

func TestLoadTrend(t *testing.T) {
	var history []Observation
	for i := range 3 {
		var s Observation
		if err := json.Unmarshal([]byte(`{"collection":"ok","instance":"same","rates":{"http_5xx_ratio":0.2,"qps":1}}`), &s); err != nil {
			t.Fatal(err)
		}
		s.Rates.QPS += float64(i)
		history = append(history, s)
	}
	if d := evaluateIncident(history, "running"); d.Classification != "load_rising" || d.Action != "observe" {
		t.Fatal(d)
	}
	history[1].Rates.ErrorRatio = nil
	if d := evaluateIncident(history, "running"); d.Classification != "normal" {
		t.Fatal(d)
	}
}

func TestRecoveryDoesNotHideProbeFailure(t *testing.T) {
	at := time.Now().UTC()
	for _, probe := range []string{"failed", "invalid"} {
		e := incidentEvidence{Interval: 1000, Recovering: true, History: []Observation{{At: at, Collection: "ok", Probe: probe}}}
		if d := e.evaluate(at); d == nil || d.Action != "check_probe" {
			t.Fatal(d)
		}
	}
}

package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDistinctIncidents(t *testing.T) {
	e := newTestEngine(t, nil)
	seen := map[string]bool{}
	for cycle := 0; cycle < 2; cycle++ {
		at := ruleBaseTime.Add(time.Duration(cycle) * time.Minute)
		var pair []Event
		for i := 0; i < 3; i++ {
			pair = append(pair, e.Observe(failObservation(at.Add(time.Duration(i)*time.Second), FailStatus))...)
		}
		for _, offset := range []time.Duration{4, 5} {
			pair = append(pair, e.Observe(okObservation(at.Add(offset*time.Second), 42, "same", 0, 0, 0))...)
		}
		incident := ""
		for _, ev := range pair {
			if ev.Type != EventUnreachable && ev.Type != EventRecovered {
				continue
			}
			raw, _ := json.Marshal(ev)
			var v struct {
				ID string `json:"incident_id"`
			}
			json.Unmarshal(raw, &v)
			if len(v.ID) != 32 || (incident != "" && incident != v.ID) {
				t.Errorf("unpaired %s", raw)
			}
			incident = v.ID
			id := eventID(ev)
			if seen[id] {
				t.Errorf("repeated event %s", id)
			}
			seen[id] = true
		}
	}
	if len(seen) != 4 {
		t.Fatalf("got %d unique events", len(seen))
	}
}

func TestRunnerRemembersIncident(t *testing.T) {
	cfg := Config{Interval: Duration(DefaultInterval), Dir: t.TempDir(), SnapshotURL: "http://127.0.0.1:9088/runtime"}
	r := NewRunner(cfg, nil, nil)
	for i := 0; i < 3; i++ {
		obs := failObservation(ruleBaseTime.Add(time.Duration(i)*time.Second), FailStatus)
		r.engine.Observe(obs)
		if err := r.sink.WriteStatus(r.statusOf(obs)); err != nil {
			t.Fatal(err)
		}
	}
	restarted := NewRunner(cfg, nil, nil)
	restarted.engine.Observe(okObservation(ruleBaseTime.Add(time.Minute), 8, "new", 0, 0, 0))
	events := restarted.engine.Observe(okObservation(ruleBaseTime.Add(time.Minute+time.Second), 8, "new", 0, 0, 0))
	for _, ev := range events {
		if ev.Type == EventRecovered && ev.IncidentID == r.engine.incidentID && ev.IncidentID != "" {
			return
		}
	}
	t.Fatal("restart lost open incident")
}

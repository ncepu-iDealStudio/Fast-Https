package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const incidentA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const incidentB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func alertEvent(kind, id, intent string, at time.Time) lineEvent {
	e := incidentEvidence{IncidentID: id, Intent: ServiceIntent(intent), Interval: 5000}
	for i := 2; i >= 0; i-- {
		c := "unreachable"
		if kind == "recovered" && i < 2 {
			c = "ok"
		}
		e.History = append(e.History, Observation{At: at.Add(-time.Duration(i) * 5 * time.Second), Collection: c, Instance: "sensitive-example"})
	}
	raw, _ := json.Marshal(e)
	return lineEvent{Time: at.Format(time.RFC3339Nano), Type: kind, IncidentID: id, Evidence: raw, Message: "sensitive-example 10.3.4.5"}
}

func insertAlertEvent(t *testing.T, st *Store, ev lineEvent, now time.Time) {
	t.Helper()
	if _, err := st.InsertEvent(ev, eventID(ev), now); err != nil {
		t.Fatal(err)
	}
}

func alertStates(t *testing.T, st *Store, want string) {
	t.Helper()
	var got string
	err := st.db.QueryRow("SELECT coalesce(group_concat(phase||'/'||status,','),'') FROM (SELECT phase,status FROM agent_alert ORDER BY id)").Scan(&got)
	if err != nil || got != want {
		t.Fatalf("alerts %q, want %q, err=%v", got, want, err)
	}
}

func TestAlertIncidentAndRestart(t *testing.T) {
	records := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Content struct{ Text string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		for _, key := range []string{incidentA, "时间", "影响", "证据", "建议"} {
			if !strings.Contains(body.Content.Text, key) {
				t.Error(body)
			}
		}
		if strings.Contains(body.Content.Text, "sensitive") || strings.Contains(body.Content.Text, "10.3.4.5") {
			t.Error(body)
		}
		records <- r.Header.Get("X-Alert-ID")
		fmt.Fprint(w, `{"code":0}`)
	}))
	defer srv.Close()
	sink := localSink(t, srv)
	dir := t.TempDir()
	st := mustStore(t, dir)
	now := time.Now().UTC()
	insertAlertEvent(t, st, alertEvent("unreachable", incidentB, "running", now), now)
	st.alertTarget = sink.target
	for _, ev := range []lineEvent{
		alertEvent("unreachable", incidentB, "maintenance", now),
		alertEvent("unreachable", "bad", "running", now),
		alertEvent("5xx_ratio", incidentB, "running", now.Add(-time.Hour)),
		alertEvent("collect_error", incidentA, "running", now),
		alertEvent("recovered", incidentB, "running", now),
	} {
		ev.EventID = ""
		ev.Message += string(ev.Evidence)
		insertAlertEvent(t, st, ev, now)
	}
	alertStates(t, st, "")
	down := alertEvent("unreachable", incidentA, "running", now)
	insertAlertEvent(t, st, down, now)
	down.Message = "duplicate"
	insertAlertEvent(t, st, down, now)
	alertStates(t, st, "initial/pending")
	deliver(t, st, sink, now)
	st.Close()
	st = mustStore(t, dir)
	defer st.Close()
	st.alertTarget = sink.target
	deliver(t, st, sink, now.Add(5*time.Second))
	alertStates(t, st, "initial/sent")
	for _, sec := range []int{55, 60, 65} {
		at := now.Add(time.Duration(sec) * time.Second)
		evidence := alertEvent("unreachable", incidentA, "running", at).Evidence
		raw, _ := json.Marshal(map[string]any{"schema_version": "1", "sampled_at": at, "interval_ms": 5000, "collection": "unreachable", "evidence": evidence})
		if err := os.WriteFile(filepath.Join(dir, "latest.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := st.escalateAlert(sink.target, dir, at); err != nil {
			t.Fatal(err)
		}
		if sec == 55 {
			alertStates(t, st, "initial/sent")
		}
		deliver(t, st, sink, at)
	}
	up := alertEvent("recovered", incidentA, "running", now.Add(70*time.Second))
	insertAlertEvent(t, st, up, now.Add(70*time.Second))
	deliver(t, st, sink, now.Add(71*time.Second))
	insertAlertEvent(t, st, up, now.Add(73*time.Second))
	alertStates(t, st, "initial/sent,escalated/sent,recovered/sent")
	var received []string
	for len(records) > 0 {
		received = append(received, <-records)
	}
	if strings.Join(received, ",") != incidentA+".initial,"+incidentA+".escalated,"+incidentA+".recovered" {
		t.Fatal(received)
	}
	if n, err := st.AuditCount("alert"); err != nil || n != 3 {
		t.Fatal(n, err)
	}
}

func localSink(t *testing.T, srv *httptest.Server) *alertSink {
	t.Helper()
	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	sink, err := newAlertSink(Config{AlertChannel: "local", AlertLocalPort: port})
	if err != nil {
		t.Fatal(err)
	}
	return sink
}

func deliver(t *testing.T, st *Store, sink *alertSink, now time.Time) {
	t.Helper()
	if err := st.deliverAlert(context.Background(), sink, now); err != nil {
		t.Fatal(err)
	}
}

func TestAlertRateRetryAndRecovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":11232,"msg":"sensitive-example"}`)
	}))
	defer srv.Close()
	sink := localSink(t, srv)
	dir := t.TempDir()
	st := mustStore(t, dir)
	st.alertTarget = sink.target
	now := time.Now().UTC()
	for _, id := range []string{incidentA, incidentB} {
		insertAlertEvent(t, st, alertEvent("unreachable", id, "running", now), now)
	}
	deliver(t, st, sink, now)
	st.Close()
	st = mustStore(t, dir)
	defer st.Close()
	st.alertTarget = sink.target
	deliver(t, st, sink, now.Add(time.Second))
	alertStates(t, st, "initial/retry,initial/pending")
	deliver(t, st, sink, now.Add(3*time.Second))
	alertStates(t, st, "initial/retry,initial/retry")
	insertAlertEvent(t, st, alertEvent("recovered", incidentA, "running", now.Add(4*time.Second)), now.Add(4*time.Second))
	alertStates(t, st, "initial/superseded,initial/retry,recovered/superseded")
	var n int
	if err := st.db.QueryRow("SELECT count(*) FROM agent_audit WHERE kind='alert' AND payload_json LIKE '%sensitive-example%'").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

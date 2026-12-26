package main

import (
	"context"
	"encoding/json"
	"fast-https/agent/model"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIncidentRecoveryWithoutSnapshot(t *testing.T) {
	dir := t.TempDir()
	st := mustStore(t, dir)
	defer st.Close()
	for i, kind := range []string{"unreachable", "unreachable", "recovered", "recovered"} {
		id := strings.Repeat(string(rune('a'+i)), 32)
		incident := strings.Repeat(string(rune('a'+i%2)), 32)
		ev, err := parseLine(`{"type":"` + kind + `","incident_id":"` + incident + `"}`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.InsertEvent(ev, id, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := st.saveContext("t_"+id, "{}", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := DiagnosePending(dir, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRow("SELECT count(*) FROM agent_task WHERE status='COMPLETED'").Scan(&n); err != nil || n != 4 {
		t.Fatalf("completed=%d err=%v", n, err)
	}
}

type checkedNarrator struct{ t *testing.T }

func (p checkedNarrator) Generate(_ context.Context, r model.Request) (*model.Response, error) {
	if strings.Contains(r.User, "sensitive-example") || strings.Contains(r.User, "10.3.4.5") {
		p.t.Error("raw message reached model")
	}
	return &model.Response{Provider: "local", Content: json.RawMessage(`{"explanation":"服务不可用"}`)}, nil
}
func TestNarrationPrivacyAudit(t *testing.T) {
	dir := seedTask(t, "unreachable", "sensitive-example 10.3.4.5", strings.Repeat("c", 32), "", "{}")
	if _, err := DiagnosePending(dir, time.Now(), checkedNarrator{t}); err != nil {
		t.Fatal(err)
	}
	st := mustStore(t, dir)
	defer st.Close()
	var raw string
	if err := st.db.QueryRow("SELECT payload_json FROM agent_audit WHERE kind='model_call'").Scan(&raw); err != nil || !strings.Contains(raw, "duration_ms") || strings.Contains(raw, "sensitive-example") {
		t.Errorf("audit %s %v", raw, err)
	}
}
func TestOfflineRotation(t *testing.T) {
	d := t.TempDir()
	s := t.TempDir()
	now := time.Now()
	for i, name := range []string{"one", "two", "three"} {
		if i == 1 {
			f, err := os.OpenFile(filepath.Join(d, eventsFile), os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString("{\"type\":\"extra\"}\n")
			f.Close()
		}
		if i > 0 {
			if err := os.Rename(filepath.Join(d, eventsFile), filepath.Join(d, eventsFile+".1")); err != nil {
				t.Fatal(err)
			}
		}
		writeEvents(t, d, "{\"type\":\""+name+"\"}\n")
		if i == 0 {
			if _, err := IngestOnce(d, s, now); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			if err := os.Rename(filepath.Join(d, eventsFile+".1"), filepath.Join(d, eventsFile+".2")); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, err := IngestOnce(d, s, now)
	if err != nil || r.Added != 3 {
		t.Fatalf("added=%d %v", r.Added, err)
	}
}

func TestUnrelatedProxyGroups(t *testing.T) {
	doc := `{"runtime":{"upstreams":[{"location_ids":[1],"address":"a","health":"unhealthy"},{"location_ids":[1],"address":"b","health":"healthy"},{"location_ids":[2],"address":"c","health":"healthy"}]}}`
	for _, kind := range []string{"port_unreachable", "http_5xx_spike"} {
		if len(drainStep(kind, doc)) > 0 {
			t.Error("global failure attributed to unrelated site")
		}
	}
}
func TestStructuredCounters(t *testing.T) {
	raw := `{"commands":{"test":{"responses_502_total":999}},"runtime":{"responses_502_total":4}}`
	if value, ok := jsonNumber(raw, "responses_502_total"); !ok || value != "4" {
		t.Fatal(value)
	}
}
func TestCertVersionAndIdentity(t *testing.T) {
	for _, item := range []struct {
		name, expires string
		want          int
	}{{"not-a.pem", "2027-01-01T00:00:00Z", 1}, {"a.pem", "2026-01-01T00:00:00Z", 1}, {"a.pem", "2027-01-01T00:00:00Z", 0}} {
		mon := t.TempDir()
		writeEvents(t, mon, `{"type":"certificate_expiring","message":"certificate expiring: `+item.name+` days_left=9","not_after":"`+item.expires+`"}`+"\n")
		n, err := PollCerts(mon, t.TempDir(), "fast-https", 30, func(context.Context, string, ...string) ([]byte, error) {
			return []byte(`{"ok":true,"data":{"certificates":[{"domains":["a.example"],"file":"cert/a.pem","not_after":"2027-01-01T00:00:00Z","days_left":9}]}}`), nil
		}, time.Now())
		if err != nil || n != item.want {
			t.Errorf("%+v: %d %v", item, n, err)
		}
	}
}

func TestNoFailoverToHTTP500(t *testing.T) {
	doc := `{"runtime":{"upstreams":[{"location_ids":[1],"address":"a","health":"unhealthy"},{"location_ids":[1],"address":"b","health":"healthy","last_http_status":500}]}}`
	if len(drainStep("http_5xx_spike", doc)) != 0 {
		t.Fatal("selected failing HTTP backend as backup")
	}
}

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAlertRestartWithUnconsumedRecovery(t *testing.T) {
	posted := make(chan bool, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted <- true
		fmt.Fprint(w, `{"code":0}`)
	}))
	defer srv.Close()
	now := time.Now().UTC()
	cfg := defaultConfig()
	cfg.alerts = localSink(t, srv)
	cfg.StateDir = t.TempDir()
	cfg.MonitorDir = t.TempDir()
	cfg.FastHTTPSBin = filepath.Join(cfg.StateDir, "missing")
	cfg.RuntimeURL = "http://127.0.0.1:1/runtime"
	st := mustStore(t, cfg.StateDir)
	defer st.Close()
	st.alertTarget = cfg.alerts.target
	insertAlertEvent(t, st, alertEvent("unreachable", incidentA, "running", now.Add(-time.Minute)), now)
	raw, _ := json.Marshal(alertEvent("recovered", incidentA, "running", now))
	writeEvents(t, cfg.MonitorDir, string(raw)+"\n")
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() { defer close(done); st.watchAlerts(ctx, cfg) }()
	defer func() { cancel(); <-done }()
	select {
	case <-posted:
		t.Fatal("sent before reading recovery")
	case <-time.After(200 * time.Millisecond):
	}
	if err := runEventCycle(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	alertStates(t, st, "initial/superseded,recovered/superseded")
}

func TestAlertStaleAndStillDown(t *testing.T) {
	dir := t.TempDir()
	st := mustStore(t, dir)
	defer st.Close()
	st.alertTarget = "lab"
	now := time.Now().UTC()
	old := now.Add(-time.Hour)
	insertAlertEvent(t, st, alertEvent("unreachable", incidentA, "running", old), old)
	insertAlertEvent(t, st, alertEvent("unreachable", incidentB, "running", old), now)
	if _, err := st.claimAlert(t.Context(), "lab", now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale claim %v", err)
	}
	for _, sample := range []struct {
		at     time.Time
		intent string
		want   bool
	}{{old, "running", false}, {now, "maintenance", false}, {now, "running", true}} {
		evidence := alertEvent("unreachable", incidentB, sample.intent, sample.at).Evidence
		body, _ := json.Marshal(map[string]any{"schema_version": "1", "sampled_at": sample.at, "interval_ms": 5000, "collection": "unreachable", "evidence": evidence})
		if err := os.WriteFile(filepath.Join(dir, "latest.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
		if err := st.escalateAlert("lab", dir, now); err != nil {
			t.Fatal(err)
		}
		a, err := st.claimAlert(t.Context(), "lab", now)
		if sample.want {
			if err != nil || a.phase != "escalated" || a.incident != incidentB {
				t.Fatal(a, err)
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(a, err)
		}
	}
}

func TestAlertRecoveryDuringDelivery(t *testing.T) {
	for _, result := range []string{"retry", "failed", "sent", "unknown"} {
		t.Run(result, func(t *testing.T) {
			st := mustStore(t, t.TempDir())
			defer st.Close()
			st.alertTarget = "lab"
			now := time.Now().UTC()
			insertAlertEvent(t, st, alertEvent("unreachable", incidentA, "running", now), now)
			a, err := st.claimAlert(t.Context(), "lab", now)
			if err != nil {
				t.Fatal(err)
			}
			up := alertEvent("recovered", incidentA, "running", now.Add(time.Second))
			insertAlertEvent(t, st, up, now.Add(time.Second))
			if err := st.finishAlert(a, &alertSink{target: "lab"}, now, result, "test"); err != nil {
				t.Fatal(err)
			}
			r, err := st.claimAlert(t.Context(), "lab", now.Add(3*time.Second))
			if result == "sent" || result == "unknown" {
				if err != nil || r.phase != "recovered" {
					t.Fatal(r, err)
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("orphan recovery", r, err)
			}
		})
	}
}

func TestAlertStaleOrUnrelatedRecovery(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.alertTarget = "lab"
	now := time.Now().UTC()
	insertAlertEvent(t, st, alertEvent("unreachable", incidentA, "running", now), now)
	a, err := st.claimAlert(t.Context(), "lab", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.finishAlert(a, &alertSink{target: "lab"}, now, "sent", "accepted"); err != nil {
		t.Fatal(err)
	}
	up := alertEvent("recovered", incidentA, "running", now.Add(time.Minute))
	bad := up
	bad.Evidence = alertEvent("recovered", incidentB, "running", now.Add(time.Minute)).Evidence
	bad.Message = "wrong"
	insertAlertEvent(t, st, bad, now.Add(time.Minute))
	alertStates(t, st, "initial/sent")
	insertAlertEvent(t, st, up, now.Add(time.Hour))
	if _, err := st.claimAlert(t.Context(), "lab", now.Add(time.Hour)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("stale recovery", err)
	}
}

func TestAlertCertificateAcrossDays(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.alertTarget = "lab"
	now := time.Now().UTC()
	run := func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"ok":true,"data":{"certificates":[{"domains":["abc.test"],"file":"cert/site.pem","not_after":"2027-01-01T08:00:00+08:00","days_left":3}]}}`), nil
	}
	if _, err := st.pollCerts(t.Context(), t.TempDir(), "fast-https", 30, run, now); err != nil {
		t.Fatal(err)
	}
	for day := 0; day < 2; day++ {
		at := now.Add(time.Duration(day) * 24 * time.Hour)
		ev := lineEvent{Type: "certificate_expiring", NotAfter: "2027-01-01T00:00:00Z", Time: at.Format(time.RFC3339), Message: fmt.Sprintf("certificate expiring: site.pem days_left=%d", 3-day)}
		insertAlertEvent(t, st, ev, at)
	}
	alertStates(t, st, "initial/pending")
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestAlertCycleDoesNotWaitForDelivery(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		fmt.Fprint(w, `{"code":0}`)
	}))
	defer srv.Close()
	defer close(release)
	cfg := defaultConfig()
	cfg.StateDir = t.TempDir()
	cfg.MonitorDir = t.TempDir()
	cfg.alerts = localSink(t, srv)
	cfg.FastHTTPSBin = filepath.Join(cfg.StateDir, "missing")
	cfg.RuntimeURL = "http://127.0.0.1:1/runtime"
	now := time.Now()
	raw, _ := json.Marshal(alertEvent("unreachable", incidentA, "running", now))
	writeEvents(t, cfg.MonitorDir, string(raw)+"\n")
	if err := runEventCycle(context.Background(), cfg, false); err != nil {
		t.Fatal(err)
	}
	st := mustStore(t, cfg.StateDir)
	defer st.Close()
	alertStates(t, st, "initial/pending")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); st.watchAlerts(ctx, cfg) }()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery not started")
	}
	// 另一连接应能在发件请求未结束前处理新事件。
	insertAlertEvent(t, st, alertEvent("unreachable", incidentB, "running", now), now)
	alertStates(t, st, "initial/sending")
	if n, err := st.TaskCount(); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestAlertClaimCrashAndNewDestination(t *testing.T) {
	dir := t.TempDir()
	st := mustStore(t, dir)
	now := time.Now()
	sink, err := newAlertSink(Config{AlertChannel: "local", AlertLocalPort: 19091})
	if err != nil {
		t.Fatal(err)
	}
	st.alertTarget = sink.target
	insertAlertEvent(t, st, alertEvent("unreachable", incidentA, "running", now), now)
	if _, err = st.claimAlert(context.Background(), "different", now); err == nil {
		t.Fatal("cross destination")
	}
	if _, err = st.claimAlert(context.Background(), sink.target, now); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st = mustStore(t, dir)
	defer st.Close()
	deliver(t, st, sink, now.Add(31*time.Second))
	alertStates(t, st, "initial/unknown")
}

func TestAlertCertWithoutIncident(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.alertTarget = "test"
	now := time.Now()
	ev := lineEvent{Type: "certificate_expiring", Message: "private.example", Time: now.Format(time.RFC3339)}
	insertAlertEvent(t, st, ev, now)
	a, err := st.claimAlert(context.Background(), "test", now)
	if err != nil || a.incident != eventID(ev) {
		t.Fatal(a, err)
	}
}

func TestAlertSupplementaryCertificate(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.alertTarget = "test"
	run := func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"ok":true,"data":{"certificates":[{"domains":["abc.test"],"not_after":"2027-01-01T00:00:00Z","days_left":3}]}}`), nil
	}
	if _, err := st.pollCerts(context.Background(), t.TempDir(), "fast-https", 30, run, time.Now()); err != nil {
		t.Fatal(err)
	}
	alertStates(t, st, "initial/pending")
}

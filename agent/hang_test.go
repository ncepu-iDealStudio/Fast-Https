package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHangConfigOptIn(t *testing.T) {
	t.Setenv("FASTHTTPS_RUNTIME_URL", "")
	path := filepath.Join(t.TempDir(), "agent.json")
	for _, tc := range []struct {
		raw              string
		enabled, invalid bool
	}{
		{`{}`, false, false},
		{`{"auto_restart_hang":true}`, false, true},
		{`{"auto_restart_hang":true,"health_port":9088}`, false, true},
		{`{"auto_restart_hang":true,"health_port":9089}`, false, true},
		{`{"auto_restart_hang":true,"health_port":8000,"runtime_url":"http://example.invalid/runtime"}`, false, true},
		{`{"auto_restart_hang":true,"health_port":8000}`, true, false},
	} {
		if err := os.WriteFile(path, []byte(tc.raw), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if (err != nil) != tc.invalid || cfg.AutoRestartHang != tc.enabled {
			t.Fatal(tc.raw, err)
		}
	}
}

func TestHangSystemdOnlyTriesRunningUnit(t *testing.T) {
	_, s := recoveryFixture()
	calls := 0
	run := func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		calls++
		if bin != "/usr/bin/systemctl" || strings.Join(args, " ") != "--user --no-ask-password --no-block --job-mode=fail try-restart fast-https.service" {
			t.Fatal(bin, args)
		}
		return nil, nil
	}
	for _, state := range []string{"inactive", "failed", "deactivating", "active"} {
		m := s.Manager
		m.Scope, m.Active = "user", state
		if err := tryRestartSystemd(t.Context(), m, run); (err == nil) != (state == "active") {
			t.Fatal(state, err)
		}
	}
	s.Manager.Scope = "--host=other"
	if err := tryRestartSystemd(t.Context(), s.Manager, run); err == nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestHangProbeRequiresSilentConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthy":
			fmt.Fprint(w, "fast-https-ok")
		case "/redirect":
			http.Redirect(w, r, "/healthy", 302)
		case "/timeout":
			<-r.Context().Done()
		case "/partial":
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			http.Error(w, "busy", 503)
		}
	}))
	defer srv.Close()
	for path, want := range map[string]string{"/healthy": "healthy", "/timeout": "timeout", "/redirect": "invalid", "/partial": "invalid", "/busy": "invalid"} {
		if got := checkHangEndpoint(t.Context(), srv.URL+path, 300*time.Millisecond); got != want {
			t.Fatal(path, got)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if checkHangEndpoint(ctx, srv.URL, time.Second) != "invalid" {
		t.Fatal("cancellation treated as a hang")
	}
	srv.Close()
	if checkHangEndpoint(t.Context(), srv.URL, time.Second) != "invalid" {
		t.Fatal("connection refused treated as a hang")
	}
}

func TestHangEligibility(t *testing.T) {
	for _, tc := range []string{"eligible", "disabled", "maintenance", "stale", "manager_changed", "bad_config", "probe_mismatch", "no_baseline", "different_process", "single_channel", "short_history", "missing_incident", "busy"} {
		t.Run(tc, func(t *testing.T) {
			d, s := recoveryFixture()
			for i := range 3 {
				s.History = append(s.History, Observation{At: s.Now.Add(time.Duration(i-2) * time.Second), Instance: s.Instance, Process: "alive", Probe: "failed", Collection: "unreachable"})
			}
			cfg := defaultConfig()
			cfg.AutoRestartHang, cfg.HealthPort = true, 8000
			sample := &liveSample{decision: &d, evidence: &incidentEvidence{HealthPort: 8000}}
			c := hangController{baseline: s.Instance}
			switch tc {
			case "disabled":
				cfg.AutoRestartHang = false
			case "maintenance":
				s.Intent = "maintenance"
			case "stale":
				s.Now = s.Now.Add(3 * time.Second)
			case "manager_changed":
				s.Manager.Instance = "101:51"
			case "bad_config":
				s.ConfigOK = false
			case "probe_mismatch":
				cfg.HealthPort++
			case "no_baseline":
				c.baseline = ""
			case "different_process":
				s.History[1].Instance = "101:51"
			case "single_channel":
				s.History[0].Probe = "healthy"
			case "short_history":
				s.History = s.History[1:]
			case "missing_incident":
				s.Incident = ""
			case "busy":
				s.Manager.Busy = true
			}
			if c.eligible(cfg, sample, s) != (tc == "eligible") {
				t.Fatal(tc)
			}
		})
	}
}

func TestHangDurableClaimAndCooldown(t *testing.T) {
	dir := t.TempDir()
	a, b := mustStore(t, dir), mustStore(t, dir)
	d, s := recoveryFixture()
	p := planRecovery(d, s)
	p.DryRun = false
	var claimed atomic.Int32
	var wg sync.WaitGroup
	for _, st := range []*Store{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := st.claimHang(t.Context(), p, s.Now)
			if err != nil {
				t.Error(err)
			}
			if ok {
				claimed.Add(1)
			}
		}()
	}
	wg.Wait()
	a.Close()
	b.Close()
	if claimed.Load() != 1 {
		t.Fatalf("claims = %d", claimed.Load())
	}
	st := mustStore(t, dir)
	defer st.Close()
	if err := st.expireHangAttempts(s.Now.Add(proposalLifetime)); err != nil {
		t.Fatal(err)
	}
	if found, err := st.checkHangAttempt(&p, d, s); err != nil || !found || p.Reason != "unconfirmed" {
		t.Fatal(found, p, err)
	}
	if ok, err := st.claimHang(t.Context(), p, s.Now.Add(time.Hour)); err != nil || ok {
		t.Fatal("replayed after interruption", err)
	}
	p.Incident = strings.Repeat("b", 32)
	if ok, err := st.claimHang(t.Context(), p, s.Now.Add(9*time.Minute)); err != nil || ok {
		t.Fatal("lost cooldown", err)
	}
	if ok, err := st.claimHang(t.Context(), p, s.Now.Add(recoveryCooldown)); err != nil || !ok {
		t.Fatal("cooldown did not expire", err)
	}
}

func TestHangVerificationNeedsNewHealthyPair(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	d, s := recoveryFixture()
	p := planRecovery(d, s)
	p.DryRun = false
	p.Baseline = true
	if ok, err := st.claimHang(t.Context(), p, s.Now); err != nil || !ok {
		t.Fatal(err)
	}
	if err := st.finishHang(p, "claimed", "requested", s.Now); err != nil {
		t.Fatal(err)
	}
	for i, instance := range []string{s.Instance, s.Instance, "101:51", "101:51"} {
		s.Now = s.Now.Add(time.Second)
		d.At, s.Instance, s.Manager.Instance = s.Now, instance, instance
		if i >= 2 {
			s.Manager.PID = 101
		}
		s.History = append(s.History, Observation{At: s.Now, Instance: instance, Process: "alive", Collection: "ok", Probe: "healthy"})
		if ok, err := st.checkHangAttempt(&p, d, s); err != nil || !ok || (p.Reason == "recovery_verified") != (i == 3) {
			t.Fatal(i, p, err)
		}
	}
}

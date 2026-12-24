package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func (st *Store) recordSimulation(d Decision, s RecoveryState) (RecoveryPlan, error) {
	tx, err := st.db.Begin()
	if err != nil {
		return RecoveryPlan{}, err
	}
	defer tx.Rollback()
	if err = lockOtherIncidents(tx, s.Manager.Scope, s.Incident, s.Now); err != nil {
		return RecoveryPlan{}, err
	}
	p, err := recordSimulation(tx, d, s)
	if err != nil {
		return RecoveryPlan{}, err
	}
	return p, tx.Commit()
}

func TestSimulationDoesNotReviveAfterFailedRecheck(t *testing.T) {
	for _, tc := range []string{"config", "failed", "maintenance", "instance", "manager_lost", "expiry"} {
		t.Run(tc, func(t *testing.T) {
			d, s := recoveryFixture()
			dir := t.TempDir()
			st := mustStore(t, dir)
			p, err := st.recordSimulation(d, s)
			if err != nil || p.Decision != "request_approval" {
				t.Fatal(p, err)
			}
			next := s
			switch tc {
			case "config":
				next.ConfigOK = false
			case "failed":
				next.Manager.Active = "failed"
			case "maintenance":
				next.Intent = "maintenance"
			case "instance":
				next.Manager.Instance = "100:77"
			case "manager_lost":
				next.Manager.Available = false
			case "expiry":
				next.Now = p.ExpiresAt
			}
			changed := d
			changed.At = next.Now
			if p, err := st.recordSimulation(changed, next); err != nil || p.Decision == "request_approval" {
				t.Fatal(p, err)
			}
			st.Close()
			st = mustStore(t, dir)
			defer st.Close()
			p, err = st.recordSimulation(d, s)
			if err != nil || p.Reason != "incident_locked" {
				t.Fatal("proposal revived", p, err)
			}
		})
	}
}

func TestMetricsDeriveRecoveryFromTrustedInputs(t *testing.T) {
	cfg := defaultConfig()
	cfg.StateDir, cfg.MonitorDir = t.TempDir(), t.TempDir()
	st := mustStore(t, cfg.StateDir)
	defer st.Close()
	for _, withEvidence := range []bool{true, false} {
		now := time.Now().UTC()
		doc := map[string]any{"schema_version": "1", "sampled_at": now, "interval_ms": 1000, "collection": "unreachable",
			"Recovery": map[string]any{"decision": "request_approval"}, "triage": map[string]any{"classification": "hang_suspected"}}
		if withEvidence {
			doc["evidence"] = incidentEvidence{Intent: "maintenance", Interval: 1000, History: []Observation{{At: now, Collection: "unreachable"}}}
		}
		raw, _ := json.Marshal(doc)
		if err := os.WriteFile(filepath.Join(cfg.MonitorDir, "latest.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := runCycle(t.Context(), cfg, false); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := st.db.QueryRow("SELECT sample FROM agent_observation").Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(stored, "request_approval") || strings.Contains(stored, "hang_suspected") ||
			withEvidence && !strings.Contains(stored, "intent_not_running") {
			t.Fatal(stored)
		}
	}
}

func recoveryFixture() (Decision, RecoveryState) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	return Decision{At: now, Classification: "hang_suspected"}, RecoveryState{
		Now: now, Interval: time.Second, Intent: "running", Incident: strings.Repeat("a", 32), Instance: "100:50", ConfigOK: true,
		Manager: ManagerStatus{Available: true, Scope: "system", Active: "active", Sub: "running", Result: "success", PID: 100, Instance: "100:50"},
	}
}

func TestSimulationRequiresNewHealthyInstance(t *testing.T) {
	for _, tc := range []string{"new", "old", "one", "probe", "mixed", "gap", "prior", "busy", "repeat"} {
		t.Run(tc, func(t *testing.T) {
			d, s := recoveryFixture()
			st := mustStore(t, t.TempDir())
			defer st.Close()
			if _, err := st.recordSimulation(d, s); err != nil {
				t.Fatal(err)
			}
			s.Now = s.Now.Add(3 * time.Second)
			if tc != "old" {
				s.Instance = "101:61"
				s.Manager.PID = 101
				s.Manager.Instance = s.Instance
			}
			d.At = s.Now
			d.Classification = "normal"
			first := Observation{At: s.Now.Add(-time.Second), Collection: "ok", Probe: "healthy", Process: "alive", Instance: s.Instance}
			last := first
			last.At = s.Now
			s.History = []Observation{first, last}
			switch tc {
			case "one":
				s.History = s.History[1:]
				d.Classification = "recovering"
			case "mixed":
				s.History[0].Instance = "102:70"
			case "probe":
				s.History[0].Probe = "failed"
			case "gap":
				s.History[0].At = s.Now.Add(-6 * time.Second)
			case "prior":
				s.History[0].At = s.Now.Add(-3 * time.Second)
			case "busy":
				s.Manager.Busy = true
			case "repeat":
				s.Manager.Restarts = 2
			}
			p, err := st.recordSimulation(d, s)
			if err != nil {
				t.Fatal(err)
			}
			var result string
			if err := st.db.QueryRow("SELECT outcome FROM agent_recovery_simulation").Scan(&result); err != nil {
				t.Fatal(err)
			}
			if (result == "recovered") != (tc == "new") || (p.Reason == "recovery_verified") != (tc == "new") {
				t.Fatal(p, result)
			}
			if tc == "one" && p.Decision != "wait" {
				t.Fatal(p)
			}
		})
	}
}

func TestManagerTakesOverBeforeMonitorRefresh(t *testing.T) {
	d, s := recoveryFixture()
	st := mustStore(t, t.TempDir())
	defer st.Close()
	check := func(want string) {
		t.Helper()
		p, err := st.recordSimulation(d, s)
		if err != nil || p.Reason != want {
			t.Fatalf("want %s got %+v %v", want, p, err)
		}
	}
	check("manual_review_required")
	s.Manager.Active = "activating"
	s.Manager.Sub = "auto-restart"
	check("manager_busy")
	s.Manager.Active, s.Manager.Sub = "active", "running"
	s.Manager.PID, s.Manager.Instance, s.Manager.Restarts = 101, "101:60", 1
	s.Instance = "" // systemd 已看到新实例，Monitor 的失败样本仍属于旧进程。
	check("confirm_health")
	// Ubuntu 实测在 systemd 等待两秒时采到一次缺失进程的失败样本。
	d.Classification = "unavailable_unknown"
	s.History = []Observation{{At: d.At, Process: "unknown", Collection: "unreachable", Probe: "failed"}}
	check("confirm_health")
	s.Instance = s.Manager.Instance
	d.Classification = "recovering"
	s.Now = s.Now.Add(time.Second)
	d.At = s.Now
	check("confirm_health")
	first := Observation{At: d.At, Instance: s.Instance, Collection: "ok", Process: "alive", Probe: "healthy"}
	last := first
	last.At = first.At.Add(time.Second)
	s.History = []Observation{first, last}
	d.At, s.Now, d.Classification = last.At, last.At, "normal"
	check("recovery_verified")
}

func TestManagedIncidentCannotProposeAfterAgentRestart(t *testing.T) {
	d, s := recoveryFixture()
	dir := t.TempDir()
	st := mustStore(t, dir)
	s.Manager.Busy = true
	if p, err := st.recordSimulation(d, s); err != nil || p.Decision != "wait" {
		t.Fatal(p, err)
	}
	st.Close()
	st = mustStore(t, dir)
	defer st.Close()
	s.Manager.Busy = false
	s.Manager.Restarts++
	if p, err := st.recordSimulation(d, s); err != nil || p.Decision != "escalate" {
		t.Fatal(p, err)
	}
}

func TestLostIncidentInvalidatesPending(t *testing.T) {
	d, s := recoveryFixture()
	st := mustStore(t, t.TempDir())
	defer st.Close()
	if _, err := st.recordSimulation(d, s); err != nil {
		t.Fatal(err)
	}
	other := s
	other.Incident = ""
	if _, err := st.recordSimulation(Decision{At: s.Now, Classification: "normal"}, other); err != nil {
		t.Fatal(err)
	}
	if p, err := st.recordSimulation(d, s); err != nil || p.Decision != "escalate" {
		t.Fatal(p, err)
	}
}

func TestCancelRefreshKeepsCachedObservation(t *testing.T) {
	cfg := defaultConfig()
	cfg.MonitorDir = t.TempDir()
	st := mustStore(t, t.TempDir())
	defer st.Close()
	if _, err := st.db.Exec("INSERT INTO agent_observation VALUES(1,'previous')"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = st.refreshObservation(ctx, cfg)
	var sample string
	if err := st.db.QueryRow("SELECT sample FROM agent_observation").Scan(&sample); err != nil || sample != "previous" {
		t.Fatal(sample, err)
	}
}

func TestFailedPublicationRollsBackLock(t *testing.T) {
	cfg := defaultConfig()
	cfg.MonitorDir = t.TempDir()
	st := mustStore(t, t.TempDir())
	defer st.Close()
	d, s := recoveryFixture()
	if _, err := st.recordSimulation(d, s); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO agent_observation VALUES(1,'previous');
	CREATE TRIGGER abort_refresh BEFORE DELETE ON agent_observation BEGIN SELECT RAISE(ABORT,'cannot clear'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.refreshObservation(t.Context(), cfg); err == nil {
		t.Fatal("expected database error")
	}
	var status string
	var audits int
	if err := st.db.QueryRow("SELECT outcome,(SELECT COUNT(*) FROM agent_audit) FROM agent_recovery_simulation").Scan(&status, &audits); err != nil || status != "pending" || audits != 1 {
		t.Fatal(status, audits, err)
	}
}

func TestRepeatedEvidenceCannotCrashAgent(t *testing.T) {
	cfg := defaultConfig()
	cfg.MonitorDir = t.TempDir()
	st := mustStore(t, t.TempDir())
	defer st.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	raw := fmt.Sprintf(`{"schema_version":"1","sampled_at":"%[1]s","interval_ms":1000,"collection":"unreachable","evidence":{"interval_ms":1000,"history":[{"at":"%[1]s","collection":"unreachable"}]},"evidence":{"interval_ms":1000}}`, now)
	if err := os.WriteFile(filepath.Join(cfg.MonitorDir, "latest.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.refreshObservation(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	var sample string
	if err := st.db.QueryRow("SELECT sample FROM agent_observation").Scan(&sample); err != nil || strings.Contains(sample, "triage") || strings.Contains(sample, "recovery") {
		t.Fatal(sample, err)
	}
}

func TestRecoveryConfigValidation(t *testing.T) {
	for _, out := range []string{
		`{"ok":true,"command":"config.validate","data":{"valid":true,"candidate":false}}`,
		`{"ok":false,"command":"config.validate","data":{"valid":true,"candidate":false}}`,
		`{"ok":true,"command":"config.validate","data":{"valid":true,"candidate":true}}`,
		`{"ok":true,"command":"config.validate","data":{"valid":true}}`,
		`{"ok":true,"command":"config.show","data":{"valid":true,"candidate":false}}`,
		`{} {}`,
	} {
		got := validateRecoveryConfig(t.Context(), "fast-https", func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if _, ok := ctx.Deadline(); !ok || name != "fast-https" || strings.Join(args, " ") != "config validate --json" {
				t.Fatal(name, args)
			}
			return []byte(out), nil
		})
		if got != (out == `{"ok":true,"command":"config.validate","data":{"valid":true,"candidate":false}}`) {
			t.Fatal(out, got)
		}
	}
}

func TestManagerScope(t *testing.T) {
	for scope, want := range map[string]string{"": "system", "user": "user", "system": "system", "--host=other": ""} {
		path := filepath.Join(t.TempDir(), "agent.json")
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"manager_scope":%q}`, scope)), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if (err != nil) != (want == "") || cfg.ManagerScope != want {
			t.Fatal(scope, err, cfg.ManagerScope)
		}
	}
}

func TestNoRestartOnManualStop(t *testing.T) {
	d, s := recoveryFixture()
	for _, i := range []ServiceIntent{"unknown", "stopped", "maintenance", ""} {
		s.Intent = i
		if p := planRecovery(d, s); p.Decision != "deny" || !p.DryRun {
			t.Fatal(p)
		}
	}
	s.Intent = "running"
	s.Manager.Active = "inactive"
	s.Manager.Sub = "dead"
	if p := planRecovery(d, s); p.Decision != "deny" {
		t.Fatal(p)
	}
}

func TestManagerAlreadyRecovering(t *testing.T) {
	d, s := recoveryFixture()
	for _, tc := range []struct {
		active, sub, want string
		busy              bool
	}{
		{"activating", "auto-restart", "wait", false}, {"active", "running", "wait", true}, {"failed", "failed", "escalate", false}, {"active", "running", "request_approval", false},
	} {
		s.Manager.Active = tc.active
		s.Manager.Sub = tc.sub
		s.Manager.Busy = tc.busy
		if p := planRecovery(d, s); p.Decision != tc.want || !p.DryRun {
			t.Fatalf("%+v got %+v", tc, p)
		}
	}
}

func TestStaleApproval(t *testing.T) {
	d, s := recoveryFixture()
	proposal := planRecovery(d, s)
	if !proposal.validFor(d, s) {
		t.Fatalf("initial %+v", proposal)
	}
	for i, change := range []func(*RecoveryState){
		func(s *RecoveryState) { s.Now = s.Now.Add(3 * time.Second) },
		func(s *RecoveryState) { s.Now = proposal.ExpiresAt },
		func(s *RecoveryState) { s.Manager.Instance = "100:51" },
		func(s *RecoveryState) { s.Manager.Scope = "user" },
		func(s *RecoveryState) { s.Manager.Busy = true },
		func(s *RecoveryState) { s.Incident = strings.Repeat("b", 32) },
		func(s *RecoveryState) { s.ConfigOK = false },
		func(s *RecoveryState) { s.Manager.Available = false },
		func(s *RecoveryState) { s.Manager.Restarts++ },
		func(s *RecoveryState) { s.Intent = "maintenance" },
	} {
		next := s
		change(&next)
		if proposal.validFor(d, next) {
			t.Errorf("stale approval accepted %d", i)
		}
	}
	d.Classification = "management_unavailable"
	if proposal.validFor(d, s) {
		t.Fatal("changed diagnosis")
	}
}

func TestRecoveryCooldownAcrossAgentRestart(t *testing.T) {
	dir := t.TempDir()
	d, s := recoveryFixture()
	first := mustStore(t, dir)
	plan, err := first.recordSimulation(d, s)
	if err != nil || plan.Decision != "request_approval" {
		t.Fatal(plan, err)
	}
	first.Close()
	st := mustStore(t, dir)
	defer st.Close()
	s.Now = s.Now.Add(time.Second)
	d.At = s.Now
	repeated, err := st.recordSimulation(d, s)
	if err != nil || !repeated.ExpiresAt.Equal(plan.ExpiresAt) {
		t.Fatal(repeated, err)
	}
	s.Incident = strings.Repeat("c", 32)
	p, err := st.recordSimulation(d, s)
	if err != nil || p.Decision != "wait" || p.Reason != "cooldown" {
		t.Fatal(p, err)
	}
	s.Now = s.Now.Add(10 * time.Minute)
	d.At = s.Now
	p, err = st.recordSimulation(d, s)
	if err != nil || p.Decision != "request_approval" {
		t.Fatal(p, err)
	}
	s.Incident = plan.Incident
	p, err = st.recordSimulation(d, s)
	if err != nil || p.Decision != "escalate" {
		t.Fatal(p, err)
	}
}

func TestConcurrentRecoverySimulations(t *testing.T) {
	dir := t.TempDir()
	d, s := recoveryFixture()
	a, b := mustStore(t, dir), mustStore(t, dir)
	defer a.Close()
	defer b.Close()
	var wg sync.WaitGroup
	for i, store := range []*Store{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next := s
			next.Incident = fmt.Sprintf("%032x", i+1)
			if _, err := store.recordSimulation(d, next); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var count, approvals int
	if err := a.db.QueryRow("SELECT COUNT(*),(SELECT COUNT(*) FROM agent_approval) FROM agent_recovery_simulation").Scan(&count, &approvals); err != nil || count != 1 || approvals != 0 {
		t.Fatal(count, approvals, err)
	}
}

func TestReadOnlyManager(t *testing.T) {
	for _, job := range []string{"", "99"} {
		m := readManager(t.Context(), "system", func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name != "/usr/bin/systemctl" || !strings.Contains(strings.Join(args, " "), "show") || args[len(args)-1] != "fast-https.service" {
				t.Fatalf("unexpected command %s %v", name, args)
			}
			return []byte("Id=fast-https.service\nLoadState=loaded\nActiveState=activating\nSubState=auto-restart\nResult=signal\nMainPID=0\nNRestarts=3\nExecMainCode=2\nExecMainStatus=9\nJob=" + job + "\n"), nil
		})
		if !m.Available || m.Restarts != 3 || m.ExitStatus != 9 || m.Busy != (job != "") {
			t.Fatalf("%+v", m)
		}
	}
	if readManager(t.Context(), "system", func(context.Context, string, ...string) ([]byte, error) { return []byte("ActiveState=active"), nil }).Available {
		t.Error("partial data accepted")
	}
}

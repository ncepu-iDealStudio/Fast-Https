package main

import (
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

func f64ptr(v float64) *float64 { return &v }
func u64ptr(v uint64) *uint64   { return &v }
func boolptr(v bool) *bool      { return &v }

func TestTask8ContrastMatrix(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	makeHistory := func(col, proc, probe string, cpu, hostCPU, hostMem *float64) []Observation {
		h := make([]Observation, 0, 3)
		for i := range 3 {
			h = append(h, Observation{
				At:         now.Add(time.Duration(i-2) * time.Second),
				Collection: col,
				Instance:   "100:50",
				Process:    proc,
				Probe:      probe,
				CPUCores:   cpu,
				HostCPU:    hostCPU,
				HostMemory: hostMem,
			})
		}
		return h
	}

	cases := []struct {
		name         string
		intent       ServiceIntent
		history      []Observation
		ov           *OverloadEvidence
		wantClass    string
		wantDecision string
		wantReason   string
		wantEligible bool
	}{
		{
			name:         "healthy_high_throughput",
			intent:       "running",
			history:      makeHistory("ok", "alive", "healthy", f64ptr(0.55), f64ptr(0.60), f64ptr(0.50)),
			wantClass:    "normal",
			wantDecision: "deny",
			wantReason:   "no_fault",
			wantEligible: false,
		},
		{
			name:         "sustained_overload_with_progress",
			intent:       "running",
			history:      makeHistory("ok", "alive", "healthy", f64ptr(0.95), f64ptr(0.90), f64ptr(0.82)),
			ov:           &OverloadEvidence{State: "sustained", MakingProgress: boolptr(true), Reason: "sustained_resource_and_quality_degradation"},
			wantClass:    "overload_sustained",
			wantDecision: "deny",
			wantReason:   "overload_no_restart",
			wantEligible: false,
		},
		{
			name:         "overload_double_timeout_pre_outage",
			intent:       "running",
			history:      makeHistory("unreachable", "alive", "failed", f64ptr(0.05), f64ptr(0.40), f64ptr(0.60)),
			ov:           &OverloadEvidence{State: "outage_pressure", PreOutageOverload: true, Reason: "pre_outage_overload"},
			wantClass:    "overload_suspected",
			wantDecision: "wait",
			wantReason:   "overload_defer_restart",
			wantEligible: false,
		},
		{
			name:         "overload_double_timeout_high_proc_cpu",
			intent:       "running",
			history:      makeHistory("unreachable", "alive", "failed", f64ptr(0.85), f64ptr(0.60), f64ptr(0.50)),
			wantClass:    "overload_suspected",
			wantDecision: "wait",
			wantReason:   "overload_defer_restart",
			wantEligible: false,
		},
		{
			name:         "overload_double_timeout_host_memory_saturated",
			intent:       "running",
			history:      makeHistory("unreachable", "alive", "failed", f64ptr(0.05), f64ptr(0.30), f64ptr(0.95)),
			wantClass:    "overload_suspected",
			wantDecision: "wait",
			wantReason:   "overload_defer_restart",
			wantEligible: false,
		},
		{
			name:         "conflict_moderate_proc_cpu_during_outage",
			intent:       "running",
			history:      makeHistory("unreachable", "alive", "failed", f64ptr(0.25), f64ptr(0.35), f64ptr(0.50)),
			wantClass:    "hang_uncertain",
			wantDecision: "escalate",
			wantReason:   "evidence_conflict",
			wantEligible: false,
		},
		{
			name:         "conflict_missing_os_readings_during_outage",
			intent:       "running",
			history:      makeHistory("unreachable", "alive", "failed", nil, nil, nil),
			ov:           &OverloadEvidence{State: "conflict", Reason: "os_readings_missing_during_outage"},
			wantClass:    "hang_uncertain",
			wantDecision: "escalate",
			wantReason:   "evidence_conflict",
			wantEligible: false,
		},
		{
			name:         "maintenance_double_timeout",
			intent:       "maintenance",
			history:      makeHistory("unreachable", "alive", "failed", f64ptr(0.0), f64ptr(0.05), f64ptr(0.40)),
			wantClass:    "planned_stop",
			wantDecision: "deny",
			wantReason:   "intent_not_running",
			wantEligible: false,
		},
		{
			name:         "real_process_hang_low_cpu_no_overload",
			intent:       "running",
			history:      makeHistory("unreachable", "alive", "failed", f64ptr(0.0), f64ptr(0.05), f64ptr(0.40)),
			ov:           &OverloadEvidence{State: "normal", OSReadingsAvailable: true},
			wantClass:    "hang_suspected",
			wantDecision: "request_approval",
			wantReason:   "manual_review_required",
			wantEligible: true,
		},
		{
			name:         "memory_growth_across_gc",
			intent:       "running",
			history:      makeHistory("ok", "alive", "healthy", f64ptr(0.10), f64ptr(0.20), f64ptr(0.60)),
			ov:           &OverloadEvidence{State: "normal", MemoryGrowth: true},
			wantClass:    "memory_growth",
			wantDecision: "deny",
			wantReason:   "overload_no_restart",
			wantEligible: false,
		},
		{
			name:         "disk_low_no_restart",
			intent:       "running",
			history:      makeHistory("ok", "alive", "healthy", f64ptr(0.05), f64ptr(0.10), f64ptr(0.40)),
			ov:           &OverloadEvidence{State: "normal", DiskLow: true, DiskRole: "logs+state"},
			wantClass:    "disk_low",
			wantDecision: "deny",
			wantReason:   "overload_no_restart",
			wantEligible: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := evaluateIncidentWithOverload(tc.history, tc.intent, tc.ov)
			if d.Classification != tc.wantClass {
				t.Fatalf("class = %q, want %q (decision=%+v)", d.Classification, tc.wantClass, d)
			}
			_, baseState := recoveryFixture()
			baseState.Now = now
			baseState.Intent = tc.intent
			baseState.History = tc.history
			baseState.Overload = tc.ov
			p := planRecovery(d, baseState)
			if p.Decision != tc.wantDecision || p.Reason != tc.wantReason {
				t.Fatalf("plan = %s/%s, want %s/%s", p.Decision, p.Reason, tc.wantDecision, tc.wantReason)
			}
			cfg := defaultConfig()
			cfg.AutoRestartHang, cfg.HealthPort = true, 8000
			sample := &liveSample{decision: &d, evidence: &incidentEvidence{HealthPort: 8000, Overload: tc.ov}}
			ctrl := hangController{baseline: baseState.Instance}
			if got := ctrl.eligible(cfg, sample, baseState); got != tc.wantEligible {
				t.Fatalf("eligible = %v, want %v", got, tc.wantEligible)
			}
		})
	}
}

func TestHandleHangAuditsSuppressedOverloadAndConflict(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.recovery = &hangController{baseline: "100:50"}

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	cfg := defaultConfig()
	cfg.AutoRestartHang, cfg.HealthPort = true, 8000

	for _, tc := range []struct {
		inc    string
		cpu    float64
		want   string
		reason string
	}{
		{strings.Repeat("1", 32), 0.85, "deferred_overload", "overload_defer_restart"},
		{strings.Repeat("2", 32), 0.25, "escalated_conflict", "evidence_conflict"},
	} {
		var h []Observation
		for i := range 3 {
			h = append(h, Observation{
				At: now.Add(time.Duration(i-2) * time.Second), Collection: "unreachable",
				Instance: "100:50", Process: "alive", Probe: "failed", CPUCores: f64ptr(tc.cpu),
			})
		}
		d := evaluateIncidentWithOverload(h, "running", nil)
		_, s := recoveryFixture()
		s.Now, s.Incident, s.History = now, tc.inc, h
		sample := &liveSample{Collection: "unreachable", decision: &d, evidence: &incidentEvidence{HealthPort: 8000, IncidentID: tc.inc, Intent: "running", Interval: 1000, History: h}}
		p, err := st.handleHang(t.Context(), cfg, sample, s)
		if err != nil {
			t.Fatal(err)
		}
		if p.Reason != tc.reason {
			t.Fatalf("reason = %q, want %q", p.Reason, tc.reason)
		}
		// 重复采样不应刷屏写重复审计
		if _, err := st.handleHang(t.Context(), cfg, sample, s); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM agent_audit WHERE kind='hang_restart' AND payload_json LIKE ?`, "%"+tc.want+"%").Scan(&count); err != nil || count != 1 {
			t.Fatalf("audit %s count=%d err=%v", tc.want, count, err)
		}
	}
}

func TestHighLoadAndDiskLowAlertLifecycleAndFailureIsolation(t *testing.T) {
	var sent []string
	var failDelivery bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failDelivery {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var body struct{ Content struct{ Text string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		sent = append(sent, body.Content.Text)
		fmt.Fprint(w, `{"code":0}`)
	}))
	defer srv.Close()

	sink := localSink(t, srv)
	dir := t.TempDir()
	monDir := t.TempDir()
	st := mustStore(t, dir)
	st.alertTarget = sink.target

	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	ov := &OverloadEvidence{
		State:          "sustained",
		IncidentID:     incidentA,
		WindowSeconds:  5,
		MakingProgress: boolptr(true),
		QPS:            f64ptr(150.5),
		P95MS:          f64ptr(250),
		ErrorRatio:     f64ptr(0.12),
		ProcessCPU:     f64ptr(0.92),
		HostCPU:        f64ptr(0.89),
		HostMemory:     f64ptr(0.81),
	}
	evEvidence, _ := json.Marshal(incidentEvidence{
		IncidentID: incidentA, Intent: "running", Interval: 1000, Overload: ov,
		History: []Observation{{At: now, Collection: "ok", Instance: "100:1", Process: "alive"}},
	})
	hl := lineEvent{
		Time: now.Format(time.RFC3339Nano), Type: "high_load", IncidentID: incidentA,
		Evidence: evEvidence, Message: "secret-internal-path /etc/secret.key",
	}

	// 1. 首次入队 + 重复采样去重
	insertAlertEvent(t, st, hl, now)
	hlDup := hl
	hlDup.Message = "duplicate sample"
	insertAlertEvent(t, st, hlDup, now)
	alertStates(t, st, "initial/pending")

	// 2. 投递失败（429 限流）不影响恢复/过载判断
	failDelivery = true
	deliver(t, st, sink, now)
	alertStates(t, st, "initial/retry")
	// 验证投递失败不会改变过载门禁判断
	d := evaluateIncidentWithOverload([]Observation{{At: now, Collection: "ok", Instance: "100:1", Process: "alive"}}, "running", ov)
	if d.Classification != "overload_sustained" {
		t.Fatalf("alert failure changed classification: %+v", d)
	}

	// 3. 恢复投递，并验证重启 Agent 后不会重发首次告警
	failDelivery = false
	deliver(t, st, sink, now.Add(6*time.Second))
	alertStates(t, st, "initial/sent")
	st.Close()
	st = mustStore(t, dir)
	defer st.Close()
	st.alertTarget = sink.target
	deliver(t, st, sink, now.Add(10*time.Second))
	if len(sent) != 1 {
		t.Fatalf("sent after restart = %d, want 1", len(sent))
	}
	for _, want := range []string{"首次告警", incidentA, "窗口=5s", "QPS=150.5", "P95<=250ms", "5xx=12.0%", "进程CPU=0.92核", "系统CPU=89.0%", "暂缓重启"} {
		if !strings.Contains(sent[0], want) {
			t.Fatalf("initial high_load alert missing %q:\n%s", want, sent[0])
		}
	}
	if strings.Contains(sent[0], "secret") {
		t.Fatalf("leaked raw message into alert: %s", sent[0])
	}

	// 4. 持续 60s 升级（55s 不升级，60s 升级一次）
	for _, sec := range []int{55, 60} {
		at := now.Add(time.Duration(sec) * time.Second)
		ovAt := *ov
		ovAt.WindowSeconds = float64(sec)
		eAt, _ := json.Marshal(incidentEvidence{
			IncidentID: "", Intent: "running", Interval: 1000, Overload: &ovAt,
			History: []Observation{{At: at, Collection: "ok", Instance: "100:1", Process: "alive"}},
		})
		raw, _ := json.Marshal(map[string]any{
			"schema_version": "1", "sampled_at": at, "interval_ms": 1000, "collection": "ok",
			"server": map[string]any{"pid": 100, "state": "running", "started_at": "2026-12-25T00:00:00Z"},
			"requests": map[string]any{"total": 500},
			"evidence": json.RawMessage(eAt),
		})
		if err := os.WriteFile(filepath.Join(monDir, "latest.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := st.escalateAlert(sink.target, monDir, at); err != nil {
			t.Fatal(err)
		}
		deliver(t, st, sink, at.Add(3*time.Second))
	}
	alertStates(t, st, "initial/sent,escalated/sent")
	if len(sent) != 2 || !strings.Contains(sent[1], "告警升级") || !strings.Contains(sent[1], "窗口=60s") {
		t.Fatalf("unexpected escalation alert: %v", sent)
	}

	// 5. 配对恢复通知
	recAt := now.Add(75 * time.Second)
	recEv, _ := json.Marshal(incidentEvidence{
		Intent: "running", Interval: 1000,
		Overload: &OverloadEvidence{State: "normal", QPS: f64ptr(40), P95MS: f64ptr(5), ErrorRatio: f64ptr(0)},
		History:  []Observation{{At: recAt, Collection: "ok", Instance: "100:1", Process: "alive"}},
	})
	insertAlertEvent(t, st, lineEvent{Time: recAt.Format(time.RFC3339Nano), Type: "high_load_recovered", IncidentID: incidentA, Evidence: recEv}, recAt)
	deliver(t, st, sink, recAt.Add(3*time.Second))
	alertStates(t, st, "initial/sent,escalated/sent,recovered/sent")
	if len(sent) != 3 || !strings.Contains(sent[2], "恢复通知") {
		t.Fatalf("unexpected recovery alert: %v", sent)
	}

	// 6. 磁盘低空间与恢复通知（含卷角色与下降速率，不暴露目录路径）
	diskAt := now.Add(90 * time.Second)
	diskEv, _ := json.Marshal(incidentEvidence{
		Intent: "running", Interval: 1000,
		Overload: &OverloadEvidence{
			DiskLow: true, DiskIncidentID: incidentB, DiskRole: "logs+state",
			DiskUsedRatio: f64ptr(0.935), DiskAvailBytes: u64ptr(128 << 20), DiskDropBPS: f64ptr(2 << 20),
		},
		History: []Observation{{At: diskAt, Collection: "ok", Instance: "100:1", Process: "alive"}},
	})
	insertAlertEvent(t, st, lineEvent{Time: diskAt.Format(time.RFC3339Nano), Type: "disk_low", IncidentID: incidentB, Evidence: diskEv, Message: "/var/log/secret-dir"}, diskAt)
	deliver(t, st, sink, diskAt.Add(3*time.Second))
	if len(sent) != 4 || !strings.Contains(sent[3], "卷=logs+state") || !strings.Contains(sent[3], "占用=93.5%") || !strings.Contains(sent[3], "下降=2.00MiB/s") || strings.Contains(sent[3], "/var/log") {
		t.Fatalf("unexpected disk alert: %v", sent[3])
	}
	diskRecAt := now.Add(100 * time.Second)
	insertAlertEvent(t, st, lineEvent{Time: diskRecAt.Format(time.RFC3339Nano), Type: "disk_low_recovered", IncidentID: incidentB, Evidence: diskEv}, diskRecAt)
	deliver(t, st, sink, diskRecAt.Add(3*time.Second))
	if len(sent) != 5 || !strings.Contains(sent[4], "恢复通知") {
		t.Fatalf("unexpected disk recovery alert: %v", sent)
	}
}

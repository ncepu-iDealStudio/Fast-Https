package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func boolPtr(v bool) *bool { return &v }

// 9F.3 & 9F.7: 维护期与维护后待复核均必须拦截卡死重启（误重启=0），且清除基线不沿用维护期累计失败。
func TestHangRecoveryBlockedDuringMaintenanceAndEmergencyPause(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	now := time.Now().UTC()

	// 写入生效中维护记录
	if _, err := st.db.Exec(`
INSERT INTO agent_maintenance (maintenance_id, status, target, reason, notify_scope, started_at, ends_at, actor, pause_verified, created_at, updated_at)
VALUES ('mnt_1', 'active', 'instance', 'planned upgrade', 'suppress_non_critical', ?, ?, 'cli', 1, ?, ?)`,
		now.Add(-5*time.Minute).Format(time.RFC3339),
		now.Add(25*time.Minute).Format(time.RFC3339),
		now.Add(-5*time.Minute).Format(time.RFC3339),
		now.Add(-5*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	st.recovery = &hangController{baseline: "100:1"}
	cfg := defaultConfig()
	cfg.AutoRestartHang = true
	cfg.HealthPort = 18080

	d, s := recoveryFixture()
	s.Now = now
	s.Instance = "100:1"
	s.Manager.Instance = "100:1"
	sample := &liveSample{
		At:         now,
		Interval:   5000,
		Collection: "error",
		decision:   &d,
		evidence:   &incidentEvidence{HealthPort: cfg.HealthPort, History: s.History, IncidentID: s.Incident},
	}

	plan, err := st.handleHang(context.Background(), cfg, sample, s)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Decision != "deny" || plan.Reason != "maintenance_active" {
		t.Fatalf("expected deny/maintenance_active, got %+v", plan)
	}
	if st.recovery.baseline != "" {
		t.Fatal("maintenance must clear health baseline so post-maintenance requires fresh healthy samples")
	}

	// 退出维护但未通过复核（ends_at 已过期自动转为 pending_recheck）-> 仍禁止重启
	if _, err := st.db.Exec(`UPDATE agent_maintenance SET ends_at=? WHERE maintenance_id='mnt_1'`, now.Add(-1*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	plan2, err := st.handleHang(context.Background(), cfg, sample, s)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.Decision != "deny" || plan2.Reason != "maintenance_post_check_pending" {
		t.Fatalf("expected deny/maintenance_post_check_pending after expiry, got %+v", plan2)
	}

	// 结束维护后开启紧急停用 -> 同样禁止重启（0 次重启）
	if _, err := st.db.Exec(`UPDATE agent_maintenance SET status='ended' WHERE maintenance_id='mnt_1'`); err != nil {
		t.Fatal(err)
	}
	cfg.EmergencyPaused = true
	st.recovery.baseline = "100:1"
	plan3, err := st.handleHang(context.Background(), cfg, sample, s)
	if err != nil {
		t.Fatal(err)
	}
	if plan3.Decision != "deny" || plan3.Reason != "emergency_paused" {
		t.Fatalf("expected deny/emergency_paused, got %+v", plan3)
	}

	var restarts int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM agent_hang_restart`).Scan(&restarts); err != nil {
		t.Fatal(err)
	}
	if restarts != 0 {
		t.Fatalf("expected 0 hang restart records, got %d", restarts)
	}
}

// 9F.7: 后端全部不可达、但本机独立静态探针与 /runtime 正常时，Server 重启请求数必须为 0。
func TestAllUpstreamsDownLocalProbeHealthyZeroRestarts(t *testing.T) {
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fast-https-ok"))
	}))
	defer healthSrv.Close()
	if got := checkHangEndpoint(context.Background(), healthSrv.URL, time.Second); got != "healthy" {
		t.Fatalf("local static probe should be healthy, got %q", got)
	}

	// Monitor 双通道样本均为 ok/healthy（即使上游 5xx），判定分类为 normal，绝不触发 hang_suspected 或重启。
	now := time.Now().UTC()
	hist := []Observation{
		{At: now.Add(-10 * time.Second), Instance: "100:1", Process: "alive", Collection: "ok", Probe: "healthy"},
		{At: now.Add(-5 * time.Second), Instance: "100:1", Process: "alive", Collection: "ok", Probe: "healthy"},
		{At: now, Instance: "100:1", Process: "alive", Collection: "ok", Probe: "healthy"},
	}
	dec := evaluateIncidentWithOverload(hist, ServiceIntent("running"), nil)
	if dec.Classification == "hang_suspected" {
		t.Fatalf("healthy local probe + /runtime must never classify as hang_suspected: %+v", dec)
	}
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.recovery = &hangController{baseline: "100:1"}
	cfg := defaultConfig()
	cfg.AutoRestartHang = true
	cfg.HealthPort = 18080
	s := RecoveryState{
		Now: now, Interval: 5 * time.Second, Intent: ServiceIntent("running"), Incident: "inc_upstream_down",
		Instance: "100:1", Manager: ManagerStatus{Available: true, Scope: "windows", Active: "active", Sub: "running", Result: "success", PID: 100, Instance: "100:1"},
		History: hist,
	}
	sample := &liveSample{At: now, Interval: 5000, Collection: "ok", decision: &dec, evidence: &incidentEvidence{HealthPort: 18080, History: hist, IncidentID: s.Incident}}
	plan, err := st.handleHang(context.Background(), cfg, sample, s)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Decision == "request_approval" || plan.Reason == "restart_requested" {
		t.Fatalf("upstream outage with healthy local probe must never request server restart: %+v", plan)
	}
}

// 9F.5: 分项受控自动调节边界、dry-run 演练、无授权/维护/冲突/管理员改值/冷却/上限保护。
func TestEvaluateAutoAdjustmentGuardsAndDryRun(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	baseCfg := defaultConfig()
	baseCfg.AutoRateLimit = true
	baseCfg.AutoRevokeRateLimit = true
	baseCfg.AutoRateMin = 10
	baseCfg.AutoRateMax = 1000
	baseCfg.AutoMaxDurationSecs = 900
	baseCfg.AutoCooldownSecs = 600
	baseCfg.AutoMaxExecPerHour = 2

	// 1. 默认 dry_run_only=true -> 只记录拟执行决策，不写入
	dry := EvaluateAutoAdjustment(AutoAdjustEvalInput{
		Action: "apply_rate_limit", Config: baseCfg, RuntimeReachable: true,
		ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600, Now: now,
	})
	if dry.Decision != "dry_run_recorded" || !dry.DryRun {
		t.Fatalf("default auto adjustment must be dry_run_recorded, got %+v", dry)
	}

	// 2. 显式关闭 dry_run 后满足边界 -> allow_execute
	liveCfg := baseCfg
	liveCfg.AutoAdjustmentDryRun = boolPtr(false)
	ok := EvaluateAutoAdjustment(AutoAdjustEvalInput{
		Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true,
		ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600, Now: now,
	})
	if ok.Decision != "allow_execute" {
		t.Fatalf("expected allow_execute, got %+v", ok)
	}

	// 3. 逐项负向守卫：缺授权、维护期、紧急停用、失联、证据冲突、管理员改值、单站点作用域、超区间、冷却、小时上限 -> 全部 blocked
	cases := []struct {
		name string
		in   AutoAdjustEvalInput
	}{
		{"unauthorized", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: defaultConfig(), RuntimeReachable: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"maintenance", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, MaintenanceReason: "maintenance_active", RuntimeReachable: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"emergency_paused", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: func() Config { c := liveCfg; c.EmergencyPaused = true; return c }(), RuntimeReachable: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"runtime_down", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: false, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"conflict", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true, EvidenceConflict: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"admin_modified", AutoAdjustEvalInput{Action: "revoke_expired", Config: liveCfg, RuntimeReachable: true, AdminModifiedValue: true}},
		{"scope_mismatch", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true, ScopeMismatch: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"upstream_fault", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true, UpstreamFaultOnly: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600}},
		{"out_of_bounds", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true, ProposedRate: 2, ProposedBurst: 4, DurationSeconds: 600}},
		{"cooldown", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600, LastAutoExecAt: now.Add(-2 * time.Minute), Now: now}},
		{"hourly_cap", AutoAdjustEvalInput{Action: "apply_rate_limit", Config: liveCfg, RuntimeReachable: true, ProposedRate: 50, ProposedBurst: 100, DurationSeconds: 600, RecentExecsInOneHour: 2, Now: now}},
	}
	for _, tc := range cases {
		res := EvaluateAutoAdjustment(tc.in)
		if res.Decision != "blocked" {
			t.Errorf("%s: expected blocked, got %+v", tc.name, res)
		}
	}

	// 4. 恶化回退、压力解除撤销、到期撤销均受 auto_revoke_rate_limit 独立授权保护
	for _, act := range []string{"rollback_deterioration", "revoke_pressure_relief", "revoke_expired"} {
		res := EvaluateAutoAdjustment(AutoAdjustEvalInput{Action: act, Config: liveCfg, RuntimeReachable: true, Now: now})
		if res.Decision != "allow_execute" {
			t.Errorf("%s: expected allow_execute when authorized, got %+v", act, res)
		}
		noRevokeCfg := liveCfg
		noRevokeCfg.AutoRevokeRateLimit = false
		res2 := EvaluateAutoAdjustment(AutoAdjustEvalInput{Action: act, Config: noRevokeCfg, RuntimeReachable: true, Now: now})
		if res2.Decision != "blocked" {
			t.Errorf("%s: expected blocked when auto_revoke unauthorized, got %+v", act, res2)
		}
	}
}

package main

import (
	"testing"
	"time"
)

func floatPtr(v float64) *float64 { return &v }
func uint64Ptr(v uint64) *uint64  { return &v }

func TestEvaluateAdjustmentGuardsHealthyBurstAndUpstreamFault(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// 1. 健康高吞吐：高 QPS 但延迟、5xx 和 CPU 正常 -> 零建议
	healthy := EvaluateAdjustmentRecommendations(AdjustmentEvalInput{
		InstanceID:       "100@2026-12-27T10:00:00Z",
		ServerPID:        100,
		ServerStartedAt:  "2026-12-27T10:00:00Z",
		ConfigGeneration: 1,
		AffectedSites:    []string{"www.example.com:443", "api.example.com:443"},
		WindowSeconds:    120,
		ConsecutiveBad:   5,
		Completed:        12000,
		QPS:              100,
		P95MS:            floatPtr(25),
		ErrorRatio:       0.001,
		HostCPU:          floatPtr(0.55),
		HostMemory:       floatPtr(0.45),
	}, now)
	if len(healthy) != 0 {
		t.Fatalf("healthy high throughput should produce 0 suggestions, got %d", len(healthy))
	}

	// 2. 短时突发（window < 30s 或 consecutive < 3）-> 零建议
	burst := EvaluateAdjustmentRecommendations(AdjustmentEvalInput{
		InstanceID:     "100@2026-12-27T10:00:00Z",
		WindowSeconds:  10,
		ConsecutiveBad: 1,
		Completed:      500,
		QPS:            50,
		P95MS:          floatPtr(800),
		ErrorRatio:     0.12,
		HostCPU:        floatPtr(0.92),
	}, now)
	if len(burst) != 0 {
		t.Fatalf("short burst should produce 0 suggestions, got %d", len(burst))
	}

	// 3. 上游故障（UpstreamUnhealthy=true）-> 不应生成限流建议
	upstreamFault := EvaluateAdjustmentRecommendations(AdjustmentEvalInput{
		InstanceID:        "100@2026-12-27T10:00:00Z",
		WindowSeconds:     90,
		ConsecutiveBad:    4,
		Completed:         400,
		QPS:               40,
		P95MS:             floatPtr(900),
		ErrorRatio:        0.15,
		HostCPU:           floatPtr(0.88),
		UpstreamUnhealthy: true,
	}, now)
	for _, rec := range upstreamFault {
		if rec.Kind == adjKindRateLimit {
			t.Fatalf("upstream fault must not generate rate limit recommendation: %+v", rec)
		}
	}
}

func TestEvaluateAdjustmentOverloadBaselineScopeAndAdvisoryTypes(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// 1. 持续真实过载 + 可信基线 + 实例作用域 -> 可控全局 per-IP 限流 + 只读连接上限建议
	recs := EvaluateAdjustmentRecommendations(AdjustmentEvalInput{
		InstanceID:       "100@2026-12-27T10:00:00Z",
		ServerPID:        100,
		ServerStartedAt:  "2026-12-27T10:00:00Z",
		ConfigGeneration: 2,
		AffectedSites:    []string{"www.example.com:443", "api.example.com:443", "admin.example.com:8443"},
		WindowSeconds:    120,
		ConsecutiveBad:   4,
		Completed:        3600,
		QPS:              30,
		P95MS:            floatPtr(750),
		ErrorRatio:       0.08,
		HostCPU:          floatPtr(0.91),
		ActiveConns:      320,
		CurrentRate:      20,
		CurrentBurst:     40,
		ConfigRate:       20,
		ConfigBurst:      40,
		MemoryGrowth:     true,
		ProcessRSSBytes:  uint64Ptr(512 << 20),
		DiskLow:          true,
		DiskRole:         "logs",
		DiskAvailBytes:   uint64Ptr(40 << 20),
		DiskDropBPS:      floatPtr(2 << 20),
	}, now)
	if len(recs) != 4 {
		t.Fatalf("expected 4 recommendations (rate/conns/mem/disk), got %d", len(recs))
	}
	byKind := map[string]AdjustmentRecord{}
	for _, r := range recs {
		byKind[r.Kind] = r
	}
	rl := byKind[adjKindRateLimit]
	if rl.Mode != adjModeControl || rl.ScopeMismatch || rl.TargetScope != "global_per_ip" {
		t.Fatalf("rate limit recommendation unexpected: %+v", rl)
	}
	if rl.ProposedValue.Rate != 14 || rl.ProposedValue.Burst != 30 {
		t.Fatalf("proposed rate/burst = %d/%d, want 14/30", rl.ProposedValue.Rate, rl.ProposedValue.Burst)
	}
	if byKind[adjKindMaxConns].Mode != adjModeAdvisory || byKind[adjKindMemGrowth].Mode != adjModeAdvisory || byKind[adjKindDiskLow].Mode != adjModeAdvisory {
		t.Fatalf("max_connections, memory_growth, disk_low must all be advisory_only")
	}

	// 2. 9E.1 无可信基线（完成请求 < 20）-> 仅 advisory_only，且不编造 proposed rate
	noBase := EvaluateAdjustmentRecommendations(AdjustmentEvalInput{
		InstanceID:     "100@2026-12-27T10:00:00Z",
		WindowSeconds:  90,
		ConsecutiveBad: 4,
		Completed:      5,
		QPS:            0.1,
		P95MS:          floatPtr(900),
		HostCPU:        floatPtr(0.90),
	}, now)
	if len(noBase) != 1 || noBase[0].Mode != adjModeAdvisory || noBase[0].ProposedValue.Rate != 0 {
		t.Fatalf("missing baseline must stay advisory without numeric proposal: %+v", noBase)
	}

	// 3. 9E.7 单站点异常（detected_site = api.example.com:443）-> scope_mismatch=true 且 advisory_only
	singleSite := EvaluateAdjustmentRecommendations(AdjustmentEvalInput{
		InstanceID:     "100@2026-12-27T10:00:00Z",
		DetectedSite:   "api.example.com:443",
		AffectedSites:  []string{"api.example.com:443", "admin.example.com:8443"},
		WindowSeconds:  90,
		ConsecutiveBad: 4,
		Completed:      600,
		QPS:            20,
		P95MS:          floatPtr(800),
		HostCPU:        floatPtr(0.89),
		CurrentRate:    20,
		CurrentBurst:   40,
	}, now)
	if len(singleSite) != 1 || !singleSite[0].ScopeMismatch || singleSite[0].Mode != adjModeAdvisory {
		t.Fatalf("single-site suggestion must be marked scope_mismatch and advisory_only: %+v", singleSite)
	}
}

func TestReconcileAdjustmentsOnStartup(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	saveRow := func(id, status string, pid int, startedAt string, cfgGen uint64, observeUntil string) {
		rec := AdjustmentRecord{
			AdjustmentID:     id,
			Kind:             adjKindRateLimit,
			Mode:             adjModeControl,
			Status:           status,
			InstanceID:       "100@" + startedAt,
			ServerPID:        pid,
			ServerStartedAt:  startedAt,
			ConfigGeneration: cfgGen,
			TargetScope:      "global_per_ip",
			AffectedSites:    []string{"api.example.com:443"},
			TargetParam:      "global_per_ip_rate_limit",
			CurrentValue:     AdjustmentValue{Rate: 50, Burst: 20},
			ProposedValue:    AdjustmentValue{Rate: 15, Burst: 10},
			AppliedValue:     AdjustmentValue{Rate: 15, Burst: 10},
			OwnerToken:       "adj:" + id,
			ObserveUntil:     observeUntil,
			CreatedAt:        now.Add(-20 * time.Minute).Format(time.RFC3339),
			UpdatedAt:        now.Add(-20 * time.Minute).Format(time.RFC3339),
		}
		if ok, err := st.SaveAdjustmentSuggestion(rec, now.Add(-20*time.Minute)); err != nil || !ok {
			t.Fatalf("save %s failed: ok=%v err=%v", id, ok, err)
		}
	}

	// 场景 A: 跨 reload 覆盖保留 + 观察期已到期 -> expired_pending_revoke
	saveRow("a_reload_expired", "active", 100, "2026-12-27T10:00:00Z", 1, now.Add(-1*time.Minute).Format(time.RFC3339))
	resA, err := st.ReconcileAdjustmentsOnStartup(&LiveControlSnapshot{
		PID: 100, StartedAt: "2026-12-27T10:00:00Z", ConfigGeneration: 2,
		Rate: 15, Burst: 10, OverlayActive: true, Owner: "adj:a_reload_expired",
	}, now)
	if err != nil || len(resA) != 1 || resA[0].ToStatus != "expired_pending_revoke" {
		t.Fatalf("reload+expired reconcile = %+v err=%v", resA, err)
	}

	// 场景 B: 管理员改值 -> review 且不覆写
	st2 := mustStore(t, t.TempDir())
	defer st2.Close()
	recB := AdjustmentRecord{
		AdjustmentID: "b_admin", Kind: adjKindRateLimit, Mode: adjModeControl, Status: "active",
		ServerPID: 100, ServerStartedAt: "2026-12-27T10:00:00Z", ConfigGeneration: 1,
		TargetScope: "global_per_ip", TargetParam: "global_per_ip_rate_limit",
		AppliedValue: AdjustmentValue{Rate: 15, Burst: 10}, OwnerToken: "adj:b_admin",
		ObserveUntil: now.Add(10 * time.Minute).Format(time.RFC3339),
	}
	if _, err := st2.SaveAdjustmentSuggestion(recB, now); err != nil {
		t.Fatal(err)
	}
	resB, err := st2.ReconcileAdjustmentsOnStartup(&LiveControlSnapshot{
		PID: 100, StartedAt: "2026-12-27T10:00:00Z", ConfigGeneration: 1,
		Rate: 30, Burst: 20, OverlayActive: true, Owner: "external",
	}, now)
	if err != nil || len(resB) != 1 || resB[0].ToStatus != "review" {
		t.Fatalf("admin drift reconcile = %+v err=%v", resB, err)
	}

	// 场景 C: Server 重启（PID 变化）-> superseded，绝不重放旧计划
	st3 := mustStore(t, t.TempDir())
	defer st3.Close()
	recC := AdjustmentRecord{
		AdjustmentID: "c_restart", Kind: adjKindRateLimit, Mode: adjModeControl, Status: "active",
		ServerPID: 100, ServerStartedAt: "2026-12-27T10:00:00Z", ConfigGeneration: 1,
		TargetScope: "global_per_ip", TargetParam: "global_per_ip_rate_limit",
		AppliedValue: AdjustmentValue{Rate: 15, Burst: 10}, OwnerToken: "adj:c_restart",
	}
	if _, err := st3.SaveAdjustmentSuggestion(recC, now); err != nil {
		t.Fatal(err)
	}
	resC, err := st3.ReconcileAdjustmentsOnStartup(&LiveControlSnapshot{
		PID: 200, StartedAt: "2026-12-27T11:55:00Z", ConfigGeneration: 1,
		Rate: 50, Burst: 20, OverlayActive: false,
	}, now)
	if err != nil || len(resC) != 1 || resC[0].ToStatus != "superseded" {
		t.Fatalf("server restart reconcile = %+v err=%v", resC, err)
	}
}

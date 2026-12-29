package cmd

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/management/agentview"
	"fast-https/management/rtclient"
	"fast-https/modules/safe"
	"fast-https/runtime/metrics"
)

func TestAgentMaintenanceBlocksAdjustmentsAndPostCheckPreservesPause(t *testing.T) {
	workDir := t.TempDir()
	stateDir := filepath.Join(workDir, "agent-state")
	cfgPath := filepath.Join(workDir, "agent.json")
	t.Setenv("FASTHTTPS_STATE_DIR", filepath.Join(workDir, "server-state"))
	if err := writeRenewToken(); err != nil {
		t.Fatal(err)
	}
	prevLimit := config.Current().Limit
	config.Current().Limit.Rate = 40
	config.Current().Limit.Burst = 20
	t.Cleanup(func() {
		config.Current().Limit = prevLimit
		_ = safe.ClearGlobalRateLimit("test_cleanup")
	})
	_ = safe.ClearGlobalRateLimit("test_init")

	ctrlSrv := httptest.NewServer(http.HandlerFunc(serveControlRateLimit))
	defer ctrlSrv.Close()
	t.Setenv("FASTHTTPS_CONTROL_URL", ctrlSrv.URL)

	// 开启手动调节授权
	if _, err := runAgentAdjCLI(t, "agent", "permissions", "set", "--state-dir", stateDir, "--agent-config", cfgPath, "--preset", "manual_approval", "--yes"); err != nil {
		t.Fatalf("set manual_approval failed: %v", err)
	}

	// 进入计划维护窗口
	startEnv, err := runAgentAdjCLI(t, "agent", "maintenance", "start", "--state-dir", stateDir, "--target", "instance", "--reason", "kernel patch", "--duration-minutes", "30", "--yes")
	if err != nil {
		t.Fatalf("maintenance start failed: %v", err)
	}
	if !startEnv["data"].(map[string]any)["active"].(bool) {
		t.Fatalf("expected maintenance active=true, got %+v", startEnv)
	}

	// 写入一条本可批准的全球限流建议，验证维护期间 approve 必须拒绝且写入次数为 0
	snap := metrics.TakeSnapshot()
	now := time.Now().UTC()
	seedAdjustmentRow(t, stateDir, agentview.AdjustmentItem{
		AdjustmentID:     "adj_mnt_block",
		Kind:             "global_rate_limit",
		Mode:             "controllable",
		Status:           "suggested",
		ServerPID:        snap.Server.PID,
		ServerStartedAt:  snap.Server.StartedAt,
		ConfigGeneration: snap.Server.ConfigGeneration,
		TargetScope:      "global_per_ip",
		TargetParam:      "global_per_ip_rate_limit",
		CurrentValue:     agentview.AdjustmentValue{Rate: 40, Burst: 20},
		ProposedValue:    agentview.AdjustmentValue{Rate: 15, Burst: 8},
		CreatedAt:        now.Format(time.RFC3339),
		UpdatedAt:        now.Format(time.RFC3339),
		ExpiresAt:        now.Add(30 * time.Minute).Format(time.RFC3339),
	})
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", "adj_mnt_block", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("maintenance window must block adjustment approve")
	}
	if safe.GetGlobalRateLimitControl().OverlayActive {
		t.Fatal("maintenance rejection must cause 0 writes")
	}

	// 退出维护时指向不可达的 /runtime（模拟手动停服）-> 复核不通过，必须保持 pending_recheck（自动化继续暂停，绝不自动启动）
	t.Setenv(rtclient.EnvURL, "http://127.0.0.1:1/runtime")
	endEnv, err := runAgentAdjCLI(t, "agent", "maintenance", "end", "--state-dir", stateDir, "--yes")
	if err != nil {
		t.Fatalf("maintenance end failed: %v", err)
	}
	mntData := endEnv["data"].(map[string]any)["maintenance"].(map[string]any)
	if !mntData["pending_recheck"].(bool) || !mntData["automation_paused"].(bool) {
		t.Fatalf("unmet post-check must keep pending_recheck and automation_paused: %+v", mntData)
	}

	// 强制确认退出 -> ended
	endForceEnv, err := runAgentAdjCLI(t, "agent", "maintenance", "end", "--state-dir", stateDir, "--force", "--yes")
	if err != nil {
		t.Fatalf("maintenance end --force failed: %v", err)
	}
	mntData2 := endForceEnv["data"].(map[string]any)["maintenance"].(map[string]any)
	if mntData2["automation_paused"].(bool) {
		t.Fatalf("forced end should lift maintenance pause: %+v", mntData2)
	}
}

func TestAgentRecoveryCheckZeroRestartsAndEmergencyPause(t *testing.T) {
	workDir := t.TempDir()
	stateDir := filepath.Join(workDir, "agent-state")
	cfgPath := filepath.Join(workDir, "agent.json")
	t.Setenv(rtclient.EnvURL, "http://127.0.0.1:1/runtime")

	// 9F.2 模拟检查清单真实重启次数恒为 0
	chkEnv, err := runAgentAdjCLI(t, "agent", "recovery", "check", "--state-dir", stateDir, "--agent-config", cfgPath)
	if err != nil {
		t.Fatalf("recovery check failed: %v", err)
	}
	chkData := chkEnv["data"].(map[string]any)
	if chkData["real_restarts"].(float64) != 0 {
		t.Fatalf("recovery check must have real_restarts=0, got %+v", chkData)
	}
	if chkData["ready_for_hang_recovery"].(bool) {
		t.Fatal("default unconfigured environment must not be ready_for_hang_recovery")
	}

	// 9F.6 紧急暂停与恢复：不清除审计，立即持久化 emergency_paused=true
	pauseEnv, err := runAgentAdjCLI(t, "agent", "automation", "pause", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes")
	if err != nil {
		t.Fatalf("automation pause failed: %v", err)
	}
	if !pauseEnv["data"].(map[string]any)["permissions"].(map[string]any)["emergency_paused"].(bool) {
		t.Fatalf("expected emergency_paused=true: %+v", pauseEnv)
	}
	resumeEnv, err := runAgentAdjCLI(t, "agent", "automation", "resume", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes")
	if err != nil {
		t.Fatalf("automation resume failed: %v", err)
	}
	if resumeEnv["data"].(map[string]any)["permissions"].(map[string]any)["emergency_paused"].(bool) {
		t.Fatalf("expected emergency_paused=false: %+v", resumeEnv)
	}
}

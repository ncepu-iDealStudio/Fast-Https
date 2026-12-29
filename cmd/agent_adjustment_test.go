package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/management/agentview"
	"fast-https/modules/safe"
	"fast-https/runtime/metrics"
)

func runAgentAdjCLI(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	cmd := RootCmd()
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(append([]string{"--json"}, args...))
	err := cmd.Execute()
	var env map[string]any
	if out.Len() > 0 {
		_ = json.Unmarshal(out.Bytes(), &env)
	}
	return env, err
}

func seedAdjustmentRow(t *testing.T, stateDir string, item agentview.AdjustmentItem) {
	t.Helper()
	db, err := openAgentWritableDB(stateDir, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if item.PlanHash == "" {
		item.PlanHash = agentview.ComputeAdjustmentPlanHash(item)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := insertAdjustmentItem(tx, item); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestAgentAdjustmentsLifecycleGuardsAndScopeProtection(t *testing.T) {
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

	srv := httptest.NewServer(http.HandlerFunc(serveControlRateLimit))
	defer srv.Close()
	t.Setenv("FASTHTTPS_CONTROL_URL", srv.URL)

	snap := metrics.TakeSnapshot()
	now := time.Now().UTC()

	// 1. 9E.7: 单站点建议（scope_mismatch=true）绝不能被 approve 误用全局接口，写入次数必须为 0
	singleSite := agentview.AdjustmentItem{
		AdjustmentID:          "adj_single_1",
		Kind:                  "global_rate_limit",
		Mode:                  "advisory_only",
		Status:                "suggested",
		InstanceID:            "inst1",
		ServerPID:             snap.Server.PID,
		ServerStartedAt:       snap.Server.StartedAt,
		ConfigGeneration:      snap.Server.ConfigGeneration,
		DetectedSite:          "api.example.com:443",
		TargetScope:           "global_per_ip",
		AffectedSites:         []string{"api.example.com:443", "admin.example.com:8443"},
		ScopeMismatch:         true,
		TargetParam:           "global_per_ip_rate_limit",
		Unit:                  "req/s per IP + burst",
		CurrentValue:          agentview.AdjustmentValue{Rate: 40, Burst: 20},
		ProposedValue:         agentview.AdjustmentValue{Rate: 15, Burst: 8},
		ConfigValue:           agentview.AdjustmentValue{Rate: 40, Burst: 20},
		DurationSeconds:       900,
		CreatedAt:             now.Format(time.RFC3339),
		UpdatedAt:             now.Format(time.RFC3339),
		ExpiresAt:             now.Add(30 * time.Minute).Format(time.RFC3339),
	}
	seedAdjustmentRow(t, stateDir, singleSite)

	// 先开启手动调节授权，验证即使授权开启，单站点建议也无法误调全局接口！
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "policy", "--agent-config", cfgPath, "--allow-manual-adjustment=true", "--yes"); err != nil {
		t.Fatalf("enable policy failed: %v", err)
	}
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", "adj_single_1", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("single-site scope_mismatch recommendation MUST be rejected on approve")
	}
	if cur := safe.GetGlobalRateLimitControl(); cur.OverlayActive || cur.Rate != 40 {
		t.Fatalf("single-site rejection must cause 0 writes, got %+v", cur)
	}

	// 2. 通过 create-global 生成独立的全局待批计划（包含全体受影响站点，且不自动批准）
	env, err := runAgentAdjCLI(t, "agent", "adjustments", "create-global", "adj_single_1", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes")
	if err != nil {
		t.Fatalf("create-global failed: %v", err)
	}
	data := env["data"].(map[string]any)
	globalObj := data["global_adjustment"].(map[string]any)
	globalID := globalObj["adjustment_id"].(string)
	if globalObj["status"].(string) != "suggested" || globalObj["scope_mismatch"].(bool) {
		t.Fatalf("global plan should start suggested without mismatch: %+v", globalObj)
	}
	if cur := safe.GetGlobalRateLimitControl(); cur.OverlayActive {
		t.Fatal("create-global must not write to running server")
	}

	// 3. 切回只读模式 -> 批准全局计划也必须拒绝且零写入
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "policy", "--agent-config", cfgPath, "--allow-manual-adjustment=false", "--yes"); err != nil {
		t.Fatalf("disable policy failed: %v", err)
	}
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", globalID, "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("read-only mode must block approve")
	}
	if cur := safe.GetGlobalRateLimitControl(); cur.OverlayActive {
		t.Fatal("read-only rejection must cause 0 writes")
	}

	// 4. 重新授权 -> preview 通过 -> approve 成功且实测生效 -> 再次 approve 必须冲突
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "policy", "--agent-config", cfgPath, "--allow-manual-adjustment=true", "--yes"); err != nil {
		t.Fatal(err)
	}
	prevEnv, err := runAgentAdjCLI(t, "agent", "adjustments", "preview", globalID, "--state-dir", stateDir, "--agent-config", cfgPath)
	if err != nil || !prevEnv["data"].(map[string]any)["can_approve"].(bool) {
		t.Fatalf("preview should allow approval: err=%v env=%+v", err, prevEnv)
	}
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", globalID, "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err != nil {
		t.Fatalf("approve global plan failed: %v", err)
	}
	if cur := safe.GetGlobalRateLimitControl(); !cur.OverlayActive || cur.Rate != 15 || cur.Burst != 8 {
		t.Fatalf("live rate limit after approve = %+v, want 15/8 overlay", cur)
	}
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", globalID, "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("second approve on active adjustment must fail")
	}

	// 5. 模拟管理员改值 -> revoke 必须保留管理员新值并转人工 review！
	if err := safe.SetGlobalRateLimit(25, 12); err != nil {
		t.Fatal(err)
	}
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "revoke", globalID, "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("revoke after admin change must fail with conflict and preserve admin value")
	}
	if cur := safe.GetGlobalRateLimitControl(); cur.Rate != 25 || cur.Burst != 12 {
		t.Fatalf("admin value must not be overwritten, got %+v", cur)
	}
	afterDrift, err := agentview.GetAdjustment(stateDir, globalID)
	if err != nil || afterDrift.Status != "review" {
		t.Fatalf("adjustment should move to review after admin drift, got %+v err=%v", afterDrift, err)
	}

	// 6. 恢复受控所有者后，人工确认 revoke -> 恢复继承磁盘配置 40/20 且 overlay=false
	if err := safe.SetGlobalRateLimitOwned(15, 8, afterDrift.OwnerToken); err != nil {
		t.Fatal(err)
	}
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "revoke", globalID, "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err != nil {
		t.Fatalf("revoke failed: %v", err)
	}
	if cur := safe.GetGlobalRateLimitControl(); cur.OverlayActive || cur.Rate != 40 || cur.Burst != 20 {
		t.Fatalf("after revoke expected inherited 40/20 without overlay, got %+v", cur)
	}
	revokedItem, err := agentview.GetAdjustment(stateDir, globalID)
	if err != nil || revokedItem.Status != "revoked" || revokedItem.RevokedAt == "" {
		t.Fatalf("expected status=revoked, got %+v err=%v", revokedItem, err)
	}
}

func TestAgentAdjustmentsExpiredVersionConflictAndIgnore(t *testing.T) {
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

	srv := httptest.NewServer(http.HandlerFunc(serveControlRateLimit))
	defer srv.Close()
	t.Setenv("FASTHTTPS_CONTROL_URL", srv.URL)

	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "policy", "--agent-config", cfgPath, "--allow-manual-adjustment=true", "--yes"); err != nil {
		t.Fatal(err)
	}

	snap := metrics.TakeSnapshot()
	now := time.Now().UTC()

	// 1. 已过期计划 -> 拒绝且零写入
	seedAdjustmentRow(t, stateDir, agentview.AdjustmentItem{
		AdjustmentID:     "adj_expired",
		Kind:             "global_rate_limit",
		Mode:             "controllable",
		Status:           "suggested",
		ServerPID:        snap.Server.PID,
		ServerStartedAt:  snap.Server.StartedAt,
		ConfigGeneration: snap.Server.ConfigGeneration,
		TargetScope:      "global_per_ip",
		TargetParam:      "global_per_ip_rate_limit",
		CurrentValue:     agentview.AdjustmentValue{Rate: 40, Burst: 20},
		ProposedValue:    agentview.AdjustmentValue{Rate: 10, Burst: 5},
		CreatedAt:        now.Add(-45 * time.Minute).Format(time.RFC3339),
		UpdatedAt:        now.Add(-45 * time.Minute).Format(time.RFC3339),
		ExpiresAt:        now.Add(-5 * time.Minute).Format(time.RFC3339),
	})
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", "adj_expired", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("expired adjustment must be rejected")
	}
	if safe.GetGlobalRateLimitControl().OverlayActive {
		t.Fatal("expired adjustment must cause 0 writes")
	}

	// 2. 配置代次冲突 -> 拒绝且零写入
	seedAdjustmentRow(t, stateDir, agentview.AdjustmentItem{
		AdjustmentID:     "adj_gen_conflict",
		Kind:             "global_rate_limit",
		Mode:             "controllable",
		Status:           "suggested",
		ServerPID:        snap.Server.PID,
		ServerStartedAt:  snap.Server.StartedAt,
		ConfigGeneration: snap.Server.ConfigGeneration + 99,
		TargetScope:      "global_per_ip",
		TargetParam:      "global_per_ip_rate_limit",
		CurrentValue:     agentview.AdjustmentValue{Rate: 40, Burst: 20},
		ProposedValue:    agentview.AdjustmentValue{Rate: 10, Burst: 5},
		CreatedAt:        now.Format(time.RFC3339),
		UpdatedAt:        now.Format(time.RFC3339),
		ExpiresAt:        now.Add(30 * time.Minute).Format(time.RFC3339),
	})
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "approve", "adj_gen_conflict", "--state-dir", stateDir, "--agent-config", cfgPath, "--yes"); err == nil {
		t.Fatal("config_generation mismatch must be rejected")
	}
	if safe.GetGlobalRateLimitControl().OverlayActive {
		t.Fatal("config_generation conflict must cause 0 writes")
	}

	// 3. ignore 忽略建议 -> 状态变为 ignored 且零写入
	if _, err := runAgentAdjCLI(t, "agent", "adjustments", "ignore", "adj_gen_conflict", "--state-dir", stateDir, "--yes"); err != nil {
		t.Fatalf("ignore failed: %v", err)
	}
	ig, err := agentview.GetAdjustment(stateDir, "adj_gen_conflict")
	if err != nil || ig.Status != "ignored" {
		t.Fatalf("expected status=ignored, got %+v err=%v", ig, err)
	}
}

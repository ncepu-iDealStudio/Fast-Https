package agentview

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestPermissionsPresetNeverBulkEnablesUnverifiedAndPreservesConfig(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "agent.json")

	// 1. 新用户默认 read_only
	def, err := ReadPermissions(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if def.Preset != "read_only" || def.AllowManualAdjustment || def.AutoRestartHang || def.AutoRateLimit || !def.AutoAdjustmentDryRun {
		t.Fatalf("unexpected default permissions: %+v", def)
	}

	// 2. 切换至 controlled_auto 不得批量打开 auto_restart_hang / auto_rate_limit / max_connections
	preset := "controlled_auto"
	afterPreset, err := SavePermissions(cfg, PermissionsPatch{Preset: &preset})
	if err != nil {
		t.Fatal(err)
	}
	if afterPreset.AutoRestartHang || afterPreset.AutoRateLimit || afterPreset.AutoRevokeRateLimit {
		t.Fatalf("switching preset to controlled_auto must not bulk-enable auto toggles: %+v", afterPreset)
	}
	for _, cap := range afterPreset.Capabilities {
		if cap.ID == "max_connections" && (cap.Mode != "advisory_only" || cap.Effective) {
			t.Fatalf("max_connections must always stay advisory_only: %+v", cap)
		}
		if cap.ID == "upstream_drain_undrain" && cap.CanAutoEnable {
			t.Fatalf("upstream drain/undrain must always require manual approval: %+v", cap)
		}
	}

	// 3. 开启 auto_restart_hang 时缺少合法独立 health_port 必须拒绝
	on := true
	if _, err := SavePermissions(cfg, PermissionsPatch{AutoRestartHang: &on}); err == nil {
		t.Fatal("auto_restart_hang without valid health_port must fail")
	}
	badPort := 9088
	if _, err := SavePermissions(cfg, PermissionsPatch{AutoRestartHang: &on, HealthPort: &badPort}); err == nil {
		t.Fatal("health_port=9088 must be rejected")
	}
	goodPort := 18080
	saved, err := SavePermissions(cfg, PermissionsPatch{AutoRestartHang: &on, HealthPort: &goodPort, AutoRateLimit: &on})
	if err != nil || !saved.AutoRestartHang || saved.HealthPort != 18080 || !saved.AutoRateLimit || !saved.AutoAdjustmentDryRun {
		t.Fatalf("expected valid save with dry_run still true: %+v err=%v", saved, err)
	}

	// 4. 切回 read_only 立即撤销所有自动与人工写权限
	ro := "read_only"
	revoked, err := SavePermissions(cfg, PermissionsPatch{Preset: &ro})
	if err != nil {
		t.Fatal(err)
	}
	if revoked.AllowManualAdjustment || revoked.AutoRestartHang || revoked.AutoRateLimit || revoked.AutoRevokeRateLimit {
		t.Fatalf("switching to read_only must revoke all write toggles: %+v", revoked)
	}
}

func TestMaintenanceStatusTransitionsExpiredToPendingRecheck(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureMaintenanceTable(db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	if _, err := db.Exec(`
INSERT INTO agent_maintenance (maintenance_id, status, target, reason, notify_scope, started_at, ends_at, actor, pause_verified, created_at, updated_at)
VALUES ('mnt_exp', 'active', 'instance', 'upgrade', 'suppress_non_critical', ?, ?, 'cli', 1, ?, ?)`,
		now.Add(-40*time.Minute).Format(time.RFC3339),
		now.Add(-5*time.Minute).Format(time.RFC3339),
		now.Add(-40*time.Minute).Format(time.RFC3339),
		now.Add(-40*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	st, err := ReadMaintenanceStatus(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if !st.PendingRecheck || !st.AutomationPaused || st.Active {
		t.Fatalf("expired maintenance must stay paused in pending_recheck until post-check passes: %+v", st)
	}
}

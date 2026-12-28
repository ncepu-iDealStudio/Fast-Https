package agentview

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fast-https/infra/files"
)

// CapabilityPermission 描述单项运维能力的实际生效权限、配置来源与边界说明（9F.1）。
type CapabilityPermission struct {
	ID            string `json:"id"`
	Mode          string `json:"mode"` // read_only | manual_approval | dry_run | auto_enabled | advisory_only | paused
	Effective     bool   `json:"effective"`
	Source        string `json:"source"`
	CanAutoEnable bool   `json:"can_auto_enable"`
	Note          string `json:"note"`
}

// AutoAdjustmentBounds 是 9F.5 分项自动调节的受控参数边界。
type AutoAdjustmentBounds struct {
	MinRate         int `json:"min_rate"`
	MaxRate         int `json:"max_rate"`
	MaxDurationSecs int `json:"max_duration_seconds"`
	CooldownSecs    int `json:"cooldown_seconds"`
	MaxExecPerHour  int `json:"max_executions_per_hour"`
}

// PermissionsView 是 9F.1 按能力授权与 9F.6 紧急停用的完整视图。
type PermissionsView struct {
	DesktopSession        bool                   `json:"desktop_session,omitempty"`
	Preset                string                 `json:"preset"` // read_only | manual_approval | controlled_auto
	EmergencyPaused       bool                   `json:"emergency_paused"`
	PausedByEnvironment   bool                   `json:"paused_by_environment"`
	AllowManualAdjustment bool                   `json:"allow_manual_adjustment"`
	AutoRestartHang       bool                   `json:"auto_restart_hang"`
	HealthPort            int                    `json:"health_port"`
	AutoRateLimit         bool                   `json:"auto_rate_limit"`
	AutoRevokeRateLimit   bool                   `json:"auto_revoke_rate_limit"`
	AutoAdjustmentDryRun  bool                   `json:"auto_adjustment_dry_run"`
	Bounds                AutoAdjustmentBounds   `json:"bounds"`
	ConfigSource          string                 `json:"config_source"`
	ConfigPath            string                 `json:"config_path"`
	Capabilities          []CapabilityPermission `json:"capabilities"`
}

// PermissionsPatch 用于原子更新一项或多项授权配置，未传字段保持原值。
type PermissionsPatch struct {
	Preset                *string
	EmergencyPaused       *bool
	AllowManualAdjustment *bool
	AutoRestartHang       *bool
	HealthPort            *int
	AutoRateLimit         *bool
	AutoRevokeRateLimit   *bool
	AutoAdjustmentDryRun  *bool
	MinRate               *int
	MaxRate               *int
	MaxDurationSecs       *int
	CooldownSecs          *int
	MaxExecPerHour        *int
}

// MaintenanceRecord 对应 agent_maintenance 表（9F.3）。
type MaintenanceRecord struct {
	MaintenanceID string         `json:"maintenance_id"`
	Status        string         `json:"status"` // active | pending_recheck | ended
	Target        string         `json:"target"`
	Reason        string         `json:"reason"`
	NotifyScope   string         `json:"notify_scope"`
	StartedAt     string         `json:"started_at"`
	EndsAt        string         `json:"ends_at"`
	EndedAt       string         `json:"ended_at,omitempty"`
	Actor         string         `json:"actor"`
	PauseVerified bool           `json:"pause_verified"`
	PostCheck     map[string]any `json:"post_check,omitempty"`
	CreatedAt     string         `json:"created_at"`
	UpdatedAt     string         `json:"updated_at"`
}

// MaintenanceStatusView 汇总当前生效/待复核的计划维护及历史记录。
type MaintenanceStatusView struct {
	Active           bool                `json:"active"`
	PendingRecheck   bool                `json:"pending_recheck"`
	AutomationPaused bool                `json:"automation_paused"`
	Current          *MaintenanceRecord  `json:"current,omitempty"`
	Recent           []MaintenanceRecord `json:"recent"`
	RemainingSeconds int64               `json:"remaining_seconds,omitempty"`
}

// HangAttemptRecord 是 agent_hang_restart 的只读条目（9F.4）。
type HangAttemptRecord struct {
	Scope      string `json:"scope"`
	IncidentID string `json:"incident_id"`
	CreatedAt  string `json:"created_at"`
	Outcome    string `json:"outcome"`
	Decision   string `json:"decision,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Unit       string `json:"unit,omitempty"`
	Instance   string `json:"instance,omitempty"`
}

// EvidenceChannelView 显式隔离 9F.7 的四类检测通道。
type EvidenceChannelView struct {
	Channel string `json:"channel"`
	Role    string `json:"role"` // business_only | server_hang_evidence
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

// RecoveryStatusView 展示 9F.2/9F.4/9F.7 的卡死恢复与四通道隔离状态。
type RecoveryStatusView struct {
	DesktopSession           bool                  `json:"desktop_session,omitempty"`
	AutoRestartHang          bool                  `json:"auto_restart_hang"`
	HealthPort               int                   `json:"health_port"`
	EmergencyPaused          bool                  `json:"emergency_paused"`
	MaintenanceBlocked       bool                  `json:"maintenance_blocked"`
	BaselineVerified         bool                  `json:"baseline_verified"`
	CurrentDecision          string                `json:"current_decision,omitempty"`
	CurrentReason            string                `json:"current_reason,omitempty"`
	CooldownRemainingSeconds int64                 `json:"cooldown_remaining_seconds"`
	ActiveAttempts           int                   `json:"active_attempts"`
	CrashSupervisorNote      string                `json:"crash_supervisor_note"`
	HangRecoveryNote         string                `json:"hang_recovery_note"`
	DisconnectWarning        string                `json:"disconnect_warning"`
	Channels                 []EvidenceChannelView `json:"channels"`
	RecentAttempts           []HangAttemptRecord   `json:"recent_attempts"`
}

// EnsureMaintenanceTable 确保 agent_maintenance 表存在。
func EnsureMaintenanceTable(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS agent_maintenance (
  maintenance_id TEXT PRIMARY KEY,
  status TEXT NOT NULL,
  target TEXT NOT NULL,
  reason TEXT NOT NULL,
  notify_scope TEXT NOT NULL,
  started_at TEXT NOT NULL,
  ends_at TEXT NOT NULL,
  ended_at TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT 'cli',
  pause_verified INTEGER NOT NULL DEFAULT 1,
  post_check_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS agent_maintenance_status_idx ON agent_maintenance(status, updated_at);
`)
	return err
}

func pausedByEnvironment() bool {
	v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_EMERGENCY_PAUSED"))
	return v == "1" || strings.EqualFold(v, "true")
}

// ReadPermissions 读取 9F.1 按能力授权与来源（新用户默认 read_only，不静默改写既有配置）。
func ReadPermissions(configPath string) (PermissionsView, error) {
	path := resolveAgentConfigPath(configPath)
	out := PermissionsView{
		Preset:               "read_only",
		AutoAdjustmentDryRun: true,
		Bounds: AutoAdjustmentBounds{
			MinRate:         5,
			MaxRate:         5000,
			MaxDurationSecs: 900,
			CooldownSecs:    600,
			MaxExecPerHour:  2,
		},
		ConfigSource: "default",
		ConfigPath:   path,
	}

	hasEnv := false
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_ALLOW_MANUAL_ADJUSTMENT"))); v != "" {
		hasEnv = true
		out.AllowManualAdjustment = v == "1" || v == "true"
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_EMERGENCY_PAUSED"))); v != "" {
		hasEnv = true
		out.PausedByEnvironment = pausedByEnvironment()
		out.EmergencyPaused = out.PausedByEnvironment
	}

	hasFile := false
	if path != "" {
		raw, err := os.ReadFile(path)
		if err == nil {
			var f struct {
				PermissionPreset      string `json:"permission_preset"`
				EmergencyPaused       *bool  `json:"emergency_paused"`
				AllowManualAdjustment *bool  `json:"allow_manual_adjustment"`
				AutoRestartHang       *bool  `json:"auto_restart_hang"`
				HealthPort            *int   `json:"health_port"`
				AutoRateLimit         *bool  `json:"auto_rate_limit"`
				AutoRevokeRateLimit   *bool  `json:"auto_revoke_rate_limit"`
				AutoRateMin           *int   `json:"auto_rate_min"`
				AutoRateMax           *int   `json:"auto_rate_max"`
				AutoMaxDurationSecs   *int   `json:"auto_max_duration_seconds"`
				AutoCooldownSecs      *int   `json:"auto_cooldown_seconds"`
				AutoMaxExecPerHour    *int   `json:"auto_max_executions_per_hour"`
			}
			if jerr := json.Unmarshal(raw, &f); jerr != nil {
				return out, jerr
			}
			hasFile = true
			if p := strings.TrimSpace(f.PermissionPreset); p == "read_only" || p == "manual_approval" || p == "controlled_auto" {
				out.Preset = p
			}
			if f.EmergencyPaused != nil {
				out.EmergencyPaused = out.EmergencyPaused || *f.EmergencyPaused
			}
			if f.AllowManualAdjustment != nil {
				out.AllowManualAdjustment = *f.AllowManualAdjustment
			}
			if f.AutoRestartHang != nil {
				out.AutoRestartHang = *f.AutoRestartHang
			}
			if f.HealthPort != nil && *f.HealthPort > 0 {
				out.HealthPort = *f.HealthPort
			}
			if f.AutoRateLimit != nil {
				out.AutoRateLimit = *f.AutoRateLimit
			}
			if f.AutoRevokeRateLimit != nil {
				out.AutoRevokeRateLimit = *f.AutoRevokeRateLimit
			}
			if f.AutoRateMin != nil && *f.AutoRateMin > 0 {
				out.Bounds.MinRate = *f.AutoRateMin
			}
			if f.AutoRateMax != nil && *f.AutoRateMax > 0 {
				out.Bounds.MaxRate = *f.AutoRateMax
			}
			if f.AutoMaxDurationSecs != nil && *f.AutoMaxDurationSecs > 0 {
				out.Bounds.MaxDurationSecs = *f.AutoMaxDurationSecs
			}
			if f.AutoCooldownSecs != nil && *f.AutoCooldownSecs > 0 {
				out.Bounds.CooldownSecs = *f.AutoCooldownSecs
			}
			if f.AutoMaxExecPerHour != nil && *f.AutoMaxExecPerHour > 0 {
				out.Bounds.MaxExecPerHour = *f.AutoMaxExecPerHour
			}

		} else if !os.IsNotExist(err) {
			return out, err
		}
	}

	switch {
	case hasFile && hasEnv:
		out.ConfigSource = "file+env"
	case hasFile:
		out.ConfigSource = "file"
	case hasEnv:
		out.ConfigSource = "env"
	}

	// 兼容旧配置及单项授权：预设不得低估已实际开启的能力。
	out.normalizePreset()
	out.Capabilities = buildCapabilityPermissions(out)
	return out, nil
}

func (v *PermissionsView) normalizePreset() {
	if v.AutoRestartHang || v.AutoRateLimit || v.AutoRevokeRateLimit {
		v.Preset = "controlled_auto"
	} else if v.Preset == "read_only" && v.AllowManualAdjustment {
		v.Preset = "manual_approval"
	}
}

// ApplySession 保留用户保存的授权，仅将当前桌面会话禁止的能力标记为只读。
func (v *PermissionsView) ApplySession(desktop bool) {
	v.DesktopSession = desktop
	if !v.DesktopSession {
		return
	}
	for i := range v.Capabilities {
		c := &v.Capabilities[i]
		switch c.ID {
		case "hang_restart", "global_rate_limit_auto", "global_rate_limit_auto_revoke":
			c.Mode, c.Source = "desktop_read_only", "desktop_session"
			c.Effective, c.CanAutoEnable = false, false
			c.Note = "桌面托管会话不执行卡死重启、自动限流或撤销演练"
		}
	}
}

func buildCapabilityPermissions(v PermissionsView) []CapabilityPermission {
	src := v.ConfigSource
	hangMode := "disabled"
	if v.AutoRestartHang {
		hangMode = "auto_enabled"
	}
	if v.EmergencyPaused && v.AutoRestartHang {
		hangMode = "paused"
	}

	rateManualMode := "read_only"
	if v.AllowManualAdjustment {
		rateManualMode = "manual_approval"
		if v.EmergencyPaused {
			rateManualMode = "paused"
		}
	}

	drillMode := func(enabled bool) string {
		if !enabled {
			return "disabled"
		}
		if v.EmergencyPaused {
			return "paused"
		}
		return "dry_run"
	}
	return []CapabilityPermission{
		{
			ID:            "upstream_drain_undrain",
			Mode:          "manual_approval",
			Effective:     true,
			Source:        "policy_fixed",
			CanAutoEnable: false,
			Note:          "上游摘除与恢复始终要求人工审批（不随模式切换自动放开）",
		},
		{
			ID:            "hang_restart",
			Mode:          hangMode,
			Effective:     v.AutoRestartHang && !v.EmergencyPaused,
			Source:        src,
			CanAutoEnable: true,
			Note:          "仅在独立静态健康端口 + /runtime 连续 3 轮双通道失联且排除过载后触发；重启会断开活跃连接",
		},
		{
			ID:            "global_rate_limit_manual",
			Mode:          rateManualMode,
			Effective:     v.AllowManualAdjustment && !v.EmergencyPaused,
			Source:        src,
			CanAutoEnable: false,
			Note:          "允许经预览与确认人工应用/撤销全局 per-IP 临时限流",
		},
		{
			ID:            "global_rate_limit_auto",
			Mode:          drillMode(v.AutoRateLimit),
			Effective:     false,
			Source:        src,
			CanAutoEnable: false,
			Note:          "只记录限流演练决策，实际应用需要人工批准",
		},
		{
			ID:            "global_rate_limit_auto_revoke",
			Mode:          drillMode(v.AutoRevokeRateLimit),
			Effective:     false,
			Source:        src,
			CanAutoEnable: false,
			Note:          "只记录撤销演练决策，实际撤销需要人工确认",
		},
		{
			ID:            "max_connections",
			Mode:          "advisory_only",
			Effective:     false,
			Source:        "capability_unverified",
			CanAutoEnable: false,
			Note:          "未验证运行时连接上限控制面，任何授权模式都不会放开写入",
		},
	}
}

// SavePermissions 原子更新 agent.json 中的能力授权配置（9F.1 / 9F.5 / 9F.6）。
// 切换至 controlled_auto 时绝不批量开启未验证操作或自动动作，必须逐项显式开启。
func SavePermissions(configPath string, patch PermissionsPatch) (PermissionsView, error) {
	path := resolveAgentConfigPath(configPath)
	pauseOnly := patch == (PermissionsPatch{EmergencyPaused: patch.EmergencyPaused})
	// 紧急停用不得被其他功能的配置错误挡住，也不顺带持久化环境变量。
	if patch.EmergencyPaused != nil {
		if *patch.EmergencyPaused && pauseOnly {
			if err := writePermissionFields(path, map[string]any{"emergency_paused": true}); err != nil {
				return PermissionsView{}, err
			}
			return ReadPermissions(path)
		}
		if !*patch.EmergencyPaused && pausedByEnvironment() {
			return PermissionsView{}, errors.New("FASTHTTPS_AGENT_EMERGENCY_PAUSED is still enabled; automation remains paused")
		}
	}
	cur, err := ReadPermissions(path)
	if err != nil {
		return PermissionsView{}, err
	}

	next := cur
	if patch.Preset != nil {
		p := strings.TrimSpace(*patch.Preset)
		switch p {
		case "read_only":
			next.Preset = p
			next.AllowManualAdjustment = false
			next.AutoRestartHang = false
			next.AutoRateLimit = false
			next.AutoRevokeRateLimit = false
		case "manual_approval":
			next.Preset = p
			next.AllowManualAdjustment = true
			next.AutoRestartHang = false
			next.AutoRateLimit = false
			next.AutoRevokeRateLimit = false
		case "controlled_auto":
			// 9F.1: 模式切换不批量放开未验证操作，保留各项当前状态由用户逐项开启。
			next.Preset = p
		default:
			return PermissionsView{}, fmt.Errorf("invalid permission preset %q (must be read_only, manual_approval, or controlled_auto)", p)
		}
	}
	if patch.EmergencyPaused != nil {
		next.EmergencyPaused = *patch.EmergencyPaused
	}
	if patch.AllowManualAdjustment != nil {
		next.AllowManualAdjustment = *patch.AllowManualAdjustment
	}
	if patch.HealthPort != nil {
		next.HealthPort = *patch.HealthPort
	}
	if patch.AutoRestartHang != nil {
		next.AutoRestartHang = *patch.AutoRestartHang
	}
	if patch.AutoRateLimit != nil {
		next.AutoRateLimit = *patch.AutoRateLimit
	}
	if patch.AutoRevokeRateLimit != nil {
		next.AutoRevokeRateLimit = *patch.AutoRevokeRateLimit
	}
	if patch.AutoAdjustmentDryRun != nil && !*patch.AutoAdjustmentDryRun {
		return PermissionsView{}, errors.New("automatic rate-limit changes are unavailable; only --auto-dry-run=true is supported")
	}
	if patch.MinRate != nil {
		next.Bounds.MinRate = *patch.MinRate
	}
	if patch.MaxRate != nil {
		next.Bounds.MaxRate = *patch.MaxRate
	}
	if patch.MaxDurationSecs != nil {
		next.Bounds.MaxDurationSecs = *patch.MaxDurationSecs
	}
	if patch.CooldownSecs != nil {
		next.Bounds.CooldownSecs = *patch.CooldownSecs
	}
	if patch.MaxExecPerHour != nil {
		next.Bounds.MaxExecPerHour = *patch.MaxExecPerHour
	}

	requested := next.Preset
	next.normalizePreset()
	if patch.Preset != nil && (requested != next.Preset || requested == "manual_approval" && !next.AllowManualAdjustment) {
		return PermissionsView{}, fmt.Errorf("permission preset %s conflicts with requested capabilities", requested)
	}

	// 参数合法性校验
	if next.AutoRestartHang {
		if next.HealthPort < 1 || next.HealthPort > 65535 || next.HealthPort == 9088 || next.HealthPort == 9089 {
			return PermissionsView{}, errors.New("auto_restart_hang requires an independent health_port (1..65535, not 9088 or 9089)")
		}
	}
	if next.Bounds.MinRate < 1 || next.Bounds.MaxRate < next.Bounds.MinRate || next.Bounds.MaxRate > 100000 {
		return PermissionsView{}, errors.New("auto rate bounds must satisfy 1 <= min_rate <= max_rate <= 100000")
	}
	if next.Bounds.MaxDurationSecs < 60 || next.Bounds.MaxDurationSecs > 3600 {
		return PermissionsView{}, errors.New("auto_max_duration_seconds must be 60..3600")
	}
	if next.Bounds.CooldownSecs < 60 || next.Bounds.CooldownSecs > 86400 {
		return PermissionsView{}, errors.New("auto_cooldown_seconds must be 60..86400")
	}
	if next.Bounds.MaxExecPerHour < 1 || next.Bounds.MaxExecPerHour > 12 {
		return PermissionsView{}, errors.New("auto_max_executions_per_hour must be 1..12")
	}

	fields := map[string]any{
		"permission_preset":            next.Preset,
		"allow_manual_adjustment":      next.AllowManualAdjustment,
		"auto_restart_hang":            next.AutoRestartHang,
		"auto_rate_limit":              next.AutoRateLimit,
		"auto_revoke_rate_limit":       next.AutoRevokeRateLimit,
		"auto_adjustment_dry_run":      next.AutoAdjustmentDryRun,
		"auto_rate_min":                next.Bounds.MinRate,
		"auto_rate_max":                next.Bounds.MaxRate,
		"auto_max_duration_seconds":    next.Bounds.MaxDurationSecs,
		"auto_cooldown_seconds":        next.Bounds.CooldownSecs,
		"auto_max_executions_per_hour": next.Bounds.MaxExecPerHour,
	}
	if next.HealthPort > 0 {
		fields["health_port"] = next.HealthPort
	}
	if patch.EmergencyPaused != nil {
		fields["emergency_paused"] = *patch.EmergencyPaused
		if pauseOnly {
			fields = map[string]any{"emergency_paused": *patch.EmergencyPaused}
		}
	}
	if err := writePermissionFields(path, fields); err != nil {
		return PermissionsView{}, err
	}
	return ReadPermissions(path)
}

func writePermissionFields(path string, fields map[string]any) error {
	doc := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
			return errors.New("agent config must be a valid JSON object")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for key, value := range fields {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		doc[key] = raw
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return files.WriteAtomic(path, append(encoded, '\n'), 0o600)
}

// ReadMaintenanceStatus 读取计划维护窗口状态与历史（9F.3）。
func ReadMaintenanceStatus(stateDir string, now time.Time) (MaintenanceStatusView, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := MaintenanceStatusView{Recent: []MaintenanceRecord{}}
	db, err := openReadOnly(stateDir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer db.Close()

	var exists int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_maintenance'`).Scan(&exists); err != nil || exists == 0 {
		return out, err
	}
	rows, err := db.Query(`
SELECT maintenance_id, status, target, reason, notify_scope, started_at, ends_at, ended_at,
       actor, pause_verified, post_check_json, created_at, updated_at
FROM agent_maintenance
WHERE status IN ('active','pending_recheck') OR maintenance_id IN (
 SELECT maintenance_id FROM agent_maintenance ORDER BY created_at DESC, rowid DESC LIMIT 20
)
ORDER BY created_at DESC, rowid DESC`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r MaintenanceRecord
		var pv int
		var pcRaw string
		if err := rows.Scan(&r.MaintenanceID, &r.Status, &r.Target, &r.Reason, &r.NotifyScope,
			&r.StartedAt, &r.EndsAt, &r.EndedAt, &r.Actor, &pv, &pcRaw, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return out, err
		}
		r.PauseVerified = pv != 0
		if strings.TrimSpace(pcRaw) != "" && pcRaw != "{}" {
			_ = json.Unmarshal([]byte(pcRaw), &r.PostCheck)
		}
		// 若 active 已过 ends_at，在只读视图中即标记 pending_recheck（自动化保持暂停）。
		if r.Status == "active" {
			if exp, perr := time.Parse(time.RFC3339, r.EndsAt); perr == nil && !now.Before(exp) {
				r.Status = "pending_recheck"
			}
		}
		if len(out.Recent) < 20 {
			out.Recent = append(out.Recent, r)
		}
		if out.Current == nil && (r.Status == "active" || r.Status == "pending_recheck") {
			copyRec := r
			out.Current = &copyRec
			out.AutomationPaused = true
			if r.Status == "active" {
				out.Active = true
				if exp, perr := time.Parse(time.RFC3339, r.EndsAt); perr == nil {
					rem := int64(exp.Sub(now).Seconds())
					if rem > 0 {
						out.RemainingSeconds = rem
					}
				}
			} else {
				out.PendingRecheck = true
			}
		}
	}
	return out, rows.Err()
}

// ReadRecoveryStatus 读取 9F.4/9F.7 的卡死恢复记录、冷却倒计时与四类隔离通道视图。
func ReadRecoveryStatus(stateDir, configPath string, now time.Time) (RecoveryStatusView, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	perm, err := ReadPermissions(configPath)
	if err != nil {
		return RecoveryStatusView{}, err
	}
	mnt, err := ReadMaintenanceStatus(stateDir, now)
	if err != nil {
		return RecoveryStatusView{}, err
	}
	status, err := readStatusAt(stateDir, now)
	if err != nil {
		return RecoveryStatusView{}, err
	}
	out := RecoveryStatusView{
		DesktopSession:      status.DesktopSession,
		AutoRestartHang:     perm.AutoRestartHang && !status.DesktopSession,
		HealthPort:          perm.HealthPort,
		EmergencyPaused:     perm.EmergencyPaused,
		MaintenanceBlocked:  mnt.AutomationPaused,
		CrashSupervisorNote: "进程意外退出（崩溃）由 Windows 守护进程或 Linux systemd 自动拉起，不依赖 Agent",
		HangRecoveryNote:    "进程存活但双通道连续 3 轮无响应（卡死）才由 Agent 核验后请求重启；同事故最多 1 次，冷却 10 分钟，新实例连续 2 次健康检查通过才算恢复，5 分钟未确认转人工且绝不重放",
		DisconnectWarning:   "警告：触发卡死重启会立即断开当前所有活跃连接，请在启用前完成下方恢复检查清单并核对独立健康端口",
		RecentAttempts:      []HangAttemptRecord{},
	}

	if status.DesktopSession {
		out.HangRecoveryNote = "桌面托管会话只读，不执行卡死重启"
	}

	// 读取最新观测中的恢复结论与四通道隔离证据
	runtimeChannelStatus := "unknown"
	runtimeChannelDetail := "尚未读取到最新 /runtime 样本"
	staticProbeStatus := "unconfigured"
	staticProbeDetail := "未配置独立静态健康端口（health_port）"
	if perm.HealthPort > 0 {
		staticProbeStatus = "configured"
		staticProbeDetail = fmt.Sprintf("http://127.0.0.1:%d/fast-https-health.txt（仅用于本机卡死双通道核验）", perm.HealthPort)
	}
	passiveDetail := "真实代理业务请求（5xx / 连接失败），仅用于故障定位，绝不单独触发 Server 重启"
	activeProbeDetail := "后台定时主动探测（active_probes），仅用于后端定位，绝不替代本机探针判定 Server 卡死"

	db, err := openReadOnly(stateDir)
	if err == nil {
		defer db.Close()
		var sampleRaw string
		if qerr := db.QueryRow(`SELECT sample FROM agent_observation WHERE id = 1`).Scan(&sampleRaw); qerr == nil && sampleRaw != "" {
			var doc struct {
				Collection string `json:"collection"`
				SampledAt  string `json:"sampled_at"`
				Recovery   *struct {
					Baseline bool   `json:"baseline_verified"`
					Decision string `json:"decision"`
					Reason   string `json:"reason"`
				} `json:"recovery"`
				Upstream *struct {
					Healthy       int `json:"healthy"`
					Unhealthy     int `json:"unhealthy"`
					ActiveHealthy int `json:"active_healthy"`
					ActiveBad     int `json:"active_unhealthy"`
				} `json:"upstream"`
			}
			if json.Unmarshal([]byte(sampleRaw), &doc) == nil {
				if doc.Collection == "ok" {
					runtimeChannelStatus = "ok"
					runtimeChannelDetail = "本机 /runtime 采样正常（" + doc.SampledAt + "）"
				} else if doc.Collection != "" {
					runtimeChannelStatus = doc.Collection
					runtimeChannelDetail = "本机 /runtime 采样状态：" + doc.Collection
				}
				if doc.Recovery != nil {
					out.BaselineVerified = doc.Recovery.Baseline
					out.CurrentDecision = doc.Recovery.Decision
					out.CurrentReason = doc.Recovery.Reason
					if doc.Recovery.Baseline {
						staticProbeStatus = "healthy"
						staticProbeDetail = fmt.Sprintf("独立静态探针（端口 %d）已建立健康基线", perm.HealthPort)
					}
				}
				if doc.Upstream != nil {
					passiveDetail = fmt.Sprintf("被动业务健康：正常 %d / 异常 %d（仅用于业务定位，不触发 Server 重启）", doc.Upstream.Healthy, doc.Upstream.Unhealthy)
					activeProbeDetail = fmt.Sprintf("主动健康探测：通过 %d / 失败 %d（仅用于后端定位，不触发 Server 重启）", doc.Upstream.ActiveHealthy, doc.Upstream.ActiveBad)
				}
			}
		}

		// 读取最近卡死重启尝试与 10 分钟冷却余时
		var hasHangTable int
		if db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_hang_restart'`).Scan(&hasHangTable) == nil && hasHangTable > 0 {
			rows, qerr := db.Query(`SELECT scope, incident_id, created_ms, plan, outcome FROM agent_hang_restart ORDER BY created_ms DESC LIMIT 20`)
			if qerr == nil {
				defer rows.Close()
				for rows.Next() {
					var scope, incID, planRaw, outcome string
					var createdMS int64
					if rows.Scan(&scope, &incID, &createdMS, &planRaw, &outcome) != nil {
						continue
					}
					createdAt := time.UnixMilli(createdMS).UTC()
					var planDoc struct {
						Decision string `json:"decision"`
						Reason   string `json:"reason"`
						Unit     string `json:"unit"`
						Instance string `json:"instance"`
					}
					_ = json.Unmarshal([]byte(planRaw), &planDoc)
					out.RecentAttempts = append(out.RecentAttempts, HangAttemptRecord{
						Scope:      scope,
						IncidentID: incID,
						CreatedAt:  createdAt.Format(time.RFC3339),
						Outcome:    outcome,
						Decision:   planDoc.Decision,
						Reason:     planDoc.Reason,
						Unit:       planDoc.Unit,
						Instance:   planDoc.Instance,
					})
					if outcome == "claimed" || outcome == "requested" {
						out.ActiveAttempts++
					}
					rem := int64(createdAt.Add(10 * time.Minute).Sub(now).Seconds())
					if rem > out.CooldownRemainingSeconds {
						out.CooldownRemainingSeconds = rem
					}
				}
			}
		}
	}

	out.Channels = []EvidenceChannelView{
		{Channel: "backend_active_probes", Role: "business_only", Status: "isolated", Detail: activeProbeDetail},
		{Channel: "real_proxy_requests", Role: "business_only", Status: "isolated", Detail: passiveDetail},
		{Channel: "local_runtime_endpoint", Role: "server_hang_evidence", Status: runtimeChannelStatus, Detail: runtimeChannelDetail},
		{Channel: "independent_static_probe", Role: "server_hang_evidence", Status: staticProbeStatus, Detail: staticProbeDetail},
	}
	return out, nil
}

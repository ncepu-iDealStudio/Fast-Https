package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Store) migrateV15() error {
	_, err := s.db.Exec(`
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

// MaintenanceRecord 对应 agent_maintenance 表中的一条计划维护记录（9F.3）。
type MaintenanceRecord struct {
	MaintenanceID string `json:"maintenance_id"`
	Status        string `json:"status"` // active | pending_recheck | ended
	Target        string `json:"target"`
	Reason        string `json:"reason"`
	NotifyScope   string `json:"notify_scope"`
	StartedAt     string `json:"started_at"`
	EndsAt        string `json:"ends_at"`
	EndedAt       string `json:"ended_at,omitempty"`
	Actor         string `json:"actor"`
	PauseVerified bool   `json:"pause_verified"`
	PostCheckJSON string `json:"post_check_json,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// maintenanceBlockState 检查是否存在生效中或退出后待复核的计划维护。
// 若维护已到 ends_at，自动转为 pending_recheck 并保持自动化暂停，直到退出复核通过（9F.3）。
func (s *Store) maintenanceBlockState(now time.Time) (bool, string) {
	if s == nil || s.db == nil {
		return false, ""
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var id, status, endsAt string
	err := s.db.QueryRow(`
SELECT maintenance_id, status, ends_at FROM agent_maintenance
WHERE status IN ('active', 'pending_recheck')
ORDER BY created_at DESC LIMIT 1`).Scan(&id, &status, &endsAt)
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		return false, ""
	}
	if status == "active" {
		if exp, perr := time.Parse(time.RFC3339, endsAt); perr == nil && !now.Before(exp) {
			at := now.UTC().Format(time.RFC3339)
			_, _ = s.db.Exec(`UPDATE agent_maintenance SET status='pending_recheck', updated_at=? WHERE maintenance_id=? AND status='active'`, at, id)
			return true, "maintenance_post_check_pending"
		}
		return true, "maintenance_active"
	}
	return true, "maintenance_post_check_pending"
}

// AutoAdjustEvalInput 是 9F.5 分项受控自动调节的评估输入。
type AutoAdjustEvalInput struct {
	Action               string // apply_rate_limit | rollback_deterioration | revoke_pressure_relief | revoke_expired
	Config               Config
	MaintenanceReason    string // 非空表示处于维护期或维护后待复核
	RuntimeReachable     bool
	EvidenceConflict     bool
	UpstreamFaultOnly    bool // 9F.7: 仅后端异常、本机静态探针正常
	ScopeMismatch        bool // 9E.7: 单站点建议禁止转全局
	AdminModifiedValue   bool // 9E.5/9F.5: 管理员改值后停止自动写入
	ProposedRate         int
	ProposedBurst        int
	DurationSeconds      int
	LastAutoExecAt       time.Time
	RecentExecsInOneHour int
	Now                  time.Time
}

// AutoAdjustDecision 是 9F.5 受控自动调节评估结果。
type AutoAdjustDecision struct {
	Action     string `json:"action"`
	Decision   string `json:"decision"` // allow_execute | dry_run_recorded | blocked
	StopReason string `json:"stop_reason,omitempty"`
	DryRun     bool   `json:"dry_run"`
	AlertHuman bool   `json:"alert_human"`
}

// EvaluateAutoAdjustment 对 9F.5 的四类自动调节动作执行严格边界、授权、冷却与停止条件判定。
// 缺授权、失联、维护、紧急停用、证据冲突、作用域不匹配或管理员改值时立即停止写入并告警。
func EvaluateAutoAdjustment(in AutoAdjustEvalInput) AutoAdjustDecision {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	dryRun := true
	if in.Config.AutoAdjustmentDryRun != nil {
		dryRun = *in.Config.AutoAdjustmentDryRun
	}
	block := func(reason string, alert bool) AutoAdjustDecision {
		return AutoAdjustDecision{
			Action:     in.Action,
			Decision:   "blocked",
			StopReason: reason,
			DryRun:     dryRun,
			AlertHuman: alert,
		}
	}

	if in.Config.EmergencyPaused {
		return block("emergency_paused", false)
	}
	if strings.TrimSpace(in.MaintenanceReason) != "" {
		return block(in.MaintenanceReason, false)
	}
	if !in.RuntimeReachable {
		return block("runtime_unreachable", true)
	}
	if in.EvidenceConflict {
		return block("evidence_conflict", true)
	}
	if in.AdminModifiedValue {
		return block("admin_modified_value", true)
	}
	if in.UpstreamFaultOnly {
		return block("upstream_fault_isolated", false)
	}

	switch in.Action {
	case "apply_rate_limit":
		if !in.Config.AutoRateLimit {
			return block("auto_rate_limit_unauthorized", false)
		}
		if in.ScopeMismatch {
			return block("scope_mismatch_single_site", true)
		}
		minRate := in.Config.AutoRateMin
		if minRate <= 0 {
			minRate = 5
		}
		maxRate := in.Config.AutoRateMax
		if maxRate <= 0 {
			maxRate = 5000
		}
		maxDur := in.Config.AutoMaxDurationSecs
		if maxDur <= 0 {
			maxDur = 900
		}
		if in.ProposedRate < minRate || in.ProposedRate > maxRate || in.ProposedBurst < 1 {
			return block(fmt.Sprintf("rate_out_of_bounds:%d..%d", minRate, maxRate), true)
		}
		if in.DurationSeconds <= 0 || in.DurationSeconds > maxDur {
			return block(fmt.Sprintf("duration_exceeds_max:%ds", maxDur), true)
		}
		cooldown := time.Duration(in.Config.AutoCooldownSecs) * time.Second
		if cooldown <= 0 {
			cooldown = 10 * time.Minute
		}
		if !in.LastAutoExecAt.IsZero() && now.Sub(in.LastAutoExecAt) < cooldown {
			return block("cooldown_active", false)
		}
		maxPerHour := in.Config.AutoMaxExecPerHour
		if maxPerHour <= 0 {
			maxPerHour = 2
		}
		if in.RecentExecsInOneHour >= maxPerHour {
			return block("hourly_execution_cap_reached", true)
		}
	case "rollback_deterioration", "revoke_pressure_relief", "revoke_expired":
		if !in.Config.AutoRevokeRateLimit {
			return block("auto_revoke_unauthorized", true)
		}
	default:
		return block("unsupported_auto_action", true)
	}

	if dryRun {
		return AutoAdjustDecision{
			Action:   in.Action,
			Decision: "dry_run_recorded",
			DryRun:   true,
		}
	}
	return AutoAdjustDecision{
		Action:   in.Action,
		Decision: "allow_execute",
		DryRun:   false,
	}
}

// RecordAutoDecisionAudit 记录 9F.5 演练（dry_run）或阻断告警审计，不产生任何真实配置修改。
func (s *Store) RecordAutoDecisionAudit(dec AutoAdjustDecision, detail map[string]any, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	payload := map[string]any{
		"action":      dec.Action,
		"decision":    dec.Decision,
		"stop_reason": dec.StopReason,
		"dry_run":     dec.DryRun,
		"alert_human": dec.AlertHuman,
	}
	for k, v := range detail {
		payload[k] = v
	}
	raw, _ := json.Marshal(payload)
	return s.Audit("auto_adjustment_decision", string(raw), now)
}

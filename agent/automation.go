package main

import (
	"context"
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
	if errors.Is(err, sql.ErrNoRows) {
		return false, ""
	}
	if err != nil {
		return true, "maintenance_status_unavailable"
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

	switch in.Action {
	case "apply_rate_limit":
		if in.UpstreamFaultOnly {
			return block("upstream_fault_isolated", false)
		}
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

// runAdjustmentDrill 只消费已有建议和临时策略。禁止旧配置中的 false 把演练变成写操作。
func (s *Store) runAdjustmentDrill(ctx context.Context, cfg Config, now time.Time) error {
	cfg, err := cfg.automationConfig()
	if err != nil || (!cfg.AutoRateLimit && !cfg.AutoRevokeRateLimit) {
		return err
	}
	cfg.AutoAdjustmentDryRun = nil // EvaluateAutoAdjustment 默认仅演练
	var id, status, started, proposed, applied, current, owner, until string
	var pid, duration int
	var generation uint64
	err = s.db.QueryRowContext(ctx, `SELECT adjustment_id,status,server_pid,server_started_at,config_generation,
 proposed_value_json,COALESCE(applied_value_json,''),current_value_json,owner_token,observe_until,duration_seconds
 FROM agent_adjustment WHERE kind='global_rate_limit' AND target_scope='global_per_ip'
 AND mode='controllable' AND scope_mismatch=0 AND detected_site=''
 AND (status IN ('active','expired_pending_revoke') OR
 (status='suggested' AND julianday(expires_at)>julianday(?)))
 ORDER BY status='suggested',updated_at DESC LIMIT 1`, now.UTC().Format(time.RFC3339)).Scan(
		&id, &status, &pid, &started, &generation, &proposed, &applied, &current, &owner, &until, &duration)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	apply := status == "suggested"
	if apply && !cfg.AutoRateLimit || !apply && !cfg.AutoRevokeRateLimit {
		return nil
	}
	var before, after, activeVal AdjustmentValue
	if json.Unmarshal([]byte(current), &before) != nil || json.Unmarshal([]byte(proposed), &after) != nil {
		return errors.New("invalid adjustment values")
	}
	activeVal = after
	if strings.TrimSpace(applied) != "" {
		var parsedApplied AdjustmentValue
		if json.Unmarshal([]byte(applied), &parsedApplied) == nil && parsedApplied.Rate > 0 {
			activeVal = parsedApplied
		}
	}
	in := AutoAdjustEvalInput{Config: cfg, Now: now, DurationSeconds: duration, ProposedRate: after.Rate, ProposedBurst: after.Burst}
	sample, _, err := loadObservation(cfg.MonitorDir)
	if err != nil {
		return err
	}
	fresh := sample != nil && sample.Collection == "ok" && sample.Server.PID == pid && sample.Server.Start == started &&
		!sample.At.After(now) && now.Sub(sample.At).Milliseconds()/3 < sample.Interval
	var point historyPoint
	if fresh {
		record, ok := summarize(sample)
		fresh = ok
		point = record.point
		var upstream struct {
			Unhealthy int `json:"unhealthy"`
		}
		_ = json.Unmarshal(sample.doc["upstream"], &upstream)
		in.UpstreamFaultOnly = upstream.Unhealthy > 0
	}
	if apply {
		in.Action = "apply_rate_limit"
		cooldownWindow := time.Duration(cfg.AutoCooldownSecs) * time.Second
		if cooldownWindow < time.Hour {
			cooldownWindow = time.Hour
		}
		var last string
		err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(at),''),
 COALESCE(SUM(CASE WHEN at>? THEN 1 ELSE 0 END),0) FROM agent_audit
 WHERE kind='auto_adjustment_decision' AND at>? AND json_extract(payload_json,'$.action')='apply_rate_limit'
 AND json_extract(payload_json,'$.decision')='dry_run_recorded' AND json_extract(payload_json,'$.adjustment_id')<>?`,
			now.UTC().Add(-time.Hour).Format(time.RFC3339), now.UTC().Add(-cooldownWindow).Format(time.RFC3339), id).Scan(&last, &in.RecentExecsInOneHour)
		if err != nil {
			return err
		}
		in.LastAutoExecAt, _ = time.Parse(time.RFC3339, last)
	} else {
		switch {
		case status == "expired_pending_revoke" || isObserveExpired(until, now):
			in.Action = "revoke_expired"
		case fresh && ((point.ErrorRatio != nil && *point.ErrorRatio >= 0.05) || (point.P95MS != nil && *point.P95MS >= 500)):
			in.Action = "rollback_deterioration"
		case fresh && point.HostCPU != nil && *point.HostCPU < 0.7 && point.HostMemory != nil && *point.HostMemory < 0.8 &&
			point.ErrorRatio != nil && *point.ErrorRatio < 0.05 && point.P95MS != nil && *point.P95MS < 500:
			in.Action = "revoke_pressure_relief"
		default:
			return nil
		}
	}
	_, in.MaintenanceReason = s.maintenanceBlockState(now)
	if live := fetchLiveControlFromRuntime(ctx, cfg.RuntimeURL); live != nil {
		in.RuntimeReachable = true
		in.EvidenceConflict = !fresh || live.PID != pid || live.StartedAt != started || live.ConfigGeneration != generation
		if apply {
			in.AdminModifiedValue = live.OverlayActive != before.OverlayActive || live.Rate != before.Rate || live.Burst != before.Burst
		} else {
			in.AdminModifiedValue = !live.OverlayActive || owner == "" || live.Owner != owner || live.Rate != activeVal.Rate || live.Burst != activeVal.Burst
		}
	}
	return s.RecordAutoDecisionAudit(EvaluateAutoAdjustment(in), id, now)
}

// 状态不变时不重复写审计，重启后也保留去重结果。
func (s *Store) RecordAutoDecisionAudit(dec AutoAdjustDecision, id string, now time.Time) error {
	raw, err := json.Marshal(struct {
		AutoAdjustDecision
		ID string `json:"adjustment_id"`
	}{dec, id})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO agent_audit(at,task_id,kind,payload_json)
 SELECT ?, '', 'auto_adjustment_decision', ? WHERE COALESCE((
 SELECT payload_json FROM agent_audit WHERE kind='auto_adjustment_decision'
 AND json_extract(payload_json,'$.adjustment_id')=? ORDER BY id DESC LIMIT 1),'')<>?`,
		now.UTC().Format(time.RFC3339), string(raw), id, string(raw))
	return err
}

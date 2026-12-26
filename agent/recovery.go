package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const (
	recoveryCooldown = 10 * time.Minute
	proposalLifetime = 5 * time.Minute
)

type RecoveryState struct {
	Now      time.Time
	Interval time.Duration
	Intent   ServiceIntent
	Incident string
	Instance string
	Manager  ManagerStatus
	ConfigOK bool
	History  []Observation
	Overload *OverloadEvidence
}

func (sample *liveSample) managerSnapshot(ctx context.Context, cfg Config) RecoveryState {
	e := sample.evidence
	last := e.History[len(e.History)-1]
	m := currentManager(ctx, cfg, sample.Process.PID)
	s := RecoveryState{Now: time.Now(), Interval: time.Duration(e.Interval) * time.Millisecond, Intent: e.Intent,
		Incident: e.IncidentID, History: e.History, Overload: e.Overload, Manager: m}
	if sample.Process.State == "alive" && sample.Process.PID == m.PID && sample.Process.Identity == last.Instance {
		s.Instance = last.Instance
	}
	return s
}

// 以当前样本为准。只有同一实例双通道持续失败才运行只读校验。
func (sample *liveSample) inspectRecovery(ctx context.Context, cfg Config) RecoveryState {
	s := sample.managerSnapshot(ctx, cfg)
	if planRecovery(*sample.decision, s).Reason == "config_unverified" {
		m := s.Manager
		s.ConfigOK = validateRecoveryConfig(ctx, cfg.FastHTTPSBin, nil)
		s.Manager = currentManager(ctx, cfg, sample.Process.PID)
		if m.PID != s.Manager.PID || m.Restarts != s.Manager.Restarts {
			s.Instance = ""
		}
	}
	return s
}

type RecoveryPlan struct {
	DryRun    bool          `json:"dry_run"`
	Baseline  bool          `json:"baseline_verified,omitempty"`
	Decision  string        `json:"decision"`
	Reason    string        `json:"reason"`
	Unit      string        `json:"unit"`
	Incident  string        `json:"incident_id,omitempty"`
	Instance  string        `json:"instance,omitempty"`
	Manager   ManagerStatus `json:"manager"`
	ExpiresAt time.Time     `json:"expires_at,omitzero"`
}

// 这里只生成模拟结论，绝不创建 agent_approval、可执行步骤或调用启停命令。
func planRecovery(d Decision, s RecoveryState) RecoveryPlan {
	m := s.Manager
	result := func(action, reason string) RecoveryPlan {
		return RecoveryPlan{DryRun: true, Decision: action, Reason: reason, Unit: serviceUnit, Incident: s.Incident, Instance: s.Instance, Manager: m}
	}
	age := s.Now.Sub(d.At)
	switch {
	case s.Intent != "running":
		return result("deny", "intent_not_running")
	case d.At.IsZero() || s.Interval < 100*time.Millisecond || age < 0 || age/3 >= s.Interval:
		return result("deny", "stale_evidence")
	case !m.Available || (m.Scope != "system" && m.Scope != "user" && m.Scope != "windows"):
		return result("deny", "manager_unavailable")
	case m.Busy || m.Active == "activating" || m.Active == "deactivating" || m.Active == "reloading" || m.Sub == "auto-restart" || m.Sub == "auto-restart-queued":
		return result("wait", "manager_busy")
	case m.Active == "inactive":
		return result("deny", "manager_stopped")
	case m.Active == "failed" || m.Result != "success":
		return result("escalate", "manager_failed")
	case m.Active != "active" || m.Sub != "running" || m.PID <= 0:
		return result("deny", "manager_uncertain")
	case d.Classification == "recovering" || d.Classification == "observing" || d.Classification == "instance_changed":
		return result("wait", "confirm_health")
	case d.Classification == "overload_suspected":
		return result("wait", "overload_defer_restart")
	case d.Classification == "hang_uncertain":
		return result("escalate", "evidence_conflict")
	case d.Classification == "overload_sustained" || d.Classification == "memory_growth" || d.Classification == "disk_low":
		return result("deny", "overload_no_restart")
	case d.Classification == "normal":
		return result("deny", "no_fault")
	case d.Classification != "hang_suspected":
		return result("deny", "not_confirmed_hang")
	case !validEventID(s.Incident) || s.Instance == "" || m.Instance != s.Instance:
		return result("deny", "instance_or_incident_mismatch")
	case !s.ConfigOK:
		return result("escalate", "config_unverified")
	}
	p := result("request_approval", "manual_review_required")
	p.ExpiresAt = s.Now.Add(proposalLifetime)
	return p
}

// 一个模拟建议仅适用于本次故障、本机固定服务及同一实例，复查不能延长有效期。
func (p RecoveryPlan) validFor(d Decision, s RecoveryState) bool {
	return p.DryRun && p.Decision == "request_approval" && p.Unit == serviceUnit &&
		p.Incident == s.Incident && p.Instance == s.Instance && p.Manager.Scope == s.Manager.Scope &&
		p.Manager.Restarts == s.Manager.Restarts && p.Manager.PID == s.Manager.PID &&
		!s.Now.Before(p.ExpiresAt.Add(-proposalLifetime)) && s.Now.Before(p.ExpiresAt) &&
		planRecovery(d, s).Decision == "request_approval"
}

func (s *Store) migrateV8() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_recovery_simulation(
 scope TEXT NOT NULL,incident_id TEXT NOT NULL,created_ms INTEGER NOT NULL,
 plan TEXT NOT NULL,outcome TEXT NOT NULL DEFAULT 'pending',
 PRIMARY KEY (scope,incident_id));
 CREATE INDEX IF NOT EXISTS agent_recovery_time ON agent_recovery_simulation(scope,created_ms);`)
	return err
}

func (s RecoveryState) verifiedAfter(prior RecoveryPlan, d Decision, allowEmptyProbe bool) bool {
	m := s.Manager
	if len(s.History) < 2 || s.Instance == "" || s.Instance == prior.Instance || m.Instance != s.Instance ||
		m.Restarts-prior.Manager.Restarts > 1 ||
		!m.Available || m.Busy || m.Active != "active" || m.Sub != "running" || m.Result != "success" || m.PID <= 0 {
		return false
	}
	pair := s.History[len(s.History)-2:]
	gap := pair[1].At.Sub(pair[0].At)
	if !pair[0].At.After(prior.ExpiresAt.Add(-proposalLifetime)) || gap <= 0 || gap/3 > s.Interval || !pair[1].At.Equal(d.At) {
		return false
	}
	for _, obs := range pair {
		probeOK := obs.Probe == "healthy" || (allowEmptyProbe && obs.Probe == "")
		if obs.Instance != s.Instance || obs.Process != "alive" || obs.Collection != "ok" || !probeOK {
			return false
		}
	}
	return true
}

// 复查只能缩小建议的有效范围。托管器接手后仅跟踪健康状态，禁止重新发起建议。
func recheckSimulation(p *RecoveryPlan, prior RecoveryPlan, outcome string, d Decision, s RecoveryState) string {
	if outcome == "pending" && prior.validFor(d, s) {
		p.ExpiresAt = prior.ExpiresAt
		return outcome
	}
	p.ExpiresAt = time.Time{}
	if outcome == "managed" && p.Decision != "request_approval" {
		if p.Decision == "escalate" {
			return "blocked"
		}
		return outcome
	}
	healthy := p.Reason == "no_fault" || p.Reason == "not_confirmed_hang"
	if outcome == "recovered" && healthy && s.verifiedAfter(prior, d, false) {
		p.Decision, p.Reason = "deny", "recovery_verified"
		return outcome
	}

	if outcome == "pending" || outcome == "verifying" {
		if s.Now.Before(prior.ExpiresAt) && !s.Now.Before(prior.ExpiresAt.Add(-proposalLifetime)) && s.Manager.Restarts-prior.Manager.Restarts <= 1 {
			// 重启间隙的 Monitor 样本可能仍指向旧实例，也可能暂时找不到进程。
			// 只有 systemd 已确认一次重启且新进程可核实时才继续等候。
			betweenInstances := p.Reason == "instance_or_incident_mismatch" ||
				(p.Reason == "not_confirmed_hang" && (d.Classification == "unavailable_unknown" || d.Classification == "process_missing"))
			if betweenInstances && s.Instance == "" && s.Manager.Instance != "" && s.Manager.Instance != prior.Instance && s.Manager.Restarts > prior.Manager.Restarts {
				p.Decision, p.Reason = "wait", "confirm_health"
			}
			if p.Decision == "wait" {
				return "verifying"
			}
			if healthy && s.verifiedAfter(prior, d, false) {
				p.Decision, p.Reason = "deny", "recovery_verified"
				return "recovered"
			}
		}
		outcome = "locked"
	}
	if p.Decision == "request_approval" || healthy || outcome == "locked" && p.Decision == "wait" {
		p.Decision, p.Reason = "escalate", "incident_locked"
	}
	return outcome
}

// 丢失事故编号或切换事故后不再接受原建议。错过恢复证据时保守转人工。
func lockOtherIncidents(tx *sql.Tx, scope, incident string, now time.Time) error {
	rows, err := tx.Query(`UPDATE agent_recovery_simulation SET outcome='locked'
 WHERE scope=? AND incident_id<>? AND outcome IN ('pending','verifying') RETURNING incident_id`, scope, incident)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := auditSimulation(tx, now, scope, id, "locked", "incident_changed"); err != nil {
			return err
		}
	}
	return nil
}

func auditSimulation(tx *sql.Tx, now time.Time, scope, id, outcome, reason string) error {
	return appendAudit(tx, now.UTC().Format(time.RFC3339), "", "recovery_simulation", map[string]any{
		"incident_id": id, "scope": scope, "action": "dry_run", "resource": serviceUnit,
		"executable": false, "outcome": outcome, "reason": reason,
	})
}

// 在同一写事务内判断冷却并登记，两个连接竞争时只有一个能消耗冷却窗口。
func recordSimulation(tx *sql.Tx, d Decision, s RecoveryState) (RecoveryPlan, error) {
	p := planRecovery(d, s)
	if !validEventID(s.Incident) {
		return p, nil
	}
	initial := ""
	switch p.Decision {
	case "request_approval":
		initial = "pending"
	case "escalate":
		initial = "blocked"
	case "wait":
		if p.Reason == "manager_busy" {
			initial = "managed"
		}
	}

	raw, err := json.Marshal(p)
	if err != nil {
		return RecoveryPlan{}, err
	}

	res, err := tx.Exec(`INSERT OR IGNORE INTO agent_recovery_simulation(scope,incident_id,created_ms,plan,outcome)
 SELECT ?,?,?,?,? WHERE ? IN ('blocked','managed') OR (?='pending' AND NOT EXISTS(
 SELECT 1 FROM agent_recovery_simulation WHERE scope=? AND created_ms>? AND created_ms<=? AND outcome NOT IN ('blocked','managed')))`,
		s.Manager.Scope, s.Incident, s.Now.UnixMilli(), string(raw), initial, initial, initial, s.Manager.Scope, s.Now.Add(-recoveryCooldown).UnixMilli(), s.Now.Add(time.Minute).UnixMilli())
	if err != nil {
		return RecoveryPlan{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return RecoveryPlan{}, err
	}
	transition := initial
	if n == 0 {
		transition = ""
		var saved, outcome string
		err = tx.QueryRow("SELECT plan,outcome FROM agent_recovery_simulation WHERE scope=? AND incident_id=?", s.Manager.Scope, s.Incident).Scan(&saved, &outcome)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if initial == "pending" {
				p.Decision, p.Reason, p.ExpiresAt = "wait", "cooldown", time.Time{}
			}
		case err != nil:
			return RecoveryPlan{}, err
		default:
			var prior RecoveryPlan
			if err = json.Unmarshal([]byte(saved), &prior); err != nil {
				return RecoveryPlan{}, err
			}
			next := recheckSimulation(&p, prior, outcome, d, s)
			if next != outcome {
				transition = next
				if _, err = tx.Exec("UPDATE agent_recovery_simulation SET outcome=? WHERE scope=? AND incident_id=?", next, s.Manager.Scope, s.Incident); err != nil {
					return RecoveryPlan{}, err
				}
			}
		}
	}
	if transition != "" {
		if err := auditSimulation(tx, s.Now, s.Manager.Scope, s.Incident, transition, p.Reason); err != nil {
			return RecoveryPlan{}, err
		}
	}
	return p, nil
}

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

func (s *Store) migrateV11() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_hang_restart(
 scope TEXT NOT NULL,incident_id TEXT NOT NULL,created_ms INTEGER NOT NULL,
 plan TEXT NOT NULL,outcome TEXT NOT NULL,PRIMARY KEY(scope,incident_id));
 CREATE INDEX IF NOT EXISTS agent_hang_time ON agent_hang_restart(scope,created_ms);`)
	return err
}

func (p *RecoveryPlan) setHangOutcome(outcome string) {
	p.Decision, p.Reason = "escalate", outcome
	switch outcome {
	case "claimed", "requested":
		p.Decision, p.Reason = "wait", "restart_"+outcome
	case "verified":
		p.Decision, p.Reason = "recovered", "recovery_verified"
	}
}

func auditHang(tx *sql.Tx, now time.Time, p RecoveryPlan, outcome string) error {
	return appendAudit(tx, now.UTC().Format(time.RFC3339), "", "hang_restart", map[string]any{
		"incident_id": p.Incident, "resource": p.Unit, "action": "restart",
		"outcome": outcome, "reason": p.Reason, "decision": p.Decision,
	})
}

func (st *Store) claimHang(ctx context.Context, p RecoveryPlan, now time.Time) (bool, error) {
	p.setHangOutcome("claimed")
	p.ExpiresAt = now.Add(proposalLifetime)
	raw, err := json.Marshal(p)
	if err != nil {
		return false, err
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO agent_hang_restart(scope,incident_id,created_ms,plan,outcome)
 SELECT ?,?,?,?,'claimed' WHERE NOT EXISTS(
 SELECT 1 FROM agent_hang_restart WHERE scope=? AND created_ms>? AND created_ms<=?)`,
		p.Manager.Scope, p.Incident, now.UnixMilli(), string(raw), p.Manager.Scope, now.Add(-recoveryCooldown).UnixMilli(), now.Add(time.Minute).UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if err := auditHang(tx, now, p, "claimed"); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (st *Store) finishHang(p RecoveryPlan, from, to string, now time.Time) error {
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE agent_hang_restart SET outcome=? WHERE scope=? AND incident_id=? AND outcome=?",
		to, p.Manager.Scope, p.Incident, from)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if err := auditHang(tx, now, p, to); err != nil {
		return err
	}
	return tx.Commit()
}

func (st *Store) checkHangAttempt(p *RecoveryPlan, d Decision, s RecoveryState) (bool, error) {
	var raw, outcome string
	err := st.db.QueryRow("SELECT plan,outcome FROM agent_hang_restart WHERE scope=? AND incident_id=?",
		s.Manager.Scope, s.Incident).Scan(&raw, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		// 冷却中的新事故不再向已卡死的服务发送额外请求。真正领取仍由写事务裁决。
		if p.Reason == "config_unverified" {
			var cooling bool
			if err := st.db.QueryRow("SELECT EXISTS(SELECT 1 FROM agent_hang_restart WHERE scope=? AND created_ms>? AND created_ms<=?)",
				s.Manager.Scope, s.Now.Add(-recoveryCooldown).UnixMilli(), s.Now.Add(time.Minute).UnixMilli()).Scan(&cooling); err != nil {
				return false, err
			}
			if cooling {
				p.Decision, p.Reason = "wait", "cooldown"
				return true, nil
			}
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var prior RecoveryPlan
	if err := json.Unmarshal([]byte(raw), &prior); err != nil {
		return false, err
	}
	p.setHangOutcome(outcome)
	if (outcome == "requested" || outcome == "claimed") && p.Baseline && s.Intent == "running" && s.Now.Before(prior.ExpiresAt) &&
		s.Now.Sub(d.At) >= 0 && s.Now.Sub(d.At)/3 < s.Interval && s.verifiedAfter(prior, d, false) {
		p.setHangOutcome("verified")
		return true, st.finishHang(*p, outcome, "verified", s.Now)
	}
	return true, nil
}

// verifyOpenHangAttempt 在 Monitor 已跨过单帧 EventRecovered 清空 IncidentID 时，
// 仍允许按当前托管范围内尚未结案的重启记录核验新实例恢复。
func (st *Store) verifyOpenHangAttempt(p *RecoveryPlan, d Decision, s RecoveryState) error {
	if !p.Baseline || s.Intent != "running" || s.Now.Sub(d.At) < 0 || s.Now.Sub(d.At)/3 >= s.Interval {
		return nil
	}
	var raw, outcome string
	err := st.db.QueryRow(`SELECT plan,outcome FROM agent_hang_restart
 WHERE scope=? AND outcome IN ('claimed','requested') AND created_ms<=? ORDER BY created_ms DESC LIMIT 1`,
		s.Manager.Scope, s.Now.Add(time.Minute).UnixMilli()).Scan(&raw, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var prior RecoveryPlan
	if err := json.Unmarshal([]byte(raw), &prior); err != nil {
		return err
	}
	// Monitor 跨过单帧 EventRecovered 后不再执行 probeHealth（obs.Probe=""），
	// 此处 p.Baseline 已由 Agent 实测业务健康端点确认，因此允许历史样本 Probe 为空（仍拒绝 failed/invalid）。
	if !s.Now.Before(prior.ExpiresAt) || !s.verifiedAfter(prior, d, true) {
		return nil
	}
	prior.setHangOutcome("verified")
	if err := st.finishHang(prior, outcome, "verified", s.Now); err != nil {
		return err
	}
	p.Incident = prior.Incident
	p.setHangOutcome("verified")
	return nil
}

// Monitor 停止、事故切换、Agent 中断或时钟回拨都可能导致遗留未结案记录。超时或未来时间戳均转人工，不重发。
func (st *Store) expireHangAttempts(now time.Time) error {
	var raw, outcome string
	err := st.db.QueryRow(`SELECT plan,outcome FROM agent_hang_restart
 WHERE outcome IN ('claimed','requested') AND (created_ms<=? OR created_ms>?) LIMIT 1`,
		now.Add(-proposalLifetime).UnixMilli(), now.Add(time.Minute).UnixMilli()).Scan(&raw, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var p RecoveryPlan
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return err
	}
	p.setHangOutcome("unconfirmed")
	return st.finishHang(p, outcome, "unconfirmed", now)
}

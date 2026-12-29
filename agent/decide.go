package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"fast-https/agent/model"
)

type openTask struct {
	taskID      string
	eventID     string
	kind        string
	message     string
	startedAt   string
	eventTime   string
	incidentID  string
	observation string
	context     string
}

// DiagnosePending 处理已有上下文的 PENDING 任务。narrator 只改写说明文字；为 nil 时保留规则原文。
// 分类、步骤和策略不交给模型。
func DiagnosePending(stateDir string, now time.Time, narrator model.Provider) (int, error) {
	return diagnosePending(context.Background(), stateDir, now, narrator, 0, false)
}
func diagnosePending(ctx context.Context, stateDir string, now time.Time, narrator model.Provider, ttl time.Duration, analyze bool) (int, error) {
	st, err := OpenStore(stateDir)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	return diagnosePendingStore(ctx, st, now, narrator, ttl, analyze)
}

func diagnosePendingStore(ctx context.Context, st *Store, now time.Time, narrator model.Provider, ttl time.Duration, analyze bool) (int, error) {
	if ttl <= 0 {
		ttl = time.Duration(defaultConfig().ApprovalTTLSeconds) * time.Second
	}
	if now.IsZero() {
		now = time.Now()
	}
	if err := st.expireApprovals(now); err != nil {
		return 0, err
	}
	tasks, err := st.pendingDiagnose()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, task := range tasks {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		if task.kind == "recovered" || task.kind == "high_load_recovered" || task.kind == "disk_low_recovered" {
			if err := st.closeRecovered(task, now); err != nil {
				return n, err
			}
			n++
			continue
		}
		d := diagnose(task.kind, task.message, task.startedAt, task.context)
		text, audit := d.Cause, ""
		if triage, ok := task.triage(); ok {
			d = triage
			text = d.Cause
		} else if !analyze {
			text, audit = narrate(ctx, narrator, d)
		}
		d.Cause = text
		if audit != "" {
			if _, err := st.db.Exec("INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES(?,?,'model_call',?)", time.Now().UTC().Format(time.RFC3339), task.taskID, audit); err != nil {
				return n, err
			}
		}
		p := makePlan(task.taskID, task.eventID, d.Classification, drainStep(d.Classification, task.context))
		decision := policyOf(d.Classification, p.Steps)
		status := statusFor(d.Classification, decision, p.Steps)
		queue := analyze && narrator != nil && status != "COMPLETED" && choicesFor(d.Classification) != nil
		if err := st.saveDiagnosis(task, d, p, decision, status, now, ttl, queue); err != nil {
			return n, err
		}
		st.generateAdjustmentsForTask(task, d, now, ttl)
		n++
	}
	return n, nil
}

func (s *Store) pendingDiagnose() ([]openTask, error) {
	rows, err := s.db.Query(`
SELECT t.task_id, t.event_id, e.monitor_type, e.summary, IFNULL(e.snapshot_started_at, ''), IFNULL(e.event_time, ''), IFNULL(e.incident_id,''), IFNULL(e.observation_json,''), IFNULL(t.context_json, '')
FROM agent_task t
JOIN agent_event e ON e.event_id = t.event_id
WHERE t.status = 'PENDING' AND t.context_json IS NOT NULL AND t.context_json != ''
ORDER BY t.created_at, t.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openTask
	for rows.Next() {
		var t openTask
		if err := rows.Scan(&t.taskID, &t.eventID, &t.kind, &t.message, &t.startedAt, &t.eventTime, &t.incidentID, &t.observation, &t.context); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// 把故障与恢复放入同一事务，避免重启后只关闭了其中一条。
func (s *Store) closeRecovered(task openTask, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 先获取写锁再 SELECT，防止 SQLite WAL 模式下读事务升级写锁绕过 busy_timeout 直接返回 SQLITE_BUSY。
	if _, err := tx.Exec("UPDATE agent_task SET status=status WHERE 0"); err != nil {
		return err
	}
	targetType := "unreachable"
	switch task.kind {
	case "high_load_recovered":
		targetType = "high_load"
	case "disk_low_recovered":
		targetType = "disk_low"
	}
	rows, err := tx.Query(`
 SELECT t.task_id FROM agent_task t JOIN agent_event e ON e.event_id=t.event_id
 WHERE e.monitor_type=?4
 AND ((?1<>'' AND e.incident_id=?1) OR
      (?1='' AND IFNULL(e.incident_id,'')='' AND ?2<>'' AND e.snapshot_started_at=?2
       AND (IFNULL(e.event_time,'')='' OR e.event_time<=?3)))
 AND (t.status IN ('PENDING','ESCALATED','WAITING_HUMAN')
 OR (?1<>'' AND t.status='COMPLETED' AND EXISTS(SELECT 1 FROM agent_diagnosis d WHERE d.task_id=t.task_id AND d.classification='planned_stop'))) LIMIT 2`, task.incidentID, task.startedAt, task.eventTime, targetType)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	at := now.UTC().Format(time.RFC3339)
	status := "IGNORED"
	if len(ids) == 1 {
		if _, err = tx.Exec("UPDATE agent_task SET status='COMPLETED',updated_at=? WHERE task_id=?", at, ids[0]); err != nil {
			return err
		}
		status = "COMPLETED"
		if err := appendAudit(tx, at, ids[0], "recovery", map[string]any{"status": status, "recovery_task_id": task.taskID}); err != nil {
			return err
		}
	} else if len(ids) > 1 || task.incidentID != "" {
		status = "WAITING_HUMAN"
	}
	res, err := tx.Exec("UPDATE agent_task SET status=?,updated_at=? WHERE task_id=? AND status='PENDING'", status, at, task.taskID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("recovery task changed: %s", task.taskID)
	}
	if status == "WAITING_HUMAN" {
		if err := appendAudit(tx, at, task.taskID, "escalation", map[string]any{"status": status, "reason": "unmatched_recovery"}); err != nil {
			return err
		}
	}
	detail, _ := json.Marshal(map[string]any{"status": status, "matched": ids})
	if _, err = tx.Exec("INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES(?,?,'recovery',?)", at, task.taskID, string(detail)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) saveDiagnosis(task openTask, d Diagnosis, p Plan, decision, status string, now time.Time, ttl time.Duration, queue bool) error {
	at := now.UTC().Format(time.RFC3339)
	evidence, _ := json.Marshal(d.Evidence)
	steps, _ := json.Marshal(p.Steps)
	needs := 0
	if d.NeedsHuman {
		needs = 1
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`
INSERT INTO agent_diagnosis (task_id, classification, subject, cause, impact, evidence_json, needs_human)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		task.taskID, d.Classification, d.Subject, d.Cause, d.Impact, string(evidence), needs); err != nil {
		return err
	}
	approval := 0
	if decision == policyApproval && executableDrain(p.Steps) {
		approval = 1
	}
	if _, err := tx.Exec(`
INSERT INTO agent_plan (plan_id, task_id, event_id, risk, plan_hash, steps_json, needs_approval, verify_text, on_failure)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, task.taskID, task.eventID, p.Risk, p.Hash, string(steps), approval, p.Verify, p.OnFailure); err != nil {
		return err
	}
	if decision == policyApproval && executableDrain(p.Steps) {
		if _, err := tx.Exec(`
INSERT INTO agent_approval (plan_id,status,reason,created_at,expires_at) VALUES (?, 'pending', ?, ?, ?)`,
			p.ID, d.Cause, at, now.Add(ttl).UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`UPDATE agent_task SET status = ?, updated_at = ? WHERE task_id = ? AND status = 'PENDING'`, status, at, task.taskID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("task %s was not PENDING", task.taskID)
	}
	if err := auditDiagnosis(tx, at, d, p, decision, status); err != nil {
		return err
	}
	if queue {
		if _, err := tx.Exec("INSERT INTO agent_analysis(task_id,status) VALUES(?,'pending')", task.taskID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) taskStatus(taskID string) (string, error) {
	var status string
	err := s.db.QueryRow(`SELECT status FROM agent_task WHERE task_id = ?`, taskID).Scan(&status)
	return status, err
}

func (s *Store) diagnosisClass(taskID string) (string, error) {
	var class string
	err := s.db.QueryRow(`SELECT classification FROM agent_diagnosis WHERE task_id = ?`, taskID).Scan(&class)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return class, err
}

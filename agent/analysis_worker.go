package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"fast-https/agent/model"
)

func (s *Store) migrateV10() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_analysis (
 task_id TEXT PRIMARY KEY,status TEXT NOT NULL,started_ms INTEGER,result_json TEXT
 );
 CREATE INDEX IF NOT EXISTS agent_analysis_status ON agent_analysis(status,started_ms);`)
	return err
}

type analysisOutcome struct {
	result   string
	status   string
	provider string
	attempts []model.Attempt
	duration int64
}

func requestAnalysis(ctx context.Context, p model.Provider, t openTask, class string) analysisOutcome {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, model.AnalysisTimeout)
	defer cancel()
	out := analysisOutcome{provider: "unknown", status: "error"}
	req := model.Request{Purpose: "analysis", System: analysisSystem(class), User: analysisInput(t, class),
		Validate: func(raw json.RawMessage) bool { _, ok := decodeAnalysis(class, raw); return ok },
		Observe: func(a model.Attempt) {
			a.Provider = knownSignal(a.Provider, "local", "external")
			a.Outcome = knownSignal(a.Outcome, "success", "timeout", "invalid", "error")
			out.attempts = append(out.attempts, a)
			out.provider = a.Provider
		}}
	resp, err := p.Generate(ctx, req)
	out.duration = time.Since(start).Milliseconds()
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		out.status = "interrupted"
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		out.status = "timeout"
	case err != nil || resp == nil:
		if n := len(out.attempts); n > 0 {
			out.status = out.attempts[n-1].Outcome
		}
	default:
		result, ok := decodeAnalysis(class, resp.Content)
		if ok {
			out.result = result
			out.status = "success"
		} else {
			out.status = "invalid"
		}
	}
	return out
}

// 进程退出时可能已发出请求。仅标记中断，不重复发送。关闭分析后取消未领取的任务。
func (s *Store) expireAnalysis(ctx context.Context, enabled bool) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_analysis SET status='interrupted'
 WHERE status='running' AND started_ms<=?`, time.Now().Add(-2*model.AnalysisTimeout).UnixMilli()); err != nil {
		return err
	}
	if !enabled {
		_, err := s.db.ExecContext(ctx, `UPDATE agent_analysis SET status='skipped' WHERE status='pending'`)
		return err
	}
	return nil
}

// 先领取，再调用模型。模型输出仅进入独立结果表，不替换规则诊断或审批依据。
func (s *Store) analyzeNext(ctx context.Context, p model.Provider) (bool, error) {
	if p == nil {
		return false, nil
	}
	var t openTask
	now := time.Now()
	err := s.db.QueryRowContext(ctx, `UPDATE agent_analysis SET status='running',started_ms=? WHERE task_id=(
 SELECT task_id FROM agent_analysis WHERE status='pending' ORDER BY rowid LIMIT 1)
 RETURNING task_id`, now.UnixMilli()).Scan(&t.taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var class string
	err = s.db.QueryRowContext(ctx, `SELECT d.classification,coalesce(e.event_time,''),coalesce(e.incident_id,''),
 coalesce(e.observation_json,''),coalesce(t.context_json,'') FROM agent_task t
 JOIN agent_diagnosis d ON d.task_id=t.task_id JOIN agent_event e ON e.event_id=t.event_id
 WHERE t.task_id=? AND t.status IN ('WAITING_HUMAN','WAITING_APPROVAL','ESCALATED')`, t.taskID).
		Scan(&class, &t.eventTime, &t.incidentID, &t.observation, &t.context)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if errors.Is(err, sql.ErrNoRows) || choicesFor(class) == nil {
		_, err = s.db.Exec("UPDATE agent_analysis SET status='skipped' WHERE task_id=?", t.taskID)
		return true, err
	}
	out := requestAnalysis(ctx, p, t, class)
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	err = tx.QueryRow(`UPDATE agent_analysis SET status=CASE WHEN EXISTS(
 SELECT 1 FROM agent_task WHERE task_id=?1 AND status IN ('WAITING_HUMAN','WAITING_APPROVAL','ESCALATED'))
 THEN ?2 ELSE 'skipped' END WHERE task_id=?1 AND status='running' AND started_ms=?3 RETURNING status`, t.taskID, out.status, now.UnixMilli()).Scan(&out.status)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if out.status == "success" {
		if _, err = tx.Exec("UPDATE agent_analysis SET result_json=? WHERE task_id=?", out.result, t.taskID); err != nil {
			return false, err
		}
	}
	if err = appendAudit(tx, time.Now().UTC().Format(time.RFC3339), t.taskID, "model_call", map[string]any{
		"purpose": "analysis", "provider": out.provider, "attempts": out.attempts, "outcome": out.status, "duration_ms": out.duration,
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) watchAnalysis(ctx context.Context, p model.Provider) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if _, err := s.analyzeNext(ctx, p); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "agent: analysis unavailable")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

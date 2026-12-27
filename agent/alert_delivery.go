package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"
)

// 同一目标最多每两秒发起一次请求，同时只允许一个在途请求。
// 先持久化领取，再释放数据库连接发 HTTP。进程在这两步间退出也不能盲目重发。
func (s *Store) claimAlert(ctx context.Context, target string, now time.Time) (alert, error) {
	var a alert
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return a, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE agent_alert SET status='expired'
 WHERE target=? AND status IN ('pending','retry') AND event_ms<?`, target, now.Add(-alertLifetime).UnixMilli())
	if err != nil {
		return a, err
	}
	if err := suppressMaintenanceAlerts(tx, target); err != nil {
		return a, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE agent_alert SET status='sending',started_ms=?1,attempts=attempts+1
 WHERE id=(
   SELECT a.id FROM agent_alert a WHERE a.target=?2 AND a.status IN ('pending','retry')
   AND (a.next_ms<=?1 OR a.next_ms>?1+180000)
   AND NOT EXISTS (SELECT 1 FROM agent_alert WHERE target=?2 AND started_ms>?1-2000 AND started_ms<=?1+2000)
   AND NOT EXISTS (SELECT 1 FROM agent_alert WHERE target=?2 AND status='sending')
   AND NOT EXISTS (SELECT 1 FROM agent_alert b WHERE b.target=?2 AND b.incident=a.incident
     AND b.id<a.id AND b.status IN ('pending','retry'))
   ORDER BY a.id LIMIT 1
 ) RETURNING id,incident,phase,kind,task_id,event_ms,attempts,IFNULL(detail,'')`, now.UnixMilli(), target).
		Scan(&a.id, &a.incident, &a.phase, &a.kind, &a.task, &a.eventMS, &a.attempts, &a.detail)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		if commitErr := tx.Commit(); commitErr != nil {
			return a, commitErr
		}
	}
	return a, err
}

// 入队和领取都在写事务中复核。被静默的事件保留本地记录，退出维护后不补发。
func suppressMaintenanceAlerts(tx *sql.Tx, target string) error {
	_, err := tx.Exec(`UPDATE agent_alert AS a SET status='suppressed'
 WHERE a.target=? AND a.status IN ('pending','retry') AND EXISTS (
 SELECT 1 FROM agent_maintenance m WHERE m.status IN ('active','pending_recheck')
 AND (m.notify_scope <> 'suppress_non_critical' OR NOT EXISTS (
 SELECT 1 FROM agent_event e WHERE e.event_id=substr(a.task_id,3)
 AND lower(e.severity) IN ('critical','error'))))`, target)
	return err
}

func (s *Store) finishAlert(a alert, sink *alertSink, now time.Time, status, reason string) error {
	delay := [...]time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}
	var next int64
	if status == "retry" {
		if a.attempts > len(delay) {
			status = "failed"
		} else {
			next = now.Add(delay[a.attempts-1]).UnixMilli()
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 在途请求被明确拒绝而事故已经恢复时，不再安排旧告警重试。
	err = tx.QueryRow(`UPDATE agent_alert SET status=CASE WHEN ?1='retry' AND phase<>'recovered'
 AND EXISTS(SELECT 1 FROM agent_alert WHERE target=?2 AND incident=?3 AND phase='recovered')
 THEN 'superseded' ELSE ?1 END, next_ms=?4 WHERE id=?5 AND status='sending' AND attempts=?6 RETURNING status`,
		status, sink.target, a.incident, next, a.id, a.attempts).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status == "retry" {
		if err := suppressMaintenanceAlerts(tx, sink.target); err != nil {
			return err
		}
	}
	if a.phase != "recovered" && (status == "superseded" || status == "failed") {
		if err := suppressOrphanRecovery(tx, sink.target, a.incident); err != nil {
			return err
		}
	}
	if err = appendAudit(tx, now.UTC().Format(time.RFC3339), a.task, "alert", map[string]any{
		"incident_id": a.incident, "provider": sink.channel, "action": a.phase, "outcome": status, "reason": reason,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) deliverAlert(ctx context.Context, sink *alertSink, now time.Time) error {
	var stale alert
	err := s.db.QueryRowContext(ctx, `SELECT id,incident,phase,task_id,attempts,IFNULL(detail,'') FROM agent_alert WHERE target=? AND status='sending' AND (started_ms<=? OR started_ms>?) LIMIT 1`,
		sink.target, now.Add(-30*time.Second).UnixMilli(), now.Add(time.Minute).UnixMilli()).Scan(&stale.id, &stale.incident, &stale.phase, &stale.task, &stale.attempts, &stale.detail)
	if err == nil {
		return s.finishAlert(stale, sink, now, "unknown", "interrupted")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	a, err := s.claimAlert(ctx, sink.target, now)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	status, reason := sink.send(ctx, a.incident+"."+a.phase, a.text())
	return s.finishAlert(a, sink, now, status, reason)
}

func (s *Store) watchAlerts(ctx context.Context, cfg Config) {
	// 停机期间可能已有恢复记录。第一次尾读成功后才允许领取旧队列。
	select {
	case <-ctx.Done():
		return
	case <-cfg.alerts.ingested:
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := s.escalateAlert(cfg.alerts.target, cfg.MonitorDir, time.Now()); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "agent: alert evidence unavailable")
		}
		if err := s.deliverAlert(ctx, cfg.alerts, time.Now()); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "agent: alert queue unavailable")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

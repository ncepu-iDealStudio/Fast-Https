package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Deadlines are recorded once, in UTC, when the plan is created. Older
// approvals have NULL deadlines. Never expire a claimed or uncertain action.
func (s *Store) expireApprovals(now time.Time) error {
	at := now.UTC().Format(time.RFC3339)
	const due = "status='pending' AND expires_at IS NOT NULL AND expires_at<=?"
	var anyDue bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM agent_approval WHERE "+due+")", at).Scan(&anyDue); err != nil || !anyDue {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("UPDATE agent_approval SET status='expired',actor='agent',decided_at=? WHERE "+due+" RETURNING plan_id", at, at)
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
	for _, id := range ids {
		var task string
		err := tx.QueryRow(`UPDATE agent_task SET status='WAITING_HUMAN',updated_at=?
 WHERE task_id=(SELECT task_id FROM agent_plan WHERE plan_id=?) AND status='WAITING_APPROVAL' RETURNING task_id`, at, id).Scan(&task)
		if errors.Is(err, sql.ErrNoRows) {
			// 对应任务已离开 WAITING_APPROVAL 或缺失时仍应完成该审批的过期标记，避免整事务回滚卡死后续全部诊断。
			if err := appendAudit(tx, at, "", "expiration", map[string]any{"plan_id": id, "actor": "agent", "approval": "expired", "reason": "deadline_elapsed_orphan_task"}); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("expire approval %s: %w", id, err)
		}
		if err := appendAudit(tx, at, task, "expiration", map[string]any{"plan_id": id, "actor": "agent", "approval": "expired", "status": "WAITING_HUMAN", "reason": "deadline_elapsed"}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

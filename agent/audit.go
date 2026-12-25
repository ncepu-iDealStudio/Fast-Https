package main

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// 附加审计与对应状态共用事务。正文和命令输出仅保留在原始事件、上下文表里。
func appendAudit(tx *sql.Tx, at, taskID, kind string, fields map[string]any) error {
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES(?,?,?,?)", at, taskID, kind, string(payload))
	return err
}

func contextSummary(raw string) map[string]any {
	var doc contextDoc
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return map[string]any{"outcome": "invalid"}
	}
	available := len(doc.Runtime) > 0 && doc.Runtime[0] == '{'
	return map[string]any{"runtime_available": available, "command_count": len(doc.Commands), "warning_count": len(doc.Warnings)}
}

func auditDiagnosis(tx *sql.Tx, at string, d Diagnosis, p Plan, decision, status string) error {
	executable := executableDrain(p.Steps) && decision == policyApproval
	reason := "policy_denied"
	switch {
	case executable:
		reason = "requires_operator"
	case decision == policyApproval:
		reason = "no_safe_step"
	case decision == policyAllow:
		reason = "observation_only"
	}
	if err := appendAudit(tx, at, p.TaskID, "diagnosis", map[string]any{"classification": d.Classification, "decision": decision, "reason": reason, "executable": executable}); err != nil {
		return err
	}
	plan := map[string]any{"plan_id": p.ID, "plan_hash": p.Hash, "risk": p.Risk, "status": status}
	if executable {
		parts := strings.Fields(p.Steps[0])
		plan["action"], plan["resource"] = parts[1], parts[2]
	}
	if err := appendAudit(tx, at, p.TaskID, "plan", plan); err != nil {
		return err
	}
	if status == "WAITING_HUMAN" || status == "ESCALATED" || status == "WAITING_APPROVAL" {
		plan["reason"] = reason
		return appendAudit(tx, at, p.TaskID, "escalation", plan)
	}
	return nil
}

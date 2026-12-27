package agentview

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"
)

// AuditFilter uses an exclusive cursor so inserts cannot shift older pages.
type AuditFilter struct {
	EventID, TaskID, Kind, Resource, Action string
	Since, Until                            time.Time
	BeforeID                                int64
	Limit                                   int
}

type AuditRecord struct {
	ID      int64          `json:"id"`
	At      string         `json:"at"`
	TaskID  string         `json:"task_id,omitempty"`
	EventID string         `json:"event_id,omitempty"`
	Kind    string         `json:"kind"`
	Details map[string]any `json:"details"`
}

var ErrFilter = errors.New("limit must be 1..500, before-id nonnegative and since earlier than until")

func ListAudit(dir string, f AuditFilter) ([]AuditRecord, error) {
	out := []AuditRecord{}
	if f.Limit < 1 || f.Limit > 500 || f.BeforeID < 0 || (!f.Since.IsZero() && !f.Until.IsZero() && !f.Since.Before(f.Until)) {
		return nil, ErrFilter
	}
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	query := `SELECT a.id,a.at,IFNULL(a.task_id,''),IFNULL(t.event_id,''),a.kind,IFNULL(a.payload_json,'')
 FROM agent_audit a LEFT JOIN agent_task t ON a.task_id=t.task_id WHERE 1=1`
	var args []any
	add := func(expr string, v any) { query += " AND " + expr; args = append(args, v) }
	if f.TaskID != "" {
		add("a.task_id=?", f.TaskID)
	}
	if f.EventID != "" {
		add("t.event_id=?", f.EventID)
	}
	if f.Kind != "" {
		add("a.kind=?", f.Kind)
	}
	if f.BeforeID > 0 {
		add("a.id<?", f.BeforeID)
	}
	if !f.Since.IsZero() {
		add("julianday(a.at)>=julianday(?)", f.Since.UTC().Format(time.RFC3339Nano))
	}
	if !f.Until.IsZero() {
		add("julianday(a.at)<julianday(?)", f.Until.UTC().Format(time.RFC3339Nano))
	}
	// Old rows may contain plain text. Never pass them directly to json_extract.
	if f.Resource != "" {
		add("CASE WHEN json_valid(a.payload_json) THEN json_extract(a.payload_json,'$.resource') END = ?", f.Resource)
	}
	if f.Action != "" {
		add("CASE WHEN json_valid(a.payload_json) THEN json_extract(a.payload_json,'$.action') END = ?", f.Action)
	}
	rows, err := db.Query(query+" ORDER BY a.id DESC LIMIT ?", append(args, f.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AuditRecord
		var raw string
		if err := rows.Scan(&r.ID, &r.At, &r.TaskID, &r.EventID, &r.Kind, &raw); err != nil {
			return nil, err
		}
		r.Details = safeAudit(raw)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Historical audit payloads can include CLI stderr, secrets and model output.
// Only expose the documented scalar metadata, never the unparsed payload.
func safeAudit(raw string) map[string]any {
	out := map[string]any{}
	var fields map[string]any
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return out
	}
	for key, value := range fields {
		switch key {
		case "status", "previous_status", "actor", "approval", "previous_approval", "outcome", "decision", "reason", "classification", "action", "resource", "operation_id", "plan_id", "plan_hash", "risk", "monitor_type", "severity", "incident_id", "recovery_task_id", "provider", "purpose", "health", "note":
			if s, ok := value.(string); ok && s != "" {
				out[key] = scrub(s)
			}
		case "command_count", "warning_count", "duration_ms":
			if n, ok := value.(float64); ok {
				out[key] = n
			}
		case "runtime_available", "executable", "applied":
			if b, ok := value.(bool); ok {
				out[key] = b
			}
		case "attempts":
			if attempts, ok := value.([]any); ok {
				var safe []map[string]any
				for _, a := range attempts {
					m, ok := a.(map[string]any)
					if !ok {
						continue
					}
					attempt := map[string]any{}
					for _, k := range []string{"provider", "outcome"} {
						if s, ok := m[k].(string); ok {
							attempt[k] = scrub(s)
						}
					}
					if n, ok := m["duration_ms"].(float64); ok {
						attempt["duration_ms"] = n
					}
					safe = append(safe, attempt)
				}
				out[key] = safe
			}
		}
	}
	return out
}

// Escalation is a live projection. Closing the task removes it from the queue.
type Escalation struct {
	TaskSummary
	Classification string   `json:"classification,omitempty"`
	Cause          string   `json:"cause,omitempty"`
	Impact         string   `json:"impact,omitempty"`
	Evidence       []string `json:"evidence"`
	Risk           string   `json:"risk,omitempty"`
	ExpiresAt      string   `json:"expires_at,omitempty"`
	Steps          []string `json:"steps"`
	NextAction     string   `json:"next_action"`
}

func ListEscalations(dir string) ([]Escalation, error) {
	out := []Escalation{}
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	incExpr := "''"
	if hasColumn(db, "agent_event", "incident_id") {
		incExpr = "IFNULL(e.incident_id,'')"
	}
	expExpr := "''"
	if hasColumn(db, "agent_approval", "expires_at") {
		expExpr = "IFNULL(a.expires_at,'')"
	}
	rows, err := db.Query(`SELECT t.task_id,t.event_id,` + incExpr + `,IFNULL(e.monitor_type,''),t.status,t.updated_at,
 IFNULL(e.severity,''),IFNULL(e.summary,''),IFNULL(d.classification,''),IFNULL(d.cause,''),IFNULL(d.impact,''),
 IFNULL(d.evidence_json,'[]'),IFNULL(p.risk,''),IFNULL(p.plan_id,''),IFNULL(a.status,''),` + expExpr + `,IFNULL(p.steps_json,'[]')
 FROM agent_task t LEFT JOIN agent_event e ON e.event_id=t.event_id
 LEFT JOIN agent_diagnosis d ON d.task_id=t.task_id LEFT JOIN agent_plan p ON p.task_id=t.task_id
 LEFT JOIN agent_approval a ON a.plan_id=p.plan_id
 WHERE t.status IN ('WAITING_HUMAN','ESCALATED','WAITING_APPROVAL')
 ORDER BY CASE e.severity WHEN 'critical' THEN 0 WHEN 'error' THEN 1 WHEN 'warning' THEN 2 ELSE 3 END,t.updated_at,t.task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Escalation
		var evidence, steps string
		if err := rows.Scan(&e.TaskID, &e.EventID, &e.IncidentID, &e.Type, &e.Status, &e.UpdatedAt, &e.Severity, &e.Message, &e.Classification, &e.Cause, &e.Impact, &evidence, &e.Risk, &e.PlanID, &e.Approval, &e.ExpiresAt, &steps); err != nil {
			return nil, err
		}
		e.Message, e.Cause, e.Impact = scrub(e.Message), scrub(e.Cause), scrub(e.Impact)
		e.Evidence = cleanList(evidence)
		e.Steps = cleanList(steps)
		switch e.Approval {
		case "pending":
			e.NextAction = "approve_or_reject"
		case "executing", "review":
			e.NextAction = "reconcile"
		default:
			e.NextAction = "investigate"
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func listTaskNotes(db *sql.DB, taskID string) ([]AuditRecord, error) {
	if !hasTable(db, "agent_audit") {
		return nil, nil
	}
	rows, err := db.Query(`SELECT id,at,IFNULL(task_id,''),kind,IFNULL(payload_json,'') FROM agent_audit WHERE task_id=? AND kind='note' ORDER BY id ASC LIMIT 100`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var r AuditRecord
		var raw string
		if err := rows.Scan(&r.ID, &r.At, &r.TaskID, &r.Kind, &raw); err != nil {
			return nil, err
		}
		r.Details = safeAudit(raw)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AlertRecord 展示告警队列中按事故与阶段去重后的投递状态（只读）。
type AlertRecord struct {
	ID       int64  `json:"id"`
	Target   string `json:"target"`
	Incident string `json:"incident_id"`
	Phase    string `json:"phase"`
	Kind     string `json:"kind"`
	TaskID   string `json:"task_id"`
	EventAt  string `json:"event_at"`
	Status   string `json:"status"`
	Attempts int    `json:"attempts"`
	Detail   string `json:"detail,omitempty"`
}

func ListAlerts(dir string, limit int) ([]AlertRecord, error) {
	out := []AlertRecord{}
	if limit < 1 || limit > 200 {
		return nil, ErrFilter
	}
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if !hasTable(db, "agent_alert") {
		return out, nil
	}
	detailExpr := "''"
	if hasColumn(db, "agent_alert", "detail") {
		detailExpr = "IFNULL(detail,'')"
	}
	rows, err := db.Query(`SELECT id,target,incident,phase,kind,task_id,event_ms,status,attempts,`+detailExpr+` FROM agent_alert ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AlertRecord
		var evMS int64
		if err := rows.Scan(&r.ID, &r.Target, &r.Incident, &r.Phase, &r.Kind, &r.TaskID, &evMS, &r.Status, &r.Attempts, &r.Detail); err != nil {
			return nil, err
		}
		r.Target = scrub(r.Target)
		r.Detail = scrub(r.Detail)
		if evMS > 0 {
			r.EventAt = time.UnixMilli(evMS).UTC().Format(time.RFC3339)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func cleanList(raw string) []string {
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil || items == nil {
		return []string{}
	}
	for i, s := range items {
		items[i] = strings.TrimSpace(scrub(s))
	}
	return items
}

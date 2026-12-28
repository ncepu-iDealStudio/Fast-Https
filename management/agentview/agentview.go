// Package agentview 只读 Agent 的 SQLite 状态。不创建任务，也不启动 Agent 进程。
package agentview

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"fast-https/config"
	"fast-https/management/logquery"
	"fast-https/management/redact"

	_ "modernc.org/sqlite"
)

const EnvDir = "FASTHTTPS_AGENT_DIR"

var ErrNotFound = errors.New("agent task not found")

// Status 是 agent status 的数据。库文件不存在时为 not_running。
type Status struct {
	DesktopSession bool   `json:"desktop_session,omitempty"`
	PID            int    `json:"pid,omitempty"`
	Status         string `json:"status"`
	Source         string `json:"source"`
	Tasks          int    `json:"tasks,omitempty"`
	LastUpdated    string `json:"last_updated,omitempty"`
}

type TaskSummary struct {
	TaskID     string `json:"task_id"`
	EventID    string `json:"event_id"`
	IncidentID string `json:"incident_id,omitempty"`
	Type       string `json:"type"`
	Severity   string `json:"severity,omitempty"`
	Status     string `json:"status"`
	Message    string `json:"message,omitempty"`
	PlanID     string `json:"plan_id,omitempty"`
	Approval   string `json:"approval,omitempty"`
	UpdatedAt  string `json:"updated_at"`
}

type TaskDetail struct {
	TaskSummary
	Analysis       *Analysis     `json:"analysis,omitempty"`
	Classification string        `json:"classification,omitempty"`
	Cause          string        `json:"cause,omitempty"`
	Impact         string        `json:"impact,omitempty"`
	Evidence       []string      `json:"evidence,omitempty"`
	Steps          string        `json:"steps,omitempty"`
	Risk           string        `json:"risk,omitempty"`
	Verify         string        `json:"verify,omitempty"`
	OnFailure      string        `json:"on_failure,omitempty"`
	ExpiresAt      string        `json:"expires_at,omitempty"`
	Decision       string        `json:"decision,omitempty"`
	Notes          []AuditRecord `json:"notes,omitempty"`
}

type Analysis struct {
	Status          string   `json:"status"`
	PossibleCauses  []string `json:"possible_causes,omitempty"`
	MissingEvidence []string `json:"missing_evidence,omitempty"`
	Checks          []string `json:"checks,omitempty"`
}

// 独立读取可选分析结果，旧库和不可用的模型不影响原有任务详情。
func taskAnalysis(db *sql.DB, id string) *Analysis {
	var status, raw string
	if err := db.QueryRow("SELECT status,coalesce(result_json,'') FROM agent_analysis WHERE task_id=?", id).Scan(&status, &raw); err != nil {
		return nil
	}
	switch status {
	case "pending", "running", "invalid", "error", "timeout", "skipped", "interrupted":
		return &Analysis{Status: status}
	case "success":
		var a Analysis
		if len(raw) > 8192 || json.Unmarshal([]byte(raw), &a) != nil {
			return &Analysis{Status: "invalid"}
		}
		for _, items := range [][]string{a.PossibleCauses, a.MissingEvidence, a.Checks} {
			if len(items) < 1 || len(items) > 3 {
				return &Analysis{Status: "invalid"}
			}
			for i, item := range items {
				if strings.TrimSpace(item) == "" || strings.ContainsAny(item, "\r\n\x1b") {
					return &Analysis{Status: "invalid"}
				}
				items[i] = scrub(item)
			}
		}
		a.Status = status
		return &a
	}
	return nil
}

type Approval struct {
	ExpiresAt string `json:"expires_at,omitempty"`
	PlanID    string `json:"plan_id"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"created_at"`
	Steps     string `json:"steps,omitempty"`
	Risk      string `json:"risk,omitempty"`
	Verify    string `json:"verify,omitempty"`
	OnFailure string `json:"on_failure,omitempty"`
}

func ResolveDir(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv(EnvDir)); v != "" {
		return v
	}
	return filepath.Join(config.FAST_HTTPS_STATE_DIR, "agent")
}

const heartbeatFresh = 30 * time.Second

func ReadStatus(dir string) (Status, error) {
	return readStatusAt(dir, time.Now())
}

func readStatusAt(dir string, now time.Time) (Status, error) {
	out := Status{Status: "unknown", Source: "agent_db"}
	db, err := openReadOnly(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return Status{}, err
	}
	defer db.Close()
	_ = db.QueryRow(`SELECT COUNT(*) FROM agent_task`).Scan(&out.Tasks)
	_ = db.QueryRow(`SELECT IFNULL(MAX(updated_at), '') FROM agent_task`).Scan(&out.LastUpdated)
	var beat sql.NullString
	err = db.QueryRow(`SELECT heartbeat_at FROM agent_heartbeat WHERE id = 1`).Scan(&beat)
	if err != nil || !beat.Valid || strings.TrimSpace(beat.String) == "" {
		return out, nil
	}
	at, err := time.Parse(time.RFC3339, beat.String)
	if err != nil {
		return out, nil
	}
	if now.Sub(at) <= heartbeatFresh {
		out.Status = "online"
		// 旧状态库可能没有 pid，保留原有心跳判定。
		_ = db.QueryRow("SELECT pid FROM agent_heartbeat WHERE id=1").Scan(&out.PID)
		_ = db.QueryRow("SELECT agent_id = 'desktop' FROM agent_heartbeat WHERE id=1").Scan(&out.DesktopSession)
		return out, nil
	}
	out.Status = "offline"
	return out, nil
}

func hasColumn(db *sql.DB, table, col string) bool {
	var ok bool
	_ = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('`+table+`') WHERE name=?)`, col).Scan(&ok)
	return ok
}

func hasTable(db *sql.DB, table string) bool {
	var ok bool
	_ = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&ok)
	return ok
}

func ListTasks(dir, status string) ([]TaskSummary, error) {
	db, err := openReadOnly(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []TaskSummary{}, nil
		}
		return nil, err
	}
	defer db.Close()
	incExpr := "''"
	if hasColumn(db, "agent_event", "incident_id") {
		incExpr = "IFNULL(e.incident_id, '')"
	}
	planJoin, planCols := "", "'', ''"
	if hasTable(db, "agent_plan") && hasTable(db, "agent_approval") {
		planJoin = " LEFT JOIN agent_plan p ON p.task_id = t.task_id LEFT JOIN agent_approval a ON a.plan_id = p.plan_id"
		planCols = "IFNULL(p.plan_id, ''), IFNULL(a.status, '')"
	}
	q := `
SELECT t.task_id, t.event_id, ` + incExpr + `, IFNULL(e.monitor_type, ''), IFNULL(e.severity, ''), t.status, IFNULL(e.summary, ''), ` + planCols + `, t.updated_at
FROM agent_task t
LEFT JOIN agent_event e ON e.event_id = t.event_id` + planJoin
	var args []any
	if status != "" {
		q += ` WHERE t.status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY t.updated_at`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskSummary
	for rows.Next() {
		var t TaskSummary
		if err := rows.Scan(&t.TaskID, &t.EventID, &t.IncidentID, &t.Type, &t.Severity, &t.Status, &t.Message, &t.PlanID, &t.Approval, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.Message = scrub(t.Message)
		out = append(out, t)
	}
	if out == nil {
		out = []TaskSummary{}
	}
	return out, rows.Err()
}

func GetTask(dir, id string) (TaskDetail, error) {
	db, err := openReadOnly(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return TaskDetail{}, ErrNotFound
		}
		return TaskDetail{}, err
	}
	defer db.Close()
	incExpr := "''"
	if hasColumn(db, "agent_event", "incident_id") {
		incExpr = "IFNULL(e.incident_id, '')"
	}
	verifyExpr, failExpr := "''", "''"
	if hasColumn(db, "agent_plan", "verify_text") {
		verifyExpr = "IFNULL(p.verify_text, '')"
	}
	if hasColumn(db, "agent_plan", "on_failure") {
		failExpr = "IFNULL(p.on_failure, '')"
	}
	expExpr := "''"
	if hasColumn(db, "agent_approval", "expires_at") {
		expExpr = "IFNULL(a.expires_at, '')"
	}
	var t TaskDetail
	var evidenceRaw string
	err = db.QueryRow(`
SELECT t.task_id, t.event_id, `+incExpr+`, IFNULL(e.monitor_type, ''), IFNULL(e.severity, ''), t.status, t.updated_at, IFNULL(e.summary, ''),
       IFNULL(d.classification, ''), IFNULL(d.cause, ''), IFNULL(d.impact, ''), IFNULL(d.evidence_json, '[]'),
       IFNULL(p.plan_id, ''), IFNULL(a.status, ''), IFNULL(p.steps_json, ''), IFNULL(p.risk, ''), `+verifyExpr+`, `+failExpr+`, `+expExpr+`,
       CASE WHEN p.needs_approval = 1 THEN 'REQUIRE_APPROVAL' WHEN p.plan_id IS NULL THEN '' ELSE 'NO_WRITE' END
FROM agent_task t
LEFT JOIN agent_event e ON e.event_id = t.event_id
LEFT JOIN agent_diagnosis d ON d.task_id = t.task_id
LEFT JOIN agent_plan p ON p.task_id = t.task_id
LEFT JOIN agent_approval a ON a.plan_id = p.plan_id
WHERE t.task_id = ?`, id).Scan(
		&t.TaskID, &t.EventID, &t.IncidentID, &t.Type, &t.Severity, &t.Status, &t.UpdatedAt, &t.Message,
		&t.Classification, &t.Cause, &t.Impact, &evidenceRaw,
		&t.PlanID, &t.Approval, &t.Steps, &t.Risk, &t.Verify, &t.OnFailure, &t.ExpiresAt, &t.Decision)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskDetail{}, ErrNotFound
	}
	if err != nil {
		return TaskDetail{}, err
	}
	var decision string
	// 兼容未记录策略的旧库。
	if err := db.QueryRow(`SELECT json_extract(payload_json,'$.decision') FROM agent_audit WHERE task_id=? AND kind='diagnosis' AND json_valid(payload_json) ORDER BY rowid DESC LIMIT 1`, id).Scan(&decision); err == nil && decision != "" {
		t.Decision = decision
	}
	t.Steps = scrub(t.Steps)
	t.Message = scrub(t.Message)
	t.Cause = scrub(t.Cause)
	t.Impact = scrub(t.Impact)
	t.Risk = scrub(t.Risk)
	t.Verify = scrub(t.Verify)
	t.OnFailure = scrub(t.OnFailure)
	if ev := cleanList(evidenceRaw); len(ev) > 0 {
		t.Evidence = ev
	}
	t.Analysis = taskAnalysis(db, id)
	if notes, err := listTaskNotes(db, id); err == nil && len(notes) > 0 {
		t.Notes = notes
	}
	return t, nil
}

func ListApprovals(dir string) ([]Approval, error) {
	db, err := openReadOnly(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []Approval{}, nil
		}
		return nil, err
	}
	defer db.Close()
	extra := "'', ''"
	var columns int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('agent_plan') WHERE name IN ('verify_text','on_failure')`).Scan(&columns); err != nil {
		return nil, err
	}
	if columns == 2 {
		extra = "IFNULL(p.verify_text,''),IFNULL(p.on_failure,'')"
	}
	var hasDeadline bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_approval') WHERE name='expires_at')`).Scan(&hasDeadline); err != nil {
		return nil, err
	}
	if hasDeadline {
		extra += ",IFNULL(a.expires_at,'')"
	} else {
		extra += ",''"
	}
	rows, err := db.Query(`SELECT a.plan_id,a.status,IFNULL(a.reason,''),a.created_at,IFNULL(p.steps_json,''),IFNULL(p.risk,''),` + extra + `
 FROM agent_approval a LEFT JOIN agent_plan p ON a.plan_id=p.plan_id
 WHERE a.status IN ('pending','executing','review') ORDER BY a.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		var a Approval
		if err := rows.Scan(&a.PlanID, &a.Status, &a.Reason, &a.CreatedAt, &a.Steps, &a.Risk, &a.Verify, &a.OnFailure, &a.ExpiresAt); err != nil {
			return nil, err
		}
		a.Reason = scrub(a.Reason)
		a.Steps = scrub(a.Steps)
		a.Verify = scrub(a.Verify)
		a.OnFailure = scrub(a.OnFailure)
		out = append(out, a)
	}
	if out == nil {
		out = []Approval{}
	}
	return out, rows.Err()
}

func openReadOnly(dir string) (*sql.DB, error) {
	return openReadOnlyFile(dir, "agent.db")
}

func openReadOnlyFile(dir, name string) (*sql.DB, error) {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	// 读取观测可能恰逢 Agent 原子提交模拟记录和审计，允许短暂等待写锁。
	escaped := (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath()
	dsn := "file:" + escaped + "?mode=ro&_pragma=busy_timeout(1000)"
	return sql.Open("sqlite", dsn)
}

// 事件说明有时混有 key=value 或 JSON 片段，补充日志脱敏器未处理的独立字段。
var assignment = regexp.MustCompile(`(?i)(["']?([a-z_][a-z0-9_.-]*)["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'[^']*'|[^\s,;&}\]]+)`)

func scrub(s string) string {
	s = logquery.Redact(s)
	s = assignment.ReplaceAllStringFunc(s, func(match string) string {
		parts := assignment.FindStringSubmatch(match)
		key := strings.ReplaceAll(strings.ToLower(parts[2]), "-", "_")
		if !redact.IsSensitiveKey(key) && key != "model_key" && key != "model_external_key" {
			return match
		}
		masked := redact.Mask
		if parts[3][0] == '"' || parts[3][0] == '\'' {
			quote := parts[3][:1]
			masked = quote + masked + quote
		}
		return parts[1] + masked
	})
	s = strings.ReplaceAll(s, "ssl_certificate_key", "")
	return s
}

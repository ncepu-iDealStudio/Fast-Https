package cmd

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"github.com/spf13/cobra"
)

func newAgentAuditCmd() *cobra.Command {
	var filter agentview.AuditFilter
	var since, until string
	c := &cobra.Command{
		Use: "audit", Short: cli.T("查询 Agent 事件和操作审计", "query agent event and operation history"),
		Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			f := filter
			var err error
			if since != "" {
				f.Since, err = time.Parse(time.RFC3339, since)
				if err != nil {
					return cli.UsageError(err)
				}
			}
			if until != "" {
				f.Until, err = time.Parse(time.RFC3339, until)
				if err != nil {
					return cli.UsageError(err)
				}
			}
			rows, err := agentview.ListAudit(agentview.ResolveDir(dir), f)
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(err)
			}
			if err != nil {
				return err
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.audit", map[string]any{"records": rows}, nil)
			}
			for _, r := range rows {
				details, _ := json.Marshal(r.Details)
				fmt.Fprintf(cmd.OutOrStdout(), "%d\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.At, r.EventID, r.TaskID, r.Kind, details)
			}
			return nil
		}}
	flags := c.Flags()
	flags.StringVar(&filter.EventID, "event-id", "", cli.T("按事件 ID 过滤", "filter by event ID"))
	flags.StringVar(&filter.TaskID, "task-id", "", cli.T("按任务 ID 过滤", "filter by task ID"))
	flags.StringVar(&filter.Kind, "kind", "", cli.T("审计类型，如 verification", "record kind, e.g. verification"))
	flags.StringVar(&filter.Resource, "resource", "", cli.T("目标地址，如 127.0.0.1:8080", "target address, e.g. 127.0.0.1:8080"))
	flags.StringVar(&filter.Action, "action", "", cli.T("操作，如 drain 或 undrain", "action, e.g. drain or undrain"))
	flags.StringVar(&since, "since", "", cli.T("起始时间，RFC3339，含边界", "inclusive RFC3339 start"))
	flags.StringVar(&until, "until", "", cli.T("截止时间，RFC3339，不含边界", "exclusive RFC3339 end"))
	flags.IntVar(&filter.Limit, "limit", 100, cli.T("返回条数，1 到 500", "result limit, 1 to 500"))
	flags.Int64Var(&filter.BeforeID, "before-id", 0, cli.T("仅取指定记录 ID 之前的记录", "only records older than this ID"))
	return c
}

func newAgentEscalationsCmd() *cobra.Command {
	return &cobra.Command{Use: "escalations", Short: cli.T("列出需要人工处理的故障与审批", "list incidents and approvals requiring attention"), Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			rows, err := agentview.ListEscalations(agentview.ResolveDir(dir))
			if err != nil {
				return err
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.escalations", map[string]any{"escalations": rows}, nil)
			}
			for _, e := range rows {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\t%s\t%q\n", e.TaskID, e.Severity, e.Status, e.Type, e.PlanID, e.NextAction, e.Message)
			}
			return nil
		}}
}

func newAgentResolveCmd() *cobra.Command {
	var yes bool
	var outcome string
	c := &cobra.Command{Use: "resolve <task-id>", Short: cli.T("人工关闭无活动审批的故障", "close an incident with no active approval"), Args: cobra.ExactArgs(1), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes || (outcome != "resolved" && outcome != "false-positive") {
				return cli.UsageError(errors.New("--yes and --outcome resolved|false-positive are required"))
			}
			dir, _ := cmd.Flags().GetString("state-dir")
			if err := resolveTask(agentview.ResolveDir(dir), args[0], outcome); err != nil {
				return err
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.resolve", map[string]string{"task_id": args[0], "outcome": outcome, "status": "COMPLETED"}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\tCOMPLETED\t%s\n", args[0], outcome)
			return nil
		}}
	c.Flags().BoolVar(&yes, "yes", false, cli.T("确认人工结案", "confirm closing the task"))
	c.Flags().StringVar(&outcome, "outcome", "", cli.T("处理结果，resolved 或 false-positive", "resolution, resolved or false-positive"))
	return c
}

func resolveTask(dir, taskID, outcome string) error {
	path := filepath.Join(dir, "agent.db")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return &cli.CLIError{Command: "agent.resolve", Code: cli.CodeNotFound, Message: "agent state not found"}
		}
		return err
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: filepath.ToSlash(path)}).EscapedPath()+"?mode=rw")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := time.Now().UTC().Format(time.RFC3339)
	// Only a successful conditional update can append a resolution. No upstream action is executed.
	err = changedOne(tx.Exec(`UPDATE agent_task SET status='COMPLETED',updated_at=?
 WHERE task_id=? AND status IN ('ESCALATED','WAITING_HUMAN')
 AND NOT EXISTS(SELECT 1 FROM agent_plan p JOIN agent_approval a ON a.plan_id=p.plan_id
 WHERE p.task_id=agent_task.task_id AND IFNULL(a.status,'') NOT IN ('rejected','expired','approved'))`, at, taskID))
	if errors.Is(err, errApprovalPairChanged) {
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM agent_task WHERE task_id=?", taskID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return &cli.CLIError{Command: "agent.resolve", Code: cli.CodeNotFound, Message: "task not found"}
		}
		return &cli.CLIError{Command: "agent.resolve", Code: cli.CodeConflict, Message: "task is not open for manual resolution or has an active approval"}
	}
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]string{"actor": "cli", "outcome": outcome, "status": "COMPLETED"})
	if _, err := tx.Exec("INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES(?,?,'resolution',?)", at, taskID, string(payload)); err != nil {
		return err
	}
	return tx.Commit()
}

func newAgentAlertsCmd() *cobra.Command {
	var limit int
	c := &cobra.Command{
		Use:          "alerts",
		Short:        cli.T("查看告警通知投递队列与状态", "list alert delivery records and statuses"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			rows, err := agentview.ListAlerts(agentview.ResolveDir(dir), limit)
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(errors.New("--limit must be 1..200"))
			}
			if err != nil {
				return err
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.alerts", map[string]any{"alerts": rows}, nil)
			}
			for _, a := range rows {
				fmt.Fprintf(cmd.OutOrStdout(), "%d\t%s\t%s\t%s\t%s\t%s\n", a.ID, a.EventAt, a.Incident, a.Phase, a.Kind, a.Status)
			}
			return nil
		},
	}
	c.Flags().IntVar(&limit, "limit", 50, cli.T("返回条数，1 到 200", "result limit, 1 to 200"))
	return c
}

func newAgentNoteCmd() *cobra.Command {
	var yes bool
	var text string
	c := &cobra.Command{
		Use:          "note <task-id>",
		Short:        cli.T("为指定故障任务追加一条人工备注（保留原始证据）", "append a manual note to an incident task without modifying evidence"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			clean := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(text))
			if !yes || clean == "" || utf8.RuneCountInString(clean) > 500 {
				return cli.UsageError(errors.New("--yes and non-empty --text (<= 500 chars) are required"))
			}
			dir, _ := cmd.Flags().GetString("state-dir")
			id, at, err := appendTaskNote(agentview.ResolveDir(dir), args[0], clean)
			if err != nil {
				return err
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.note", map[string]any{"id": id, "task_id": args[0], "at": at, "actor": "local"}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%d\t%s\t%s\n", id, at, args[0])
			return nil
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, cli.T("确认写入人工备注", "confirm appending the manual note"))
	c.Flags().StringVar(&text, "text", "", cli.T("备注内容（最多 500 字）", "note text (max 500 chars)"))
	return c
}

func appendTaskNote(dir, taskID, note string) (int64, string, error) {
	path := filepath.Join(dir, "agent.db")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return 0, "", &cli.CLIError{Command: "agent.note", Code: cli.CodeNotFound, Message: "agent state not found"}
		}
		return 0, "", err
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: filepath.ToSlash(path)}).EscapedPath()+"?mode=rw")
	if err != nil {
		return 0, "", err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		return 0, "", err
	}
	var exists int
	if err := db.QueryRow("SELECT COUNT(*) FROM agent_task WHERE task_id=?", taskID).Scan(&exists); err != nil {
		return 0, "", err
	}
	if exists == 0 {
		return 0, "", &cli.CLIError{Command: "agent.note", Code: cli.CodeNotFound, Message: "task not found"}
	}
	at := time.Now().UTC().Format(time.RFC3339)
	payload, _ := json.Marshal(map[string]string{"actor": "local", "note": note})
	res, err := db.Exec("INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES(?,?,'note',?)", at, taskID, string(payload))
	if err != nil {
		return 0, "", err
	}
	id, _ := res.LastInsertId()
	return id, at, nil
}

// Operation records retain their own lifecycle. The audit links them to the
// approval and task without copying runtime bodies or raw error strings.
type approvalTrace struct {
	kind, operationID, outcome, health string
}

func recordApproval(tx *sql.Tx, at, planID, from, to, taskFrom, taskTo string, trace approvalTrace) error {
	var taskID, hash, raw string
	if err := tx.QueryRow("SELECT task_id,plan_hash,steps_json FROM agent_plan WHERE plan_id=?", planID).Scan(&taskID, &hash, &raw); err != nil {
		return err
	}
	meta := map[string]string{"actor": "cli", "plan_id": planID, "plan_hash": hash, "previous_approval": from, "approval": to, "previous_status": taskFrom, "status": taskTo, "operation_id": trace.operationID, "outcome": trace.outcome, "health": trace.health}
	var steps []string
	if json.Unmarshal([]byte(raw), &steps) == nil {
		if action, host, ok := parseDrainStep(steps); ok {
			meta["action"], meta["resource"] = action, host
		}
	}
	if trace.kind == "" {
		trace.kind = "approval"
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES(?,?,?,?)", at, taskID, trace.kind, string(body))
	return err
}

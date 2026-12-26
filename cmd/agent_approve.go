package cmd

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/config"
	"fast-https/management/agentview"
	"fast-https/management/operation"
	"fast-https/management/rtclient"
	"fast-https/modules/proxy"

	"github.com/spf13/cobra"
	_ "modernc.org/sqlite"
)

// 与 agent/plan.go 的常量保持一致。cmd 不能引用 Agent 进程。
const (
	approveVerify    = "重新读取 /runtime 与 upstream 名单，不自动执行"
	approveOnFailure = "停止自动尝试并保留待审批记录"
)

func newAgentApproveCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "approve <plan-id>",
		Short: cli.T("批准并执行一条摘除或恢复计划", "approve and run one drain or undrain plan"),
		Long: cli.T(
			"只执行计划里已经写好的一条 upstream drain 或 upstream undrain。\n参数哈希不一致、计划不是待审批，或会摘掉最后一个地址时，不改名单。",
			"Runs only the single upstream drain or undrain step already stored in the plan.\nA hash mismatch, a plan that is not pending, or draining the last address leaves the list unchanged."),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAgentApprove(cmd, args[0])
		},
	}
	cli.AddConfigFlag(c)
	c.Flags().Bool("yes", false, cli.T("确认执行该计划", "confirm execution of this plan"))
	return c
}

type approvePlan struct {
	eventID string
	hash    string
	steps   []string
	status  string
	taskID  string
	risk    string
	verify  string
	failure string
}

func newAgentRejectCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "reject <plan-id>",
		Short:        cli.T("拒绝待批计划或人工关闭待复核计划", "reject a pending plan or close a reviewed plan"),
		Long:         cli.T("仅更新审批记录和任务，不执行或撤销已有名单修改。", "Only updates the approval and task. Existing drain list changes are left in place."),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAgentApprove(cmd, args[0])
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认关闭该计划", "confirm closing this plan"))
	return c
}

func newAgentReconcileCmd() *cobra.Command {
	c := newAgentApproveCmd()
	c.Use = "reconcile <plan-id>"
	c.Short = cli.T("核对中断的审批，不重放操作", "check an interrupted approval without replaying it")
	c.Long = cli.T("核对操作记录、摘除名单及运行状态。无法确认时转为人工复核。", "Check the operation record, drain list and runtime. Flag uncertain results for manual review.")
	c.Flags().Lookup("yes").Usage = cli.T("确认更新审批及任务状态", "confirm updating approval and task status")
	return c
}

func runAgentApprove(cmd *cobra.Command, planID string) error {
	command := "agent." + cmd.Name()
	yes, _ := cmd.Flags().GetBool("yes")
	if !yes {
		return cli.UsageError(fmt.Errorf("--yes is required"))
	}
	dir, _ := cmd.Flags().GetString("state-dir")
	dir = agentview.ResolveDir(dir)
	dbPath := filepath.Join(dir, "agent.db")
	if _, err := os.Stat(dbPath); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeNotFound, Message: "agent state not found", Cause: err}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	_, _ = db.Exec(`PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL`)
	if err := ensureApprovalColumns(db); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	plan, err := loadApprovePlan(db, planID, command)
	if err != nil {
		return err
	}
	if cmd.Name() == "reject" {
		from := "WAITING_APPROVAL"
		if plan.status == "review" {
			from = "WAITING_HUMAN"
		} else if plan.status != "pending" {
			return &cli.CLIError{Command: "agent.reject", Code: cli.CodeConflict, Message: "plan is not pending or under review"}
		}
		if err := transitionApprovalPair(db, planID, plan.status, "rejected", from, "CANCELLED"); err != nil {
			if errors.Is(err, errApprovalPairChanged) {
				return &cli.CLIError{Command: "agent.reject", Code: cli.CodeConflict, Message: "plan or task status changed concurrently", Cause: err}
			}
			return err
		}
		if cli.JSONMode(cmd) {
			return cli.EmitOK(cmd, "agent.reject", map[string]string{"plan_id": planID, "status": "rejected"}, nil)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "rejected %s\n", planID)
		return nil
	}
	if planHash(plan.eventID, plan.risk, plan.verify, plan.failure, plan.steps) != plan.hash {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "plan hash does not match the stored steps"}
	}
	action, host, ok := parseDrainStep(plan.steps)
	if !ok {
		return &cli.CLIError{Command: command, Code: cli.CodeNotSupported, Message: "only one upstream drain or undrain step can be approved"}
	}
	cfgPath, _ := cmd.Flags().GetString("config")
	if cfgPath == "" {
		cfgPath = config.CONFIG_FILE_PATH
	}
	if cmd.Name() == "reconcile" {
		release, err := lockDrain("agent.reconcile")
		if err != nil {
			return err
		}
		defer release()
		fresh, err := loadApprovePlan(db, planID, "agent.reconcile")
		if err != nil {
			return err
		}
		return reconcileApproval(cmd, db, planID, fresh, action, host, cfgPath)
	}
	switch plan.status {
	case "executing":
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConflict, Message: "plan is already being approved"}
	case "pending":
	default:
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConflict, Message: "plan is not pending"}
	}

	release, err := lockDrain("agent.approve")
	if err != nil {
		return err
	}
	defer release()
	if err := expireIfDue(db, planID); err != nil {
		return err
	}
	if err := checkPlanSource(db, plan.taskID, "agent.approve"); err != nil {
		return err
	}
	if _, err := proxy.ReadDrained(); err != nil {
		return err
	}
	if err := recheckDrain(action, host, cfgPath); err != nil {
		return err
	}
	claimed, err := claimApproval(db, planID)
	if err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if !claimed {
		if err := expireIfDue(db, planID); err != nil {
			return err
		}
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConflict, Message: "plan is already being approved"}
	}
	return executeClaimedApproval(cmd, db, planID, plan.taskID, action, host, cfgPath)
}

func loadApprovePlan(db *sql.DB, planID, command string) (approvePlan, error) {
	var plan approvePlan
	var stepsRaw string
	err := db.QueryRow(`
SELECT p.event_id, p.plan_hash, p.steps_json, a.status, p.task_id,
       IFNULL(p.risk, ''), IFNULL(p.verify_text, ''), IFNULL(p.on_failure, '')
FROM agent_plan p JOIN agent_approval a ON a.plan_id = p.plan_id
WHERE p.plan_id = ?`, planID).Scan(
		&plan.eventID, &plan.hash, &stepsRaw, &plan.status, &plan.taskID, &plan.risk, &plan.verify, &plan.failure)
	if err != nil {
		return approvePlan{}, &cli.CLIError{Command: command, Code: cli.CodeNotFound, Message: "plan not found: " + err.Error(), Cause: err}
	}
	if json.Unmarshal([]byte(stepsRaw), &plan.steps) != nil {
		return approvePlan{}, &cli.CLIError{Command: command, Code: cli.CodeOperationFailed, Message: "plan steps are not a string list"}
	}
	return plan, nil
}

func recheckDrain(action, host, cfgPath string) error {
	if action != "drain" {
		groups, err := config.ProxyPeerGroups(cfgPath)
		if err != nil {
			return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
		}
		if !peerKnown(groups, host) {
			return &cli.CLIError{Command: "agent.approve", Code: cli.CodeNotFound, Message: "upstream address is not in the configuration"}
		}
		return nil
	}
	groups, err := config.ProxyPeerGroups(cfgPath)
	if err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
	}
	return checkDrainBeforeWrite(groups, proxy.DrainedList(), host)
}

func checkDrainBeforeWrite(groups [][]string, drained []string, host string) error {
	if err := proxy.EvaluateDrain(groups, drained, host); err != nil {
		code := cli.CodeNotFound
		if err == proxy.ErrLastUpstream {
			code = cli.CodeOperationFailed
		}
		return &cli.CLIError{Command: "agent.approve", Code: code, Message: err.Error(), Cause: err}
	}
	rows, err := currentUpstreams()
	if err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeServiceDown, Message: "runtime snapshot is required before drain", Cause: err}
	}
	if err := drainStillAllowed(groups, drained, rows, host); err != nil {
		code := cli.CodeOperationFailed
		if errors.Is(err, proxy.ErrUpstreamNotFound) {
			code = cli.CodeNotFound
		}
		return &cli.CLIError{Command: "agent.approve", Code: code, Message: err.Error(), Cause: err}
	}
	return nil
}

func peerKnown(groups [][]string, host string) bool {
	for _, group := range groups {
		for _, peer := range group {
			if proxy.NormalizePeer(peer) == host {
				return true
			}
		}
	}
	return false
}

func currentUpstreams() ([]rtclient.UpstreamAddrInfo, error) {
	snap, err := rtclient.Default().Get(context.Background())
	if err != nil {
		return nil, err
	}
	if snap.Upstream == nil {
		return nil, errors.New("runtime snapshot has no upstream section")
	}
	return snap.Upstream.Upstreams, nil
}

func drainStillAllowed(groups [][]string, drained []string, rows []rtclient.UpstreamAddrInfo, host string) error {
	for _, row := range rows {
		if row.Address != host {
			continue
		}
		if row.Drained {
			if !slices.Contains(drained, host) {
				return errors.New("runtime and local drain list disagree on the target")
			}
		} else if interpretUpstreamHealth(row.Health, row.Healthy) != "unhealthy" {
			return errors.New("upstream is not currently unhealthy")
		}
		return checkHealthyBackups(groups, drained, rows, host)
	}
	return proxy.ErrUpstreamNotFound
}

var errApprovalPairChanged = errors.New("approval or task is not in the expected state")

func claimApproval(db *sql.DB, planID string) (bool, error) {
	err := transitionApprovalPair(db, planID, "pending", "executing", "WAITING_APPROVAL", "EXECUTING")
	if errors.Is(err, errApprovalPairChanged) {
		return false, nil
	}
	return err == nil, err
}

func transitionApprovalPair(db *sql.DB, planID, approvalFrom, approvalTo, taskFrom, taskTo string) error {
	return transitionWithAudit(db, planID, approvalFrom, approvalTo, taskFrom, taskTo, approvalTrace{outcome: approvalTo})
}
func transitionWithAudit(db *sql.DB, planID, approvalFrom, approvalTo, taskFrom, taskTo string, trace approvalTrace) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	fields := "status = ?"
	args := []any{approvalTo}
	switch approvalTo {
	case "executing", "rejected", "expired":
		if approvalFrom == approvalTo {
			break
		}
		fields += ", actor = 'cli', decided_at = ?"
		args = append(args, now)
	case "pending":
		fields += ", actor = NULL, decided_at = NULL"
	}
	guard := ""
	if approvalFrom == "pending" && approvalTo == "executing" {
		guard = " AND (expires_at IS NULL OR julianday(expires_at)>julianday('now'))"
	} else if approvalTo == "expired" {
		guard = " AND expires_at IS NOT NULL AND COALESCE(julianday(expires_at),0)<=julianday('now')"
	}
	if err := changedOne(tx.Exec(`UPDATE agent_approval SET `+fields+` WHERE plan_id = ? AND status = ?`+guard, append(args, planID, approvalFrom)...)); err != nil {
		return err
	}
	if err := changedOne(tx.Exec(`UPDATE agent_task SET status = ?, updated_at = ?
WHERE task_id = (SELECT task_id FROM agent_plan WHERE plan_id = ?) AND status = ?`, taskTo, now, planID, taskFrom)); err != nil {
		return err
	}
	if err := recordApproval(tx, now, planID, approvalFrom, approvalTo, taskFrom, taskTo, trace); err != nil {
		return err
	}
	return tx.Commit()
}

func changedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errApprovalPairChanged
	}
	return err
}

func executeClaimedApproval(cmd *cobra.Command, db *sql.DB, planID, taskID, action, host, cfgPath string) error {
	store := operation.Store{Dir: cli.StateDir()}
	rec, err := store.Begin(approvalOperation(planID, action, host))
	if err != nil {
		// 名单还没写。审批和任务一起退回，才能再次批准。
		return approvalRecoveryError(cli.FromStateError("agent.approve", err), restoreApprovalBeforeAction(db, planID))
	}
	// Persist the operation ID before any upstream mutation. The status guard
	// prevents recording an execution against a task that changed concurrently.
	if err := transitionWithAudit(db, planID, "executing", "executing", "EXECUTING", "EXECUTING", approvalTrace{kind: "operation", operationID: rec.ID, outcome: "prepared"}); err != nil {
		var finishErr error
		if rec.Status == operation.StatusRunning {
			_, finishErr = store.Finish(rec, operation.StatusFailed, "not-started", nil, &operation.ErrorBody{Message: "could not record operation audit"})
		}
		return approvalRecoveryError(err, finishErr, restoreApprovalBeforeAction(db, planID))
	}
	if rec.Status == operation.StatusSucceeded || alreadyInState(action, host) {
		return verifyAndFinish(cmd, db, planID, taskID, action, host, cfgPath, true, rec)
	}
	if err := prepareApprovedDrain(); err != nil {
		failure := &cli.CLIError{Command: "agent.approve", Code: cli.CodeOperationFailed, Message: "drain did not start: " + err.Error(), Cause: err}
		_, finishErr := store.Finish(rec, operation.StatusFailed, "not-started", nil, &operation.ErrorBody{Message: failure.Message})
		return approvalRecoveryError(failure, finishErr, restoreApprovalBeforeAction(db, planID))
	}
	if err := applyApprovedDrain(action, host, cfgPath); err != nil {
		_, finishErr := store.Finish(rec, operation.StatusUnknown, "unconfirmed", nil, &operation.ErrorBody{Message: "drain result not confirmed"})
		return approvalRecoveryError(err, finishErr, transitionWithAudit(db, planID, "executing", "review", "EXECUTING", "WAITING_HUMAN", approvalTrace{kind: "operation", operationID: rec.ID, outcome: "unconfirmed"}))
	}
	return verifyAndFinish(cmd, db, planID, taskID, action, host, cfgPath, false, rec)
}

func approvalRecoveryError(primary error, recovery ...error) error {
	if err := errors.Join(recovery...); err != nil {
		cause := fmt.Errorf("%w; recording approval state failed: %w", primary, err)
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeRecoveryRequired, Message: cause.Error(), Cause: cause}
	}
	return primary
}

func alreadyInState(action, host string) bool {
	found := false
	for _, item := range proxy.DrainedList() {
		if item == host {
			found = true
			break
		}
	}
	if action == "drain" {
		return found
	}
	return !found
}

// prepareApprovedDrain 在写名单之前运行。测试用它模拟「操作还没开始就失败」。
var prepareApprovedDrain = func() error { return nil }

func restoreApprovalBeforeAction(db *sql.DB, planID string) error {
	return transitionApprovalPair(db, planID, "executing", "pending", "EXECUTING", "WAITING_APPROVAL")
}

func applyApprovedDrain(action, host, cfgPath string) error {
	groups, err := config.ProxyPeerGroups(cfgPath)
	if err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
	}
	current, err := proxy.ReadDrained()
	if err != nil {
		return err
	}
	next := append([]string{}, current...)
	if action == "drain" {
		if err := checkDrainBeforeWrite(groups, current, host); err != nil {
			return err
		}
		next = append(next, host)
	} else {
		kept := next[:0]
		for _, item := range next {
			if item != host {
				kept = append(kept, item)
			}
		}
		next = kept
	}
	if err := proxy.SaveDrained(next); err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
	}
	return nil
}

func verifyAndFinish(cmd *cobra.Command, db *sql.DB, planID, taskID, action, host, cfgPath string, idempotent bool, rec operation.Record) error {
	if err := requireTransition(db, taskID, "EXECUTING", "VERIFYING"); err != nil {
		return err
	}
	health, err := confirmedEffect(action, host, cfgPath)
	store := operation.Store{Dir: cli.StateDir()}
	if err != nil {
		failure := &cli.CLIError{Command: "agent.approve", Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
		_, finishErr := store.Finish(rec, operation.StatusUnknown, "unconfirmed", nil, &operation.ErrorBody{Message: "drain result not confirmed"})
		return approvalRecoveryError(failure, finishErr, transitionWithAudit(db, planID, "executing", "review", "VERIFYING", "WAITING_HUMAN", approvalTrace{kind: "verification", operationID: rec.ID, outcome: "unconfirmed", health: health}))
	}
	phase := "committed"
	if idempotent {
		phase = "already"
	}
	if _, err := store.Finish(rec, operation.StatusSucceeded, phase, map[string]any{"address": host, "plan_id": planID, "applied": !idempotent}, nil); err != nil {
		return approvalRecoveryError(cli.FromStateError("agent.approve", err), transitionWithAudit(db, planID, "executing", "review", "VERIFYING", "WAITING_HUMAN", approvalTrace{kind: "verification", operationID: rec.ID, outcome: "operation_record_failed", health: health}))
	}
	if err := transitionWithAudit(db, planID, "executing", "approved", "VERIFYING", "COMPLETED", approvalTrace{kind: "verification", operationID: rec.ID, outcome: phase, health: health}); err != nil {
		code := cli.CodeInternal
		if errors.Is(err, errApprovalPairChanged) {
			code = cli.CodeConflict
		}
		return &cli.CLIError{Command: "agent.approve", Code: code, Message: err.Error(), Cause: err}
	}
	data := map[string]any{
		"plan_id": planID, "address": host, "action": action, "idempotent": idempotent, "operation_id": rec.ID,
		"config_verified": true, "runtime_health": health,
	}
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, "agent.approve", data, nil)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "approved %s %s\n", action, host)
	return nil
}

type drainVerification struct {
	ConfigOK bool
}

func verifyDrainEffect(action, host, cfgPath string) (drainVerification, string, error) {
	drained, err := proxy.ReadDrained()
	if err != nil {
		return drainVerification{}, "unknown", err
	}
	inList := slices.Contains(drained, host)
	configOK := (action == "drain" && inList) || (action == "undrain" && !inList)
	rows, runtimeErr := currentUpstreams()
	if action == "drain" && configOK {
		if runtimeErr != nil {
			return drainVerification{}, "unavailable", runtimeErr
		}
		groups, err := config.ProxyPeerGroups(cfgPath)
		if err != nil {
			return drainVerification{}, "", err
		}
		if err := checkHealthyBackups(groups, drained, rows, host); err != nil {
			return drainVerification{}, "", err
		}
	}
	if runtimeErr != nil {
		return drainVerification{}, "unavailable", runtimeErr
	}
	for _, row := range rows {
		if row.Address == host {
			if row.Drained != inList {
				return drainVerification{}, "unknown", errors.New("runtime and local drain list disagree on the target")
			}
			if action == "undrain" && row.LastHTTPStatus >= 500 {
				return drainVerification{}, "unhealthy", errors.New("upstream still returns HTTP 5xx")
			}
			return drainVerification{ConfigOK: configOK}, interpretUpstreamHealth(row.Health, row.Healthy), nil
		}
	}
	return drainVerification{}, "unknown", proxy.ErrUpstreamNotFound
}

func checkHealthyBackups(groups [][]string, drained []string, rows []rtclient.UpstreamAddrInfo, host string) error {
	healthy := map[string]bool{}
	for _, row := range rows {
		if row.Address != host && !row.Drained && row.LastHTTPStatus < 500 && interpretUpstreamHealth(row.Health, row.Healthy) == "healthy" {
			healthy[row.Address] = true
		}
	}
	for _, peer := range drained {
		delete(healthy, peer)
	}
	found := false
	for _, group := range groups {
		contains, backup := false, false
		for _, peer := range group {
			h := proxy.NormalizePeer(peer)
			contains = contains || h == host
			backup = backup || healthy[h]
		}
		if contains {
			found = true
			if !backup {
				return errors.New("affected location has no other healthy upstream")
			}
		}
	}
	if !found {
		return proxy.ErrUpstreamNotFound
	}
	return nil
}

func interpretUpstreamHealth(health string, legacy *bool) string {
	switch health {
	case "healthy", "unhealthy", "unknown":
		return health
	case "":
		if legacy != nil && *legacy {
			return "healthy"
		}
		return "unknown"
	default:
		return "unknown"
	}
}

func requireTransition(db *sql.DB, taskID, from, to string) error {
	ok, err := transitionTask(db, taskID, from, to)
	if err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if ok {
		return nil
	}
	var status string
	err = db.QueryRow(`SELECT status FROM agent_task WHERE task_id = ?`, taskID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeNotFound, Message: "task not found"}
	}
	if err != nil {
		return &cli.CLIError{Command: "agent.approve", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConflict, Message: fmt.Sprintf("task status is %s, cannot move from %s to %s", status, from, to)}
}

func transitionTask(db *sql.DB, taskID, from, to string) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := db.Exec(`UPDATE agent_task SET status = ?, updated_at = ? WHERE task_id = ? AND status = ?`, to, now, taskID, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func ensureApprovalColumns(db *sql.DB) error {
	cols := []struct{ table, name, decl string }{
		{"agent_plan", "verify_text", "TEXT"},
		{"agent_plan", "on_failure", "TEXT"},
		{"agent_approval", "expires_at", "TEXT"},
		{"agent_approval", "decided_at", "TEXT"},
		{"agent_approval", "actor", "TEXT"},
	}
	hasCol := func(table, colName string) (bool, error) {
		rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, notNull, pk int
			var name, typ string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				return false, err
			}
			if name == colName {
				return true, nil
			}
		}
		return false, rows.Err()
	}
	missing := false
	for _, col := range cols {
		found, err := hasCol(col.table, col.name)
		if err != nil {
			return err
		}
		if !found {
			missing = true
			break
		}
	}
	if !missing {
		return nil
	}
	if _, err := db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return err
	}
	for _, col := range cols {
		found, err := hasCol(col.table, col.name)
		if err != nil {
			_, _ = db.Exec(`ROLLBACK`)
			return err
		}
		if found {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + col.table + ` ADD COLUMN ` + col.name + ` ` + col.decl); err != nil {
			_, _ = db.Exec(`ROLLBACK`)
			return err
		}
	}
	if _, err := db.Exec(`COMMIT`); err != nil {
		_, _ = db.Exec(`ROLLBACK`)
		return err
	}
	return nil
}

// planHash 覆盖事件、步骤、风险、校验方式和失败策略。结构体字段顺序固定。
func planHash(eventID, risk, verify, onFailure string, steps []string) string {
	if steps == nil {
		steps = []string{}
	}
	raw, _ := json.Marshal(struct {
		EventID   string   `json:"event_id"`
		OnFailure string   `json:"on_failure"`
		Risk      string   `json:"risk"`
		Steps     []string `json:"steps"`
		Verify    string   `json:"verify"`
	}{eventID, onFailure, risk, steps, verify})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func parseDrainStep(steps []string) (action, host string, ok bool) {
	if len(steps) != 1 {
		return "", "", false
	}
	fields := strings.Fields(steps[0])
	if len(fields) != 3 || fields[0] != "upstream" {
		return "", "", false
	}
	if fields[1] != "drain" && fields[1] != "undrain" {
		return "", "", false
	}
	host = proxy.NormalizePeer(fields[2])
	if host == "" || strings.ContainsAny(fields[2], ";&|$`'\"\\") {
		return "", "", false
	}
	return fields[1], host, true
}

func approvalOperation(planID, action, host string) operation.BeginInput {
	return operation.BeginInput{
		RequestID: "approve:" + planID,
		Command:   "agent.approve",
		Args:      map[string]string{"plan_id": planID, "action": action, "address": host},
		Phase:     "prepared",
	}
}

func confirmedEffect(action, host, cfgPath string) (string, error) {
	verified, health, err := verifyDrainEffect(action, host, cfgPath)
	switch {
	case err != nil:
		err = fmt.Errorf("drain result could not be confirmed: %w", err)
	case !verified.ConfigOK:
		err = errors.New("drain list does not match the approved action")
	case action == "undrain" && health != "healthy":
		err = errors.New("upstream was restored in the drain list but is not confirmed healthy")
	}
	return health, err
}

// reconcileApproval 只核对已登记的操作。即便名单看似符合预期，也不能替没有操作记录的计划签字。
func reconcileApproval(cmd *cobra.Command, db *sql.DB, planID string, plan approvePlan, action, host, cfgPath string) error {
	const command = "agent.reconcile"
	var task string
	if err := db.QueryRow("SELECT status FROM agent_task WHERE task_id=?", plan.taskID).Scan(&task); err != nil {
		return err
	}
	if (plan.status != "executing" && plan.status != "review") || (task != "EXECUTING" && task != "VERIFYING" && task != "WAITING_HUMAN") {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "plan does not require reconciliation"}
	}
	store := operation.Store{Dir: cli.StateDir()}
	input := approvalOperation(planID, action, host)
	rec, found, err := store.Lookup(input.RequestID)
	if err != nil {
		return cli.FromStateError(command, err)
	}
	status, next, reason := "review", "WAITING_HUMAN", "missing or inconsistent operation record"
	if found && rec.RequestID == input.RequestID && rec.Command == input.Command && rec.ArgsHash == operation.HashArgs(input.Command, input.Args) &&
		(rec.Status == operation.StatusRunning || rec.Status == operation.StatusSucceeded || rec.Status == operation.StatusUnknown || rec.Status == operation.StatusRecoveryRequired) {
		if err := checkPlanSource(db, plan.taskID, command); err != nil {
			reason = err.Error()
		} else if _, err := confirmedEffect(action, host, cfgPath); err != nil {
			reason = err.Error()
		} else {
			if rec.Status != operation.StatusSucceeded {
				if _, err := store.Finish(rec, operation.StatusSucceeded, "reconciled", map[string]any{"address": host, "plan_id": planID}, nil); err != nil {
					return cli.FromStateError(command, err)
				}
			}
			status, next, reason = "approved", "COMPLETED", "verified"
		}
	}
	if err := transitionWithAudit(db, planID, plan.status, status, task, next, approvalTrace{kind: "reconciliation", operationID: rec.ID, outcome: status}); err != nil {
		if errors.Is(err, errApprovalPairChanged) {
			return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "plan or task status changed concurrently", Cause: err}
		}
		return err
	}
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, command, map[string]any{"plan_id": planID, "approval": status, "task_status": next, "reason": reason}, nil)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", planID, status, reason)
	return nil
}

// 新任务携带采集端点和实例。老库缺少这些字段，仍然要通过名单与实时健康复查。
func checkPlanSource(db *sql.DB, taskID, command string) error {
	var raw string
	if err := db.QueryRow("SELECT IFNULL(context_json,'') FROM agent_task WHERE task_id=?", taskID).Scan(&raw); err != nil {
		return err
	}
	if raw == "" {
		return nil
	}
	var doc struct {
		URL     string          `json:"runtime_url"`
		Runtime json.RawMessage `json:"runtime"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return err
	}
	conflict := &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "runtime endpoint, server instance or configuration differs from plan evidence"}
	if doc.URL != "" && doc.URL != rtclient.DefaultURL() {
		return conflict
	}
	if len(doc.Runtime) == 0 {
		return nil
	}
	var snap rtclient.Snapshot
	if err := json.Unmarshal(doc.Runtime, &snap); err != nil {
		return conflict
	}
	prev := snap.Server
	if prev.StartedAt == "" && prev.PID == 0 && prev.ConfigGeneration == 0 {
		return nil
	}
	live, err := rtclient.Default().Get(context.Background())
	if err != nil {
		return err
	}
	if prev.StartedAt != live.Server.StartedAt || prev.PID != live.Server.PID || prev.ConfigGeneration != live.Server.ConfigGeneration {
		return conflict
	}
	return nil
}

// Check before contacting Runtime, and again if a deadline elapsed during preflight.
func expireIfDue(db *sql.DB, planID string) error {
	var expired bool
	if err := db.QueryRow(`SELECT status='expired' OR (status='pending' AND expires_at IS NOT NULL AND COALESCE(julianday(expires_at),0)<=julianday('now')) FROM agent_approval WHERE plan_id=?`, planID).Scan(&expired); err != nil || !expired {
		return err
	}
	err := transitionWithAudit(db, planID, "pending", "expired", "WAITING_APPROVAL", "WAITING_HUMAN", approvalTrace{kind: "expiration", outcome: "deadline_elapsed"})
	if err != nil && !errors.Is(err, errApprovalPairChanged) {
		return err
	}
	return &cli.CLIError{Command: "agent.approve", Code: cli.CodeConflict, Message: "approval has expired"}
}

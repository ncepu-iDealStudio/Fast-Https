package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"fast-https/management/operation"

	"github.com/spf13/cobra"
	_ "modernc.org/sqlite"
)

func newAgentAdjustmentsCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "adjustments",
		Short:        cli.T("查看优化建议、预览并人工批准或撤销临时调节", "list recommendations and preview, approve, or revoke temporary adjustments"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.PersistentFlags().String("agent-config", "", cli.T("Agent 配置文件路径（默认 agent.json）", "path to agent.json"))
	root.AddCommand(
		newAgentAdjustmentsListCmd(),
		newAgentAdjustmentsGetCmd(),
		newAgentAdjustmentsPreviewCmd(),
		newAgentAdjustmentsApproveCmd(),
		newAgentAdjustmentsRevokeCmd(),
		newAgentAdjustmentsIgnoreCmd(),
		newAgentAdjustmentsCreateGlobalCmd(),
		newAgentAdjustmentsReconcileCmd(),
		newAgentAdjustmentsPolicyCmd(),
		newAgentAdjustmentsEvaluateCmd(),
	)
	return root
}

func newAgentAdjustmentsListCmd() *cobra.Command {
	var status string
	var limit int
	c := &cobra.Command{
		Use:          "list",
		Short:        cli.T("列出优化建议与人工调节记录", "list optimization recommendations and manual adjustments"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := resolvedAgentDir(cmd)
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			items, err := agentview.ListAdjustments(dir, status, limit)
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(errors.New("--limit must be 1..200"))
			}
			if err != nil {
				return &cli.CLIError{Command: "agent.adjustments.list", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			policy, err := agentview.ReadAdjustmentPolicy(cfgPath)
			if err != nil {
				return &cli.CLIError{Command: "agent.adjustments.list", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			var live *ControlStateResponse
			caps := DefaultControlCapabilities()
			if st, _, lerr := fetchControlRateLimitState(context.Background()); lerr == nil && st.OK {
				live = &st
				if len(st.Capabilities) > 0 {
					caps = st.Capabilities
				}
			}
			activeCount := 0
			for _, it := range items {
				if it.Status == "active" || it.Status == "expired_pending_revoke" || it.Status == "executing" || it.Status == "revoking" {
					activeCount++
				}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.adjustments.list", map[string]any{
					"adjustments":  items,
					"policy":       policy,
					"capabilities": caps,
					"live_control": live,
					"active_count": activeCount,
				}, nil)
			}
			if len(items) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(no adjustments)")
				return nil
			}
			for _, it := range items {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\n", it.AdjustmentID, it.Kind, it.Mode, it.Status, it.TargetScope)
			}
			return nil
		},
	}
	c.Flags().StringVar(&status, "status", "", cli.T("按状态过滤", "filter by status"))
	c.Flags().IntVar(&limit, "limit", 50, cli.T("返回条数（1-200）", "result limit (1-200)"))
	return c
}

func newAgentAdjustmentsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "get <adjustment-id>",
		Short:        cli.T("查看单条优化建议/调节详情及前后效果对照", "show one adjustment with before/after effect comparison"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := resolvedAgentDir(cmd)
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			item, err := agentview.GetAdjustment(dir, args[0])
			if err != nil {
				code := cli.CodeInternal
				if errors.Is(err, agentview.ErrNotFound) {
					code = cli.CodeNotFound
				}
				return &cli.CLIError{Command: "agent.adjustments.get", Code: code, Message: err.Error(), Cause: err}
			}
			policy, _ := agentview.ReadAdjustmentPolicy(cfgPath)
			effect := agentview.EvaluateEffectComparison(dir, item, time.Now().UTC())
			var live *ControlStateResponse
			caps := DefaultControlCapabilities()
			if st, _, lerr := fetchControlRateLimitState(context.Background()); lerr == nil && st.OK {
				live = &st
				if len(st.Capabilities) > 0 {
					caps = st.Capabilities
				}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.adjustments.get", map[string]any{
					"adjustment":   item,
					"effect":       effect,
					"policy":       policy,
					"capabilities": caps,
					"live_control": live,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n%s\n", item.AdjustmentID, item.Kind, item.Status, item.TargetScope, effect.Summary)
			return nil
		},
	}
}

type adjustmentPreviewResult struct {
	Adjustment   agentview.AdjustmentItem       `json:"adjustment"`
	Policy       agentview.AdjustmentPolicyView `json:"policy"`
	LiveControl  *ControlStateResponse          `json:"live_control,omitempty"`
	CanApprove   bool                           `json:"can_approve"`
	BlockReasons []string                       `json:"block_reasons"`
	RestorePlan  string                         `json:"restore_plan"`
}

func newAgentAdjustmentsPreviewCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "preview <adjustment-id>",
		Short:        cli.T("预览单项调整的差异、作用范围、原值与撤销责任（只读）", "preview diff, scope, live vs config values, and revoke plan (read-only)"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := resolvedAgentDir(cmd)
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			item, err := agentview.GetAdjustment(dir, args[0])
			if err != nil {
				code := cli.CodeInternal
				if errors.Is(err, agentview.ErrNotFound) {
					code = cli.CodeNotFound
				}
				return &cli.CLIError{Command: "agent.adjustments.preview", Code: code, Message: err.Error(), Cause: err}
			}
			policy, err := agentview.ReadAdjustmentPolicy(cfgPath)
			if err != nil {
				return &cli.CLIError{Command: "agent.adjustments.preview", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			res := buildAdjustmentPreview(dir, item, policy, time.Now().UTC())
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.adjustments.preview", res, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\tcan_approve=%t\tscope=%s\n", item.AdjustmentID, res.CanApprove, item.TargetScope)
			for _, r := range res.BlockReasons {
				fmt.Fprintf(cmd.OutOrStdout(), "blocked: %s\n", r)
			}
			return nil
		},
	}
}

func buildAdjustmentPreview(dir string, item agentview.AdjustmentItem, policy agentview.AdjustmentPolicyView, now time.Time) adjustmentPreviewResult {
	var reasons []string
	var live *ControlStateResponse
	if st, _, err := fetchControlRateLimitState(context.Background()); err == nil && st.OK {
		live = &st
	}
	if !policy.AllowManualAdjustment {
		reasons = append(reasons, "read_only_mode: 当前为只读模式，需先显式开启手动调节授权（allow_manual_adjustment）")
	}
	if policy.MaintenanceActive {
		reasons = append(reasons, "maintenance_active: 当前处于维护模式或紧急暂停状态，禁止执行新调节")
	} else if mnt, merr := agentview.ReadMaintenanceStatus(dir, now); merr != nil {
		reasons = append(reasons, "maintenance_unknown: 无法核实维护状态")
	} else if mnt.AutomationPaused {
		reasons = append(reasons, "maintenance_active: 当前处于计划维护或维护退出待复核阶段，禁止执行新调节")
	}
	if item.Status != "suggested" {
		reasons = append(reasons, fmt.Sprintf("status_not_suggested: 当前状态为 %s", item.Status))
	}
	if item.Expired || isRFC3339Expired(item.ExpiresAt, now) {
		reasons = append(reasons, "plan_expired: 审批建议已过有效期，请重新评估")
	}
	if item.ScopeMismatch {
		reasons = append(reasons, "scope_mismatch: 单站点异常不能直接批准全局限流，请先单独生成全局范围计划并核对全体受影响站点")
	}
	if item.Mode != "controllable" || item.Kind != "global_rate_limit" {
		reasons = append(reasons, "advisory_only: 该项当前为只读建议模式，不支持直接写入")
	}
	if item.Kind == "global_rate_limit" && (item.ProposedValue.Rate < 1 || item.ProposedValue.Burst < 1) {
		reasons = append(reasons, "missing_proposed_value: 缺少可信基线建议数值")
	}
	if item.PlanHash != "" && item.PlanHash != agentview.ComputeAdjustmentPlanHash(item) {
		reasons = append(reasons, "plan_hash_mismatch: 计划内容哈希不一致")
	}
	if busy, err := hasActiveTargetAdjustment(dir, item.TargetParam, item.AdjustmentID); err != nil {
		reasons = append(reasons, "target_unknown: 无法核实当前生效的调节")
	} else if busy {
		reasons = append(reasons, "target_busy: 同一调节目标已有活动中的调整，同一时间只允许一个活动调整")
	}
	if live == nil {
		reasons = append(reasons, "control_unreachable: 无法连接运行中实例的本机控制通道")
	} else {
		if item.ServerPID <= 0 || live.Server.PID != item.ServerPID {
			reasons = append(reasons, fmt.Sprintf("instance_changed: 运行实例 PID 已变化（%d → %d）", item.ServerPID, live.Server.PID))
		}
		if live.Server.StartedAt != item.ServerStartedAt || (live.Server.State == "running" && item.ServerStartedAt == "") {
			reasons = append(reasons, "instance_changed: 运行实例启动时间已变化")
		}
		if live.Server.ConfigGeneration != item.ConfigGeneration {
			reasons = append(reasons, fmt.Sprintf("config_generation_changed: 配置代次已变化（%d → %d）", item.ConfigGeneration, live.Server.ConfigGeneration))
		}
		if item.Kind == "global_rate_limit" {
			if live.RateLimit.Rate != item.CurrentValue.Rate || live.RateLimit.Burst != item.CurrentValue.Burst || live.RateLimit.OverlayActive != item.PreviousOverlayActive {
				reasons = append(reasons, fmt.Sprintf("value_changed: 当前运行值（%d/%d, overlay=%t）与建议生成时原值（%d/%d, overlay=%t）不一致",
					live.RateLimit.Rate, live.RateLimit.Burst, live.RateLimit.OverlayActive,
					item.CurrentValue.Rate, item.CurrentValue.Burst, item.PreviousOverlayActive))
			}
		}
	}

	restorePlan := "撤销时清除运行时覆盖，恢复继承磁盘配置（config.limit）"
	if item.PreviousOverlayActive {
		restorePlan = fmt.Sprintf("撤销时恢复为调整前的运行时覆盖值（rate=%d, burst=%d）", item.CurrentValue.Rate, item.CurrentValue.Burst)
	}
	if reasons == nil {
		reasons = []string{}
	}
	return adjustmentPreviewResult{
		Adjustment:   item,
		Policy:       policy,
		LiveControl:  live,
		CanApprove:   len(reasons) == 0,
		BlockReasons: reasons,
		RestorePlan:  restorePlan,
	}
}

func newAgentAdjustmentsApproveCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "approve <adjustment-id>",
		Short:        cli.T("批准并执行单项已验证可控的临时调节", "approve and apply one verified controllable temporary adjustment"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAgentAdjustmentApprove(cmd, args[0])
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认执行该临时调节", "confirm applying this temporary adjustment"))
	return c
}

func runAgentAdjustmentApprove(cmd *cobra.Command, id string) error {
	const command = "agent.adjustments.approve"
	yes, _ := cmd.Flags().GetBool("yes")
	if !yes {
		return cli.UsageError(errors.New("--yes is required"))
	}
	dir := resolvedAgentDir(cmd)
	cfgPath, _ := cmd.Flags().GetString("agent-config")
	policy, err := agentview.ReadAdjustmentPolicy(cfgPath)
	if err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
	}
	if mnt, merr := agentview.ReadMaintenanceStatus(dir, time.Now().UTC()); merr != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: merr.Error(), Cause: merr}
	} else if mnt.AutomationPaused {
		policy.MaintenanceActive = true
	}
	if !policy.AllowManualAdjustment {
		return &cli.CLIError{Command: command, Code: cli.CodePermissionDenied, Message: "manual adjustment is disabled (read-only mode); enable allow_manual_adjustment first"}
	}
	if policy.PausedByEnvironment {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "FASTHTTPS_AGENT_EMERGENCY_PAUSED is active; new adjustments are blocked"}
	}
	if policy.MaintenanceActive {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "maintenance or emergency pause is active; new adjustments are blocked"}
	}

	db, err := openAgentWritableDB(dir, command)
	if err != nil {
		return err
	}
	defer db.Close()

	item, err := agentview.GetAdjustment(dir, id)
	if err != nil {
		code := cli.CodeInternal
		if errors.Is(err, agentview.ErrNotFound) {
			code = cli.CodeNotFound
		}
		return &cli.CLIError{Command: command, Code: code, Message: err.Error(), Cause: err}
	}
	// 9E.7: 单站点建议严禁误用全局接口
	if item.ScopeMismatch {
		return &cli.CLIError{Command: command, Code: cli.CodeNotSupported, Message: "single-site recommendation cannot be applied through the global rate-limit control; create and approve a separate global-scope plan instead"}
	}
	if item.Mode != "controllable" || item.Kind != "global_rate_limit" {
		return &cli.CLIError{Command: command, Code: cli.CodeNotSupported, Message: "this recommendation is advisory_only and cannot be applied automatically"}
	}
	if item.ProposedValue.Rate < 1 || item.ProposedValue.Burst < 1 {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "recommendation has no credible proposed rate/burst values"}
	}
	if item.PlanHash != "" && item.PlanHash != agentview.ComputeAdjustmentPlanHash(item) {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "adjustment plan hash mismatch"}
	}

	now := time.Now().UTC()
	if item.Status != "suggested" {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: fmt.Sprintf("adjustment status is %s, not suggested", item.Status)}
	}
	if isRFC3339Expired(item.ExpiresAt, now) {
		_, _ = db.Exec(`UPDATE agent_adjustment SET status='expired', updated_at=? WHERE adjustment_id=? AND status='suggested'`, now.Format(time.RFC3339), id)
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "adjustment recommendation has expired"}
	}
	if busy, err := hasActiveTargetAdjustment(dir, item.TargetParam, id); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	} else if busy {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "another active adjustment already exists for this target"}
	}

	live, _, err := fetchControlRateLimitState(context.Background())
	if err != nil || !live.OK {
		return &cli.CLIError{Command: command, Code: cli.CodeServiceDown, Message: "running server control endpoint is unreachable", Cause: err}
	}
	if item.ServerPID <= 0 || live.Server.PID != item.ServerPID {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "server PID changed since recommendation was generated"}
	}
	if live.Server.StartedAt != item.ServerStartedAt || (live.Server.State == "running" && item.ServerStartedAt == "") {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "server instance changed since recommendation was generated"}
	}
	if live.Server.ConfigGeneration != item.ConfigGeneration {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "server config_generation changed since recommendation was generated"}
	}
	if live.RateLimit.Rate != item.CurrentValue.Rate || live.RateLimit.Burst != item.CurrentValue.Burst || live.RateLimit.OverlayActive != item.PreviousOverlayActive {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "live rate limit changed concurrently; preserving current value"}
	}

	// 9E.3: 先持久化意图与唯一操作编号，再经受控控制面执行。
	owner := "adj:" + id
	reqID := "adjust:apply:" + id
	opStore := operation.Store{Dir: cli.StateDir()}
	rec, err := opStore.Begin(operation.BeginInput{
		RequestID: reqID,
		Command:   command,
		Args: map[string]string{
			"adjustment_id": id,
			"rate":          fmt.Sprintf("%d", item.ProposedValue.Rate),
			"burst":         fmt.Sprintf("%d", item.ProposedValue.Burst),
		},
		Phase: "prepared",
	})
	if err != nil {
		return cli.FromStateError(command, err)
	}

	at := now.Format(time.RFC3339)
	claimed, err := claimAdjustmentTransition(db, id, "suggested", "executing", owner, rec.ID, "", at, item.SourceTaskID, "adjustment_apply_prepared", map[string]any{
		"adjustment_id": id,
		"operation_id":  rec.ID,
		"proposed":      item.ProposedValue,
		"target_scope":  item.TargetScope,
	})
	if err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if !claimed {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "adjustment was concurrently claimed or modified; run reconcile"}
	}

	gen := live.Server.ConfigGeneration
	expRate := item.CurrentValue.Rate
	expBurst := item.CurrentValue.Burst
	expOv := item.PreviousOverlayActive
	postResp, httpCode, postErr := postControlRateLimit(context.Background(), ControlRateLimitRequest{
		Action:                   "set",
		Rate:                     item.ProposedValue.Rate,
		Burst:                    item.ProposedValue.Burst,
		Owner:                    owner,
		RequestID:                "control:apply:" + id,
		ExpectedPID:              live.Server.PID,
		ExpectedStartedAt:        live.Server.StartedAt,
		ExpectedConfigGeneration: &gen,
		ExpectedRate:             &expRate,
		ExpectedBurst:            &expBurst,
		ExpectedOverlayActive:    &expOv,
	})
	if postErr != nil {
		status := operation.StatusUnknown
		nextAdj := "review"
		reviewReason := "apply_unconfirmed_manual_reconcile_required"
		cliCode := cli.CodeOperationFailed
		if httpCode == 409 {
			status = operation.StatusFailed
			reviewReason = "conflict_" + postResp.Code
			cliCode = cli.CodeConflict
		}
		_, _ = opStore.Finish(rec, status, "unconfirmed", nil, &operation.ErrorBody{Code: postResp.Code, Message: postErr.Error()})
		_ = finalizeAdjustmentReview(db, id, "executing", nextAdj, reviewReason, time.Now().UTC().Format(time.RFC3339), item.SourceTaskID, rec.ID)
		return &cli.CLIError{Command: command, Code: cliCode, Message: postErr.Error(), Cause: postErr}
	}

	// 9E.3: 执行后独立读取运行中实例实际生效值确认。
	verified, _, vErr := fetchControlRateLimitState(context.Background())
	if vErr != nil || !verified.OK || !verified.RateLimit.OverlayActive ||
		verified.RateLimit.Rate != item.ProposedValue.Rate || verified.RateLimit.Burst != item.ProposedValue.Burst {
		_, _ = opStore.Finish(rec, operation.StatusUnknown, "unverified", nil, &operation.ErrorBody{Message: "post-apply verification failed"})
		_ = finalizeAdjustmentReview(db, id, "executing", "review", "post_apply_verification_mismatch", time.Now().UTC().Format(time.RFC3339), item.SourceTaskID, rec.ID)
		return &cli.CLIError{Command: command, Code: cli.CodeOperationFailed, Message: "applied rate limit could not be verified on running server", Cause: vErr}
	}

	appliedNow := time.Now().UTC()
	appliedAt := appliedNow.Format(time.RFC3339)
	dur := item.DurationSeconds
	if dur <= 0 {
		dur = 900
	}
	observeUntil := appliedNow.Add(time.Duration(dur) * time.Second).Format(time.RFC3339)
	appliedVal := agentview.AdjustmentValue{
		Rate:          verified.RateLimit.Rate,
		Burst:         verified.RateLimit.Burst,
		OverlayActive: verified.RateLimit.OverlayActive,
	}
	appliedRaw, _ := json.Marshal(appliedVal)
	_, _ = opStore.Finish(rec, operation.StatusSucceeded, "committed", map[string]any{
		"adjustment_id": id,
		"rate":          appliedVal.Rate,
		"burst":         appliedVal.Burst,
		"observe_until": observeUntil,
	}, nil)

	tx, err := db.Begin()
	if err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
UPDATE agent_adjustment
SET status='active', applied_value_json=?, applied_at=?, observe_until=?, updated_at=?, review_reason=''
WHERE adjustment_id=? AND status='executing'`,
		string(appliedRaw), appliedAt, observeUntil, appliedAt, id); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if err := insertAdjustmentAudit(tx, appliedAt, item.SourceTaskID, "adjustment_applied", map[string]any{
		"adjustment_id":  id,
		"operation_id":   rec.ID,
		"target_scope":   item.TargetScope,
		"affected_sites": item.AffectedSites,
		"before":         item.CurrentValue,
		"after":          appliedVal,
		"observe_until":  observeUntil,
		"actor":          "cli",
	}); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if err := tx.Commit(); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}

	updated, _ := agentview.GetAdjustment(dir, id)
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, command, map[string]any{
			"adjustment":   updated,
			"operation_id": rec.ID,
			"live_control": verified,
		}, nil)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "approved %s rate=%d burst=%d observe_until=%s\n", id, appliedVal.Rate, appliedVal.Burst, observeUntil)
	return nil
}

func newAgentAdjustmentsRevokeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "revoke <adjustment-id>",
		Short:        cli.T("人工确认撤销一项生效中的临时调节并恢复原状态", "manually confirm and revoke an active temporary adjustment"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAgentAdjustmentRevoke(cmd, args[0])
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认撤销该临时调节", "confirm revoking this adjustment"))
	return c
}

func runAgentAdjustmentRevoke(cmd *cobra.Command, id string) error {
	const command = "agent.adjustments.revoke"
	yes, _ := cmd.Flags().GetBool("yes")
	if !yes {
		return cli.UsageError(errors.New("--yes is required"))
	}
	dir := resolvedAgentDir(cmd)
	db, err := openAgentWritableDB(dir, command)
	if err != nil {
		return err
	}
	defer db.Close()

	item, err := agentview.GetAdjustment(dir, id)
	if err != nil {
		code := cli.CodeInternal
		if errors.Is(err, agentview.ErrNotFound) {
			code = cli.CodeNotFound
		}
		return &cli.CLIError{Command: command, Code: code, Message: err.Error(), Cause: err}
	}
	switch item.Status {
	case "active", "expired_pending_revoke", "review":
	default:
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: fmt.Sprintf("adjustment status is %s and cannot be revoked", item.Status)}
	}
	if item.Kind != "global_rate_limit" {
		return &cli.CLIError{Command: command, Code: cli.CodeNotSupported, Message: "only controllable rate limit adjustments can be revoked"}
	}

	live, _, err := fetchControlRateLimitState(context.Background())
	if err != nil || !live.OK {
		return &cli.CLIError{Command: command, Code: cli.CodeServiceDown, Message: "running server control endpoint is unreachable", Cause: err}
	}

	now := time.Now().UTC()
	at := now.Format(time.RFC3339)

	// 9E.6: 跨 Server 重启后不再向新实例写入旧撤销操作。
	if (item.ServerPID > 0 && live.Server.PID != item.ServerPID) || (item.ServerStartedAt != "" && live.Server.StartedAt != item.ServerStartedAt) {
		_ = finalizeAdjustmentReview(db, id, item.Status, "superseded", "server_restarted_old_plan_not_replayed", at, item.SourceTaskID, "")
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "server restarted since adjustment was applied; old plan marked superseded without modifying new instance"}
	}

	// 9E.5: 回退前确认当前值仍为本次写入值且所有者一致；管理员改过值时保留新值并转人工！
	applied := item.AppliedValue
	if applied.Rate == 0 {
		applied = item.ProposedValue
	}
	if !live.RateLimit.OverlayActive || live.RateLimit.Rate != applied.Rate || live.RateLimit.Burst != applied.Burst ||
		(item.OwnerToken != "" && live.RateLimit.Owner != item.OwnerToken) {
		_ = finalizeAdjustmentReview(db, id, item.Status, "review", "admin_modified_value_preserved", at, item.SourceTaskID, "")
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: fmt.Sprintf("live rate limit (%d/%d owner=%q) differs from applied value (%d/%d owner=%q); preserving current value and flagged for manual review",
			live.RateLimit.Rate, live.RateLimit.Burst, live.RateLimit.Owner, applied.Rate, applied.Burst, item.OwnerToken)}
	}

	reqID := "adjust:revoke:" + id
	opStore := operation.Store{Dir: cli.StateDir()}
	rec, err := opStore.Begin(operation.BeginInput{
		RequestID: reqID,
		Command:   command,
		Args:      map[string]string{"adjustment_id": id, "restore_overlay": fmt.Sprintf("%t", item.PreviousOverlayActive)},
		Phase:     "prepared",
	})
	if err != nil {
		return cli.FromStateError(command, err)
	}

	claimed, err := claimAdjustmentTransition(db, id, item.Status, "revoking", item.OwnerToken, "", rec.ID, at, item.SourceTaskID, "adjustment_revoke_prepared", map[string]any{
		"adjustment_id": id,
		"operation_id":  rec.ID,
	})
	if err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if !claimed {
		return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "adjustment status changed concurrently"}
	}

	expRate := applied.Rate
	expBurst := applied.Burst
	ovTrue := true
	ctrlReq := ControlRateLimitRequest{
		Action:                "clear",
		Owner:                 item.OwnerToken,
		RequestID:             "control:revoke:" + id,
		ExpectedPID:           live.Server.PID,
		ExpectedStartedAt:     live.Server.StartedAt,
		ExpectedRate:          &expRate,
		ExpectedBurst:         &expBurst,
		ExpectedOverlayActive: &ovTrue,
		ExpectedOwner:         item.OwnerToken,
		RequireOwnerMatch:     item.OwnerToken != "",
	}
	if item.PreviousOverlayActive && item.CurrentValue.Rate > 0 && item.CurrentValue.Burst > 0 {
		ctrlReq.Action = "set"
		ctrlReq.Rate = item.CurrentValue.Rate
		ctrlReq.Burst = item.CurrentValue.Burst
		ctrlReq.Owner = "restored"
	}

	postResp, httpCode, postErr := postControlRateLimit(context.Background(), ctrlReq)
	if postErr != nil {
		status := operation.StatusUnknown
		cliCode := cli.CodeOperationFailed
		reason := "revoke_unconfirmed"
		if httpCode == 409 {
			status = operation.StatusFailed
			cliCode = cli.CodeConflict
			reason = "admin_modified_value_" + postResp.Code
		}
		_, _ = opStore.Finish(rec, status, "unconfirmed", nil, &operation.ErrorBody{Code: postResp.Code, Message: postErr.Error()})
		_ = finalizeAdjustmentReview(db, id, "revoking", "review", reason, time.Now().UTC().Format(time.RFC3339), item.SourceTaskID, rec.ID)
		return &cli.CLIError{Command: command, Code: cliCode, Message: postErr.Error(), Cause: postErr}
	}

	verified, _, vErr := fetchControlRateLimitState(context.Background())
	restoredOK := vErr == nil && verified.OK &&
		((!item.PreviousOverlayActive && !verified.RateLimit.OverlayActive) ||
			(item.PreviousOverlayActive && verified.RateLimit.OverlayActive && verified.RateLimit.Rate == item.CurrentValue.Rate && verified.RateLimit.Burst == item.CurrentValue.Burst))
	if !restoredOK {
		_, _ = opStore.Finish(rec, operation.StatusUnknown, "unverified", nil, &operation.ErrorBody{Message: "post-revoke verification failed"})
		_ = finalizeAdjustmentReview(db, id, "revoking", "review", "revoke_verification_mismatch", time.Now().UTC().Format(time.RFC3339), item.SourceTaskID, rec.ID)
		return &cli.CLIError{Command: command, Code: cli.CodeOperationFailed, Message: "revoked state could not be verified on running server", Cause: vErr}
	}

	revokedAt := time.Now().UTC().Format(time.RFC3339)
	_, _ = opStore.Finish(rec, operation.StatusSucceeded, "revoked", map[string]any{
		"adjustment_id":  id,
		"rate":           verified.RateLimit.Rate,
		"burst":          verified.RateLimit.Burst,
		"overlay_active": verified.RateLimit.OverlayActive,
	}, nil)

	tx, err := db.Begin()
	if err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
UPDATE agent_adjustment
SET status='revoked', revoked_at=?, updated_at=?, review_reason=''
WHERE adjustment_id=? AND status='revoking'`, revokedAt, revokedAt, id); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if err := insertAdjustmentAudit(tx, revokedAt, item.SourceTaskID, "adjustment_revoked", map[string]any{
		"adjustment_id": id,
		"operation_id":  rec.ID,
		"before":        applied,
		"after": map[string]any{
			"rate":           verified.RateLimit.Rate,
			"burst":          verified.RateLimit.Burst,
			"overlay_active": verified.RateLimit.OverlayActive,
		},
		"actor": "cli",
	}); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if err := tx.Commit(); err != nil {
		return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}

	updated, _ := agentview.GetAdjustment(dir, id)
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, command, map[string]any{
			"adjustment":   updated,
			"operation_id": rec.ID,
			"live_control": verified,
		}, nil)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "revoked %s rate=%d burst=%d overlay=%t\n", id, verified.RateLimit.Rate, verified.RateLimit.Burst, verified.RateLimit.OverlayActive)
	return nil
}

func newAgentAdjustmentsIgnoreCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "ignore <adjustment-id>",
		Short:        cli.T("忽略一条待处理的优化建议（不修改运行配置）", "ignore a suggested recommendation without changing runtime state"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.adjustments.ignore"
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required"))
			}
			dir := resolvedAgentDir(cmd)
			db, err := openAgentWritableDB(dir, command)
			if err != nil {
				return err
			}
			defer db.Close()
			item, err := agentview.GetAdjustment(dir, args[0])
			if err != nil {
				code := cli.CodeInternal
				if errors.Is(err, agentview.ErrNotFound) {
					code = cli.CodeNotFound
				}
				return &cli.CLIError{Command: command, Code: code, Message: err.Error(), Cause: err}
			}
			if item.Status != "suggested" {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "only suggested recommendations can be ignored"}
			}
			at := time.Now().UTC().Format(time.RFC3339)
			tx, err := db.Begin()
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			defer tx.Rollback()
			res, err := tx.Exec(`UPDATE agent_adjustment SET status='ignored', updated_at=? WHERE adjustment_id=? AND status='suggested'`, at, args[0])
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "recommendation status changed concurrently"}
			}
			if err := insertAdjustmentAudit(tx, at, item.SourceTaskID, "adjustment_ignored", map[string]any{"adjustment_id": args[0], "actor": "cli"}); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if err := tx.Commit(); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{"adjustment_id": args[0], "status": "ignored"}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ignored %s\n", args[0])
			return nil
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认忽略该建议", "confirm ignoring this suggestion"))
	return c
}

func newAgentAdjustmentsCreateGlobalCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "create-global <adjustment-id>",
		Short:        cli.T("从单站点异常建议单独生成明确列出全体受影响站点的全局限流计划（不自动批准）", "create a separate global-scope rate-limit plan listing all affected sites (not auto-approved)"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.adjustments.create_global"
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required"))
			}
			dir := resolvedAgentDir(cmd)
			db, err := openAgentWritableDB(dir, command)
			if err != nil {
				return err
			}
			defer db.Close()
			src, err := agentview.GetAdjustment(dir, args[0])
			if err != nil {
				code := cli.CodeInternal
				if errors.Is(err, agentview.ErrNotFound) {
					code = cli.CodeNotFound
				}
				return &cli.CLIError{Command: command, Code: code, Message: err.Error(), Cause: err}
			}
			if !src.ScopeMismatch || src.Kind != "global_rate_limit" || src.Status != "suggested" {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "only a scope-mismatched suggested rate-limit recommendation can spawn a global plan"}
			}
			if src.ProposedValue.Rate < 1 || src.ProposedValue.Burst < 1 {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "source recommendation has no credible proposed rate/burst"}
			}

			now := time.Now().UTC()
			at := now.Format(time.RFC3339)
			expires, err := time.Parse(time.RFC3339, src.ExpiresAt)
			if err != nil || !now.Before(expires) {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "source recommendation expired or missing expiry; evaluate again"}
			}
			next := src
			next.DetectedSite = ""
			next.ScopeMismatch = false
			next.Mode = "controllable"
			next.Status = "suggested"
			next.TargetScope = "global_per_ip"
			next.CreatedAt = at
			next.UpdatedAt = at
			// 变更范围不能延长原始证据的有效期。
			if limit := now.Add(30 * time.Minute); expires.After(limit) {
				next.ExpiresAt = limit.Format(time.RFC3339)
			}
			next.Risk = fmt.Sprintf("已由单站点异常（%s）单独生成全局 per-IP 限流计划，将同时影响全部托管站点（%s），请核对后再批准",
				src.DetectedSite, strings.Join(src.AffectedSites, "、"))
			next.Note = fmt.Sprintf("spawned_from=%s detected_site=%s", src.AdjustmentID, src.DetectedSite)
			next.PlanHash = agentview.ComputeAdjustmentPlanHash(next)
			next.AdjustmentID = "adj_g_" + next.PlanHash[:10]

			tx, err := db.Begin()
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			defer tx.Rollback()
			if err := insertAdjustmentItem(tx, next); errors.Is(err, errAdjustmentExists) {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: err.Error(), Cause: err}
			} else if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			res, err := tx.Exec(`UPDATE agent_adjustment SET status='superseded', review_reason=?, updated_at=?
 WHERE adjustment_id=? AND status='suggested' AND plan_hash=? AND expires_at=? AND julianday(expires_at)>julianday('now')`,
				"replaced_by_global_plan:"+next.AdjustmentID, at, src.AdjustmentID, src.PlanHash, src.ExpiresAt)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "source recommendation changed or expired; evaluate again", Cause: err}
			}
			if err := insertAdjustmentAudit(tx, at, src.SourceTaskID, "adjustment_global_plan_created", map[string]any{
				"source_adjustment_id": src.AdjustmentID,
				"global_adjustment_id": next.AdjustmentID,
				"detected_site":        src.DetectedSite,
				"affected_sites":       next.AffectedSites,
				"actor":                "cli",
			}); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if err := tx.Commit(); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"source_adjustment_id": src.AdjustmentID,
					"global_adjustment":    next,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created global plan %s (status=suggested)\n", next.AdjustmentID)
			return nil
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认生成独立的全局范围待批计划", "confirm creating a separate pending global-scope plan"))
	return c
}

func newAgentAdjustmentsReconcileCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "reconcile",
		Short:        cli.T("核对所有未终态调节与运行中实例状态（不自动重放旧计划）", "reconcile non-terminal adjustments with live server state without replaying old plans"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.adjustments.reconcile"
			yes, _ := cmd.Flags().GetBool("yes")
			dir := resolvedAgentDir(cmd)
			items, err := agentview.ActiveAdjustments(dir)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			var live *ControlStateResponse
			if st, _, lerr := fetchControlRateLimitState(context.Background()); lerr == nil && st.OK {
				live = &st
			}
			now := time.Now().UTC()
			at := now.Format(time.RFC3339)

			type change struct {
				AdjustmentID string `json:"adjustment_id"`
				FromStatus   string `json:"from_status"`
				ToStatus     string `json:"to_status"`
				Reason       string `json:"reason"`
				Applied      bool   `json:"applied"`
			}
			changes := []change{}
			var db *sql.DB
			if yes {
				db, err = openAgentWritableDB(dir, command)
				if err != nil {
					return err
				}
				defer db.Close()
			}
			for _, it := range items {
				nextStatus := it.Status
				reason := ""
				if live == nil {
					if it.Status == "executing" || it.Status == "revoking" {
						nextStatus = "review"
						reason = "state_unknown_control_unreachable"
					} else if it.Status == "active" && isRFC3339Expired(it.ObserveUntil, now) {
						nextStatus = "expired_pending_revoke"
						reason = "observation_expired_pending_manual_revoke"
					}
				} else if (it.ServerPID > 0 && live.Server.PID != it.ServerPID) || (it.ServerStartedAt != "" && live.Server.StartedAt != it.ServerStartedAt) {
					nextStatus = "superseded"
					reason = "server_restarted_old_plan_not_replayed"
				} else if it.Kind == "global_rate_limit" {
					switch it.Status {
					case "executing":
						if live.RateLimit.OverlayActive && live.RateLimit.Rate == it.ProposedValue.Rate && live.RateLimit.Burst == it.ProposedValue.Burst {
							nextStatus = "active"
							reason = "verified_effective_on_reconcile"
						} else {
							nextStatus = "review"
							reason = "not_written_or_state_uncertain"
						}
					case "active", "expired_pending_revoke":
						target := it.AppliedValue
						if target.Rate == 0 {
							target = it.ProposedValue
						}
						if !live.RateLimit.OverlayActive || live.RateLimit.Rate != target.Rate || live.RateLimit.Burst != target.Burst ||
							(it.OwnerToken != "" && live.RateLimit.Owner != it.OwnerToken) {
							nextStatus = "review"
							reason = "admin_modified_value_preserved"
						} else if it.Status == "active" && isRFC3339Expired(it.ObserveUntil, now) {
							nextStatus = "expired_pending_revoke"
							reason = "observation_expired_pending_manual_revoke"
						}
					case "revoking":
						restored := (!it.PreviousOverlayActive && !live.RateLimit.OverlayActive) ||
							(it.PreviousOverlayActive && live.RateLimit.OverlayActive && live.RateLimit.Rate == it.CurrentValue.Rate && live.RateLimit.Burst == it.CurrentValue.Burst)
						if restored {
							nextStatus = "revoked"
							reason = "revoke_verified_on_reconcile"
						} else {
							nextStatus = "review"
							reason = "revoke_unconfirmed"
						}
					}
				}
				if nextStatus == it.Status {
					continue
				}
				ch := change{AdjustmentID: it.AdjustmentID, FromStatus: it.Status, ToStatus: nextStatus, Reason: reason}
				if yes && db != nil {
					if err := finalizeAdjustmentReview(db, it.AdjustmentID, it.Status, nextStatus, reason, at, it.SourceTaskID, ""); err != nil {
						return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
					}
					ch.Applied = true
				}
				changes = append(changes, ch)
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{"changes": changes, "committed": yes}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "reconciled %d adjustment(s) committed=%t\n", len(changes), yes)
			return nil
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认写入核对状态变更", "confirm writing reconciled state changes"))
	return c
}

func newAgentAdjustmentsPolicyCmd() *cobra.Command {
	var allowFlag string
	c := &cobra.Command{
		Use:          "policy",
		Short:        cli.T("查看或修改手动调节授权开关（默认只读）", "inspect or toggle manual adjustment authorization (read-only by default)"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.adjustments.policy"
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			if strings.TrimSpace(allowFlag) == "" {
				pol, err := agentview.ReadAdjustmentPolicy(cfgPath)
				if err != nil {
					return &cli.CLIError{Command: command, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
				}
				if cli.JSONMode(cmd) {
					return cli.EmitOK(cmd, command, pol, nil)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "allow_manual_adjustment=%t source=%s maintenance=%t\n", pol.AllowManualAdjustment, pol.ConfigSource, pol.MaintenanceActive)
				return nil
			}
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required to update adjustment policy"))
			}
			var next bool
			switch strings.ToLower(strings.TrimSpace(allowFlag)) {
			case "true", "1", "on":
				next = true
			case "false", "0", "off":
				next = false
			default:
				return cli.UsageError(errors.New("--allow-manual-adjustment must be true or false"))
			}
			pol, err := agentview.SaveAdjustmentPolicy(cfgPath, next)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, pol, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "allow_manual_adjustment=%t source=%s\n", pol.AllowManualAdjustment, pol.ConfigSource)
			return nil
		},
	}
	c.Flags().StringVar(&allowFlag, "allow-manual-adjustment", "", cli.T("设置是否允许人工批准临时调节（true|false）", "set whether manual adjustment approval is allowed (true|false)"))
	c.Flags().Bool("yes", false, cli.T("确认更新授权配置", "confirm updating adjustment policy"))
	return c
}

// 只接受最新连续段。进程标识 PID:创建时间 与运行时 PID@启动时间是两种不同的时钟。
func currentAdjustmentSamples(samples []agentview.HistorySample, live ControlStateResponse, now time.Time) []agentview.HistorySample {
	started, err := time.Parse(time.RFC3339Nano, live.Server.StartedAt)
	if err != nil || !live.OK || live.Server.PID <= 0 || live.Server.State != "running" || len(samples) == 0 {
		return nil
	}
	want := fmt.Sprintf("%d@%s", live.Server.PID, started.UTC().Format(time.RFC3339Nano))
	last := samples[len(samples)-1]
	if !last.RuntimeOK || last.Instance == "" || last.At.After(now) || now.Sub(last.At).Milliseconds()/3 >= last.Interval {
		return nil
	}
	i := len(samples)
	for i > 0 {
		s := samples[i-1]
		if s.Segment != last.Segment || s.Gap || !s.RuntimeOK || s.At.Before(started) ||
			(s.ServerInstance != want && (s.ServerInstance != "" || s.Instance != want)) {
			break
		}
		i--
	}
	return samples[i:]
}

func newAgentAdjustmentsEvaluateCmd() *cobra.Command {
	var site string
	var windowMinutes int
	c := &cobra.Command{
		Use:          "evaluate",
		Short:        cli.T("基于近期历史指标执行一次只读建议评估（不写入运行中 Server）", "evaluate recent history metrics and persist suggestions without touching running Server"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.adjustments.evaluate"
			if windowMinutes < 1 || windowMinutes > 60 {
				return cli.UsageError(errors.New("--window-minutes must be 1..60"))
			}
			dir := resolvedAgentDir(cmd)
			now := time.Now().UTC()
			since := now.Add(-time.Duration(windowMinutes) * time.Minute)
			hist, err := agentview.ReadMetricHistoryQuery(dir, agentview.MetricHistoryQuery{
				Since:       since,
				Until:       now,
				Limit:       1000,
				Granularity: "raw",
				Site:        strings.TrimSpace(site),
			})
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			live, _, liveErr := fetchControlRateLimitState(cmd.Context())
			samples := currentAdjustmentSamples(hist.Samples, live, now)
			if liveErr != nil {
				samples = nil
			}
			var completed, rejected, resp5xx uint64
			var badSamples int
			var winSecs, badSecs, qpsSum, hcpuMax, hmemMax, p95Max float64
			var qpsN int
			for _, s := range samples {
				if s.WindowSeconds != nil {
					winSecs += *s.WindowSeconds
				}
				if s.Completed != nil {
					completed += *s.Completed
				}
				if s.Responses5xx != nil {
					resp5xx += *s.Responses5xx
				}
				if s.RejectedDelta != nil {
					rejected += *s.RejectedDelta
				}
				if s.QPS != nil {
					qpsSum += *s.QPS
					qpsN++
				}
				if s.P95MS != nil && *s.P95MS > p95Max {
					p95Max = *s.P95MS
				}
				if s.HostCPU != nil && *s.HostCPU > hcpuMax {
					hcpuMax = *s.HostCPU
				}
				if s.HostMemory != nil && *s.HostMemory > hmemMax {
					hmemMax = *s.HostMemory
				}
				press := (s.HostCPU != nil && *s.HostCPU >= 0.80) || (s.HostMemory != nil && *s.HostMemory >= 0.85) || (s.CPU != nil && *s.CPU >= 0.75)
				deg := (s.P95MS != nil && *s.P95MS >= 500) || (s.ErrorRatio != nil && *s.ErrorRatio >= 0.05)
				if press && deg {
					badSamples++
					if s.WindowSeconds != nil {
						badSecs += *s.WindowSeconds
					}
				} else {
					badSamples, badSecs = 0, 0
				}
			}
			created := []agentview.AdjustmentItem{}
			errRatio := 0.0
			if completed > 0 {
				errRatio = float64(resp5xx) / float64(completed)
			}
			qpsMean := 0.0
			if qpsN > 0 {
				qpsMean = qpsSum / float64(qpsN)
			}
			if badSecs >= 30 && badSamples >= 3 {
				db, err := openAgentWritableDB(dir, command)
				if err != nil {
					return err
				}
				defer db.Close()
				credible := completed >= 20 && qpsMean > 0
				scopeMismatch := strings.TrimSpace(site) != ""
				mode := "controllable"
				var proposed agentview.AdjustmentValue
				if !credible {
					mode = "advisory_only"
					proposed = agentview.AdjustmentValue{Note: "缺少足够完成请求基线（需 >= 20 次完成响应且有效 QPS），不自动填写建议数值"}
				} else {
					propRate, propBurst := evalProposedRate(live.RateLimit.Rate, live.RateLimit.Burst, qpsMean)
					proposed = agentview.AdjustmentValue{Rate: propRate, Burst: propBurst}
				}
				if scopeMismatch {
					mode = "advisory_only"
				}
				at := now.Format(time.RFC3339)
				item := agentview.AdjustmentItem{
					Kind:                  "global_rate_limit",
					Mode:                  mode,
					Status:                "suggested",
					InstanceID:            samples[len(samples)-1].Instance,
					ServerPID:             live.Server.PID,
					ServerStartedAt:       live.Server.StartedAt,
					ConfigGeneration:      live.Server.ConfigGeneration,
					DetectedSite:          strings.TrimSpace(site),
					TargetScope:           "global_per_ip",
					AffectedSites:         []string{},
					ScopeMismatch:         scopeMismatch,
					TargetParam:           "global_per_ip_rate_limit",
					Unit:                  "req/s per IP + burst",
					CurrentValue:          agentview.AdjustmentValue{Rate: live.RateLimit.Rate, Burst: live.RateLimit.Burst, OverlayActive: live.RateLimit.OverlayActive},
					ProposedValue:         proposed,
					PreviousOverlayActive: live.RateLimit.OverlayActive,
					ConfigValue:           agentview.AdjustmentValue{Rate: live.RateLimit.ConfigRate, Burst: live.RateLimit.ConfigBurst},
					DurationSeconds:       900,
					EvidenceWindowSeconds: winSecs,
					Evidence: map[string]any{
						"window_seconds": winSecs,
						"bad_samples":    badSamples,
						"completed":      completed,
						"qps":            math.Round(qpsMean*100) / 100,
						"p95_max_ms":     p95Max,
						"http_5xx_ratio": errRatio,
						"rejected_delta": rejected,
						"host_cpu_max":   hcpuMax,
						"host_mem_max":   hmemMax,
					},
					Benefit:               "在持续资源压力与质量恶化期间收敛单 IP 速率，保护实例可用余量",
					Risk:                  "全局每 IP 限流会影响本实例全部站点，共享出口场景可能抬升其他站点拒绝量",
					InvalidationCondition: "实例重启、配置代次变更、审批超时（30 分钟）或原限流值被管理员改写时自动失效",
					RevokeCondition:       "观察期到期（15 分钟）、站点拒绝量激增或压力解除后经人工确认撤销",
					CreatedAt:             at,
					UpdatedAt:             at,
					ExpiresAt:             now.Add(30 * time.Minute).Format(time.RFC3339),
				}
				if scopeMismatch {
					item.AffectedSites = []string{strings.TrimSpace(site)}
				}
				item.PlanHash = agentview.ComputeAdjustmentPlanHash(item)
				item.AdjustmentID = "adj_" + item.PlanHash[:12]
				tx, err := db.Begin()
				if err != nil {
					return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
				}
				defer tx.Rollback()
				inserted, err := saveEvaluatedAdjustment(tx, &item, now)
				if err != nil {
					return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
				}
				if err := tx.Commit(); err != nil {
					return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
				}
				if inserted {
					created = append(created, item)
				}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"created":        created,
					"evaluated_rows": len(samples),
					"bad_samples":    badSamples,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "evaluated %d samples, created %d recommendation(s)\n", len(samples), len(created))
			return nil
		},
	}
	c.Flags().StringVar(&site, "site", "", cli.T("可选：限定评估单个站点键（命中时将标记作用域不匹配）", "optional site key to evaluate (marks scope_mismatch when set)"))
	c.Flags().IntVar(&windowMinutes, "window-minutes", 5, cli.T("评估窗口分钟数（1-60）", "evaluation window in minutes (1-60)"))
	return c
}

func resolvedAgentDir(cmd *cobra.Command) string {
	dir, _ := cmd.Flags().GetString("state-dir")
	return agentview.ResolveDir(dir)
}

func openAgentWritableDB(dir, command string) (*sql.DB, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		return nil, &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000; PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL`); err != nil {
		_ = db.Close()
		return nil, &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS agent_audit (id INTEGER PRIMARY KEY, at TEXT, task_id TEXT, kind TEXT, payload_json TEXT)`); err != nil {
		_ = db.Close()
		return nil, &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	if err := agentview.EnsureAdjustmentTable(db); err != nil {
		_ = db.Close()
		return nil, &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
	}
	return db, nil
}

func hasActiveTargetAdjustment(dir, targetParam, excludeID string) (bool, error) {
	items, err := agentview.ActiveAdjustments(dir)
	for _, it := range items {
		if it.AdjustmentID != excludeID && it.TargetParam == targetParam {
			return true, nil
		}
	}
	return false, err
}

func isRFC3339Expired(raw string, now time.Time) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	return !now.Before(t)
}

func claimAdjustmentTransition(db *sql.DB, id, from, to, owner, applyOpID, revokeOpID, at, taskID, auditKind string, payload map[string]any) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`
UPDATE agent_adjustment
SET status=?, owner_token=CASE WHEN ?<>'' THEN ? ELSE owner_token END,
    apply_operation_id=CASE WHEN ?<>'' THEN ? ELSE apply_operation_id END,
    revoke_operation_id=CASE WHEN ?<>'' THEN ? ELSE revoke_operation_id END,
    updated_at=?
WHERE adjustment_id=? AND status=? AND (? <> 'executing' OR NOT EXISTS (
 SELECT 1 FROM agent_adjustment busy WHERE busy.target_param=agent_adjustment.target_param
 AND busy.status IN ('active','expired_pending_revoke','executing','revoking')))`,
		to, owner, owner, applyOpID, applyOpID, revokeOpID, revokeOpID, at, id, from, to)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return false, nil
	}
	if err := insertAdjustmentAudit(tx, at, taskID, auditKind, payload); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func finalizeAdjustmentReview(db *sql.DB, id, from, to, reason, at, taskID, opID string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revokedAt := ""
	if to == "revoked" {
		revokedAt = at
	}
	if _, err := tx.Exec(`
UPDATE agent_adjustment
SET status=?, review_reason=?, updated_at=?, revoked_at=CASE WHEN ?<>'' THEN ? ELSE revoked_at END
WHERE adjustment_id=? AND status=?`,
		to, reason, at, revokedAt, revokedAt, id, from); err != nil {
		return err
	}
	if err := insertAdjustmentAudit(tx, at, taskID, "adjustment_reconcile", map[string]any{
		"adjustment_id": id,
		"operation_id":  opID,
		"from_status":   from,
		"to_status":     to,
		"reason":        reason,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func insertAdjustmentAudit(tx *sql.Tx, at, taskID, kind string, payload map[string]any) error {
	raw, _ := json.Marshal(payload)
	_, err := tx.Exec(`INSERT INTO agent_audit (at, task_id, kind, payload_json) VALUES (?, ?, ?, ?)`, at, taskID, kind, string(raw))
	return err
}

// 相同计划未到期或已被忽略时不重复创建。过期后重新评估产生独立编号。
func saveEvaluatedAdjustment(tx *sql.Tx, item *agentview.AdjustmentItem, now time.Time) (bool, error) {
	at := now.Format(time.RFC3339)
	if _, err := tx.Exec(`UPDATE agent_adjustment SET status='expired', updated_at=?
 WHERE plan_hash=? AND status='suggested' AND julianday(expires_at)<=julianday(?)`, at, item.PlanHash, at); err != nil {
		return false, err
	}
	var prior, expired int
	if err := tx.QueryRow("SELECT COUNT(*),COUNT(*) FILTER (WHERE status='expired') FROM agent_adjustment WHERE plan_hash=?", item.PlanHash).Scan(&prior, &expired); err != nil {
		return false, err
	}
	if prior != expired {
		return false, nil
	}
	if expired > 0 {
		item.AdjustmentID += fmt.Sprintf("_%d", now.UnixNano())
	}
	if err := insertAdjustmentItem(tx, *item); errors.Is(err, errAdjustmentExists) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	err := insertAdjustmentAudit(tx, at, "", "adjustment_suggested", map[string]any{
		"adjustment_id": item.AdjustmentID, "kind": item.Kind, "mode": item.Mode, "scope_mismatch": item.ScopeMismatch,
	})
	return err == nil, err
}

var errAdjustmentExists = errors.New("adjustment already exists")

func insertAdjustmentItem(tx *sql.Tx, item agentview.AdjustmentItem) error {
	sites := item.AffectedSites
	if sites == nil {
		sites = []string{}
	}
	sitesRaw, _ := json.Marshal(sites)
	curRaw, _ := json.Marshal(item.CurrentValue)
	propRaw, _ := json.Marshal(item.ProposedValue)
	appRaw, _ := json.Marshal(item.AppliedValue)
	cfgRaw, _ := json.Marshal(item.ConfigValue)
	evRaw := "{}"
	if item.Evidence != nil {
		if b, err := json.Marshal(item.Evidence); err == nil {
			evRaw = string(b)
		}
	}
	sm := 0
	if item.ScopeMismatch {
		sm = 1
	}
	prevOv := 0
	if item.PreviousOverlayActive {
		prevOv = 1
	}
	res, err := tx.Exec(`
INSERT INTO agent_adjustment (
  adjustment_id, kind, mode, status, instance_id, server_pid, server_started_at, config_generation,
  detected_site, target_scope, affected_sites_json, scope_mismatch, target_param, unit,
  current_value_json, proposed_value_json, applied_value_json, previous_overlay_active, config_value_json,
  duration_seconds, evidence_window_seconds, evidence_json, benefit, risk, invalidation_condition, revoke_condition,
  source_task_id, source_incident_id, owner_token, apply_operation_id, revoke_operation_id, plan_hash,
  created_at, updated_at, expires_at, applied_at, observe_until, revoked_at, review_reason, note
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(adjustment_id) DO NOTHING`,
		item.AdjustmentID, item.Kind, item.Mode, item.Status, item.InstanceID, item.ServerPID, item.ServerStartedAt, item.ConfigGeneration,
		item.DetectedSite, item.TargetScope, string(sitesRaw), sm, item.TargetParam, item.Unit,
		string(curRaw), string(propRaw), string(appRaw), prevOv, string(cfgRaw),
		item.DurationSeconds, item.EvidenceWindowSeconds, evRaw, item.Benefit, item.Risk, item.InvalidationCondition, item.RevokeCondition,
		item.SourceTaskID, item.SourceIncidentID, item.OwnerToken, item.ApplyOperationID, item.RevokeOperationID, item.PlanHash,
		item.CreatedAt, item.UpdatedAt, item.ExpiresAt, item.AppliedAt, item.ObserveUntil, item.RevokedAt, item.ReviewReason, item.Note)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errAdjustmentExists
	}
	return err
}

func evalProposedRate(currentRate, currentBurst int, observedQPS float64) (int, int) {
	if currentRate > 0 {
		nextRate := max(1, int(math.Round(float64(currentRate)*0.7)))
		if nextRate >= currentRate && currentRate > 1 {
			nextRate = currentRate - 1
		}
		baseBurst := currentBurst
		if baseBurst <= 0 {
			baseBurst = nextRate * 2
		}
		nextBurst := max(nextRate, int(math.Round(float64(baseBurst)*0.75)))
		return min(max(nextRate, 1), controlRateLimitMaxRate), min(max(nextBurst, 1), controlRateLimitMaxBurst)
	}
	est := min(max(int(math.Round(observedQPS*0.5)), 10), 5000)
	burst := min(max(est*2, est), 10000)
	return est, burst
}

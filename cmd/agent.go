package cmd

import (
	"errors"
	"fast-https/cmd/internal/cli"
	"fmt"
	"strings"

	"fast-https/management/agentview"

	"github.com/spf13/cobra"
)

func newAgentCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "agent",
		Short: cli.T("查询 Agent 任务和审计，处理审批与人工升级", "inspect agent history and manage approvals and escalations"),
		Long: cli.T(
			"查询命令只读状态库。审批、核对和人工结案需要 --yes。\n没有心跳或库文件不存在时 status 为 unknown；心跳超过 30 秒为 offline。",
			"Queries are read-only. Decisions and manual resolution require --yes.\nA missing database or heartbeat is unknown. A heartbeat older than 30 seconds is offline."),
		SilenceUsage: true,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return nil
			}
			return cli.UsageError(fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath()))
		},
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.PersistentFlags().String("state-dir", "", cli.T("Agent 状态目录", "agent state directory"))
	root.AddCommand(newAgentStatusCmd(), newAgentMetricsCmd(), newAgentTasksCmd(), newAgentTaskCmd(), newAgentApprovalsCmd(), newAgentApproveCmd(), newAgentReconcileCmd(), newAgentRejectCmd(), newAgentAuditCmd(), newAgentAlertsCmd(), newAgentEscalationsCmd(), newAgentResolveCmd(), newAgentNoteCmd(), newAgentReportsCmd(), newAgentModelCmd(), newAgentAdjustmentsCmd(), newAgentPermissionsCmd(), newAgentRecoveryCmd(), newAgentMaintenanceCmd(), newAgentAutomationCmd())
	return root
}

func newAgentStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "status",
		Short:        cli.T("查询 Agent 状态库", "query the agent state database"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			st, err := agentview.ReadStatus(agentview.ResolveDir(dir))
			if err != nil {
				return &cli.CLIError{Command: "agent.status", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.status", st, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agent: %s\n", st.Status)
			return nil
		},
	}
}

func newAgentTasksCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "tasks",
		Short:        cli.T("列出 Agent 任务", "list agent tasks"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			status, _ := cmd.Flags().GetString("status")
			tasks, err := agentview.ListTasks(agentview.ResolveDir(dir), status)
			if err != nil {
				return &cli.CLIError{Command: "agent.tasks", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.tasks", map[string]any{"tasks": tasks}, nil)
			}
			if len(tasks) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(no tasks)")
				return nil
			}
			for _, t := range tasks {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", t.TaskID, t.Status, t.Type)
			}
			return nil
		},
	}
	c.Flags().String("status", "", cli.T("按状态过滤", "filter by status"))
	return c
}

func newAgentTaskCmd() *cobra.Command {
	get := &cobra.Command{
		Use:          "get <task-id>",
		Short:        cli.T("查看一条 Agent 任务", "show one agent task"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			task, err := agentview.GetTask(agentview.ResolveDir(dir), args[0])
			if err != nil {
				code := cli.CodeInternal
				if errors.Is(err, agentview.ErrNotFound) {
					code = cli.CodeNotFound
				}
				return &cli.CLIError{Command: "agent.task.get", Code: code, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.task.get", task, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", task.TaskID, task.Status, task.Classification)
			if a := task.Analysis; a != nil {
				w := cmd.OutOrStdout()
				fmt.Fprintf(w, "AI 辅助分析（仅供参考）  %s\n", a.Status)
				if a.Status == "success" {
					fmt.Fprintf(w, "可能原因  %s\n缺失证据  %s\n排查建议  %s\n", strings.Join(a.PossibleCauses, "、"), strings.Join(a.MissingEvidence, "、"), strings.Join(a.Checks, "、"))
				}
			}
			return nil
		},
	}
	root := &cobra.Command{
		Use:          "task",
		Short:        cli.T("查看 Agent 任务", "show an agent task"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.AddCommand(get)
	return root
}

func newAgentApprovalsCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "approvals",
		Short:        cli.T("列出待审批、执行中和待复核计划", "list pending, executing and unverified plans"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			items, err := agentview.ListApprovals(agentview.ResolveDir(dir))
			if err != nil {
				return &cli.CLIError{Command: "agent.approvals", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.approvals", map[string]any{"approvals": items}, nil)
			}
			if len(items) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(no approvals)")
				return nil
			}
			for _, a := range items {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", a.PlanID, a.Status, strings.TrimSpace(a.Steps+" "+a.Reason))
			}
			return nil
		},
	}
}

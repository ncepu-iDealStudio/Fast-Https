package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"github.com/spf13/cobra"
)

func newAgentReportsCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "reports",
		Short:        cli.T("生成与查询历史趋势分析报告", "create and query historical trend analysis reports"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.AddCommand(newAgentReportsListCmd(), newAgentReportsGetCmd(), newAgentReportsCreateCmd())
	return root
}

func newAgentReportsListCmd() *cobra.Command {
	var limit int
	c := &cobra.Command{
		Use:          "list",
		Short:        cli.T("列出已生成的趋势分析报告", "list saved trend analysis reports"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			rows, err := agentview.ListReports(agentview.ResolveDir(dir), limit)
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(errors.New("--limit must be 1..200"))
			}
			if err != nil {
				return &cli.CLIError{Command: "agent.reports.list", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.reports.list", map[string]any{"reports": rows}, nil)
			}
			if len(rows) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(no reports)")
				return nil
			}
			for _, r := range rows {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\n", r.ReportID, r.CreatedAt, r.Granularity, r.Classification, r.ModelStatus)
			}
			return nil
		},
	}
	c.Flags().IntVar(&limit, "limit", 20, cli.T("返回条数，1 到 200", "result limit, 1 to 200"))
	return c
}

func newAgentReportsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "get <report-id>",
		Short:        cli.T("查看指定历史趋势报告详情", "show one saved trend report"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			rep, err := agentview.GetReport(agentview.ResolveDir(dir), args[0])
			if err != nil {
				code := cli.CodeInternal
				if errors.Is(err, agentview.ErrNotFound) {
					code = cli.CodeNotFound
				}
				return &cli.CLIError{Command: "agent.reports.get", Code: code, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.reports.get", rep, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n%s\n", rep.ReportID, rep.RuleFindings.Classification, rep.ModelResult.Status, rep.RuleFindings.Summary)
			return nil
		},
	}
}

func newAgentReportsCreateCmd() *cobra.Command {
	var since, until, preset, baseline, site, incidentID, agentCfg, tz string
	var sections []string
	var preview, useModel bool
	c := &cobra.Command{
		Use:          "create",
		Short:        cli.T("基于本地历史指标生成可比较趋势报告（支持预览外发内容）", "compute and persist a comparable trend report (supports outbound preview)"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			start, end, err := resolveReportWindow(preset, since, until, time.Now().UTC())
			if err != nil {
				return cli.UsageError(err)
			}
			dir, _ := cmd.Flags().GetString("state-dir")
			stateDir := agentview.ResolveDir(dir)
			q := agentview.TrendReportQuery{
				Since:        start,
				Until:        end,
				BaselineMode: baseline,
				Site:         site,
				IncidentID:   incidentID,
				Sections:     sections,
				Timezone:     tz,
			}
			rep, err := agentview.ComputeTrendReport(stateDir, q)
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(errors.New("invalid report time range (max 30d) or baseline mode (auto|previous|last_week|none)"))
			}
			if err != nil {
				return &cli.CLIError{Command: "agent.reports.create", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if preview {
				// --preview 只返回本地统计与脱敏外发预览，不写库、不发起任何模型请求
				if cli.JSONMode(cmd) {
					return cli.EmitOK(cmd, "agent.reports.create", map[string]any{"preview": true, "report": rep}, nil)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "preview %s\t%s\tcomparable=%t\n", rep.OutboundPreview.RelativeWindow, rep.RuleFindings.Classification, rep.Comparable)
				return nil
			}
			// 幂等去重：相同请求直接复用已有报告，绝不重复发起模型请求
			if existing, ok, err := agentview.LookupExistingReport(stateDir, rep.RequestHash); err == nil && ok {
				if cli.JSONMode(cmd) {
					return cli.EmitOK(cmd, "agent.reports.create", map[string]any{"reused": true, "report": existing}, nil)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s (reused)\t%s\n", existing.ReportID, existing.RuleFindings.Summary)
				return nil
			}
			if useModel {
				agentview.EnrichReportWithModel(context.Background(), agentCfg, &rep)
			}
			saved, reused, err := agentview.SaveOrGetReport(stateDir, rep)
			if err != nil {
				return &cli.CLIError{Command: "agent.reports.create", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.reports.create", map[string]any{"reused": reused, "report": saved}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\tmodel=%s\n%s\n", saved.ReportID, saved.RuleFindings.Classification, saved.ModelResult.Status, saved.RuleFindings.Summary)
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&preset, "preset", "", cli.T("快捷时段：1h / 6h / today / 7d", "preset range: 1h, 6h, today, or 7d"))
	f.StringVar(&since, "since", "", cli.T("起始时间（RFC3339）", "start timestamp (RFC3339)"))
	f.StringVar(&until, "until", "", cli.T("结束时间（RFC3339）", "end timestamp (RFC3339)"))
	f.StringVar(&baseline, "baseline", "auto", cli.T("基准模式：auto / previous / last_week / none", "baseline mode: auto, previous, last_week, or none"))
	f.StringVar(&site, "site", "", cli.T("按站点键限定范围", "limit report to one site key"))
	f.StringVar(&incidentID, "incident-id", "", cli.T("关联事故编号（仅本机关联，不外发）", "linked incident ID (kept local only)"))
	f.StringSliceVar(&sections, "sections", nil, cli.T("包含板块：traffic,latency,errors,resources,incidents", "sections to include: traffic,latency,errors,resources,incidents"))
	f.StringVar(&tz, "timezone", "", cli.T("展示时区名称", "display timezone name"))
	f.StringVar(&agentCfg, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))
	f.BoolVar(&preview, "preview", false, cli.T("仅预览本地摘要与脱敏外发内容，不写库且不调用模型", "preview local summary and sanitized outbound payload without saving or calling any model"))
	f.BoolVar(&useModel, "use-model", false, cli.T("允许将脱敏摘要发送至已配置模型生成补充说明", "optionally call configured model with sanitized summary"))
	return c
}

func resolveReportWindow(preset, since, until string, now time.Time) (time.Time, time.Time, error) {
	if since != "" || until != "" {
		var s, e time.Time
		var err error
		if until == "" {
			e = now
		} else {
			e, err = time.Parse(time.RFC3339Nano, until)
			if err != nil {
				return time.Time{}, time.Time{}, err
			}
		}
		if since == "" {
			s = e.Add(-time.Hour)
		} else {
			s, err = time.Parse(time.RFC3339Nano, since)
			if err != nil {
				return time.Time{}, time.Time{}, err
			}
		}
		return s, e, nil
	}
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "", "1h":
		return now.Add(-time.Hour), now, nil
	case "6h":
		return now.Add(-6 * time.Hour), now, nil
	case "today":
		y, m, d := now.Date()
		start := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
		if !start.Before(now) {
			start = now.Add(-time.Minute)
		}
		return start, now, nil
	case "7d":
		return now.Add(-7 * 24 * time.Hour), now, nil
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("unknown preset %q (use 1h, 6h, today, or 7d)", preset)
	}
}

func newAgentModelCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "model",
		Short:        cli.T("查看模型连接状态与执行无业务内容连通测试", "inspect model settings and run non-business connectivity test"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	var cfgPath string
	statusCmd := &cobra.Command{
		Use:          "status",
		Short:        cli.T("只读查看模型端点、凭据来源与隐私开关（不暴露密钥）", "inspect configured model endpoints, credential sources, and privacy switches"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := agentview.ReadModelSettings(cfgPath)
			if err != nil {
				return &cli.CLIError{Command: "agent.model.status", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.model.status", view, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "source=%s  disabled=%t  analysis=%t  local=%s  external=%s\n",
				view.ConfigSource, view.ModelDisabled, view.ModelAnalysis, view.LocalURL, view.ExternalURL)
			return nil
		},
	}
	statusCmd.Flags().StringVar(&cfgPath, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))

	var testCfg, target string
	var yes bool
	testCmd := &cobra.Command{
		Use:          "test",
		Short:        cli.T("用固定无业务内容样例测试模型连接", "test model connectivity with a fixed zero-business-data ping"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if target != "local" && target != "external" {
				return cli.UsageError(errors.New("--target must be local or external"))
			}
			if target == "external" && !yes {
				return cli.UsageError(errors.New("--yes is required before sending a connectivity ping to external model"))
			}
			res, err := agentview.TestModelConnection(context.Background(), testCfg, target)
			if err != nil {
				return &cli.CLIError{Command: "agent.model.test", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.model.test", res, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\tok=%t\tlatency=%dms\t%s\n", res.Target, res.OK, res.LatencyMS, res.Error)
			return nil
		},
	}
	testCmd.Flags().StringVar(&testCfg, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))
	testCmd.Flags().StringVar(&target, "target", "local", cli.T("测试目标：local 或 external", "target endpoint: local or external"))
	testCmd.Flags().BoolVar(&yes, "yes", false, cli.T("确认向外部模型发送连通测试", "confirm sending connectivity test to external model"))

	root.AddCommand(statusCmd, testCmd)
	return root
}

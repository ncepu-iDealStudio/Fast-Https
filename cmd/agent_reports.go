package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
		Short:        cli.T("查看、配置并测试多协议模型供应商", "inspect, configure, and test multi-protocol model providers"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	var cfgPath string
	statusCmd := &cobra.Command{
		Use:          "status",
		Short:        cli.T("只读查看模型端点、协议、凭据来源与隐私开关（不暴露密钥）", "inspect configured model endpoints, protocols, credential sources, and privacy switches"),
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
			fmt.Fprintf(cmd.OutOrStdout(), "source=%s  disabled=%t  analysis=%t  local=%s(%s)  external=%s(%s)\n",
				view.ConfigSource, view.ModelDisabled, view.ModelAnalysis, view.LocalURL, view.LocalProtocol, view.ExternalURL, view.ExternalProtocol)
			return nil
		},
	}
	statusCmd.Flags().StringVar(&cfgPath, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))

	var testCfg, target, testProto, testURL, testModel string
	var yes, testStdin bool
	testCmd := &cobra.Command{
		Use:          "test",
		Short:        cli.T("用固定无业务内容样例测试模型连接（支持已保存或 --stdin 临时配置）", "test model connectivity with a fixed zero-business-data ping"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			in := agentview.ModelEndpointInput{
				Target:   target,
				Protocol: testProto,
				URL:      testURL,
				Model:    testModel,
				KeyMode:  "keep",
			}
			if testStdin {
				raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
				if err != nil {
					return cli.UsageError(err)
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return cli.UsageError(fmt.Errorf("invalid stdin JSON: %w", err))
				}
			}
			if in.Target == "" {
				in.Target = "local"
			}
			if in.Target != "local" && in.Target != "external" {
				return cli.UsageError(errors.New("--target must be local or external"))
			}
			if in.Target == "external" && !yes {
				return cli.UsageError(errors.New("--yes is required before sending a connectivity ping to external model"))
			}
			res, err := agentview.TestModelEndpoint(context.Background(), testCfg, in, !testStdin && testURL == "")
			if err != nil {
				return &cli.CLIError{Command: "agent.model.test", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.model.test", res, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\tok=%t\tlatency=%dms\t%s\n", res.Target, res.Protocol, res.OK, res.LatencyMS, res.Error)
			return nil
		},
	}
	testCmd.Flags().StringVar(&testCfg, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))
	testCmd.Flags().StringVar(&target, "target", "local", cli.T("测试目标：local 或 external", "target endpoint: local or external"))
	testCmd.Flags().StringVar(&testProto, "protocol", "", cli.T("可选覆盖协议：openai / openai_responses / anthropic / gemini", "optional protocol override"))
	testCmd.Flags().StringVar(&testURL, "url", "", cli.T("可选临时 Base URL", "optional temporary base URL"))
	testCmd.Flags().StringVar(&testModel, "model", "", cli.T("可选临时模型 ID", "optional temporary model ID"))
	testCmd.Flags().BoolVar(&testStdin, "stdin", false, cli.T("从标准输入读取临时端点 JSON（含 api_key，避免进入进程参数）", "read temporary endpoint JSON from stdin"))
	testCmd.Flags().BoolVar(&yes, "yes", false, cli.T("确认向外部模型发送连通测试", "confirm sending connectivity test to external model"))

	var fetchCfg, fetchTarget, fetchProto, fetchURL string
	var fetchStdin bool
	fetchCmd := &cobra.Command{
		Use:          "fetch",
		Short:        cli.T("从供应商接口拉取可用模型 ID 列表", "fetch available model IDs from provider"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			in := agentview.ModelEndpointInput{
				Target:   fetchTarget,
				Protocol: fetchProto,
				URL:      fetchURL,
				KeyMode:  "keep",
			}
			if fetchStdin {
				raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
				if err != nil {
					return cli.UsageError(err)
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return cli.UsageError(fmt.Errorf("invalid stdin JSON: %w", err))
				}
			}
			res, err := agentview.FetchModels(context.Background(), fetchCfg, in)
			if err != nil {
				return &cli.CLIError{Command: "agent.model.fetch", Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.model.fetch", res, nil)
			}
			for _, id := range res.Models {
				fmt.Fprintln(cmd.OutOrStdout(), id)
			}
			return nil
		},
	}
	fetchCmd.Flags().StringVar(&fetchCfg, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))
	fetchCmd.Flags().StringVar(&fetchTarget, "target", "local", cli.T("复用已存密钥的目标槽位：local 或 external", "slot whose saved key may be reused"))
	fetchCmd.Flags().StringVar(&fetchProto, "protocol", "", cli.T("协议：openai / openai_responses / anthropic / gemini", "protocol"))
	fetchCmd.Flags().StringVar(&fetchURL, "url", "", cli.T("供应商 Base URL", "provider base URL"))
	fetchCmd.Flags().BoolVar(&fetchStdin, "stdin", false, cli.T("从标准输入读取临时端点 JSON", "read endpoint JSON from stdin"))

	var detectCfg, detectTarget, detectURL string
	var detectStdin bool
	detectCmd := &cobra.Command{
		Use:          "detect",
		Short:        cli.T("自动检测供应商 Base URL 支持的模型协议", "detect compatible protocol for a provider base URL"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			in := agentview.ModelEndpointInput{Target: detectTarget, URL: detectURL, KeyMode: "keep"}
			if detectStdin {
				raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
				if err != nil {
					return cli.UsageError(err)
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return cli.UsageError(fmt.Errorf("invalid stdin JSON: %w", err))
				}
			}
			res, err := agentview.DetectModelProtocol(context.Background(), detectCfg, in)
			if err != nil {
				return &cli.CLIError{Command: "agent.model.detect", Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.model.detect", res, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "detected=%t  protocol=%s  models=%d  %s\n", res.Detected, res.Protocol, len(res.Models), res.Error)
			return nil
		},
	}
	detectCmd.Flags().StringVar(&detectCfg, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))
	detectCmd.Flags().StringVar(&detectTarget, "target", "local", cli.T("槽位：local 或 external", "slot: local or external"))
	detectCmd.Flags().StringVar(&detectURL, "url", "", cli.T("供应商 Base URL", "provider base URL"))
	detectCmd.Flags().BoolVar(&detectStdin, "stdin", false, cli.T("从标准输入读取临时端点 JSON", "read endpoint JSON from stdin"))

	var saveCfg string
	var saveYes, saveStdin bool
	saveCmd := &cobra.Command{
		Use:          "save",
		Short:        cli.T("以 0600 权限原子保存模型配置到 agent.json（保留其他配置项）", "atomically save model settings to agent.json (0600, preserving other fields)"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !saveYes || !saveStdin {
				return cli.UsageError(errors.New("--yes and --stdin (JSON body) are required"))
			}
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
			if err != nil {
				return cli.UsageError(err)
			}
			var in agentview.ModelSaveInput
			if err := json.Unmarshal(raw, &in); err != nil {
				return cli.UsageError(fmt.Errorf("invalid stdin JSON: %w", err))
			}
			view, err := agentview.SaveModelSettings(saveCfg, in)
			if err != nil {
				return &cli.CLIError{Command: "agent.model.save", Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.model.save", view, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "saved %s (disabled=%t analysis=%t)\n", saveCfg, view.ModelDisabled, view.ModelAnalysis)
			return nil
		},
	}
	saveCmd.Flags().StringVar(&saveCfg, "agent-config", "agent.json", cli.T("Agent 配置文件路径", "path to agent.json"))
	saveCmd.Flags().BoolVar(&saveYes, "yes", false, cli.T("确认写入模型配置", "confirm saving model settings"))
	saveCmd.Flags().BoolVar(&saveStdin, "stdin", false, cli.T("从标准输入读取模型配置 JSON", "read model settings JSON from stdin"))

	root.AddCommand(statusCmd, testCmd, fetchCmd, detectCmd, saveCmd)
	return root
}

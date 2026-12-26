package cmd

import (
	"errors"
	"fmt"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"github.com/spf13/cobra"
)

func newAgentTuningCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "tuning", Short: cli.T("查看只读资源调节建议", "show read-only resource tuning advice"),
		Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, _ := c.Flags().GetString("state-dir")
			m, err := agentview.ReadMetrics(agentview.ResolveDir(dir))
			if err != nil {
				return &cli.CLIError{Command: "agent.tuning", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			result := agentview.Recommend(m)
			if cli.JSONMode(c) {
				return cli.EmitOK(c, "agent.tuning", result, nil)
			}
			w := c.OutOrStdout()
			fmt.Fprintf(w, "read-only  %s  %s\n", result.Status, result.Reason)
			if result.Generation != nil {
				fmt.Fprintf(w, "sample: %s  instance: %s  config generation: %d\n", result.At, result.Instance, *result.Generation)
			}
			if b := result.Baseline; b != nil {
				fmt.Fprintf(w, "window: %.2f s  QPS: %.2f", b.Seconds, b.QPS)
				if b.Completed != nil {
					fmt.Fprintf(w, "  completed: %d", *b.Completed)
				}
				if b.RateRejected != nil {
					fmt.Fprintf(w, "  rate rejected: %d", *b.RateRejected)
				}
				if b.P95 != nil {
					fmt.Fprintf(w, "  P95 <= %g ms", *b.P95)
				}
				if b.ErrorRatio != nil {
					fmt.Fprintf(w, "  5xx: %.2f%%", 100**b.ErrorRatio)
				}
				fmt.Fprintln(w)
			}
			if p := result.Proposal; p != nil {
				fmt.Fprintf(w, "%s  %s\n%d -> %d %s\n风险  %s\n撤销  %s\n", p.Target, p.Scope, p.Current, p.Proposed, p.Unit, p.Risk, p.Rollback)
			}
			return nil
		},
	}
	cmd.AddCommand(newTuningCompareCmd())
	return cmd
}

func newTuningCompareCmd() *cobra.Command {
	var until string
	var windows int
	cmd := &cobra.Command{Use: "compare", Short: cli.T("对比试验前后的连续窗口", "compare consecutive windows around a trial"), Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if windows < 3 || windows > 100 {
				return cli.UsageError(fmt.Errorf("windows must be 3-100"))
			}
			var end time.Time
			var err error
			if until != "" {
				end, err = time.Parse(time.RFC3339Nano, until)
				if err != nil {
					return cli.UsageError(err)
				}
			}
			dir, _ := c.Flags().GetString("state-dir")
			history, err := agentview.ReadMetricHistory(agentview.ResolveDir(dir), time.Time{}, end, windows*2+1)
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(err)
			}
			if err != nil {
				return &cli.CLIError{Command: "agent.tuning.compare", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			result := agentview.CompareTrial(history.Samples, windows)
			if cli.JSONMode(c) {
				return cli.EmitOK(c, "agent.tuning.compare", result, nil)
			}
			w := c.OutOrStdout()
			fmt.Fprintf(w, "%s  windows per side: %d\n", result.Status, windows)
			if result.Before != nil && result.After != nil {
				fmt.Fprintf(w, "instance: %s  excluded sample: %s\n", result.Instance, result.Transition.Format(time.RFC3339Nano))
				fmt.Fprintln(w, "window\tgeneration\tlimit\tcompleted/s\trejected/s\tmax P95(ms)\t5xx")
				for i, row := range []*agentview.TrialWindow{result.Before, result.After} {
					fmt.Fprintf(w, "%s\t%d\t%d\t%.2f\t%.2f\t%.2f\t%.2f%%\n", []string{"before", "after"}[i], row.Generation, row.RateLimit, row.Throughput, row.RejectedPerSecond, row.MaxP95, 100*row.ErrorRatio)
				}
			}
			return nil
		}}
	cmd.Flags().IntVar(&windows, "windows", 5, cli.T("前后各取多少个窗口（3–100）", "windows on each side (3–100)"))
	cmd.Flags().StringVar(&until, "until", "", cli.T("最后一条样本的时间上限（RFC3339）", "last sample cutoff (RFC3339)"))
	return cmd
}

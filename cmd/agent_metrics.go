package cmd

import (
	"fmt"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"github.com/spf13/cobra"
)

func newAgentMetricsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "metrics",
		Short:        cli.T("查看 Agent 最新运行指标和采样状态", "show the latest agent metrics and sample freshness"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			m, err := agentview.ReadMetrics(agentview.ResolveDir(dir))
			if err != nil {
				return &cli.CLIError{Command: "agent.metrics", Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				data := struct {
					agentview.Metrics
					Tuning agentview.Tuning `json:"tuning"`
				}{m, agentview.Recommend(m)}
				return cli.EmitOK(cmd, "agent.metrics", data, nil)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "agent: %s  monitor: %s  service: %s\n", m.AgentStatus, m.MonitorStatus, m.ServiceState)
			if m.SampledAt != "" {
				fmt.Fprintf(w, "sample: %s  collection: %s\n", m.SampledAt, m.Collection)
			}
			if d := m.Triage; d != nil {
				fmt.Fprintf(w, "triage: %s  action: %s\n%s。%s\n", d.Classification, d.Action, d.Reason, d.BlockedReason)
			}
			if p := m.Recovery; p != nil {
				mode := "automatic"
				if p.DryRun {
					mode = "dry-run"
				} else if p.Baseline {
					mode = "automatic, baseline verified"
				}
				fmt.Fprintf(w, "recovery (%s): %s  reason: %s  unit: %s\n", mode, p.Decision, p.Reason, p.Unit)
				if m := p.Manager; m.Available {
					if m.Scope == "windows" {
						fmt.Fprintf(w, "watchdog: %s/%s  pid: %d\n", m.Active, m.Sub, m.PID)
					} else {
						fmt.Fprintf(w, "systemd (%s): %s/%s  job: %t  pid: %d  restarts: %d  result: %s  exit: %d/%d\n",
							m.Scope, m.Active, m.Sub, m.Busy, m.PID, m.Restarts, m.Result, m.ExitCode, m.ExitStatus)
					}
				}
			}
			if p := m.Process; p != nil {
				fmt.Fprintf(w, "process: %s", p.State)
				if p.PID > 0 {
					fmt.Fprintf(w, "  pid: %d", p.PID)
				}
				if p.CPUCores != nil {
					fmt.Fprintf(w, "  cpu: %.3f cores", *p.CPUCores)
				}
				if p.MemoryBytes != nil {
					fmt.Fprintf(w, "  memory: %.2f MiB (%s)", float64(*p.MemoryBytes)/(1<<20), p.Source)
				}
				fmt.Fprintln(w)
			}
			printResources(w, m.Resources)
			if m.ServiceMetrics != nil {
				fmt.Fprintf(w, "requests: %d", *m.Requests.Total)
				if m.Connections != nil {
					fmt.Fprintf(w, "  connections: %d", m.Connections.Active)
				}
				fmt.Fprintln(w)
				if r := m.Rates; r != nil {
					fmt.Fprintf(w, "QPS: %.2f", r.QPS)
					if r.InBPS != nil && r.OutBPS != nil {
						fmt.Fprintf(w, "  in: %.2f B/s  out: %.2f B/s", *r.InBPS, *r.OutBPS)
					}
					if r.ErrorRatio != nil {
						fmt.Fprintf(w, "  5xx: %.2f%%", 100**r.ErrorRatio)
					}
					if r.Completed != nil {
						fmt.Fprintf(w, "  responses: %d", *r.Completed)
					}
					fmt.Fprintln(w)
					if h := r.Latency; h != nil && h.Samples > 0 && h.MaxFiniteMS > 0 {
						value := func(bound *float64) string {
							if bound == nil {
								return fmt.Sprintf("> %g ms", h.MaxFiniteMS)
							}
							return fmt.Sprintf("<= %g ms", *bound)
						}
						fmt.Fprintf(w, "latency (n=%d): P50 %s  P95 %s  P99 %s\n", h.Samples, value(h.P50), value(h.P95), value(h.P99))
					}
				}
			}
			return nil
		},
	}
	c.AddCommand(newMetricsHistoryCmd())
	return c
}

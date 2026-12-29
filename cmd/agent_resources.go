package cmd

import (
	"errors"
	"fmt"
	"io"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"github.com/spf13/cobra"
)

func printResources(w io.Writer, r agentview.Resources) {
	if s := r.System; s != nil {
		if s.CPURatio != nil {
			fmt.Fprintf(w, "system CPU: %.2f%%\n", 100**s.CPURatio)
		}
		show := func(label string, c agentview.Capacity) {
			if c.Available != nil && c.Total != nil && c.UsedRatio != nil {
				fmt.Fprintf(w, "%s: %.2f / %.2f GiB available (%.2f%% used)\n", label, float64(*c.Available)/(1<<30), float64(*c.Total)/(1<<30), 100**c.UsedRatio)
			}
		}
		if s.Memory != nil {
			show("system memory", *s.Memory)
		}
		for _, d := range s.Disks {
			show("disk "+d.Role, d.Capacity)
		}
	}
	if g := r.Go; g != nil {
		if g.Goroutines != nil {
			fmt.Fprintf(w, "goroutines: %d\n", *g.Goroutines)
		}
		if g.HeapInUseBytes != nil {
			fmt.Fprintf(w, "heap in use: %.2f MiB\n", float64(*g.HeapInUseBytes)/(1<<20))
		}
		if g.GCCount != nil && g.PauseNS != nil {
			fmt.Fprintf(w, "GC: %d cycles, %.2f ms paused (total)\n", *g.GCCount, float64(*g.PauseNS)/1e6)
		}
		if wdw := r.GC; wdw != nil && wdw.CyclesPerSecond != nil && wdw.PauseRatio != nil {
			fmt.Fprintf(w, "GC window: %.3f cycles/s, %.4f%% paused\n", *wdw.CyclesPerSecond, 100**wdw.PauseRatio)
		}
	} else if r.LastGo != "" {
		fmt.Fprintf(w, "Go runtime: unknown (last success %s)\n", r.LastGo)
	}
	if ov := r.Overload; ov != nil {
		fmt.Fprintf(w, "overload: %s", ov.State)
		if ov.Reason != "" {
			fmt.Fprintf(w, " (%s)", ov.Reason)
		}
		if ov.MemoryGrowth {
			fmt.Fprint(w, "  memory_growth=true")
		}
		if ov.DiskLow {
			fmt.Fprintf(w, "  disk_low=%s", ov.DiskRole)
		}
		fmt.Fprintln(w)
	}
}

func newMetricsHistoryCmd() *cobra.Command {
	var since, until, granularity, site string
	var limit int
	c := &cobra.Command{Use: "history", Short: cli.T("按时间范围查看资源与流量历史", "query resource and traffic history"), Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var start, end time.Time
			var err error
			if since != "" {
				start, err = time.Parse(time.RFC3339Nano, since)
				if err != nil {
					return cli.UsageError(err)
				}
			}
			if until != "" {
				end, err = time.Parse(time.RFC3339Nano, until)
				if err != nil {
					return cli.UsageError(err)
				}
			}
			dir, _ := cmd.Flags().GetString("state-dir")
			h, err := agentview.ReadMetricHistoryQuery(agentview.ResolveDir(dir), agentview.MetricHistoryQuery{
				Since:       start,
				Until:       end,
				Limit:       limit,
				Granularity: granularity,
				Site:        site,
			})
			if errors.Is(err, agentview.ErrFilter) {
				return cli.UsageError(fmt.Errorf("invalid time range, granularity (raw|1m|1h) or limit (1-1000)"))
			}
			if err != nil {
				return err
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "agent.metrics.history", h, nil)
			}
			w := cmd.OutOrStdout()
			if h.Site != "" {
				fmt.Fprintf(w, "site: %s  ", h.Site)
			}
			fmt.Fprintf(w, "granularity: %s  samples: %d  runtime: %d  process: %d  system: %d  gaps: %d  more: %t\n", h.Granularity, len(h.Samples), h.RuntimeSamples, h.ProcessSamples, h.SystemSamples, h.Gaps, h.HasMore)
			fmt.Fprintln(w, "time\tsegment\tinstance\truntime\tcores\tCPU%\tmemory%\tQPS\tP95(ms)")
			num := func(p *float64, scale float64) string {
				if p == nil {
					return "-"
				}
				return fmt.Sprintf("%.2f", scale**p)
			}
			for _, p := range h.Samples {
				if p.Gap {
					fmt.Fprintln(w, "--- gap ---")
				}
				fmt.Fprintf(w, "%s\t%d\t%s\t%t\t%s\t%s\t%s\t%s\t%s\n", p.At.Format(time.RFC3339Nano), p.Segment, p.Instance, p.RuntimeOK, num(p.CPU, 1), num(p.HostCPU, 100), num(p.HostMemory, 100), num(p.QPS, 1), num(p.P95MS, 1))
			}
			return nil
		}}
	f := c.Flags()
	f.StringVar(&since, "since", "", cli.T("起始时间（RFC3339）", "start timestamp (RFC3339)"))
	f.StringVar(&until, "until", "", cli.T("结束时间（RFC3339）", "end timestamp (RFC3339)"))
	f.IntVar(&limit, "limit", 100, cli.T("最新样本条数（1-1000）", "most recent samples (1-1000)"))
	f.StringVar(&granularity, "granularity", "raw", cli.T("聚合粒度：raw / 1m / 1h", "granularity: raw, 1m, or 1h"))
	f.StringVar(&site, "site", "", cli.T("按站点键筛选（如 api.example.com:443）", "filter by site key (e.g. api.example.com:443)"))
	return c
}

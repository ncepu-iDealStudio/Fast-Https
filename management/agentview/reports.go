package agentview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// TrendReportQuery 定义一次可比较趋势报告的查询条件。
type TrendReportQuery struct {
	Since        time.Time
	Until        time.Time
	BaselineMode string   // "auto" | "previous" | "last_week" | "none"
	Site         string   // 可选站点键
	IncidentID   string   // 可选关联事故编号（仅本机关联，不发往模型）
	Sections     []string // 可选：traffic, latency, errors, resources, incidents
	Timezone     string
}

// PeriodStats 是单个时间窗内的本地确定性统计，不依赖任何模型。
type PeriodStats struct {
	Since            time.Time `json:"since"`
	Until            time.Time `json:"until"`
	Samples          int       `json:"samples"`
	RuntimeSamples   int       `json:"runtime_samples"`
	Gaps             int       `json:"gaps"`
	InstanceSwitches int       `json:"instance_switches"`
	CoverageRatio    float64   `json:"coverage_ratio"`
	QPSMean          *float64  `json:"qps_mean,omitempty"`
	QPSPeak          *float64  `json:"qps_peak,omitempty"`
	P95MaxMS         *float64  `json:"p95_max_ms,omitempty"`
	ErrorRatio       *float64  `json:"http_5xx_ratio,omitempty"`
	InBPSMean        *float64  `json:"in_bytes_per_second_mean,omitempty"`
	OutBPSMean       *float64  `json:"out_bytes_per_second_mean,omitempty"`
	HostCPUMean      *float64  `json:"host_cpu_mean,omitempty"`
	HostMemMean      *float64  `json:"host_mem_mean,omitempty"`
	ProcCPUMean      *float64  `json:"proc_cpu_mean,omitempty"`
	ProcRSSMax       *uint64   `json:"proc_rss_max,omitempty"`
}

// PeriodDeltas 展示当前时段与可比基准的差值。
type PeriodDeltas struct {
	QPSDeltaRatio    *float64 `json:"qps_delta_ratio,omitempty"`
	P95DeltaMS       *float64 `json:"p95_delta_ms,omitempty"`
	ErrorDeltaPoints *float64 `json:"error_delta_points,omitempty"`
	CPUDeltaPoints   *float64 `json:"cpu_delta_points,omitempty"`
}

// TrendRuleFindings 是纯本地规则产出的确定性诊断事实。
type TrendRuleFindings struct {
	Classification  string   `json:"classification"`
	OnsetAt         string   `json:"onset_at,omitempty"`
	Summary         string   `json:"summary"`
	Reasons         []string `json:"reasons"`
	MissingEvidence []string `json:"missing_evidence"`
	Checks          []string `json:"checks"`
}

// OutboundPreview 展示实际将发往模型的脱敏白名单内容，供 9D.7 手动预览与移除字段。
// PseudonymMap 仅保存在本机，绝不放入 Payload。
type OutboundPreview struct {
	RelativeWindow   string            `json:"relative_window"`
	SiteAlias        string            `json:"site_alias,omitempty"`
	IncludedSections []string          `json:"included_sections"`
	PseudonymMap     map[string]string `json:"pseudonym_map,omitempty"`
	Payload          map[string]any    `json:"payload"`
}

// TrendModelResult 保存可选模型分析的受校验结果与规则分歧提示。
type TrendModelResult struct {
	Status          string   `json:"status"` // "disabled" | "not_configured" | "success" | "invalid" | "error" | "timeout"
	Provider        string   `json:"provider,omitempty"`
	Model           string   `json:"model,omitempty"`
	PossibleCauses  []string `json:"possible_causes,omitempty"`
	MissingEvidence []string `json:"missing_evidence,omitempty"`
	Checks          []string `json:"checks,omitempty"`
	Divergence      string   `json:"divergence,omitempty"`
}

// TrendReport 是 9D.3–9D.7 的完整报告视图，可离线独立复算，也可持久化查询。
type TrendReport struct {
	ReportID           string            `json:"report_id"`
	RequestHash        string            `json:"request_hash"`
	CreatedAt          string            `json:"created_at"`
	Status             string            `json:"status"` // "ready"
	Granularity        string            `json:"granularity"`
	Site               string            `json:"site,omitempty"`
	IncidentID         string            `json:"incident_id,omitempty"`
	Timezone           string            `json:"timezone,omitempty"`
	BaselineMode       string            `json:"baseline_mode"`
	Comparable         bool              `json:"comparable"`
	IncomparableReason string            `json:"incomparable_reason,omitempty"`
	Current            PeriodStats       `json:"current"`
	Baseline           *PeriodStats      `json:"baseline,omitempty"`
	Deltas             *PeriodDeltas     `json:"deltas,omitempty"`
	RuleFindings       TrendRuleFindings `json:"rule_findings"`
	ModelResult        TrendModelResult  `json:"model_result"`
	OutboundPreview    OutboundPreview   `json:"outbound_preview"`
}

// ReportSummary 用于列表展示与重开界面后的快速检索。
type ReportSummary struct {
	ReportID       string `json:"report_id"`
	CreatedAt      string `json:"created_at"`
	SinceAt        string `json:"since_at"`
	UntilAt        string `json:"until_at"`
	Granularity    string `json:"granularity"`
	Site           string `json:"site,omitempty"`
	IncidentID     string `json:"incident_id,omitempty"`
	Status         string `json:"status"`
	ModelStatus    string `json:"model_status"`
	Classification string `json:"classification,omitempty"`
}

var defaultTrendSections = []string{"traffic", "latency", "errors", "resources", "incidents"}

func normalizeTrendSections(in []string, isSite bool) []string {
	allowed := map[string]bool{
		"traffic": true, "latency": true, "errors": true, "resources": true, "incidents": true,
	}
	if len(in) == 0 {
		in = defaultTrendSections
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if !allowed[k] || seen[k] {
			continue
		}
		// 单站点报告禁止把整机/进程资源归因到该站点
		if isSite && k == "resources" {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func trendGranularityForSpan(span time.Duration) string {
	switch {
	case span <= 6*time.Hour:
		return "raw"
	case span <= 7*24*time.Hour:
		return "1m"
	default:
		return "1h"
	}
}

// ComputeTrendReport 基于 metrics.db 在本机独立计算可比较趋势摘要、规则结论与脱敏外发预览。
func ComputeTrendReport(dir string, q TrendReportQuery) (TrendReport, error) {
	if q.Since.IsZero() || q.Until.IsZero() || !q.Since.Before(q.Until) {
		return TrendReport{}, ErrFilter
	}
	span := q.Until.Sub(q.Since)
	if span > 30*24*time.Hour {
		return TrendReport{}, ErrFilter
	}
	mode := strings.ToLower(strings.TrimSpace(q.BaselineMode))
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "previous" && mode != "last_week" && mode != "none" {
		return TrendReport{}, ErrFilter
	}

	gran := trendGranularityForSpan(span)
	site := strings.TrimSpace(q.Site)
	sections := normalizeTrendSections(q.Sections, site != "")

	curHist, err := readFullHistoryWindow(dir, q.Since, q.Until, gran, site)
	if err != nil {
		return TrendReport{}, err
	}
	curStats, onset := summarizeHistoryWindow(curHist, q.Since, q.Until, gran, site != "")

	rep := TrendReport{
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		Status:       "ready",
		Granularity:  gran,
		Site:         site,
		IncidentID:   strings.TrimSpace(q.IncidentID),
		Timezone:     strings.TrimSpace(q.Timezone),
		BaselineMode: mode,
		Current:      curStats,
		ModelResult:  TrendModelResult{Status: "disabled"},
	}

	// 计算基准时段：相同长度、同类业务日（上周同期）或相邻前一时段。
	if mode == "none" {
		rep.Comparable = false
		rep.IncomparableReason = "已关闭基线对比，仅展示单期事实"
	} else {
		var baseStats *PeriodStats
		usedMode := mode
		tryRange := func(bs, be time.Time) (*PeriodStats, error) {
			bh, err := readFullHistoryWindow(dir, bs, be, gran, site)
			if err != nil {
				return nil, err
			}
			st, _ := summarizeHistoryWindow(bh, bs, be, gran, site != "")
			return &st, nil
		}
		if mode == "last_week" || mode == "auto" {
			st, err := tryRange(q.Since.Add(-7*24*time.Hour), q.Until.Add(-7*24*time.Hour))
			if err != nil {
				return TrendReport{}, err
			}
			if st.Samples >= 3 && st.CoverageRatio >= 0.25 {
				baseStats = st
				usedMode = "last_week"
			} else if mode == "last_week" {
				baseStats = st
			}
		}
		if baseStats == nil && (mode == "previous" || mode == "auto") {
			st, err := tryRange(q.Since.Add(-span), q.Since)
			if err != nil {
				return TrendReport{}, err
			}
			baseStats = st
			usedMode = "previous"
		}
		rep.BaselineMode = usedMode
		rep.Baseline = baseStats
		switch {
		case curStats.Samples < 3 || curStats.CoverageRatio < 0.25:
			rep.Comparable = false
			rep.IncomparableReason = "当前时段样本覆盖不足，仅展示单期事实"
		case baseStats == nil || baseStats.Samples < 3 || baseStats.CoverageRatio < 0.25:
			rep.Comparable = false
			rep.IncomparableReason = "对照基准时段缺少足够历史样本，无法建立可比基准"
		default:
			rep.Comparable = true
			rep.Deltas = computeDeltas(curStats, *baseStats)
		}
	}

	rep.RuleFindings = buildRuleFindings(rep, onset)
	rep.OutboundPreview = buildOutboundPreview(rep, sections)
	rep.RequestHash = hashTrendRequest(q, gran, sections)
	rep.ReportID = "rep_" + rep.RequestHash[:16]
	return rep, nil
}

func readFullHistoryWindow(dir string, since, until time.Time, gran, site string) (MetricHistory, error) {
	// 最多分页读取 4000 条样本，保证本地计算快速有界
	cursor := until
	seen := map[int64]HistorySample{}
	var agg MetricHistory
	agg.Granularity = gran
	agg.Site = site
	for page := 0; page < 4; page++ {
		h, err := ReadMetricHistoryQuery(dir, MetricHistoryQuery{
			Since:       since,
			Until:       cursor,
			Limit:       1000,
			Granularity: gran,
			Site:        site,
		})
		if err != nil {
			return MetricHistory{}, err
		}
		if page == 0 {
			agg.EarliestAt = h.EarliestAt
			agg.LatestAt = h.LatestAt
		}
		added := 0
		for _, s := range h.Samples {
			ns := s.At.UnixNano()
			if _, ok := seen[ns]; !ok {
				seen[ns] = s
				added++
			}
		}
		if !h.HasMore || len(h.Samples) == 0 || added == 0 {
			break
		}
		next := h.Samples[0].At
		if !next.Before(cursor) {
			break
		}
		cursor = next
	}
	keys := make([]int64, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	agg.Samples = make([]HistorySample, 0, len(keys))
	for _, k := range keys {
		agg.Samples = append(agg.Samples, seen[k])
	}
	return agg, nil
}

func summarizeHistoryWindow(h MetricHistory, since, until time.Time, gran string, isSite bool) (PeriodStats, string) {
	st := PeriodStats{
		Since:   since.UTC(),
		Until:   until.UTC(),
		Samples: len(h.Samples),
	}
	if len(h.Samples) == 0 {
		return st, ""
	}
	var (
		qpsSum, qpsPeak, errSum, inSum, outSum, cpuSum, memSum, pcpuSum float64
		qpsN, errN, inN, outN, cpuN, memN, pcpuN                        int
		p95Max                                                          *float64
		rssMax                                                          *uint64
		lastInst                                                        string
		onsetAt                                                         string
		totalIntervalMS                                                 int64
	)
	for i, s := range h.Samples {
		if s.RuntimeOK {
			st.RuntimeSamples++
		}
		if s.Gap {
			st.Gaps++
		}
		if s.Instance != "" {
			if lastInst != "" && s.Instance != lastInst {
				st.InstanceSwitches++
			}
			lastInst = s.Instance
		}
		if s.Interval > 0 {
			totalIntervalMS += s.Interval
		}
		anomalous := false
		if s.RuntimeOK {
			if s.QPS != nil {
				qpsSum += *s.QPS
				if *s.QPS > qpsPeak {
					qpsPeak = *s.QPS
				}
				qpsN++
			}
			if s.P95MS != nil {
				if p95Max == nil || *s.P95MS > *p95Max {
					v := *s.P95MS
					p95Max = &v
				}
				if *s.P95MS >= 500 {
					anomalous = true
				}
			}
			if s.ErrorRatio != nil {
				errSum += *s.ErrorRatio
				errN++
				if *s.ErrorRatio >= 0.05 {
					anomalous = true
				}
			}
			if s.InBPS != nil {
				inSum += *s.InBPS
				inN++
			}
			if s.OutBPS != nil {
				outSum += *s.OutBPS
				outN++
			}
		}
		if !isSite {
			if s.HostCPU != nil {
				cpuSum += *s.HostCPU
				cpuN++
				if *s.HostCPU >= 0.85 {
					anomalous = true
				}
			}
			if s.HostMemory != nil {
				memSum += *s.HostMemory
				memN++
			}
			if s.CPU != nil {
				pcpuSum += *s.CPU
				pcpuN++
			}
			if s.RSS != nil && (rssMax == nil || *s.RSS > *rssMax) {
				v := *s.RSS
				rssMax = &v
			}
		}
		if anomalous && onsetAt == "" && i >= 0 {
			onsetAt = s.At.UTC().Format(time.RFC3339)
		}
	}
	if qpsN > 0 {
		m := round4(qpsSum / float64(qpsN))
		p := round4(qpsPeak)
		st.QPSMean = &m
		st.QPSPeak = &p
	}
	st.P95MaxMS = p95Max
	if errN > 0 {
		v := round4(errSum / float64(errN))
		st.ErrorRatio = &v
	}
	if inN > 0 {
		v := round4(inSum / float64(inN))
		st.InBPSMean = &v
	}
	if outN > 0 {
		v := round4(outSum / float64(outN))
		st.OutBPSMean = &v
	}
	if cpuN > 0 {
		v := round4(cpuSum / float64(cpuN))
		st.HostCPUMean = &v
	}
	if memN > 0 {
		v := round4(memSum / float64(memN))
		st.HostMemMean = &v
	}
	if pcpuN > 0 {
		v := round4(pcpuSum / float64(pcpuN))
		st.ProcCPUMean = &v
	}
	st.ProcRSSMax = rssMax

	// 计算样本覆盖率（按实际间隔估算应有样本数，封顶 1.0）
	expectedStep := 5 * time.Second
	if gran == "1m" {
		expectedStep = time.Minute
	} else if gran == "1h" {
		expectedStep = time.Hour
	} else if totalIntervalMS > 0 {
		expectedStep = time.Duration(totalIntervalMS/int64(len(h.Samples))) * time.Millisecond
		if expectedStep < time.Second {
			expectedStep = time.Second
		}
	}
	expected := float64(until.Sub(since)) / float64(expectedStep)
	if expected < 1 {
		expected = 1
	}
	cov := float64(len(h.Samples)) / expected
	if cov > 1 {
		cov = 1
	}
	st.CoverageRatio = round4(cov)
	return st, onsetAt
}

func computeDeltas(cur, base PeriodStats) *PeriodDeltas {
	d := &PeriodDeltas{}
	if cur.QPSMean != nil && base.QPSMean != nil && *base.QPSMean > 0 {
		v := round4((*cur.QPSMean - *base.QPSMean) / *base.QPSMean)
		d.QPSDeltaRatio = &v
	}
	if cur.P95MaxMS != nil && base.P95MaxMS != nil {
		v := round4(*cur.P95MaxMS - *base.P95MaxMS)
		d.P95DeltaMS = &v
	}
	if cur.ErrorRatio != nil && base.ErrorRatio != nil {
		v := round4(*cur.ErrorRatio - *base.ErrorRatio)
		d.ErrorDeltaPoints = &v
	}
	if cur.HostCPUMean != nil && base.HostCPUMean != nil {
		v := round4(*cur.HostCPUMean - *base.HostCPUMean)
		d.CPUDeltaPoints = &v
	}
	return d
}

func buildRuleFindings(rep TrendReport, onset string) TrendRuleFindings {
	f := TrendRuleFindings{
		Classification:  "normal",
		OnsetAt:         onset,
		Reasons:         []string{},
		MissingEvidence: []string{},
		Checks:          []string{},
	}
	cur := rep.Current
	if cur.Samples < 3 || cur.CoverageRatio < 0.25 {
		f.Classification = "coverage_gap"
		f.Summary = fmt.Sprintf("选定时段有效样本不足（%d 条，覆盖率 %.0f%%），暂无法可靠归因。", cur.Samples, cur.CoverageRatio*100)
		f.Reasons = append(f.Reasons, "历史样本不足或存在长时段未采集")
		f.MissingEvidence = append(f.MissingEvidence, "连续完整的历史采样数据")
		f.Checks = append(f.Checks, "确认 Monitor 与 Agent 处于运行状态并检查状态卷剩余空间")
		return f
	}
	highCPU := cur.HostCPUMean != nil && *cur.HostCPUMean >= 0.85
	highLat := cur.P95MaxMS != nil && *cur.P95MaxMS >= 500
	high5xx := cur.ErrorRatio != nil && *cur.ErrorRatio >= 0.05

	switch {
	case highCPU && (highLat || high5xx):
		f.Classification = "sustained_overload"
		f.Summary = "选定时段主机资源压力与业务延迟/错误率同步升高，存在持续过载特征。"
		f.Reasons = append(f.Reasons, fmt.Sprintf("平均主机 CPU %.1f%%", *cur.HostCPUMean*100))
		if highLat {
			f.Reasons = append(f.Reasons, fmt.Sprintf("峰值 P95 达到 %.0f ms", *cur.P95MaxMS))
		}
		if high5xx {
			f.Reasons = append(f.Reasons, fmt.Sprintf("平均 5xx 占比 %.2f%%", *cur.ErrorRatio*100))
		}
		f.Checks = append(f.Checks, "按多站点排行定位流量突增或慢请求来源", "核对上游健康状态并评估是否需要受控限流")
	case high5xx:
		f.Classification = "upstream_5xx_spike"
		f.Summary = fmt.Sprintf("选定时段 5xx 比例偏高（均值 %.2f%%），需排查上游或应用错误。", *cur.ErrorRatio*100)
		f.Reasons = append(f.Reasons, fmt.Sprintf("窗口 5xx 比例 %.2f%% 超过 5%% 阈值", *cur.ErrorRatio*100))
		f.Checks = append(f.Checks, "查看对应时段的访问日志与错误日志", "对照被动真实请求与主动健康探测三类证据")
	case highLat:
		f.Classification = "latency_elevated"
		f.Summary = fmt.Sprintf("选定时段 P95 耗时偏高（峰值 %.0f ms），主机 CPU 未显著饱和。", *cur.P95MaxMS)
		f.Reasons = append(f.Reasons, fmt.Sprintf("峰值 P95 耗时 %.0f ms", *cur.P95MaxMS))
		f.Checks = append(f.Checks, "排查上游响应耗时与慢查询", "检查缓存命中率与上游连接复用情况")
	case highCPU:
		if cur.QPSMean != nil && *cur.QPSMean >= 100 {
			f.Classification = "healthy_high_throughput"
			f.Summary = "选定时段处于高吞吐运行，但延迟与 5xx 均保持稳定。"
		} else {
			f.Classification = "host_busy_sites_healthy"
			f.Summary = "主机 CPU 偏高，但业务延迟与错误率正常，不能将整机 CPU 归因到单一站点。"
			f.MissingEvidence = append(f.MissingEvidence, "同主机其他进程的 CPU 占用明细")
		}
		f.Reasons = append(f.Reasons, fmt.Sprintf("平均主机 CPU %.1f%%，未伴随 5xx 或高延迟", *cur.HostCPUMean*100))
		f.Checks = append(f.Checks, "继续观察资源余量与 GC 暂停占比，无需立即干预")
	default:
		f.Summary = "选定时段流量、耗时与错误率整体平稳，未发现显著异常。"
		f.Reasons = append(f.Reasons, fmt.Sprintf("样本 %d 条（覆盖率 %.0f%%），各项关键指标正常", cur.Samples, cur.CoverageRatio*100))
		f.Checks = append(f.Checks, "保持常规监控观察")
	}

	if cur.Gaps > 0 {
		f.MissingEvidence = append(f.MissingEvidence, fmt.Sprintf("时段内存在 %d 次采集中断", cur.Gaps))
	}
	if cur.InstanceSwitches > 0 {
		f.MissingEvidence = append(f.MissingEvidence, fmt.Sprintf("时段内发生 %d 次实例重启或切换", cur.InstanceSwitches))
	}
	if !rep.Comparable && rep.IncomparableReason != "" {
		f.MissingEvidence = append(f.MissingEvidence, rep.IncomparableReason)
	}
	return f
}

// buildOutboundPreview 构造严格脱敏的外发预览载荷：
// - 用相对时间段（如 T+0m..T+60m）替代绝对时间戳；
// - 用临时代号 site_1 替代真实站点域名/端口（映射仅留在本机 PseudonymMap）；
// - 不含真实 IP、路径、事故 ID、原始日志或凭据；
// - 按用户勾选的 sections 精确裁剪外发字段。
func buildOutboundPreview(rep TrendReport, sections []string) OutboundPreview {
	mins := int(math.Round(rep.Current.Until.Sub(rep.Current.Since).Minutes()))
	if mins < 1 {
		mins = 1
	}
	has := func(k string) bool {
		for _, s := range sections {
			if s == k {
				return true
			}
		}
		return false
	}
	var alias string
	var pmap map[string]string
	if rep.Site != "" {
		alias = "site_1"
		pmap = map[string]string{alias: rep.Site}
	}
	payload := map[string]any{
		"relative_window":   fmt.Sprintf("T+0m..T+%dm", mins),
		"granularity":       rep.Granularity,
		"samples":           rep.Current.Samples,
		"coverage_ratio":    rep.Current.CoverageRatio,
		"gaps":              rep.Current.Gaps,
		"instance_switches": rep.Current.InstanceSwitches,
		"comparable":        rep.Comparable,
		"rule_class":        rep.RuleFindings.Classification,
	}
	if alias != "" {
		payload["site_alias"] = alias
	}
	if has("traffic") {
		m := map[string]any{}
		if rep.Current.QPSMean != nil {
			m["qps_mean"] = *rep.Current.QPSMean
		}
		if rep.Current.QPSPeak != nil {
			m["qps_peak"] = *rep.Current.QPSPeak
		}
		if rep.Deltas != nil && rep.Deltas.QPSDeltaRatio != nil {
			m["qps_delta_ratio"] = *rep.Deltas.QPSDeltaRatio
		}
		payload["traffic"] = m
	}
	if has("latency") {
		m := map[string]any{}
		if rep.Current.P95MaxMS != nil {
			m["p95_max_ms"] = *rep.Current.P95MaxMS
		}
		if rep.Deltas != nil && rep.Deltas.P95DeltaMS != nil {
			m["p95_delta_ms"] = *rep.Deltas.P95DeltaMS
		}
		payload["latency"] = m
	}
	if has("errors") {
		m := map[string]any{}
		if rep.Current.ErrorRatio != nil {
			m["http_5xx_ratio"] = *rep.Current.ErrorRatio
		}
		if rep.Deltas != nil && rep.Deltas.ErrorDeltaPoints != nil {
			m["error_delta_points"] = *rep.Deltas.ErrorDeltaPoints
		}
		payload["errors"] = m
	}
	if has("resources") && rep.Site == "" {
		m := map[string]any{}
		if rep.Current.HostCPUMean != nil {
			m["host_cpu_mean"] = *rep.Current.HostCPUMean
		}
		if rep.Current.HostMemMean != nil {
			m["host_mem_mean"] = *rep.Current.HostMemMean
		}
		if rep.Deltas != nil && rep.Deltas.CPUDeltaPoints != nil {
			m["cpu_delta_points"] = *rep.Deltas.CPUDeltaPoints
		}
		payload["resources"] = m
	}
	if has("incidents") {
		payload["has_linked_incident"] = rep.IncidentID != ""
	}
	return OutboundPreview{
		RelativeWindow:   fmt.Sprintf("T+0m..T+%dm", mins),
		SiteAlias:        alias,
		IncludedSections: sections,
		PseudonymMap:     pmap,
		Payload:          payload,
	}
}

func hashTrendRequest(q TrendReportQuery, gran string, sections []string) string {
	raw, _ := json.Marshal(struct {
		Since    string   `json:"since"`
		Until    string   `json:"until"`
		Gran     string   `json:"gran"`
		Baseline string   `json:"baseline"`
		Site     string   `json:"site"`
		Incident string   `json:"incident"`
		Sections []string `json:"sections"`
	}{
		Since:    q.Since.UTC().Format(time.RFC3339),
		Until:    q.Until.UTC().Format(time.RFC3339),
		Gran:     gran,
		Baseline: strings.ToLower(strings.TrimSpace(q.BaselineMode)),
		Site:     strings.TrimSpace(q.Site),
		Incident: strings.TrimSpace(q.IncidentID),
		Sections: sections,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// SaveOrGetReport 幂等持久化报告：同一 request_hash 复用已有报告编号，避免重复调用模型。
func SaveOrGetReport(dir string, rep TrendReport) (TrendReport, bool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return TrendReport{}, false, err
	}
	dbPath := filepath.Join(dir, "agent.db")
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: filepath.ToSlash(dbPath)}).EscapedPath())
	if err != nil {
		return TrendReport{}, false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		return TrendReport{}, false, err
	}
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS agent_report (
  report_id TEXT PRIMARY KEY,
  request_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  since_at TEXT NOT NULL,
  until_at TEXT NOT NULL,
  granularity TEXT NOT NULL,
  site_key TEXT NOT NULL DEFAULT '',
  incident_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  model_status TEXT NOT NULL DEFAULT 'disabled',
  summary_json TEXT NOT NULL,
  model_json TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS agent_report_created_idx ON agent_report(created_at DESC);
`); err != nil {
		return TrendReport{}, false, err
	}

	// 检查幂等复查
	var existingRaw string
	err = db.QueryRow(`SELECT summary_json FROM agent_report WHERE request_hash=?`, rep.RequestHash).Scan(&existingRaw)
	if err == nil {
		var prev TrendReport
		if json.Unmarshal([]byte(existingRaw), &prev) == nil {
			return prev, true, nil
		}
	}

	body, err := json.Marshal(rep)
	if err != nil {
		return TrendReport{}, false, err
	}
	modelRaw, _ := json.Marshal(rep.ModelResult)
	_, err = db.Exec(`INSERT INTO agent_report(report_id,request_hash,created_at,since_at,until_at,granularity,site_key,incident_id,status,model_status,summary_json,model_json)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		rep.ReportID, rep.RequestHash, rep.CreatedAt,
		rep.Current.Since.UTC().Format(time.RFC3339), rep.Current.Until.UTC().Format(time.RFC3339),
		rep.Granularity, rep.Site, rep.IncidentID, rep.Status, rep.ModelResult.Status, string(body), string(modelRaw))
	if err != nil {
		// 并发同哈希写入时回读已有记录
		if err2 := db.QueryRow(`SELECT summary_json FROM agent_report WHERE request_hash=?`, rep.RequestHash).Scan(&existingRaw); err2 == nil {
			var prev TrendReport
			if json.Unmarshal([]byte(existingRaw), &prev) == nil {
				return prev, true, nil
			}
		}
		return TrendReport{}, false, err
	}
	return rep, false, nil
}

// LookupExistingReport 按请求哈希只读检查是否已有现成报告，用于避免重复发起模型调用。
func LookupExistingReport(dir, requestHash string) (TrendReport, bool, error) {
	db, err := openReadOnly(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return TrendReport{}, false, nil
		}
		return TrendReport{}, false, err
	}
	defer db.Close()
	if !hasTable(db, "agent_report") {
		return TrendReport{}, false, nil
	}
	var raw string
	err = db.QueryRow(`SELECT summary_json FROM agent_report WHERE request_hash=?`, requestHash).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return TrendReport{}, false, nil
	}
	if err != nil {
		return TrendReport{}, false, err
	}
	var rep TrendReport
	if err := json.Unmarshal([]byte(raw), &rep); err != nil {
		return TrendReport{}, false, err
	}
	return rep, true, nil
}

func ListReports(dir string, limit int) ([]ReportSummary, error) {
	out := []ReportSummary{}
	if limit < 1 || limit > 200 {
		return nil, ErrFilter
	}
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if !hasTable(db, "agent_report") {
		return out, nil
	}
	rows, err := db.Query(`SELECT report_id,created_at,since_at,until_at,granularity,site_key,incident_id,status,model_status,summary_json FROM agent_report ORDER BY created_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ReportSummary
		var raw string
		if err := rows.Scan(&r.ReportID, &r.CreatedAt, &r.SinceAt, &r.UntilAt, &r.Granularity, &r.Site, &r.IncidentID, &r.Status, &r.ModelStatus, &raw); err != nil {
			return nil, err
		}
		var doc struct {
			RuleFindings struct {
				Classification string `json:"classification"`
			} `json:"rule_findings"`
		}
		if json.Unmarshal([]byte(raw), &doc) == nil {
			r.Classification = doc.RuleFindings.Classification
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func GetReport(dir, id string) (TrendReport, error) {
	db, err := openReadOnly(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return TrendReport{}, ErrNotFound
		}
		return TrendReport{}, err
	}
	defer db.Close()
	if !hasTable(db, "agent_report") {
		return TrendReport{}, ErrNotFound
	}
	var raw string
	err = db.QueryRow(`SELECT summary_json FROM agent_report WHERE report_id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return TrendReport{}, ErrNotFound
	}
	if err != nil {
		return TrendReport{}, err
	}
	var rep TrendReport
	if err := json.Unmarshal([]byte(raw), &rep); err != nil {
		return TrendReport{}, err
	}
	return rep, nil
}

// ModelSettingsView 只读展示模型连接与隐私边界（绝不返回任何密钥原文）。
type ModelSettingsView struct {
	ConfigPath         string `json:"config_path,omitempty"`
	ConfigSource       string `json:"config_source"` // "file+env" | "file" | "env" | "default"
	ModelDisabled      bool   `json:"model_disabled"`
	ModelAnalysis      bool   `json:"model_analysis"`
	ExplainStillActive bool   `json:"explain_still_active"`
	LocalURL           string `json:"local_url,omitempty"`
	LocalModel         string `json:"local_model,omitempty"`
	LocalKeySource     string `json:"local_key_source"` // "file" | "env" | "none"
	ExternalURL        string `json:"external_url,omitempty"`
	ExternalModel      string `json:"external_model,omitempty"`
	ExternalKeySource  string `json:"external_key_source"` // "file" | "env" | "none"
}

type rawModelConfig struct {
	ModelURL         string `json:"model_url"`
	Model            string `json:"model"`
	ModelKey         string `json:"model_key"`
	ModelExternalURL string `json:"model_external_url"`
	ModelExternal    string `json:"model_external"`
	ModelExternalKey string `json:"model_external_key"`
	ModelAnalysis    bool   `json:"model_analysis"`
	ModelDisabled    bool   `json:"model_disabled"`
}

func resolveRawModelConfig(configPath string) (rawModelConfig, ModelSettingsView, error) {
	var cfg rawModelConfig
	view := ModelSettingsView{
		ConfigPath:        configPath,
		ConfigSource:      "default",
		LocalKeySource:    "none",
		ExternalKeySource: "none",
	}
	hasEnv, hasFile := false, false
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_URL")); v != "" {
		cfg.ModelURL = v
		hasEnv = true
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL")); v != "" {
		cfg.Model = v
		hasEnv = true
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_KEY")); v != "" {
		cfg.ModelKey = v
		view.LocalKeySource = "env"
		hasEnv = true
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL_URL")); v != "" {
		cfg.ModelExternalURL = v
		hasEnv = true
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL")); v != "" {
		cfg.ModelExternal = v
		hasEnv = true
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL_KEY")); v != "" {
		cfg.ModelExternalKey = v
		view.ExternalKeySource = "env"
		hasEnv = true
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_DISABLED"))); v == "1" || v == "true" {
		cfg.ModelDisabled = true
		hasEnv = true
	}
	if strings.TrimSpace(configPath) != "" {
		if raw, err := os.ReadFile(configPath); err == nil {
			var f rawModelConfig
			if err := json.Unmarshal(raw, &f); err != nil {
				return rawModelConfig{}, ModelSettingsView{}, fmt.Errorf("parse agent config: %w", err)
			}
			hasFile = true
			cfg.ModelAnalysis = f.ModelAnalysis
			if f.ModelDisabled {
				cfg.ModelDisabled = true
			}
			if v := strings.TrimSpace(f.ModelURL); v != "" {
				cfg.ModelURL = v
			}
			if v := strings.TrimSpace(f.Model); v != "" {
				cfg.Model = v
			}
			if v := strings.TrimSpace(f.ModelKey); v != "" {
				cfg.ModelKey = v
				view.LocalKeySource = "file"
			}
			if v := strings.TrimSpace(f.ModelExternalURL); v != "" {
				cfg.ModelExternalURL = v
			}
			if v := strings.TrimSpace(f.ModelExternal); v != "" {
				cfg.ModelExternal = v
			}
			if v := strings.TrimSpace(f.ModelExternalKey); v != "" {
				cfg.ModelExternalKey = v
				view.ExternalKeySource = "file"
			}
		} else if !os.IsNotExist(err) {
			return rawModelConfig{}, ModelSettingsView{}, err
		}
	}
	switch {
	case hasFile && hasEnv:
		view.ConfigSource = "file+env"
	case hasFile:
		view.ConfigSource = "file"
	case hasEnv:
		view.ConfigSource = "env"
	}
	if cfg.Model == "" && cfg.ModelURL != "" {
		cfg.Model = "local"
	}
	if cfg.ModelExternal == "" && cfg.ModelExternalURL != "" {
		cfg.ModelExternal = "external"
	}
	view.ModelDisabled = cfg.ModelDisabled
	view.ModelAnalysis = cfg.ModelAnalysis
	view.LocalURL = cfg.ModelURL
	view.LocalModel = cfg.Model
	view.ExternalURL = cfg.ModelExternalURL
	view.ExternalModel = cfg.ModelExternal
	hasEndpoint := cfg.ModelURL != "" || cfg.ModelExternalURL != ""
	view.ExplainStillActive = hasEndpoint && !cfg.ModelDisabled && !cfg.ModelAnalysis
	return cfg, view, nil
}

// ReadModelSettings 读取模型连接状态与来源（绝不返回密钥原文）。
func ReadModelSettings(configPath string) (ModelSettingsView, error) {
	_, view, err := resolveRawModelConfig(configPath)
	return view, err
}

// ModelTestResult 是固定无业务内容连接测试的返回结果。
type ModelTestResult struct {
	Target    string `json:"target"`
	URL       string `json:"url,omitempty"`
	Model     string `json:"model,omitempty"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// TestModelConnection 发送固定无业务内容样例校验模型接口连通性。
func TestModelConnection(ctx context.Context, configPath, target string) (ModelTestResult, error) {
	cfg, _, err := resolveRawModelConfig(configPath)
	if err != nil {
		return ModelTestResult{}, err
	}
	if target != "external" {
		target = "local"
	}
	res := ModelTestResult{Target: target}
	if cfg.ModelDisabled {
		res.Error = "model calls are disabled (model_disabled=true)"
		return res, nil
	}
	endpoint, modelName, apiKey := cfg.ModelURL, cfg.Model, cfg.ModelKey
	if target == "external" {
		endpoint, modelName, apiKey = cfg.ModelExternalURL, cfg.ModelExternal, cfg.ModelExternalKey
	}
	res.URL = endpoint
	res.Model = modelName
	if endpoint == "" {
		res.Error = "model endpoint is not configured"
		return res, nil
	}
	start := time.Now()
	_, callErr := callOpenAICompat(ctx, endpoint, modelName, apiKey,
		"Return a JSON object {\"ok\":true}. No business data is included.",
		`{"ping":"fast-https-connectivity-check"}`, 10*time.Second)
	res.LatencyMS = time.Since(start).Milliseconds()
	if callErr != nil {
		res.Error = scrub(callErr.Error())
		return res, nil
	}
	res.OK = true
	return res, nil
}

// EnrichReportWithModel 用严格脱敏后的 OutboundPreview.Payload 调用已配置模型，绝不覆盖规则结论。
func EnrichReportWithModel(ctx context.Context, configPath string, rep *TrendReport) {
	cfg, _, err := resolveRawModelConfig(configPath)
	if err != nil {
		rep.ModelResult = TrendModelResult{Status: "error"}
		return
	}
	if cfg.ModelDisabled {
		rep.ModelResult = TrendModelResult{Status: "disabled"}
		return
	}
	type target struct{ name, url, model, key string }
	var targets []target
	if cfg.ModelURL != "" {
		targets = append(targets, target{"local", cfg.ModelURL, cfg.Model, cfg.ModelKey})
	}
	if cfg.ModelExternalURL != "" {
		targets = append(targets, target{"external", cfg.ModelExternalURL, cfg.ModelExternal, cfg.ModelExternalKey})
	}
	if len(targets) == 0 {
		rep.ModelResult = TrendModelResult{Status: "not_configured"}
		return
	}
	userJSON, _ := json.Marshal(rep.OutboundPreview.Payload)
	system := `你是只读历史趋势分析员。根据脱敏数值摘要输出 JSON 对象，严格包含 possible_causes、missing_evidence、checks 三个键，各为 1 到 3 个简短中文或英文短语数组。严禁输出命令、配置修改、审批结论或虚构指标。`
	for _, tgt := range targets {
		content, callErr := callOpenAICompat(ctx, tgt.url, tgt.model, tgt.key, system, string(userJSON), 30*time.Second)
		if callErr != nil {
			continue
		}
		var parsed struct {
			PossibleCauses  []string `json:"possible_causes"`
			MissingEvidence []string `json:"missing_evidence"`
			Checks          []string `json:"checks"`
		}
		if json.Unmarshal(content, &parsed) != nil || len(parsed.PossibleCauses) < 1 || len(parsed.PossibleCauses) > 3 {
			rep.ModelResult = TrendModelResult{Status: "invalid", Provider: tgt.name, Model: tgt.model}
			return
		}
		clean := func(xs []string) ([]string, bool) {
			out := make([]string, 0, len(xs))
			for _, x := range xs {
				s := strings.TrimSpace(scrub(x))
				if s == "" || containsMutationPhrase(s) {
					return nil, false
				}
				out = append(out, s)
			}
			return out, true
		}
		causes, ok1 := clean(parsed.PossibleCauses)
		missing, ok2 := clean(parsed.MissingEvidence)
		checks, ok3 := clean(parsed.Checks)
		if !ok1 || !ok2 || !ok3 {
			rep.ModelResult = TrendModelResult{Status: "invalid", Provider: tgt.name, Model: tgt.model}
			return
		}
		div := ""
		joined := strings.ToLower(strings.Join(causes, " "))
		if (rep.RuleFindings.Classification == "healthy_high_throughput" || rep.RuleFindings.Classification == "host_busy_sites_healthy") &&
			(strings.Contains(joined, "overload") || strings.Contains(joined, "过载") || strings.Contains(joined, "故障")) {
			div = "模型推测与本地规则结论存在分歧：当前业务延迟与 5xx 正常，保留规则判断。"
		}
		rep.ModelResult = TrendModelResult{
			Status:          "success",
			Provider:        tgt.name,
			Model:           tgt.model,
			PossibleCauses:  causes,
			MissingEvidence: missing,
			Checks:          checks,
			Divergence:      div,
		}
		return
	}
	rep.ModelResult = TrendModelResult{Status: "error"}
}

func containsMutationPhrase(s string) bool {
	low := strings.ToLower(s)
	for _, banned := range []string{"config apply", "service reload", "upstream drain", "agent approve", "systemctl restart", "rm -rf"} {
		if strings.Contains(low, banned) {
			return true
		}
	}
	return false
}

func callOpenAICompat(ctx context.Context, baseURL, modelName, apiKey, system, user string, timeout time.Duration) (json.RawMessage, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	payload := map[string]any{
		"model":           modelName,
		"temperature":     0,
		"max_tokens":      256,
		"response_format": map[string]string{"type": "json_object"},
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	}
	if strings.HasPrefix(strings.ToLower(modelName), "qwen") {
		payload["chat_template_kwargs"] = map[string]bool{"enable_thinking": false}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("model response has no choices")
	}
	return json.RawMessage(parsed.Choices[0].Message.Content), nil
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"fast-https/agent/model"
)

func (s *Store) migrateV13() error {
	_, err := s.db.Exec(`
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
`)
	return err
}

// TrendEvalInput 是 9D.5 独立评测与脱敏外发的白名单数值输入。
// 严禁包含真实域名、IP、路径、凭据、证书内容或原始事件 ID；站点和后端统一用临时代号（site_1 / backend_1）。
type TrendEvalInput struct {
	WindowMinutes     int      `json:"window_minutes"`
	Granularity       string   `json:"granularity"`
	SiteAlias         string   `json:"site_alias,omitempty"`
	Samples           int      `json:"samples"`
	CoverageRatio     float64  `json:"coverage_ratio"`
	Gaps              int      `json:"gaps"`
	InstanceSwitches  int      `json:"instance_switches"`
	MaintenanceActive bool     `json:"maintenance_active,omitempty"`
	QPSMean           float64  `json:"qps_mean"`
	QPSBaseline       *float64 `json:"qps_baseline,omitempty"`
	P95MaxMS          *float64 `json:"p95_max_ms,omitempty"`
	P95BaselineMS     *float64 `json:"p95_baseline_ms,omitempty"`
	ErrorRatio        float64  `json:"http_5xx_ratio"`
	ErrorBaseline     *float64 `json:"http_5xx_baseline,omitempty"`
	HostCPUMean       *float64 `json:"host_cpu_mean,omitempty"`
	HostMemMean       *float64 `json:"host_mem_mean,omitempty"`
	ActiveProbeOK     *bool    `json:"active_probe_ok,omitempty"`
	SharedBackendFail bool     `json:"shared_backend_fail,omitempty"`
}

// TrendEvalResult 对比纯规则结论与可选模型推测；出现相反证据时显式记录分歧，模型绝不覆盖规则。
type TrendEvalResult struct {
	RuleClassification string   `json:"rule_classification"`
	RuleReasons        []string `json:"rule_reasons"`
	MissingEvidence    []string `json:"missing_evidence,omitempty"`
	Checks             []string `json:"checks"`
	ModelStatus        string   `json:"model_status"`
	ModelCauses        []string `json:"model_causes,omitempty"`
	Divergence         string   `json:"divergence,omitempty"`
}

// EvaluateTrendFacts 先完成纯规则判定；仅当提供 model.Provider 时附带脱敏白名单评估并校验分歧。
func EvaluateTrendFacts(ctx context.Context, in TrendEvalInput, provider model.Provider) TrendEvalResult {
	res := ruleEvaluateTrend(in)
	if provider == nil {
		res.ModelStatus = "disabled"
		return res
	}
	payload, _ := json.Marshal(in)
	system := `你是只读历史趋势分析员。根据脱敏数值摘要输出 JSON 对象，严格包含 possible_causes、missing_evidence、checks 三个键，各为 1 到 3 个短语。严禁输出写命令、审批建议或虚构指标。`
	resp, err := provider.Generate(ctx, model.Request{
		Purpose: "analysis",
		System:  system,
		User:    string(payload),
	})
	if err != nil || resp == nil {
		res.ModelStatus = "error"
		return res
	}
	var parsed struct {
		PossibleCauses  []string `json:"possible_causes"`
		MissingEvidence []string `json:"missing_evidence"`
		Checks          []string `json:"checks"`
	}
	if err := json.Unmarshal(resp.Content, &parsed); err != nil || len(parsed.PossibleCauses) == 0 || len(parsed.PossibleCauses) > 3 {
		res.ModelStatus = "invalid"
		return res
	}
	for _, c := range parsed.PossibleCauses {
		if strings.TrimSpace(c) == "" || mutating(c) {
			res.ModelStatus = "invalid"
			return res
		}
	}
	res.ModelStatus = "success"
	res.ModelCauses = parsed.PossibleCauses
	res.Divergence = detectTrendDivergence(res.RuleClassification, in, parsed.PossibleCauses)
	return res
}

func ruleEvaluateTrend(in TrendEvalInput) TrendEvalResult {
	res := TrendEvalResult{
		RuleClassification: "normal",
		RuleReasons:        []string{},
		Checks:             []string{},
	}
	if in.MaintenanceActive {
		res.RuleClassification = "maintenance"
		res.RuleReasons = append(res.RuleReasons, "时段内存在计划维护声明")
		res.Checks = append(res.Checks, "核对维护窗口结束后的首轮业务采样")
		return res
	}
	if in.Samples < 3 || in.CoverageRatio < 0.25 {
		res.RuleClassification = "coverage_gap"
		res.RuleReasons = append(res.RuleReasons, fmt.Sprintf("样本覆盖不足（%d 条，覆盖率 %.0f%%）", in.Samples, in.CoverageRatio*100))
		res.MissingEvidence = append(res.MissingEvidence, "连续完整的历史采样窗口")
		res.Checks = append(res.Checks, "检查 Monitor 与 Agent 采集状态及磁盘空间")
		return res
	}
	highCPU := in.HostCPUMean != nil && *in.HostCPUMean >= 0.85
	highLatency := in.P95MaxMS != nil && *in.P95MaxMS >= 500
	high5xx := in.ErrorRatio >= 0.05

	switch {
	case in.ActiveProbeOK != nil && *in.ActiveProbeOK && high5xx:
		res.RuleClassification = "upstream_5xx_spike"
		res.RuleReasons = append(res.RuleReasons, "健康页探测正常，但真实请求 5xx 偏高，提示应用或业务依赖异常")
		res.Checks = append(res.Checks, "检查该站点访问日志与应用错误日志", "核对健康页是否覆盖核心依赖")
	case in.SharedBackendFail && high5xx:
		res.RuleClassification = "shared_backend_failure"
		res.RuleReasons = append(res.RuleReasons, "共享上游节点异常且伴随 5xx 升高，属共同依赖故障（不归因到单站点 CPU）")
		res.Checks = append(res.Checks, "核对共享后端组全部受影响站点与备用节点")
	case highCPU && !highLatency && !high5xx:
		if in.QPSMean >= 100 {
			res.RuleClassification = "healthy_high_throughput"
			res.RuleReasons = append(res.RuleReasons, "高吞吐下延迟与 5xx 均保持稳定，属健康高负载")
			res.Checks = append(res.Checks, "继续观察资源余量，无需干预")
		} else {
			res.RuleClassification = "host_busy_sites_healthy"
			res.RuleReasons = append(res.RuleReasons, "整机 CPU 偏高但业务延迟与错误率正常，不能归因到单一站点")
			res.MissingEvidence = append(res.MissingEvidence, "主机其他非 fast-https 进程的资源占用")
			res.Checks = append(res.Checks, "核查本机其他进程 CPU 占用与 GC 暂停占比")
		}
	case highCPU && (highLatency || high5xx):
		res.RuleClassification = "sustained_overload"
		res.RuleReasons = append(res.RuleReasons, "主机资源压力与业务延迟/错误率同时恶化")
		res.Checks = append(res.Checks, "按站点排行定位流量突增来源", "暂缓重启，评估上游耗时或受控限流")
	case high5xx:
		res.RuleClassification = "upstream_5xx_spike"
		res.RuleReasons = append(res.RuleReasons, fmt.Sprintf("窗口 5xx 比例达到 %.2f%%", in.ErrorRatio*100))
		res.Checks = append(res.Checks, "核对上游被动健康状态与错误日志")
	default:
		res.RuleReasons = append(res.RuleReasons, "流量、耗时与错误率均在正常范围内")
		res.Checks = append(res.Checks, "保持常态观察")
	}
	if in.Gaps > 0 {
		res.MissingEvidence = append(res.MissingEvidence, fmt.Sprintf("窗口内存在 %d 次采集中断", in.Gaps))
	}
	if in.InstanceSwitches > 0 {
		res.MissingEvidence = append(res.MissingEvidence, fmt.Sprintf("窗口内发生 %d 次实例切换", in.InstanceSwitches))
	}
	if in.QPSBaseline == nil {
		res.MissingEvidence = append(res.MissingEvidence, "同期可比历史基线")
	}
	return res
}

func detectTrendDivergence(ruleClass string, in TrendEvalInput, modelCauses []string) string {
	joined := strings.ToLower(strings.Join(modelCauses, " "))
	if (ruleClass == "healthy_high_throughput" || ruleClass == "host_busy_sites_healthy") &&
		(strings.Contains(joined, "overload") || strings.Contains(joined, "过载") || strings.Contains(joined, "故障")) {
		return "模型推测与规则事实存在分歧：当前业务延迟和 5xx 正常，规则保持健康判断，不以模型结论覆盖规则"
	}
	if ruleClass == "upstream_5xx_spike" && in.ActiveProbeOK != nil && *in.ActiveProbeOK &&
		(strings.Contains(joined, "healthy") || strings.Contains(joined, "正常") || strings.Contains(joined, "无需排查")) {
		return "模型推测与规则事实存在分歧：健康页虽正常但真实流量 5xx 升高，仍需按规则排查应用日志"
	}
	return ""
}

// SanitizeSitePseudonym 将真实站点键映射为报告内临时代号，确保外发内容不含真实域名或端口。
func SanitizeSitePseudonym(sites []string) map[string]string {
	m := make(map[string]string, len(sites))
	idx := 1
	for _, s := range sites {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := m[s]; !ok {
			m[s] = fmt.Sprintf("site_%d", idx)
			idx++
		}
	}
	return m
}

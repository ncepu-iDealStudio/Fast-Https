// Command perf 对真实 fast-https 二进制执行可重复的端到端性能测量。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

type report struct {
	CreatedAt time.Time `json:"created_at"`
	GOOS      string    `json:"goos"`
	GOARCH    string    `json:"goarch"`
	GoVersion string    `json:"go_version"`
	Results   []result  `json:"results"`
}

type result struct {
	Scenario        string    `json:"scenario"`
	Binary          string    `json:"binary"`
	BinaryBytes     int64     `json:"binary_bytes"`
	StartedAt       time.Time `json:"started_at"`
	DurationSeconds float64   `json:"duration_seconds"`
	Concurrency     int       `json:"concurrency"`
	Requests        uint64    `json:"requests"`
	Errors          uint64    `json:"errors"`
	QPS             float64   `json:"qps"`
	P50MS           float64   `json:"p50_ms"`
	P99MS           float64   `json:"p99_ms"`
	ErrorSamples    []string  `json:"error_samples,omitempty"`
}

type comparison struct {
	BaselineQPS         float64              `json:"baseline_geometric_mean_qps"`
	CandidateQPS        float64              `json:"candidate_geometric_mean_qps"`
	QPSGainPercent      float64              `json:"qps_gain_percent"`
	BinaryGrowthPercent float64              `json:"binary_growth_percent"`
	RecommendPGO        bool                 `json:"recommend_pgo"`
	Scenarios           []scenarioComparison `json:"scenarios"`
}

type scenarioComparison struct {
	Scenario       string  `json:"scenario"`
	BaselineQPS    float64 `json:"baseline_qps"`
	CandidateQPS   float64 `json:"candidate_qps"`
	QPSGainPercent float64 `json:"qps_gain_percent"`
	BaselineP99MS  float64 `json:"baseline_p99_ms"`
	CandidateP99MS float64 `json:"candidate_p99_ms"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "perf:", err)
		os.Exit(1)
	}
}

func run() error {
	binary := flag.String("binary", "", "待测 fast-https 二进制")
	scenario := flag.String("scenario", "all", "static、proxy、mixed 或 all")
	duration := flag.Duration("duration", 10*time.Second, "每个场景的正式测量时长")
	warmup := flag.Duration("warmup", time.Second, "每个场景的预热时长")
	concurrency := flag.Int("concurrency", 16, "并发 worker 数")
	out := flag.String("out", "", "JSON 报告输出路径")
	compare := flag.Bool("compare", false, "比较两份已有报告，不启动服务")
	baselineReport := flag.String("baseline-report", "", "普通构建的 JSON 报告")
	candidateReport := flag.String("candidate-report", "", "PGO 构建的 JSON 报告")
	flag.Parse()

	if *compare {
		return compareAndWrite(*baselineReport, *candidateReport, *out)
	}
	if *binary == "" {
		return fmt.Errorf("-binary 不能为空")
	}
	if *duration <= 0 || *warmup < 0 || *concurrency <= 0 {
		return fmt.Errorf("duration 必须大于 0，warmup 不能小于 0，concurrency 必须大于 0")
	}

	scenarios, err := selectedScenarios(*scenario)
	if err != nil {
		return err
	}
	rep := report{
		CreatedAt: time.Now().UTC(),
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		GoVersion: runtime.Version(),
		Results:   make([]result, 0, len(scenarios)),
	}
	for _, name := range scenarios {
		res, err := runScenario(*binary, name, *duration, *warmup, *concurrency)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		printResult(res)
		rep.Results = append(rep.Results, res)
	}
	if *out != "" {
		if err := writeJSON(*out, rep); err != nil {
			return err
		}
		fmt.Println("报告已写入", *out)
	}
	for _, res := range rep.Results {
		if res.Errors != 0 {
			return fmt.Errorf("%s 出现 %d 个请求错误", res.Scenario, res.Errors)
		}
	}
	return nil
}

func selectedScenarios(name string) ([]string, error) {
	if name == "all" {
		return []string{"static", "proxy", "mixed"}, nil
	}
	if !validScenario(name) {
		return nil, fmt.Errorf("未知场景 %q", name)
	}
	return []string{name}, nil
}

func validScenario(name string) bool {
	return name == "static" || name == "proxy" || name == "mixed"
}

func printResult(res result) {
	fmt.Printf("%s: requests=%d errors=%d qps=%.2f p50=%.3fms p99=%.3fms binary=%d bytes\n",
		res.Scenario, res.Requests, res.Errors, res.QPS, res.P50MS, res.P99MS, res.BinaryBytes)
}

func compareAndWrite(baselinePath, candidatePath, out string) error {
	if baselinePath == "" || candidatePath == "" {
		return fmt.Errorf("-compare 需要 -baseline-report 与 -candidate-report")
	}
	baseline, err := readReport(baselinePath)
	if err != nil {
		return err
	}
	candidate, err := readReport(candidatePath)
	if err != nil {
		return err
	}
	cmp, err := compareReports(baseline, candidate)
	if err != nil {
		return err
	}
	fmt.Printf("几何平均 QPS：普通 %.2f，PGO %.2f，收益 %.2f%%；二进制增幅 %.2f%%；建议采用 PGO：%t\n",
		cmp.BaselineQPS, cmp.CandidateQPS, cmp.QPSGainPercent, cmp.BinaryGrowthPercent, cmp.RecommendPGO)
	for _, item := range cmp.Scenarios {
		fmt.Printf("  %s: QPS 收益 %.2f%%，P99 %.3fms -> %.3fms\n",
			item.Scenario, item.QPSGainPercent, item.BaselineP99MS, item.CandidateP99MS)
	}
	if out != "" {
		if err := writeJSON(out, cmp); err != nil {
			return err
		}
		fmt.Println("对比报告已写入", out)
	}
	return nil
}

func readReport(path string) (report, error) {
	var rep report
	data, err := os.ReadFile(path)
	if err != nil {
		return rep, err
	}
	if err := json.Unmarshal(data, &rep); err != nil {
		return rep, fmt.Errorf("解析报告 %s: %w", path, err)
	}
	if len(rep.Results) == 0 {
		return rep, fmt.Errorf("报告 %s 没有场景结果", path)
	}
	return rep, nil
}

func compareReports(baseline, candidate report) (comparison, error) {
	var cmp comparison
	candidateByScenario := make(map[string]result, len(candidate.Results))
	for _, res := range candidate.Results {
		candidateByScenario[res.Scenario] = res
	}
	var logRatioSum float64
	for _, base := range baseline.Results {
		cand, ok := candidateByScenario[base.Scenario]
		if !ok {
			return cmp, fmt.Errorf("PGO 报告缺少场景 %s", base.Scenario)
		}
		if base.Errors != 0 || cand.Errors != 0 {
			return cmp, fmt.Errorf("场景 %s 含请求错误，不能用于 PGO 结论", base.Scenario)
		}
		if base.QPS <= 0 || cand.QPS <= 0 {
			return cmp, fmt.Errorf("场景 %s 的 QPS 必须大于 0", base.Scenario)
		}
		ratio := cand.QPS / base.QPS
		logRatioSum += math.Log(ratio)
		cmp.Scenarios = append(cmp.Scenarios, scenarioComparison{
			Scenario:       base.Scenario,
			BaselineQPS:    base.QPS,
			CandidateQPS:   cand.QPS,
			QPSGainPercent: roundPercent((ratio - 1) * 100),
			BaselineP99MS:  base.P99MS,
			CandidateP99MS: cand.P99MS,
		})
	}
	if len(candidate.Results) != len(baseline.Results) {
		return cmp, fmt.Errorf("两份报告的场景集合不一致")
	}
	n := float64(len(baseline.Results))
	cmp.BaselineQPS = math.Exp(sumLogQPS(baseline.Results) / n)
	cmp.CandidateQPS = math.Exp(sumLogQPS(candidate.Results) / n)
	cmp.QPSGainPercent = roundPercent((math.Exp(logRatioSum/n) - 1) * 100)
	baseBytes := baseline.Results[0].BinaryBytes
	candidateBytes := candidate.Results[0].BinaryBytes
	if baseBytes <= 0 || candidateBytes <= 0 {
		return cmp, fmt.Errorf("报告缺少有效的二进制大小")
	}
	cmp.BinaryGrowthPercent = roundPercent((float64(candidateBytes)/float64(baseBytes) - 1) * 100)
	cmp.RecommendPGO = cmp.QPSGainPercent >= 3 && cmp.BinaryGrowthPercent <= 5
	return cmp, nil
}

// roundPercent 四舍五入到 4 位小数，消除浮点计算噪声（例如 (1.05-1)*100 得到的 5.000000000000004），
// 避免在 3% / 5% 阈值边界处因微小误差翻转 PGO 推荐结论，同时让报告输出更整洁。
func roundPercent(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func sumLogQPS(results []result) float64 {
	var sum float64
	for _, res := range results {
		sum += math.Log(res.QPS)
	}
	return sum
}

func writeJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("写入 %s: %w", path, err)
	}
	return nil
}

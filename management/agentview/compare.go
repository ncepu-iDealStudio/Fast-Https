package agentview

import (
	"time"
)

// TrialComparison 只比较两个观测区间，不能用来证明配置变动导致性能变化。
type TrialComparison struct {
	Status     string       `json:"status"`
	Windows    int          `json:"windows_per_side"`
	Transition time.Time    `json:"transition_at,omitzero"`
	Instance   string       `json:"instance,omitempty"`
	Before     *TrialWindow `json:"before,omitempty"`
	After      *TrialWindow `json:"after,omitempty"`
}

type TrialWindow struct {
	Generation        uint64  `json:"config_generation"`
	RateLimit         int64   `json:"rate_limit"`
	Burst             int64   `json:"burst"`
	Seconds           float64 `json:"seconds"`
	Throughput        float64 `json:"completed_per_second"`
	RejectedPerSecond float64 `json:"rate_rejected_per_second"`
	MaxP95            float64 `json:"max_window_p95_le_ms"`
	ErrorRatio        float64 `json:"http_5xx_ratio"`
}

// 中间一条可能横跨参数切换，明确排除。任一侧出现断点或配置混用就不输出结论。
func CompareTrial(samples []HistorySample, n int) TrialComparison {
	out := TrialComparison{Status: "insufficient_samples", Windows: n}
	if n < 3 || n > 100 || len(samples) != 2*n+1 {
		return out
	}
	first := samples[0]
	for i, s := range samples {
		if s.Instance == "" || s.Instance != first.Instance || !s.RuntimeOK || s.Gap || s.Interval != first.Interval || s.Interval < 100 ||
			(i > 0 && (!s.At.After(samples[i-1].At) || s.At.Sub(samples[i-1].At).Milliseconds()*2 > 3*s.Interval)) {
			out.Status = "discontinuous"
			return out
		}
	}
	before, after := trialWindow(samples[:n]), trialWindow(samples[n+1:])
	if before == nil || after == nil || before.Burst != after.Burst || after.Generation < before.Generation || after.Generation-before.Generation > 1 {
		out.Status = "incomparable"
		return out
	}
	out.Status = "compared"
	out.Transition = samples[n].At
	out.Instance = first.Instance
	out.Before, out.After = before, after
	return out
}

func trialWindow(samples []HistorySample) *TrialWindow {
	var w TrialWindow
	var total, errors, rejected float64
	for i, s := range samples {
		if s.Generation == nil || s.RateLimit == nil || *s.RateLimit < 0 || s.Burst == nil || *s.Burst < 0 ||
			s.Seconds == nil || *s.Seconds <= 0 || *s.Seconds > float64(s.Interval)*0.0015 ||
			s.Completed == nil || *s.Completed < 20 || s.RateRejected == nil || *s.RateRejected < 0 ||
			s.P95 == nil || *s.P95 < 0 || s.ErrorRatio == nil || *s.ErrorRatio < 0 || *s.ErrorRatio > 1 {
			return nil
		}
		if i == 0 {
			w.Generation, w.RateLimit, w.Burst = *s.Generation, *s.RateLimit, *s.Burst
		}
		if w.Generation != *s.Generation || w.RateLimit != *s.RateLimit || w.Burst != *s.Burst {
			return nil
		}
		w.Seconds += *s.Seconds
		total += float64(*s.Completed)
		errors += float64(*s.Completed) * *s.ErrorRatio
		rejected += float64(*s.RateRejected)
		w.MaxP95 = max(w.MaxP95, *s.P95)
	}
	w.Throughput = total / w.Seconds
	w.RejectedPerSecond = rejected / w.Seconds
	w.ErrorRatio = errors / total
	return &w
}

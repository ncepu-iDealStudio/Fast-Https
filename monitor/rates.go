package main

import "time"

type Traffic struct {
	InBytes  uint64 `json:"in_bytes_total"`
	OutBytes uint64 `json:"out_bytes_total"`
}

type Rates struct {
	Seconds    float64  `json:"window_seconds"`
	QPS        float64  `json:"qps"`
	InBPS      *float64 `json:"in_bytes_per_second,omitempty"`
	OutBPS     *float64 `json:"out_bytes_per_second,omitempty"`
	ErrorRatio *float64 `json:"http_5xx_ratio,omitempty"`
}

// 只比较同一实例连续的成功采样。没有完成的响应时，错误率未知。
func deriveRates(a, b Snapshot, interval time.Duration) *Rates {
	if a.Server.PID <= 0 || a.Server.PID != b.Server.PID || a.Server.StartedAt == "" || a.Server.StartedAt != b.Server.StartedAt {
		return nil
	}
	start, e1 := time.Parse(time.RFC3339Nano, a.ObservedAt)
	end, e2 := time.Parse(time.RFC3339Nano, b.ObservedAt)
	elapsed := end.Sub(start)
	if e1 != nil || e2 != nil || elapsed <= 0 || elapsed > 3*interval {
		return nil
	}
	if b.Requests.Total < a.Requests.Total || b.Responses2xx < a.Responses2xx || b.Responses3xx < a.Responses3xx || b.Responses4xx < a.Responses4xx || b.Responses5xx < a.Responses5xx {
		return nil
	}
	seconds := elapsed.Seconds()
	rates := &Rates{Seconds: seconds, QPS: float64(b.Requests.Total-a.Requests.Total) / seconds}
	if a.Traffic != nil && b.Traffic != nil {
		if b.Traffic.InBytes < a.Traffic.InBytes || b.Traffic.OutBytes < a.Traffic.OutBytes {
			return nil
		}
		in := float64(b.Traffic.InBytes-a.Traffic.InBytes) / seconds
		out := float64(b.Traffic.OutBytes-a.Traffic.OutBytes) / seconds
		rates.InBPS = &in
		rates.OutBPS = &out
	}
	errors := b.Responses5xx - a.Responses5xx
	completed := (b.Responses2xx - a.Responses2xx) + (b.Responses3xx - a.Responses3xx) + (b.Responses4xx - a.Responses4xx) + errors
	if completed > 0 {
		ratio := float64(errors) / float64(completed)
		rates.ErrorRatio = &ratio
	}
	return rates
}

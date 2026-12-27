package main

import (
	"math"
	"time"
)

type Traffic struct {
	InBytes  uint64 `json:"in_bytes_total"`
	OutBytes uint64 `json:"out_bytes_total"`
}

type Rates struct {
	Completed     uint64         `json:"completed_responses"`
	Responses5xx  uint64         `json:"responses_5xx,omitempty"`
	RequestsDelta uint64         `json:"requests_delta,omitempty"`
	RejectedDelta uint64         `json:"rejected_delta,omitempty"`
	InBytesDelta  *uint64        `json:"in_bytes_delta,omitempty"`
	OutBytesDelta *uint64        `json:"out_bytes_delta,omitempty"`
	Latency       *WindowLatency `json:"latency,omitempty"`
	Seconds       float64        `json:"window_seconds"`
	QPS           float64        `json:"qps"`
	InBPS         *float64       `json:"in_bytes_per_second,omitempty"`
	OutBPS        *float64       `json:"out_bytes_per_second,omitempty"`
	ErrorRatio    *float64       `json:"http_5xx_ratio,omitempty"`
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
	reqDelta := b.Requests.Total - a.Requests.Total
	rates := &Rates{
		Seconds:       seconds,
		RequestsDelta: reqDelta,
		QPS:           float64(reqDelta) / seconds,
	}
	if b.Connections.Rejected >= a.Connections.Rejected {
		rates.RejectedDelta = b.Connections.Rejected - a.Connections.Rejected
	}
	if a.Traffic != nil && b.Traffic != nil {
		if b.Traffic.InBytes < a.Traffic.InBytes || b.Traffic.OutBytes < a.Traffic.OutBytes {
			return nil
		}
		inDelta := b.Traffic.InBytes - a.Traffic.InBytes
		outDelta := b.Traffic.OutBytes - a.Traffic.OutBytes
		in := float64(inDelta) / seconds
		out := float64(outDelta) / seconds
		rates.InBytesDelta = &inDelta
		rates.OutBytesDelta = &outDelta
		rates.InBPS = &in
		rates.OutBPS = &out
	}
	errors := b.Responses5xx - a.Responses5xx
	completed := (b.Responses2xx - a.Responses2xx) + (b.Responses3xx - a.Responses3xx) + (b.Responses4xx - a.Responses4xx) + errors
	rates.Completed = completed
	rates.Responses5xx = errors
	rates.Latency = deriveLatency(a.Duration, b.Duration)
	if completed > 0 {
		ratio := float64(errors) / float64(completed)
		rates.ErrorRatio = &ratio
	}
	return rates
}

// WindowLatency 用最近秩所在的桶上界描述耗时。分位数落入 +Inf 时不伪造有限值。
// Bounds 与 BucketCounts 保存本窗口各耗时桶的累计增量，供分钟/小时汇总合并直方图后重算 P95。
type WindowLatency struct {
	Samples      uint64    `json:"samples"`
	P50          *float64  `json:"p50_le_ms,omitempty"`
	P95          *float64  `json:"p95_le_ms,omitempty"`
	P99          *float64  `json:"p99_le_ms,omitempty"`
	MaxFiniteMS  float64   `json:"max_finite_ms"`
	Bounds       []float64 `json:"bounds_ms,omitempty"`
	BucketCounts []uint64  `json:"bucket_counts,omitempty"`
}

func deriveLatency(a, b *Histogram) *WindowLatency {
	if a == nil || b == nil || a.Unit != "ms" || b.Unit != "ms" || len(a.Buckets) < 2 || len(a.Buckets) != len(b.Buckets) {
		return nil
	}
	if a.Count == nil || b.Count == nil || *b.Count <= *a.Count {
		return nil
	}
	n := *b.Count - *a.Count
	h := &WindowLatency{
		Samples:      n,
		Bounds:       make([]float64, 0, len(a.Buckets)-1),
		BucketCounts: make([]uint64, 0, len(a.Buckets)),
	}
	var prevDelta uint64
	for i, x := range a.Buckets {
		y := b.Buckets[i]
		if x.Count == nil || y.Count == nil || *y.Count < *x.Count || (i > 0 && *x.Count < *a.Buckets[i-1].Count) {
			return nil
		}
		delta := *y.Count - *x.Count
		if delta < prevDelta || delta > n {
			return nil
		}
		prevDelta = delta
		h.BucketCounts = append(h.BucketCounts, delta)
		if i == len(a.Buckets)-1 {
			if x.Le != "+Inf" || y.Le != "+Inf" || *x.Count != *a.Count || *y.Count != *b.Count {
				return nil
			}
			break
		}
		bound, ok := x.Le.(float64)
		if !ok || y.Le != bound || !(bound > h.MaxFiniteMS) || math.IsInf(bound, 1) {
			return nil
		}
		h.Bounds = append(h.Bounds, bound)
		h.MaxFiniteMS = bound
		// ceil(p*n) 等价于 n-floor((1-p)*n)，避免大计数乘法溢出。
		if h.P50 == nil && delta >= n-n/2 {
			h.P50 = &bound
		}
		if h.P95 == nil && delta >= n-n/20 {
			h.P95 = &bound
		}
		if h.P99 == nil && delta >= n-n/100 {
			h.P99 = &bound
		}
	}
	return h
}

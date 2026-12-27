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

// SiteSnapshot 是 /runtime sites 分段中单个站点的累计计数。
type SiteSnapshot struct {
	SiteKey      string     `json:"site_key"`
	ServerName   string     `json:"server_name"`
	Port         string     `json:"port"`
	Upstreams    []string   `json:"upstreams,omitempty"`
	Active       int64      `json:"active_requests"`
	Requests     uint64     `json:"requests_total"`
	Responses2xx uint64     `json:"responses_2xx_total"`
	Responses3xx uint64     `json:"responses_3xx_total"`
	Responses4xx uint64     `json:"responses_4xx_total"`
	Responses5xx uint64     `json:"responses_5xx_total"`
	Rejected     uint64     `json:"rejected_total"`
	CacheHits    uint64     `json:"cache_hits_total,omitempty"`
	CacheLookups uint64     `json:"cache_lookups_total,omitempty"`
	InBytes      uint64     `json:"in_bytes_total,omitempty"`
	OutBytes     uint64     `json:"out_bytes_total,omitempty"`
	Duration     *Histogram `json:"request_duration,omitempty"`
}

type SitesSnapshot struct {
	ConfigGeneration uint64         `json:"config_generation"`
	Truncated        bool           `json:"truncated,omitempty"`
	Sites            []SiteSnapshot `json:"sites"`
	Unattributed     SiteSnapshot   `json:"unattributed"`
}

// SiteRates 是单个站点在当前采样窗口内的速率、耗时、错误率与缓存命中摘要。
type SiteRates struct {
	SiteKey           string         `json:"site_key"`
	ServerName        string         `json:"server_name"`
	Port              string         `json:"port"`
	Upstreams         []string       `json:"upstreams,omitempty"`
	ActiveRequests    int64          `json:"active_requests"`
	RequestsTotal     uint64         `json:"requests_total"`
	WindowSeconds     float64        `json:"window_seconds,omitempty"`
	RequestsDelta     uint64         `json:"requests_delta,omitempty"`
	QPS               *float64       `json:"qps,omitempty"`
	Completed         uint64         `json:"completed_responses,omitempty"`
	Responses5xx      uint64         `json:"responses_5xx,omitempty"`
	ErrorRatio        *float64       `json:"http_5xx_ratio,omitempty"`
	RejectedDelta     uint64         `json:"rejected_delta,omitempty"`
	InBytesDelta      *uint64        `json:"in_bytes_delta,omitempty"`
	OutBytesDelta     *uint64        `json:"out_bytes_delta,omitempty"`
	InBPS             *float64       `json:"in_bytes_per_second,omitempty"`
	OutBPS            *float64       `json:"out_bytes_per_second,omitempty"`
	CacheHitsDelta    uint64         `json:"cache_hits_delta,omitempty"`
	CacheLookupsDelta uint64         `json:"cache_lookups_delta,omitempty"`
	CacheHitRatio     *float64       `json:"cache_hit_ratio,omitempty"`
	Latency           *WindowLatency `json:"latency,omitempty"`
}

type LatestSites struct {
	ConfigGeneration uint64      `json:"config_generation"`
	Truncated        bool        `json:"truncated,omitempty"`
	Sites            []SiteRates `json:"sites"`
	Unattributed     *SiteRates  `json:"unattributed,omitempty"`
}

func deriveSiteRates(a, b Snapshot, interval time.Duration) *LatestSites {
	if b.Sites == nil {
		return nil
	}
	sameInst := a.Sites != nil && a.Server.PID > 0 && a.Server.PID == b.Server.PID &&
		a.Server.StartedAt != "" && a.Server.StartedAt == b.Server.StartedAt
	var seconds float64
	if sameInst {
		start, e1 := time.Parse(time.RFC3339Nano, a.ObservedAt)
		end, e2 := time.Parse(time.RFC3339Nano, b.ObservedAt)
		elapsed := end.Sub(start)
		if e1 == nil && e2 == nil && elapsed > 0 && elapsed <= 3*interval {
			seconds = elapsed.Seconds()
		}
	}
	prevByKey := map[string]SiteSnapshot{}
	if seconds > 0 && a.Sites != nil {
		for _, s := range a.Sites.Sites {
			prevByKey[s.SiteKey] = s
		}
	}
	out := &LatestSites{
		ConfigGeneration: b.Sites.ConfigGeneration,
		Truncated:        b.Sites.Truncated,
		Sites:            make([]SiteRates, 0, len(b.Sites.Sites)),
	}
	for _, cur := range b.Sites.Sites {
		prev, ok := prevByKey[cur.SiteKey]
		out.Sites = append(out.Sites, calcSiteRate(prev, ok && seconds > 0, cur, seconds))
	}
	var prevUn SiteSnapshot
	hasPrevUn := seconds > 0 && a.Sites != nil
	if hasPrevUn {
		prevUn = a.Sites.Unattributed
	}
	un := calcSiteRate(prevUn, hasPrevUn, b.Sites.Unattributed, seconds)
	if un.RequestsTotal > 0 || un.RequestsDelta > 0 || un.RejectedDelta > 0 {
		out.Unattributed = &un
	}
	return out
}

func calcSiteRate(prev SiteSnapshot, hasPrev bool, cur SiteSnapshot, seconds float64) SiteRates {
	sr := SiteRates{
		SiteKey:        cur.SiteKey,
		ServerName:     cur.ServerName,
		Port:           cur.Port,
		Upstreams:      append([]string(nil), cur.Upstreams...),
		ActiveRequests: cur.Active,
		RequestsTotal:  cur.Requests,
	}
	if !hasPrev || seconds <= 0 {
		return sr
	}
	if cur.Requests < prev.Requests || cur.Responses2xx < prev.Responses2xx || cur.Responses3xx < prev.Responses3xx ||
		cur.Responses4xx < prev.Responses4xx || cur.Responses5xx < prev.Responses5xx || cur.Rejected < prev.Rejected {
		return sr
	}
	sr.WindowSeconds = seconds
	sr.RequestsDelta = cur.Requests - prev.Requests
	qps := float64(sr.RequestsDelta) / seconds
	sr.QPS = &qps
	errs := cur.Responses5xx - prev.Responses5xx
	completed := (cur.Responses2xx - prev.Responses2xx) + (cur.Responses3xx - prev.Responses3xx) + (cur.Responses4xx - prev.Responses4xx) + errs
	sr.Completed = completed
	sr.Responses5xx = errs
	if completed > 0 {
		ratio := float64(errs) / float64(completed)
		sr.ErrorRatio = &ratio
	}
	sr.RejectedDelta = cur.Rejected - prev.Rejected
	if cur.InBytes >= prev.InBytes && cur.OutBytes >= prev.OutBytes {
		inD := cur.InBytes - prev.InBytes
		outD := cur.OutBytes - prev.OutBytes
		inB := float64(inD) / seconds
		outB := float64(outD) / seconds
		sr.InBytesDelta = &inD
		sr.OutBytesDelta = &outD
		sr.InBPS = &inB
		sr.OutBPS = &outB
	}
	if cur.CacheLookups >= prev.CacheLookups && cur.CacheHits >= prev.CacheHits {
		lookups := cur.CacheLookups - prev.CacheLookups
		hits := cur.CacheHits - prev.CacheHits
		sr.CacheLookupsDelta = lookups
		sr.CacheHitsDelta = hits
		if lookups > 0 {
			hitRatio := float64(hits) / float64(lookups)
			sr.CacheHitRatio = &hitRatio
		}
	}
	sr.Latency = deriveLatency(prev.Duration, cur.Duration)
	return sr
}

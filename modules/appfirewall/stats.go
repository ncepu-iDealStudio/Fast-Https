// stats.go 提供 WAF 运行期统计指标与安全日志防洪水限频。
//
// 指标键全部是固定枚举（检测器名不超过 13 个），不引入按路径或 IP 的无界高基数指标。
package appfirewall

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"fast-https/config"
)

// StatsSnapshot 是 WAF 模块的可观测性快照，挂入 /runtime 的 "waf" 分段。
type StatsSnapshot struct {
	Enabled         bool              `json:"enabled"`
	Mode            string            `json:"mode"`
	BlockThreshold  int               `json:"block_threshold,omitempty"`
	LogThreshold    int               `json:"log_threshold,omitempty"`
	Detectors       []string          `json:"detectors,omitempty"`
	ExclusionsCount int               `json:"exclusions_count"`
	PolicyEngines   int               `json:"policy_engines"`
	InspectedTotal  uint64            `json:"inspected_total"`
	BlockedTotal    uint64            `json:"blocked_total"`
	MonitoredTotal  uint64            `json:"monitored_total"`
	LoggedTotal     uint64            `json:"logged_total"`
	PassedTotal     uint64            `json:"passed_total"`
	ByDetector      map[string]uint64 `json:"by_detector"`
}

var (
	detectorIndex = func() map[string]int {
		names := config.WAFDetectorNames()
		m := make(map[string]int, len(names))
		for i, n := range names {
			m[n] = i
		}
		return m
	}()

	wafStats struct {
		inspected  atomic.Uint64
		blocked    atomic.Uint64
		monitored  atomic.Uint64
		logged     atomic.Uint64
		passed     atomic.Uint64
		byDetector [16]atomic.Uint64
		otherDet   atomic.Uint64
	}
)

func recordDetectorHits(detectors []string) {
	for _, d := range detectors {
		if idx, ok := detectorIndex[d]; ok && idx < len(wafStats.byDetector) {
			wafStats.byDetector[idx].Add(1)
		} else {
			wafStats.otherDet.Add(1)
		}
	}
}

// Snapshot 返回当前 WAF 运行状态与累计统计。
// 始终返回 ok=true，未启用时以 enabled=false, mode="disabled" 展示清晰状态。
func Snapshot() (StatsSnapshot, bool) {
	byDet := make(map[string]uint64)
	for _, name := range config.WAFDetectorNames() {
		idx := detectorIndex[name]
		if v := wafStats.byDetector[idx].Load(); v > 0 {
			byDet[name] = v
		}
	}
	if v := wafStats.otherDet.Load(); v > 0 {
		byDet["other"] = v
	}

	snap := StatsSnapshot{
		Enabled:        false,
		Mode:           "disabled",
		InspectedTotal: wafStats.inspected.Load(),
		BlockedTotal:   wafStats.blocked.Load(),
		MonitoredTotal: wafStats.monitored.Load(),
		LoggedTotal:    wafStats.logged.Load(),
		PassedTotal:    wafStats.passed.Load(),
		ByDetector:     byDet,
	}

	st := current.Load()
	if st != nil {
		snap.Enabled = true
		snap.Mode = st.mode
		snap.BlockThreshold = st.blockThreshold
		snap.LogThreshold = st.logThreshold
		snap.ExclusionsCount = st.exclusionsCount
		snap.PolicyEngines = st.engineCount()
		dets := make([]string, len(st.activeDetectors))
		copy(dets, st.activeDetectors)
		sort.Strings(dets)
		snap.Detectors = dets
	}
	return snap, true
}

// ResetStatsForTest 清零 WAF 统计计数，仅用于测试。
func ResetStatsForTest() {
	wafStats.inspected.Store(0)
	wafStats.blocked.Store(0)
	wafStats.monitored.Store(0)
	wafStats.logged.Store(0)
	wafStats.passed.Store(0)
	for i := range wafStats.byDetector {
		wafStats.byDetector[i].Store(0)
	}
	wafStats.otherDet.Store(0)
	logLimiter.reset()
}

// safeLogLimiter 防止高频攻击流量将安全日志打爆磁盘。
// 采用固定容量（4096 槽位）+ 1 秒窗口，单 IP 单事件类型每秒最多写 20 条，
// 超限期间只抑制日志输出，不影响阻断行为与统计计数。
const (
	logRateLimitPerSec = 20
	logLimiterMaxKeys  = 4096
)

type logBucket struct {
	sec        int64
	count      int
	suppressed int
}

type safeLogRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*logBucket
}

var logLimiter = &safeLogRateLimiter{
	buckets: make(map[string]*logBucket),
}

// allow 返回是否应写出本条安全日志，以及上一窗口被抑制的条数。
func (l *safeLogRateLimiter) allow(key string) (emit bool, prevSuppressed int) {
	now := time.Now().Unix()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) >= logLimiterMaxKeys {
		// 淘汰过期槽位；若淘汰后仍满，对新键 fail-closed 抑制日志，避免清表被高基数 IP 绕过限流。
		for k, b := range l.buckets {
			if now-b.sec >= 2 {
				delete(l.buckets, k)
			}
		}
		if _, exists := l.buckets[key]; !exists && len(l.buckets) >= logLimiterMaxKeys {
			return false, 0
		}
	}

	b, ok := l.buckets[key]
	if !ok {
		l.buckets[key] = &logBucket{sec: now, count: 1}
		return true, 0
	}
	if b.sec != now {
		sup := b.suppressed
		b.sec = now
		b.count = 1
		b.suppressed = 0
		return true, sup
	}
	if b.count < logRateLimitPerSec {
		b.count++
		return true, 0
	}
	b.suppressed++
	return false, 0
}

func (l *safeLogRateLimiter) reset() {
	l.mu.Lock()
	l.buckets = make(map[string]*logBucket)
	l.mu.Unlock()
}

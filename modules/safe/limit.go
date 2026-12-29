package safe

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// limiterIdleTTL 是 per-IP 限流器的空闲回收阈值：超过它没有请求的
// IP 条目在周期清扫时删除，map 不随历史客户端无界增长。
const (
	limiterIdleTTL   = 5 * time.Minute
	limiterSweepStep = 30 * time.Second
	maxIPBuckets     = 100000
)

// ipLimiters 为每个客户端 IP 维护独立的令牌桶。
//
// 此前全进程共用一个 rate.Limiter，一个慢客户端就能把 burst 消耗光，
// 拒掉所有人；按 IP 分桶后各客户端互不影响。
type ipLimiters struct {
	mu        sync.Mutex
	limiters  map[string]*ipLimiter
	rate      rate.Limit
	burst     int
	lastSweep time.Time
}

type ipLimiter struct {
	lim      *rate.Limiter
	lastSeen time.Time
}

var g_ips = &ipLimiters{
	limiters: make(map[string]*ipLimiter),
	rate:     rate.Inf,
}

func limitInit() {
	runtimeOverlay.mu.Lock()
	limitInitLocked()
	runtimeOverlay.mu.Unlock()
}

func limitInitLocked() {
	cfg := config.Current().Limit
	r := cfg.Rate
	b := cfg.Burst
	if runtimeOverlay.rateSet {
		r, b = runtimeOverlay.rate, runtimeOverlay.burst
	}
	// rate > 0 而 burst <= 0 时默认按 burst = rate，避免 rate.NewLimiter(r, 0) 拦截 100% 流量。
	if r > 0 && b <= 0 {
		b = r
	}
	g_ips.mu.Lock()
	g_ips.rate = everyFromRate(r)
	g_ips.burst = b
	g_ips.resetBucketsLocked()
	g_ips.mu.Unlock()
}

// everyFromRate 把"每秒 rate 个请求"换算成 rate.Limit。
// rate<=0 时返回 Inf（不限流），与旧实现的行为一致。
func everyFromRate(rps int) rate.Limit {
	if rps <= 0 {
		return rate.Inf
	}
	return rate.Limit(rps)
}

// setRate 运行时调整限流参数并清空既有桶（新请求按新参数建桶）。
// 调用方负责参数校验与 overlay 记录。
func (il *ipLimiters) setRate(rate, burst int) {
	il.mu.Lock()
	defer il.mu.Unlock()
	il.rate = everyFromRate(rate)
	il.burst = burst
	il.resetBucketsLocked()
}

// resetBucketsLocked 清空全部 IP 桶，调用方必须已持锁。
func (il *ipLimiters) resetBucketsLocked() {
	il.limiters = make(map[string]*ipLimiter)
}

// state 返回当前限流参数与活跃桶数（供控制面查询）。
func (il *ipLimiters) state() RateLimitState {
	il.mu.Lock()
	defer il.mu.Unlock()
	r := 0
	if il.rate > 0 && il.rate != rate.Inf {
		r = int(il.rate)
	}
	return RateLimitState{Rate: r, Burst: il.burst, Buckets: len(il.limiters)}
}

// RateLimitState 是全局 per-IP 限流的状态采样。
type RateLimitState struct {
	Rate    int `json:"rate"`    // 每秒请求数；0 表示不限
	Burst   int `json:"burst"`   // 桶容量
	Buckets int `json:"buckets"` // 活跃 IP 桶数
}

// allow 报告该 IP 是否还能立即获得一个令牌。
func (il *ipLimiters) allow(ip string) bool {
	il.mu.Lock()
	defer il.mu.Unlock()

	// 未配置限流（rate.Inf）时直接放行，避免无意义创建 per-IP 桶占用内存。
	if il.rate == rate.Inf {
		return true
	}

	now := time.Now()
	if il.lastSweep.IsZero() || now.Sub(il.lastSweep) >= limiterSweepStep {
		il.sweepLocked(now)
	}
	l, ok := il.limiters[ip]
	if !ok {
		if len(il.limiters) >= maxIPBuckets {
			if now.Sub(il.lastSweep) >= time.Second {
				il.sweepLocked(now)
			}
			if len(il.limiters) >= maxIPBuckets {
				return false
			}
		}
		l = &ipLimiter{lim: rate.NewLimiter(il.rate, il.burst)}
		il.limiters[ip] = l
	}
	l.lastSeen = now
	return l.lim.Allow()
}

// sweepLocked 删除长时间不活跃的 IP 桶，调用方必须已持锁。
func (il *ipLimiters) sweepLocked(now time.Time) {
	il.lastSweep = now
	for ip, l := range il.limiters {
		if now.Sub(l.lastSeen) >= limiterIdleTTL {
			delete(il.limiters, ip)
		}
	}
}

func Bucket(ev *core.Event) bool {
	if isPreHTTPTrustedPeer(ev) {
		return true
	}
	stats.totalChecked.Add(1)

	// 检查是否允许进行下一个事件（按真实客户端 IP 分桶）
	if g_ips.allow(ClientIP(ev)) {
		return true
	}
	stats.rateLimitRejected.Add(1)

	if ev.RR.Req == nil {
		ev.RR.Req = request.RequestInit(false)
	}

	// write <403> and close
	logReject(ev, ReasonRateLimit, "servers_limit.limit")
	log := dynlog.DynLogger{}
	dynlog.Log(&log, ev)

	ev.RR.Res = response.DefaultTooMany()
	ev.WriteResponseClose(nil)
	return false
}

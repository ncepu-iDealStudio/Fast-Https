package safe

import (
	"fmt"
	"strings"
	"sync"

	"fast-https/config"
)

// rateOwnerTracker 记录当前限流运行时覆盖的写入所有者，便于 9E.5 撤销前校验
// 是否有管理员在外部改写了限流值，避免覆盖管理员新值。
var rateOwnerTracker = struct {
	mu    sync.Mutex
	owner string
	rate  int
	burst int
}{}

// RateLimitControlState 描述全局 per-IP 限流的运行时生效值、覆盖标记与磁盘配置值。
type RateLimitControlState struct {
	Rate          int    `json:"rate"`
	Burst         int    `json:"burst"`
	Buckets       int    `json:"buckets"`
	OverlayActive bool   `json:"overlay_active"`
	ConfigRate    int    `json:"config_rate"`
	ConfigBurst   int    `json:"config_burst"`
	Owner         string `json:"owner,omitempty"`
}

// RuntimeSafeSummary 是挂入 GET /runtime 的只读安全控制面摘要。
type RuntimeSafeSummary struct {
	GlobalRate        int    `json:"global_rate"`
	GlobalBurst       int    `json:"global_burst"`
	ActiveIPBuckets   int    `json:"active_ip_buckets"`
	OverlayActive     bool   `json:"overlay_active"`
	ConfigRate        int    `json:"config_rate"`
	ConfigBurst       int    `json:"config_burst"`
	Owner             string `json:"owner,omitempty"`
	TotalChecked      int64  `json:"total_checked"`
	RateLimitRejected int64  `json:"rate_limit_rejected"`
	BlacklistRejected int64  `json:"blacklist_rejected"`
	LocationRejected  int64  `json:"location_rejected"`
}

// SetGlobalRateLimitOwned 通过既有 SetGlobalRateLimit 协议设置全局 per-IP 限流，
// 同时记录受控操作所有者标识，供撤销前核对。
func SetGlobalRateLimitOwned(rate, burst int, owner string) error {
	if err := SetGlobalRateLimit(rate, burst); err != nil {
		return err
	}
	rateOwnerTracker.mu.Lock()
	rateOwnerTracker.owner = strings.TrimSpace(owner)
	rateOwnerTracker.rate = rate
	rateOwnerTracker.burst = burst
	rateOwnerTracker.mu.Unlock()
	return nil
}

// ClearGlobalRateLimit 撤销运行时全局 per-IP 限流覆盖，恢复继承当前磁盘配置（含不限流）。
func ClearGlobalRateLimit(reason string) error {
	runtimeOverlay.mu.Lock()
	runtimeOverlay.rateSet = false
	runtimeOverlay.rate = 0
	runtimeOverlay.burst = 0

	rateOwnerTracker.mu.Lock()
	rateOwnerTracker.owner = ""
	rateOwnerTracker.rate = 0
	rateOwnerTracker.burst = 0
	rateOwnerTracker.mu.Unlock()

	limitInitLocked()
	runtimeOverlay.mu.Unlock()

	detail := "restore_config_inheritance"
	if r := strings.TrimSpace(reason); r != "" {
		detail = fmt.Sprintf("restore_config_inheritance owner=%s", r)
	}
	logControl("clear_rate_limit", detail)
	return nil
}

// GetGlobalRateLimitControl 返回当前生效的全局 per-IP 限流、覆盖来源与磁盘配置对照。
func GetGlobalRateLimitControl() RateLimitControlState {
	st := GetGlobalRateLimit()
	ovSet, ovRate, ovBurst := rateOverlayState()
	cfg := config.Current().Limit
	owner := ""
	if ovSet {
		rateOwnerTracker.mu.Lock()
		if rateOwnerTracker.owner != "" && rateOwnerTracker.rate == ovRate && rateOwnerTracker.burst == ovBurst {
			owner = rateOwnerTracker.owner
		} else {
			owner = "external"
		}
		rateOwnerTracker.mu.Unlock()
	}
	return RateLimitControlState{
		Rate:          st.Rate,
		Burst:         st.Burst,
		Buckets:       st.Buckets,
		OverlayActive: ovSet,
		ConfigRate:    cfg.Rate,
		ConfigBurst:   cfg.Burst,
		Owner:         owner,
	}
}

// RuntimeControlSnapshot 返回可安全挂载到 /runtime 快照的只读限流与拒绝统计。
func RuntimeControlSnapshot() RuntimeSafeSummary {
	ctrl := GetGlobalRateLimitControl()
	return RuntimeSafeSummary{
		GlobalRate:        ctrl.Rate,
		GlobalBurst:       ctrl.Burst,
		ActiveIPBuckets:   ctrl.Buckets,
		OverlayActive:     ctrl.OverlayActive,
		ConfigRate:        ctrl.ConfigRate,
		ConfigBurst:       ctrl.ConfigBurst,
		Owner:             ctrl.Owner,
		TotalChecked:      stats.totalChecked.Load(),
		RateLimitRejected: stats.rateLimitRejected.Load(),
		BlacklistRejected: stats.blacklistRejected.Load(),
		LocationRejected:  stats.locationRejected.Load(),
	}
}

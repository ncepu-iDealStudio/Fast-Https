// Package safe 实现限流、临时黑名单与连接计数，
// 并提供控制面（agent/管理端）的运行时管理接口与状态收集。
package safe

import (
	"net"
	"net/netip"
	"strings"
	"sync/atomic"

	"fast-https/core"
	"fast-https/infra/logging"
)

// 安全日志里的 reason 取值。
const (
	ReasonRateLimit     = "rate_limit"
	ReasonLocationLimit = "location_limit"
	ReasonBlacklist     = "blacklist"
	ReasonControl       = "control"
)

// 数据面状态计数：控制面（agent/管理端）经 Snapshot 查询。
var stats struct {
	totalChecked             atomic.Int64
	blacklistRejected        atomic.Int64
	rateLimitRejected        atomic.Int64
	locationRejected         atomic.Int64
	locationCapacityRejected atomic.Int64
}

// StatsSnapshot 是数据面状态的一次采样，字段可 JSON 序列化，
// 供控制面直接回传。
type StatsSnapshot struct {
	TotalChecked             int64            `json:"total_checked"`
	BlacklistRejected        int64            `json:"blacklist_rejected"`
	RateLimitRejected        int64            `json:"rate_limit_rejected"`
	LocationRejected         int64            `json:"location_rejected"`
	LocationCapacityRejected int64            `json:"location_capacity_rejected,omitempty"`
	BlacklistSize            int              `json:"blacklist_size"`
	ActiveIPBuckets          int              `json:"active_ip_buckets"`
	GlobalRate               int              `json:"global_rate"`
	GlobalBurst              int              `json:"global_burst"`
	Blacklist                []BlacklistEntry `json:"blacklist"`
}

// AdmissionSnapshot 仅输出限流参数与拒绝计数，避免把黑名单和客户端信息带入运行快照。
type AdmissionSnapshot struct {
	Rate     int   `json:"rate"`
	Burst    int   `json:"burst"`
	Rejected int64 `json:"rejected_total"`
}

func Admission() AdmissionSnapshot {
	rl := GetGlobalRateLimit()
	return AdmissionSnapshot{Rate: rl.Rate, Burst: rl.Burst, Rejected: rl.TokenRejected}
}

// Snapshot 采样当前数据面状态。
func Snapshot() StatsSnapshot {
	rl := GetGlobalRateLimit()
	return StatsSnapshot{
		TotalChecked:             stats.totalChecked.Load(),
		BlacklistRejected:        stats.blacklistRejected.Load(),
		RateLimitRejected:        stats.rateLimitRejected.Load(),
		LocationRejected:         stats.locationRejected.Load(),
		LocationCapacityRejected: stats.locationCapacityRejected.Load(),
		BlacklistSize:            g_list.Size(),
		ActiveIPBuckets:          rl.Buckets,
		GlobalRate:               rl.Rate,
		GlobalBurst:              rl.Burst,
		Blacklist:                ListBlacklist(),
	}
}

// Init 按当前配置重建限流、计数与黑名单状态。
// 控制面的运行时变更以 overlay 形式在重建后重新应用。
func Init() {
	countsInit()
	limitInit()
	blacklistInit()
}

// RemoteIP 去掉端口并归一化客户端 IP（统一 IPv4-mapped IPv6 与 IPv6 缩写形式）。
// 严格仅基于直连 RemoteAddr，不无条件信任 X-Forwarded-For 等客户端可控首部。
func RemoteIP(ev *core.Event) string {
	if ev == nil || ev.Conn == nil || ev.Conn.RemoteAddr() == nil {
		return ""
	}
	return normalizeIP(ev.Conn.RemoteAddr().String())
}

// normalizeIP 去掉端口并将 IPv4-mapped IPv6（如 ::ffff:10.0.0.1）统一还原为规范字符串。
func normalizeIP(raw string) string {
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	} else {
		host = strings.Trim(raw, "[]")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().String()
	}
	return host
}

// logReject 向安全日志写一条拒绝事件，字段与访问日志、统一拒绝日志
// 保持一致：reason 保留给既有查询，reject_reason / rule / remote_ip
// 供 R-10 的统一口径检索。
func logReject(ev *core.Event, reason, rule string) {
	remoteIP := ""
	var conn net.Conn
	if ev != nil && ev.Conn != nil {
		conn = ev.Conn
		remoteIP = RemoteIP(ev)
	}
	logging.Safe().Warn().
		Str(logging.FieldRemoteAddr, remoteIP).
		Str(logging.FieldReason, reason).
		Str(logging.FieldRejectReason, reason).
		Str(logging.FieldRule, rule).
		Str(logging.FieldRemoteIP, logging.RemoteIP(conn)).
		Msg("connection rejected")
}

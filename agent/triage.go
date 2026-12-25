package main

import "time"

type ServiceIntent string

// Observation 为 Monitor 传输的单次证据。只消费明确声明的字段。
type Observation struct {
	At             time.Time `json:"at"`
	Collection     string    `json:"collection"`
	Instance       string    `json:"instance"`
	Process        string    `json:"process"`
	Probe          string    `json:"probe"`
	Memory         *uint64   `json:"memory_bytes"`
	CPUCores       *float64  `json:"cpu_cores,omitempty"`
	HostCPU        *float64  `json:"cpu_busy_ratio,omitempty"`
	HostMemory     *float64  `json:"memory_used_ratio,omitempty"`
	ActiveConns    *int64    `json:"active_connections,omitempty"`
	ActiveReqs     *int64    `json:"active_requests,omitempty"`
	HeapInUse      *uint64   `json:"heap_inuse_bytes,omitempty"`
	GCCount        *uint64   `json:"gc_cycles_total,omitempty"`
	GCPauseRatio   *float64  `json:"gc_pause_ratio,omitempty"`
	DiskUsed       *float64  `json:"disk_used_ratio,omitempty"`
	DiskAvailBytes *uint64   `json:"disk_available_bytes,omitempty"`
	Rates          *struct {
		QPS        float64  `json:"qps"`
		ErrorRatio *float64 `json:"http_5xx_ratio"`
	} `json:"rates"`
	Upstream *struct {
		Healthy   int `json:"healthy"`
		Unhealthy int `json:"unhealthy"`
		Unknown   int `json:"unknown"`
		HTTP5xx   int `json:"last_http_5xx"`
	} `json:"upstream"`
}

type incidentEvidence struct {
	HealthPort int               `json:"local_health_port,omitempty"`
	IncidentID string            `json:"incident_id,omitempty"`
	Intent     ServiceIntent     `json:"intent"`
	Interval   int64             `json:"interval_ms"`
	History    []Observation     `json:"history"`
	Recovering bool              `json:"recovering"`
	Overload   *OverloadEvidence `json:"overload,omitempty"`
}

type Decision struct {
	At             time.Time `json:"at"`
	Classification string    `json:"classification"`
	Reason         string    `json:"reason"`
	Action         string    `json:"action"`
	BlockedReason  string    `json:"blocked_reason"`
}

// 先按采集时刻检查证据连续性。延迟消费事件时不能把复查结果当作当时的现场。
func (e *incidentEvidence) evaluate(at time.Time) *Decision {
	if e == nil || e.Interval < 100 || len(e.History) == 0 || len(e.History) > 3 {
		return nil
	}
	for i, s := range e.History {
		if s.At.IsZero() || s.Collection == "" {
			return nil
		}
		if i > 0 {
			gap := s.At.Sub(e.History[i-1].At)
			if gap <= 0 || gap.Milliseconds()/3 > e.Interval {
				return nil
			}
		}
	}
	last := e.History[len(e.History)-1]
	if last.At.Sub(at).Abs() >= time.Millisecond {
		return nil
	}
	d := evaluateIncidentWithOverload(e.History, e.Intent, e.Overload)
	if e.Recovering && last.Collection == "ok" && (last.Probe == "" || last.Probe == "healthy") && d.Classification != "planned_stop" {
		d.Classification = "recovering"
		d.Reason = "等待同一实例连续两次通过采集和已启用的业务探测"
		d.Action = "observe"
	}
	return &d
}

// 输出只读建议。绝不把建议作为命令或审批步骤。
func evaluateIncident(history []Observation, intent ServiceIntent) Decision {
	return evaluateIncidentWithOverload(history, intent, nil)
}

func evaluateIncidentWithOverload(history []Observation, intent ServiceIntent, ov *OverloadEvidence) Decision {
	var last Observation
	if len(history) > 0 {
		last = history[len(history)-1]
	}
	decision := func(class, action, reason string) Decision {
		blocked := "当前阶段只读，未授权重启"
		switch intent {
		case "maintenance", "stopped":
			blocked = "服务处于维护或计划停止状态"
		case "running":
		default:
			blocked = "未确认服务期望运行"
		}
		return Decision{At: last.At, Classification: class, Reason: reason, Action: action, BlockedReason: blocked}
	}
	if len(history) == 0 {
		return decision("monitor_fault", "check_monitor", "缺少有效观测")
	}
	if intent == "maintenance" || intent == "stopped" {
		return decision("planned_stop", "record", "部署配置声明维护或计划停止")
	}
	continuous := func(matches func(Observation) bool) bool {
		if len(history) < 3 {
			return false
		}
		for _, s := range history[len(history)-3:] {
			if !matches(s) {
				return false
			}
		}
		return true
	}
	same := func(s Observation) bool { return s.Instance != "" && s.Instance == last.Instance }
	if last.Collection != "ok" {
		if last.Collection != "unreachable" {
			return decision("monitor_fault", "check_monitor", "快照内容、协议或响应状态异常")
		}
		if !continuous(func(s Observation) bool { return s.Collection == "unreachable" }) {
			return decision("observing", "observe", "管理接口失联，等待连续样本")
		}
		if last.Probe == "healthy" {
			return decision("management_unavailable", "check_management", "本地静态业务响应正常，管理接口持续失联")
		}
		if last.Probe == "invalid" {
			return decision("probe_invalid", "check_probe", "业务探针未返回预期的静态内容")
		}
		if intent == "running" && continuous(func(s Observation) bool { return s.Process == "absent" }) {
			return decision("process_missing", "check_manager", "持续缺少 PID 文件，需核实托管器状态与退出原因")
		}
		if continuous(func(s Observation) bool { return same(s) && s.Process == "alive" && s.Probe == "failed" }) {
			switch state, why := assessOutageOverload(history, ov); state {
			case "overload":
				return decision("overload_suspected", "defer_restart", "同一进程存活且双通道超时，但存在过载证据（"+why+"），暂缓重启并延迟复查")
			case "conflict":
				return decision("hang_uncertain", "manual_review", "同一进程存活且双通道超时，但系统资源证据不足或相互矛盾（"+why+"），转人工复核")
			default:
				return decision("hang_suspected", "manual_review", "同一进程存活，管理和业务探测连续三次失败且未见过载证据，需排除探针配置错误")
			}
		}
		return decision("unavailable_unknown", "check_service", "缺少足够的进程或业务证据，无法判断退出原因")
	}
	if last.Probe == "invalid" {
		return decision("probe_invalid", "check_probe", "静态探针未返回预期内容")
	}
	if last.Probe == "failed" {
		return decision("business_probe_failed", "check_probe", "管理接口可读，静态业务探测失败")
	}
	if len(history) > 1 {
		prev := history[len(history)-2]
		if prev.Collection == "ok" && prev.Instance != "" && last.Instance != "" && prev.Instance != last.Instance {
			return decision("instance_changed", "observe", "服务实例已变化，重新建立观测窗口")
		}
	}
	stable := func(s Observation) bool { return same(s) && s.Collection == "ok" }
	if continuous(func(s Observation) bool { return stable(s) && s.Upstream != nil && s.Upstream.Unhealthy > 0 }) {
		if continuous(func(s Observation) bool { return s.Upstream.Healthy == 0 && s.Upstream.Unknown == 0 }) {
			return decision("all_upstreams_unhealthy", "check_upstream", "连续三次观测到所有上游网络健康状态均异常")
		}
		return decision("upstream_failure", "check_upstream", "连续三次观测到部分上游不可用，需核实受影响的代理组")
	}
	if continuous(func(s Observation) bool { return stable(s) && s.Upstream != nil && s.Upstream.HTTP5xx > 0 }) {
		return decision("upstream_http_error", "check_upstream", "上游最近一次响应为 5xx，网络连通性与应用状态需分别检查")
	}
	if ov != nil && ov.State == "sustained" {
		return decision("overload_sustained", "check_capacity", "资源压力与服务质量连续多个窗口同时恶化，暂缓重启并建议限流或扩容")
	}
	if ov != nil && ov.DiskLow {
		return decision("disk_low", "check_disk", "日志或状态卷可用空间不足，请人工清理或扩容，不自动删除文件")
	}
	if ov != nil && ov.MemoryGrowth {
		return decision("memory_growth", "check_memory", "跨越多次 GC 后进程驻留内存与堆占用持续增长，建议排查缓存或泄漏，不凭单一曲线重启")
	}
	if continuous(func(s Observation) bool {
		return stable(s) && s.Rates != nil && s.Rates.ErrorRatio != nil && *s.Rates.ErrorRatio > 0
	}) {
		n := len(history)
		if history[n-3].Rates.QPS < history[n-2].Rates.QPS && history[n-2].Rates.QPS < last.Rates.QPS {
			return decision("load_rising", "observe", "请求速率连续上升且多个窗口出现 5xx，需核实负载")
		}
	}
	if continuous(func(s Observation) bool { return stable(s) && s.Memory != nil && s.Process == "alive" }) {
		n := len(history)
		if *history[n-3].Memory < *history[n-2].Memory && *history[n-2].Memory < *last.Memory {
			return decision("memory_rising", "observe", "同一实例连续三次内存读数递增，尚不能判定泄漏")
		}
	}
	return decision("normal", "observe", "管理接口可读，未发现持续异常")
}

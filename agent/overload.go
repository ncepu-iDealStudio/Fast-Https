package main

import (
	"fmt"
	"strings"
)

const (
	agentOutageHostCPUHigh   = 0.85
	agentOutageHostMemHigh   = 0.90
	agentOutageProcCPUHigh   = 0.50
	agentOutageProcCPUActive = 0.15
)

// OverloadEvidence 是 Monitor 传入的跨窗口过载、内存增长和磁盘压力摘要。
type OverloadEvidence struct {
	State               string   `json:"state,omitempty"`
	IncidentID          string   `json:"incident_id,omitempty"`
	ConfirmWindows      int      `json:"confirm_windows,omitempty"`
	PressureStreak      int      `json:"pressure_streak,omitempty"`
	WindowSeconds       float64  `json:"window_seconds,omitempty"`
	MakingProgress      *bool    `json:"making_progress,omitempty"`
	PreOutageOverload   bool     `json:"pre_outage_overload,omitempty"`
	PreOutageActiveReqs *int64   `json:"pre_outage_active_requests,omitempty"`
	OutageProcCPU       *float64 `json:"outage_process_cpu_cores,omitempty"`
	OutageHostCPU       *float64 `json:"outage_host_cpu_ratio,omitempty"`
	OutageHostMemory    *float64 `json:"outage_host_memory_ratio,omitempty"`
	OSReadingsAvailable bool     `json:"os_readings_available,omitempty"`
	QPS                 *float64 `json:"qps,omitempty"`
	P95MS               *float64 `json:"p95_le_ms,omitempty"`
	LatencyOverflow     bool     `json:"latency_overflow,omitempty"`
	ErrorRatio          *float64 `json:"http_5xx_ratio,omitempty"`
	ProcessCPU          *float64 `json:"process_cpu_cores,omitempty"`
	HostCPU             *float64 `json:"host_cpu_ratio,omitempty"`
	HostMemory          *float64 `json:"host_memory_ratio,omitempty"`
	MemoryGrowth        bool     `json:"memory_growth,omitempty"`
	DiskLow             bool     `json:"disk_low,omitempty"`
	DiskIncidentID      string   `json:"disk_incident_id,omitempty"`
	DiskRole            string   `json:"disk_role,omitempty"`
	DiskUsedRatio       *float64 `json:"disk_used_ratio,omitempty"`
	DiskAvailBytes      *uint64  `json:"disk_available_bytes,omitempty"`
	DiskDropBPS         *float64 `json:"disk_drop_bytes_per_second,omitempty"`
	Reason              string   `json:"reason,omitempty"`
}

// assessOutageOverload 核对双通道失联前后的系统资源与进程 CPU 证据。
// 返回 "overload"（暂缓重启）、"conflict"（证据矛盾/不足转人工）或 "clear"（已排除过载）。
func assessOutageOverload(history []Observation, ov *OverloadEvidence) (string, string) {
	if ov != nil {
		if ov.State == "outage_pressure" || ov.PreOutageOverload ||
			(ov.OutageHostCPU != nil && *ov.OutageHostCPU >= agentOutageHostCPUHigh) ||
			(ov.OutageHostMemory != nil && *ov.OutageHostMemory >= agentOutageHostMemHigh) ||
			(ov.OutageProcCPU != nil && *ov.OutageProcCPU >= agentOutageProcCPUHigh) {
			reason := ov.Reason
			if reason == "" {
				reason = "outage_resource_pressure"
			}
			return "overload", reason
		}
		if ov.State == "conflict" ||
			(ov.OutageProcCPU != nil && *ov.OutageProcCPU >= agentOutageProcCPUActive) {
			reason := ov.Reason
			if reason == "" {
				reason = "conflicting_outage_readings"
			}
			return "conflict", reason
		}
	}
	// 同时检查最近 3 次失联观测本身自带的 OS 读数，避免仅靠摘要字段遗漏。
	start := max(0, len(history)-3)
	moderateCPU := false
	for _, s := range history[start:] {
		if s.HostCPU != nil && *s.HostCPU >= agentOutageHostCPUHigh {
			return "overload", "host_cpu_saturated"
		}
		if s.HostMemory != nil && *s.HostMemory >= agentOutageHostMemHigh {
			return "overload", "host_memory_saturated"
		}
		if s.CPUCores != nil {
			if *s.CPUCores >= agentOutageProcCPUHigh {
				return "overload", "process_cpu_busy"
			}
			if *s.CPUCores >= agentOutageProcCPUActive {
				moderateCPU = true
			}
		}
	}
	if moderateCPU {
		return "conflict", "moderate_process_cpu_during_outage"
	}
	return "clear", ""
}

// formatOverloadAlertDetail 只格式化受校验的数值字段，绝不拼接原始消息、路径或模型文本。
func formatOverloadAlertDetail(ov *OverloadEvidence) string {
	if ov == nil {
		return ""
	}
	var parts []string
	if ov.WindowSeconds > 0 {
		parts = append(parts, fmt.Sprintf("窗口=%.0fs", ov.WindowSeconds))
	}
	if ov.QPS != nil && *ov.QPS >= 0 {
		parts = append(parts, fmt.Sprintf("QPS=%.1f", *ov.QPS))
	}
	if ov.P95MS != nil && *ov.P95MS >= 0 {
		parts = append(parts, fmt.Sprintf("P95<=%.0fms", *ov.P95MS))
	} else if ov.LatencyOverflow {
		parts = append(parts, "P95=超桶上限")
	}
	if ov.ErrorRatio != nil && *ov.ErrorRatio >= 0 && *ov.ErrorRatio <= 1 {
		parts = append(parts, fmt.Sprintf("5xx=%.1f%%", *ov.ErrorRatio*100))
	}
	if ov.ProcessCPU != nil && *ov.ProcessCPU >= 0 {
		parts = append(parts, fmt.Sprintf("进程CPU=%.2f核", *ov.ProcessCPU))
	}
	if ov.HostCPU != nil && *ov.HostCPU >= 0 && *ov.HostCPU <= 1 {
		parts = append(parts, fmt.Sprintf("系统CPU=%.1f%%", *ov.HostCPU*100))
	}
	if ov.HostMemory != nil && *ov.HostMemory >= 0 && *ov.HostMemory <= 1 {
		parts = append(parts, fmt.Sprintf("系统内存=%.1f%%", *ov.HostMemory*100))
	}
	if ov.MakingProgress != nil {
		if *ov.MakingProgress {
			parts = append(parts, "业务进展=仍有完成响应")
		} else {
			parts = append(parts, "业务进展=窗口无完成响应")
		}
	}
	return strings.Join(parts, " ")
}

// formatDiskAlertDetail 只允许固定卷角色名与校验过的数字，不暴露目录路径。
func formatDiskAlertDetail(ov *OverloadEvidence) string {
	if ov == nil {
		return ""
	}
	var parts []string
	switch ov.DiskRole {
	case "logs", "state", "logs+state":
		parts = append(parts, "卷="+ov.DiskRole)
	}
	if ov.DiskUsedRatio != nil && *ov.DiskUsedRatio >= 0 && *ov.DiskUsedRatio <= 1 {
		parts = append(parts, fmt.Sprintf("占用=%.1f%%", *ov.DiskUsedRatio*100))
	}
	if ov.DiskAvailBytes != nil {
		parts = append(parts, fmt.Sprintf("可用=%.1fMiB", float64(*ov.DiskAvailBytes)/(1<<20)))
	}
	if ov.DiskDropBPS != nil && *ov.DiskDropBPS > 0 {
		parts = append(parts, fmt.Sprintf("下降=%.2fMiB/s", *ov.DiskDropBPS/(1<<20)))
	}
	return strings.Join(parts, " ")
}

package main

import (
	"fmt"
	"math"
	"time"
)

// 过载、内存增长与磁盘空间不足的默认校准阈值。
// 采样间隔 1s 对应连续 5 个窗口（5s，沿用 6A 候选）；5s 间隔对应连续 3 个窗口（15s）。
const (
	overloadMinCompleted   uint64  = 20
	overloadHostCPUHigh    float64 = 0.85
	overloadHostCPURecover float64 = 0.72
	overloadHostMemHigh    float64 = 0.90
	overloadHostMemRecover float64 = 0.76
	overloadProcCPUHigh    float64 = 0.70
	overloadProcCPURecover float64 = 0.55
	overloadOutageProcCPU  float64 = 0.50
	overloadConflictCPU    float64 = 0.15
	overloadGCPauseHigh    float64 = 0.10
	overloadGCPauseRecover float64 = 0.05
	overloadLatencyP95MS   float64 = 100.0
	overloadFiveXXRecover  float64 = 0.01
	overloadActiveConns    int64   = 256
	overloadActiveReqs     int64   = 64
	overloadRecoverWins    int     = 2

	memGrowthMinBytes uint64 = 8 << 20
	memGrowthMinGC    uint64 = 2

	diskUsedHigh      float64 = 0.90
	diskUsedRecover   float64 = 0.85
	diskAvailLow      uint64  = 256 << 20
	diskAvailRecover  uint64  = 512 << 20
	diskConfirmStreak int     = 3
)

// OverloadStatus 是跨窗口的过载、内存增长与磁盘压力摘要，供 Agent 联合判定和卡死重启门禁使用。
type OverloadStatus struct {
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

type memPoint struct {
	at        time.Time
	rss       uint64
	heap      uint64
	gcCount   uint64
	hostAvail *uint64
}

type diskPoint struct {
	at    time.Time
	avail uint64
}

type overloadTracker struct {
	interval       time.Duration
	fiveXXHigh     float64
	confirmWindows int

	lastAt       time.Time
	lastInstance string

	// 持续过载状态机
	pressureStreak int
	recoverStreak  int
	overloadActive bool
	overloadID     string
	overloadStart  time.Time

	// 失联前状态缓存，用于在管理面超时期间区分“过载导致双通道超时”与“真实进程卡死”
	lastHealthyAt       time.Time
	lastHealthyInstance string
	lastHadPressure     bool
	lastPressureWeak    bool
	lastActiveReqs      *int64
	everHadOSReadings   bool

	// 跨多轮 GC 的内存增长窗口
	memWindow []memPoint

	// 磁盘空间不足状态机
	diskLowStreak int
	diskRecStreak int
	diskLowActive bool
	diskID        string
	diskPrev      map[string]diskPoint
}

func newOverloadTracker(cfg Config) *overloadTracker {
	iv := cfg.Interval.D()
	if iv <= 0 {
		iv = DefaultInterval
	}
	ratio := cfg.FiveXXRatio
	if ratio <= 0 {
		ratio = DefaultFiveXXRatio
	}
	return &overloadTracker{
		interval:       iv,
		fiveXXHigh:     ratio,
		confirmWindows: overloadConfirmForInterval(iv),
		diskPrev:       map[string]diskPoint{},
	}
}

// overloadConfirmForInterval 1s 采样取 5 个窗口（5s），5s 采样取 3 个窗口（15s），
// 兼顾短突发抑制与默认周期的识别延迟。
func overloadConfirmForInterval(interval time.Duration) int {
	sec := interval.Seconds()
	if sec <= 0 {
		return 5
	}
	n := int(math.Ceil(5.0 / sec))
	if n < 3 {
		return 3
	}
	if n > 5 {
		return 5
	}
	return n
}

func (t *overloadTracker) resetInstance() {
	t.pressureStreak = 0
	t.recoverStreak = 0
	t.overloadActive = false
	t.overloadID = ""
	t.overloadStart = time.Time{}
	t.memWindow = nil
	t.lastHadPressure = false
	t.lastPressureWeak = false
	t.lastActiveReqs = nil
	t.everHadOSReadings = false
}

func (t *overloadTracker) Observe(obs Observation, l Latest, eng *Engine) (*OverloadStatus, []Event) {
	var events []Event
	if !t.lastAt.IsZero() && (!obs.At.After(t.lastAt) || obs.At.Sub(t.lastAt) > 3*t.interval) {
		t.pressureStreak = 0
		t.recoverStreak = 0
		t.memWindow = nil
		t.diskLowStreak = 0
		t.diskRecStreak = 0
	}
	t.lastAt = obs.At

	curInst := obs.Process.Identity
	if curInst == "" && obs.Kind == CollectOK && l.Server != nil && l.Server.PID > 0 && l.Server.StartedAt != "" {
		curInst = fmt.Sprintf("%d/%s", l.Server.PID, l.Server.StartedAt)
	}
	if curInst != "" && t.lastInstance != "" && curInst != t.lastInstance {
		// 实例切换（已重启）：重置过载与内存趋势，但保留磁盘状态。
		t.resetInstance()
	}
	if curInst != "" {
		t.lastInstance = curInst
	}

	st := &OverloadStatus{
		State:          "normal",
		ConfirmWindows: t.confirmWindows,
	}

	// 1. 磁盘空间不足检测（不依赖 /runtime 成功，也绝不自动删除文件）
	if diskEv, ok := t.observeDisk(obs, l, eng, st); ok {
		events = append(events, diskEv)
	}

	// 读取当前 OS 指标
	var procCPU, hostCPU, hostMem *float64
	if l.Process.State == "alive" && l.Process.CPUCores != nil {
		procCPU = ptr(*l.Process.CPUCores)
	}
	if l.System != nil {
		if l.System.CPURatio != nil {
			hostCPU = ptr(*l.System.CPURatio)
		}
		if l.System.Memory != nil {
			hostMem = ptr(l.System.Memory.UsedRatio)
		}
	}
	osAvail := procCPU != nil || hostCPU != nil || hostMem != nil
	if osAvail {
		t.everHadOSReadings = true
	}
	st.OSReadingsAvailable = osAvail
	st.ProcessCPU = procCPU
	st.HostCPU = hostCPU
	st.HostMemory = hostMem

	// 2. 采集失败路径：结合失联前负载进展与失联期间 OS 读数，判断是否过载或证据冲突
	if obs.Kind != CollectOK {
		t.pressureStreak = 0
		t.recoverStreak = 0
		t.memWindow = nil

		st.OutageProcCPU = procCPU
		st.OutageHostCPU = hostCPU
		st.OutageHostMemory = hostMem

		samePreInst := curInst != "" && curInst == t.lastHealthyInstance
		recentPre := samePreInst && !t.lastHealthyAt.IsZero() && obs.At.Sub(t.lastHealthyAt) >= 0 && obs.At.Sub(t.lastHealthyAt) <= 6*t.interval
		if recentPre {
			st.PreOutageOverload = t.lastHadPressure
			st.PreOutageActiveReqs = t.lastActiveReqs
		}

		outageSaturated := (hostCPU != nil && *hostCPU >= overloadHostCPUHigh) ||
			(hostMem != nil && *hostMem >= overloadHostMemHigh) ||
			(procCPU != nil && *procCPU >= overloadOutageProcCPU)
		outageConflict := (procCPU != nil && *procCPU >= overloadConflictCPU && *procCPU < overloadOutageProcCPU) ||
			(recentPre && t.lastPressureWeak && !t.lastHadPressure) ||
			(t.everHadOSReadings && !osAvail && l.Process.State == "alive")

		switch {
		case st.PreOutageOverload || outageSaturated:
			st.State = "outage_pressure"
			if st.PreOutageOverload && outageSaturated {
				st.Reason = "pre_outage_and_os_saturated"
			} else if st.PreOutageOverload {
				st.Reason = "pre_outage_overload"
			} else {
				st.Reason = "outage_os_pressure"
			}
		case outageConflict:
			st.State = "conflict"
			if t.everHadOSReadings && !osAvail {
				st.Reason = "os_readings_missing_during_outage"
			} else if procCPU != nil && *procCPU >= overloadConflictCPU {
				st.Reason = "moderate_process_cpu_during_outage"
			} else {
				st.Reason = "elevated_pre_outage_pressure"
			}
		}
		return st, events
	}

	// 3. /runtime 正常路径：评估持续过载与多轮 GC 内存增长
	if l.Rates != nil {
		st.QPS = ptr(l.Rates.QPS)
		st.ErrorRatio = l.Rates.ErrorRatio
		if l.Rates.Latency != nil {
			st.P95MS = l.Rates.Latency.P95
			st.LatencyOverflow = l.Rates.Latency.Samples >= overloadMinCompleted && l.Rates.Latency.P95 == nil
		}
		progress := l.Rates.Completed > 0
		st.MakingProgress = &progress
	}

	var activeConns, activeReqs int64
	if l.Connections != nil {
		activeConns = l.Connections.Active
	}
	if l.Requests != nil {
		activeReqs = l.Requests.Active
	}

	// 判断是否仅为上游故障（本机静态探针健康且无本机资源饱和时，不把上游慢/5xx 误判为本机过载）
	localSaturated := (hostCPU != nil && *hostCPU >= overloadHostCPUHigh) ||
		(hostMem != nil && *hostMem >= overloadHostMemHigh) ||
		(procCPU != nil && *procCPU >= overloadProcCPUHigh) ||
		(l.GC != nil && l.GC.PauseRatio >= overloadGCPauseHigh)
	highConcurrency := activeConns >= overloadActiveConns || activeReqs >= overloadActiveReqs
	resourcePressure := localSaturated || highConcurrency

	upstreamOnly := (obs.Probe == "" || obs.Probe == "healthy") && l.Upstream != nil &&
		(l.Upstream.Unhealthy > 0 || l.Upstream.HTTP5xx > 0) && !localSaturated

	qualityDegraded := false
	if l.Rates != nil {
		if l.Rates.Latency != nil && l.Rates.Latency.Samples >= overloadMinCompleted {
			if l.Rates.Latency.P95 == nil || *l.Rates.Latency.P95 > overloadLatencyP95MS {
				qualityDegraded = true
			}
		}
		if l.Rates.Completed >= overloadMinCompleted && l.Rates.ErrorRatio != nil && *l.Rates.ErrorRatio >= t.fiveXXHigh {
			qualityDegraded = true
		}
		if l.Rates.Completed == 0 && activeReqs > 0 && resourcePressure {
			qualityDegraded = true
		}
	}

	// 缓存最近健康态证据供后续失联瞬间判断
	t.lastHealthyAt = obs.At
	t.lastHealthyInstance = curInst
	t.lastActiveReqs = ptr(activeReqs)

	overloadedNow := resourcePressure && qualityDegraded && !upstreamOnly && !eng.configuredStop
	if overloadedNow {
		if t.pressureStreak == 0 {
			t.overloadStart = obs.At
		}
		t.pressureStreak++
		t.recoverStreak = 0
	} else {
		t.pressureStreak = 0
		if t.overloadActive {
			healthyNow := (hostCPU == nil || *hostCPU < overloadHostCPURecover) &&
				(hostMem == nil || *hostMem < overloadHostMemRecover) &&
				(procCPU == nil || *procCPU < overloadProcCPURecover) &&
				(l.GC == nil || l.GC.PauseRatio < overloadGCPauseRecover) &&
				(l.Rates == nil || l.Rates.ErrorRatio == nil || *l.Rates.ErrorRatio <= overloadFiveXXRecover) &&
				(l.Rates == nil || l.Rates.Latency == nil || l.Rates.Latency.Samples < overloadMinCompleted ||
					(l.Rates.Latency.P95 != nil && *l.Rates.Latency.P95 <= overloadLatencyP95MS))
			if healthyNow {
				t.recoverStreak++
			} else {
				t.recoverStreak = 0
			}
		}
	}

	t.lastHadPressure = t.overloadActive || t.pressureStreak >= 2
	t.lastPressureWeak = !t.lastHadPressure && (resourcePressure || qualityDegraded)

	st.PressureStreak = t.pressureStreak
	if t.overloadActive && !t.overloadStart.IsZero() {
		st.WindowSeconds = obs.At.Sub(t.overloadStart).Seconds() + t.interval.Seconds()
	} else if t.pressureStreak > 0 {
		st.WindowSeconds = float64(t.pressureStreak) * t.interval.Seconds()
	}

	if !t.overloadActive && t.pressureStreak >= t.confirmWindows {
		t.overloadActive = true
		t.recoverStreak = 0
		t.overloadID = eventID(Event{
			Type:    EventHighLoad,
			Rule:    EventHighLoad,
			Message: eng.endpoint + " " + obs.At.UTC().Format(time.RFC3339Nano),
			Summary: summaryOf(obs.Snapshot),
		})
		msg := formatOverloadMessage(st, t.confirmWindows, t.interval)
		if ev, ok := eng.fireWithIncident(obs, EventHighLoad, "warning", msg, summaryOf(obs.Snapshot), t.overloadID, true); ok {
			events = append(events, ev)
		}
	} else if t.overloadActive && t.recoverStreak >= overloadRecoverWins {
		oldID := t.overloadID
		t.overloadActive = false
		t.recoverStreak = 0
		t.overloadID = ""
		t.overloadStart = time.Time{}
		if ev, ok := eng.fireWithIncident(obs, EventHighLoadRecovered, "info", "sustained overload recovered for two consecutive windows", summaryOf(obs.Snapshot), oldID, false); ok {
			events = append(events, ev)
		}
	}

	if t.overloadActive {
		st.State = "sustained"
		st.IncidentID = t.overloadID
		st.Reason = "sustained_resource_and_quality_degradation"
	}

	// 4. 内存持续增长检测（需跨越至少 2 轮 GC 且堆与 RSS 同步上升，绝不单凭单曲线重启）
	if memEv, ok := t.observeMemoryGrowth(obs, l, eng, st); ok {
		events = append(events, memEv)
	}

	if st.State == "normal" && st.PressureStreak == 0 && !st.MemoryGrowth && !st.DiskLow {
		return nil, events
	}
	return st, events
}

func (t *overloadTracker) observeMemoryGrowth(obs Observation, l Latest, eng *Engine, st *OverloadStatus) (Event, bool) {
	if eng.configuredStop || l.Process.State != "alive" || l.Process.MemoryBytes == nil || l.Go == nil ||
		l.Go.HeapInUseBytes == nil || l.Go.GCCount == nil {
		t.memWindow = nil
		return Event{}, false
	}
	var hostAvail *uint64
	if l.System != nil && l.System.Memory != nil {
		hostAvail = ptr(l.System.Memory.Available)
	}
	pt := memPoint{
		at:        obs.At,
		rss:       *l.Process.MemoryBytes,
		heap:      *l.Go.HeapInUseBytes,
		gcCount:   *l.Go.GCCount,
		hostAvail: hostAvail,
	}
	if n := len(t.memWindow); n > 0 {
		prev := t.memWindow[n-1]
		if pt.gcCount < prev.gcCount || pt.rss < prev.rss {
			t.memWindow = []memPoint{pt}
			return Event{}, false
		}
	}
	t.memWindow = append(t.memWindow, pt)
	if len(t.memWindow) > t.confirmWindows {
		t.memWindow = t.memWindow[len(t.memWindow)-t.confirmWindows:]
	}
	if len(t.memWindow) < t.confirmWindows {
		return Event{}, false
	}
	first, last := t.memWindow[0], t.memWindow[len(t.memWindow)-1]
	rssDelta := last.rss - first.rss
	if last.gcCount < first.gcCount+memGrowthMinGC || last.heap <= first.heap {
		return Event{}, false
	}
	if rssDelta < memGrowthMinBytes && rssDelta*10 < first.rss {
		return Event{}, false
	}
	if first.hostAvail != nil && last.hostAvail != nil && *last.hostAvail >= *first.hostAvail {
		return Event{}, false
	}
	st.MemoryGrowth = true
	msg := fmt.Sprintf("process RSS grew by %.2f MiB and heap grew after %d GC cycles; inspect cache or leaks (no restart)",
		float64(rssDelta)/(1<<20), last.gcCount-first.gcCount)
	return eng.fire(obs, EventMemoryGrowth, "warning", msg, summaryOf(obs.Snapshot), true)
}

func (t *overloadTracker) observeDisk(obs Observation, l Latest, eng *Engine, st *OverloadStatus) (Event, bool) {
	if l.System == nil || len(l.System.Disks) == 0 {
		return Event{}, false
	}
	worst := l.System.Disks[0]
	for _, d := range l.System.Disks[1:] {
		if d.UsedRatio > worst.UsedRatio || (d.UsedRatio == worst.UsedRatio && d.Available < worst.Available) {
			worst = d
		}
	}
	var dropBPS *float64
	if prev, ok := t.diskPrev[worst.Role]; ok {
		dt := obs.At.Sub(prev.at).Seconds()
		if dt > 0 && dt <= 3*t.interval.Seconds() && prev.avail > worst.Available {
			dropBPS = ptr(float64(prev.avail-worst.Available) / dt)
		}
	}
	t.diskPrev[worst.Role] = diskPoint{at: obs.At, avail: worst.Available}

	lowNow := worst.UsedRatio >= diskUsedHigh || worst.Available <= diskAvailLow
	recoveredNow := worst.UsedRatio < diskUsedRecover && worst.Available > diskAvailRecover

	if lowNow {
		t.diskLowStreak++
		t.diskRecStreak = 0
	} else {
		t.diskLowStreak = 0
		if t.diskLowActive && recoveredNow {
			t.diskRecStreak++
		} else {
			t.diskRecStreak = 0
		}
	}

	if !t.diskLowActive && t.diskLowStreak >= diskConfirmStreak {
		t.diskLowActive = true
		t.diskRecStreak = 0
		t.diskID = eventID(Event{
			Type:    EventDiskLow,
			Rule:    EventDiskLow,
			Message: eng.endpoint + " " + worst.Role + " " + obs.At.UTC().Format(time.RFC3339Nano),
		})
		st.DiskLow = true
		st.DiskIncidentID = t.diskID
		st.DiskRole = worst.Role
		st.DiskUsedRatio = ptr(worst.UsedRatio)
		st.DiskAvailBytes = ptr(worst.Available)
		st.DiskDropBPS = dropBPS
		msg := fmt.Sprintf("disk %s low space: %.1f%% used, %.1f MiB available",
			worst.Role, worst.UsedRatio*100, float64(worst.Available)/(1<<20))
		return eng.fireWithIncident(obs, EventDiskLow, "warning", msg, nil, t.diskID, true)
	}
	if t.diskLowActive && t.diskRecStreak >= overloadRecoverWins {
		oldID := t.diskID
		t.diskLowActive = false
		t.diskRecStreak = 0
		t.diskID = ""
		st.DiskRole = worst.Role
		st.DiskUsedRatio = ptr(worst.UsedRatio)
		st.DiskAvailBytes = ptr(worst.Available)
		msg := fmt.Sprintf("disk %s space recovered: %.1f%% used, %.1f MiB available",
			worst.Role, worst.UsedRatio*100, float64(worst.Available)/(1<<20))
		return eng.fireWithIncident(obs, EventDiskLowRecovered, "info", msg, nil, oldID, false)
	}
	if t.diskLowActive {
		st.DiskLow = true
		st.DiskIncidentID = t.diskID
		st.DiskRole = worst.Role
		st.DiskUsedRatio = ptr(worst.UsedRatio)
		st.DiskAvailBytes = ptr(worst.Available)
		st.DiskDropBPS = dropBPS
	}
	return Event{}, false
}

func formatOverloadMessage(st *OverloadStatus, windows int, interval time.Duration) string {
	msg := fmt.Sprintf("sustained overload for %d windows (%.0fs)", windows, float64(windows)*interval.Seconds())
	if st.QPS != nil {
		msg += fmt.Sprintf(" qps=%.1f", *st.QPS)
	}
	if st.P95MS != nil {
		msg += fmt.Sprintf(" p95<=%.0fms", *st.P95MS)
	} else if st.LatencyOverflow {
		msg += " p95=overflow"
	}
	if st.ErrorRatio != nil {
		msg += fmt.Sprintf(" 5xx=%.1f%%", *st.ErrorRatio*100)
	}
	if st.ProcessCPU != nil {
		msg += fmt.Sprintf(" proc_cpu=%.2fc", *st.ProcessCPU)
	}
	if st.HostCPU != nil {
		msg += fmt.Sprintf(" host_cpu=%.1f%%", *st.HostCPU*100)
	}
	return msg
}

package agentview

import "time"

type Resources struct {
	System   *SystemMetrics   `json:"system,omitempty"`
	LastGo   string           `json:"go_last_success_at,omitempty"`
	Go       *GoMetrics       `json:"go_runtime,omitempty"`
	GC       *GCWindow        `json:"gc_window,omitempty"`
	Overload *OverloadMetrics `json:"overload,omitempty"`
}

type OverloadMetrics struct {
	State          string   `json:"state,omitempty"`
	IncidentID     string   `json:"incident_id,omitempty"`
	ConfirmWindows int      `json:"confirm_windows,omitempty"`
	PressureStreak int      `json:"pressure_streak,omitempty"`
	WindowSeconds  float64  `json:"window_seconds,omitempty"`
	MakingProgress *bool    `json:"making_progress,omitempty"`
	MemoryGrowth   bool     `json:"memory_growth,omitempty"`
	DiskLow        bool     `json:"disk_low,omitempty"`
	DiskRole       string   `json:"disk_role,omitempty"`
	DiskDropBPS    *float64 `json:"disk_drop_bytes_per_second,omitempty"`
	Reason         string   `json:"reason,omitempty"`
}
type SystemMetrics struct {
	SampledAt string    `json:"sampled_at"`
	CPURatio  *float64  `json:"cpu_busy_ratio,omitempty"`
	Memory    *Capacity `json:"memory,omitempty"`
	Disks     []struct {
		Role string `json:"role"`
		Capacity
	} `json:"disks,omitempty"`
}
type Capacity struct {
	Total     *uint64  `json:"total_bytes,omitempty"`
	Available *uint64  `json:"available_bytes,omitempty"`
	UsedRatio *float64 `json:"used_ratio,omitempty"`
}
type GoMetrics struct {
	Goroutines     *uint64 `json:"goroutines,omitempty"`
	HeapInUseBytes *uint64 `json:"heap_inuse_bytes,omitempty"`
	GCCount        *uint64 `json:"gc_cycles_total,omitempty"`
	PauseNS        *uint64 `json:"gc_pause_ns_total,omitempty"`
}
type GCWindow struct {
	CyclesPerSecond *float64 `json:"gc_cycles_per_second,omitempty"`
	PauseRatio      *float64 `json:"gc_pause_ratio,omitempty"`
}

func resourceFresh(at string, now time.Time, intervalMS int64) bool {
	t, err := time.Parse(time.RFC3339Nano, at)
	return err == nil && !t.After(now) && now.Sub(t).Milliseconds()/3 < intervalMS
}

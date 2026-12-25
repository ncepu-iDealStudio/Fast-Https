package main

import (
	"net"
	"net/url"
	"time"
)

type Capacity struct {
	Total     uint64  `json:"total_bytes"`
	Available uint64  `json:"available_bytes"`
	UsedRatio float64 `json:"used_ratio"`
}
type DiskSample struct {
	Role string `json:"role"`
	Capacity
}
type SystemSample struct {
	SampledAt time.Time    `json:"sampled_at"`
	CPURatio  *float64     `json:"cpu_busy_ratio,omitempty"`
	Memory    *Capacity    `json:"memory,omitempty"`
	Disks     []DiskSample `json:"disks,omitempty"`
}

type GoSample struct {
	Goroutines     *uint64 `json:"goroutines,omitempty"`
	HeapInUseBytes *uint64 `json:"heap_inuse_bytes,omitempty"`
	GCCount        *uint64 `json:"gc_cycles_total,omitempty"`
	PauseNS        *uint64 `json:"gc_pause_ns_total,omitempty"`
}
type GCWindow struct {
	CyclesPerSecond float64 `json:"gc_cycles_per_second"`
	PauseRatio      float64 `json:"gc_pause_ratio"`
}
type cpuTimes struct{ Total, Idle uint64 }
type resourceBaseline struct {
	at      time.Time
	cpu     cpuTimes
	process ProcessSample
}

func ptr[T any](v T) *T { return &v }
func capacity(total, available uint64) *Capacity {
	if total == 0 || available > total {
		return nil
	}
	return &Capacity{total, available, float64(total-available) / float64(total)}
}
func sampleVolumes(logs, state string, read func(string) (uint64, *Capacity)) []DiskSample {
	var out []DiskSample
	lID, l := read(logs)
	sID, s := read(state)
	if l != nil && s != nil && lID == sID && l.Total == s.Total {
		return []DiskSample{{"logs+state", *l}}
	}
	if l != nil {
		out = append(out, DiskSample{"logs", *l})
	}
	if s != nil {
		out = append(out, DiskSample{"state", *s})
	}
	return out
}

// 网络卷的系统调用可能无法取消。每个 Runner 最多保留一个未完成的探测，丢弃迟到的结果。
type volumeProbe struct {
	pending chan []DiskSample
	timeout time.Duration
}

func (p *volumeProbe) sample(logs, state string, read func(string) (uint64, *Capacity)) []DiskSample {
	if p.pending != nil {
		select {
		case <-p.pending:
		default:
			return nil
		}
	}
	wait := p.timeout
	if wait <= 0 {
		wait = 150 * time.Millisecond
	}
	ch := make(chan []DiskSample, 1)
	p.pending = ch
	go func() { ch <- sampleVolumes(logs, state, read) }()
	select {
	case d := <-ch:
		p.pending = nil
		return d
	case <-time.After(wait):
		return nil
	}
}

func busyRatio(a, b cpuTimes) *float64 {
	if a.Total == 0 || b.Total <= a.Total || b.Idle < a.Idle {
		return nil
	}
	total, idle := b.Total-a.Total, b.Idle-a.Idle
	if idle > total {
		return nil
	}
	return ptr(float64(total-idle) / float64(total))
}
func processCores(a, b ProcessSample, interval time.Duration) *float64 {
	elapsed := b.SampledAt.Sub(a.SampledAt)
	if a.Identity == "" || a.Identity != b.Identity || a.cpuSeconds == nil || b.cpuSeconds == nil || *a.cpuSeconds > *b.cpuSeconds || elapsed <= 0 || elapsed >= 3*interval {
		return nil
	}
	return ptr((*b.cpuSeconds - *a.cpuSeconds) / elapsed.Seconds())
}
func gcWindow(a, b *GoSample, seconds float64) *GCWindow {
	if seconds <= 0 || a == nil || b == nil || a.GCCount == nil || b.GCCount == nil || a.PauseNS == nil || b.PauseNS == nil || *b.GCCount < *a.GCCount || *b.PauseNS < *a.PauseNS {
		return nil
	}
	return &GCWindow{float64(*b.GCCount-*a.GCCount) / seconds, float64(*b.PauseNS-*a.PauseNS) / 1e9 / seconds}
}

func localEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost")
}

// 进程和机器的计数不依赖 /runtime 成功。远端目标不能混入本机资源。
func (r *Runner) resources(l *Latest) {
	if !localEndpoint(r.col.URL) {
		r.baseline = resourceBaseline{}
		return
	}
	now := r.clk.Now()
	cpu, mem := readSystem()
	sys := &SystemSample{SampledAt: now, Memory: mem, Disks: r.volumes.sample(r.cfg.LogDir, r.cfg.AgentStateDir, readVolume)}
	prev := r.baseline
	if age := now.Sub(prev.at); age > 0 && age < 3*r.cfg.Interval.D() {
		sys.CPURatio = busyRatio(prev.cpu, cpu)
	}
	l.Process.CPUCores = processCores(prev.process, l.Process, r.cfg.Interval.D())
	r.baseline = resourceBaseline{now, cpu, l.Process}
	l.System = sys
}

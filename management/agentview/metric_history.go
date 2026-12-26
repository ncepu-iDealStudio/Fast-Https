package agentview

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"time"
)

type HistorySample struct {
	Generation   *uint64   `json:"config_generation,omitempty"`
	RateLimit    *int64    `json:"rate_limit,omitempty"`
	Burst        *int64    `json:"burst,omitempty"`
	Seconds      *float64  `json:"window_seconds,omitempty"`
	Completed    *uint64   `json:"completed_responses,omitempty"`
	RateRejected *int64    `json:"rate_rejected,omitempty"`
	P95          *float64  `json:"p95_le_ms,omitempty"`
	At           time.Time `json:"sampled_at"`
	Segment      int       `json:"segment"`
	Gap          bool      `json:"gap_before,omitempty"`
	Interval     int64     `json:"interval_ms"`
	Instance     string    `json:"instance,omitempty"`
	RuntimeOK    bool      `json:"runtime_ok"`
	CPU          *float64  `json:"cpu_cores,omitempty"`
	RSS          *uint64   `json:"memory_bytes,omitempty"`
	HostCPU      *float64  `json:"cpu_busy_ratio,omitempty"`
	HostMemory   *float64  `json:"memory_used_ratio,omitempty"`
	LogDisk      *float64  `json:"log_disk_used_ratio,omitempty"`
	StateDisk    *float64  `json:"state_disk_used_ratio,omitempty"`
	Heap         *uint64   `json:"heap_inuse_bytes,omitempty"`
	Goroutines   *uint64   `json:"goroutines,omitempty"`
	GCRate       *float64  `json:"gc_cycles_per_second,omitempty"`
	GCPause      *float64  `json:"gc_pause_ratio,omitempty"`
	QPS          *float64  `json:"qps,omitempty"`
	ErrorRatio   *float64  `json:"http_5xx_ratio,omitempty"`
}
type MetricHistory struct {
	Samples        []HistorySample `json:"samples"`
	RuntimeSamples int             `json:"runtime_samples"`
	ProcessSamples int             `json:"process_samples"`
	SystemSamples  int             `json:"system_samples"`
	Gaps           int             `json:"gaps"`
	HasMore        bool            `json:"has_more"`
}

func ReadMetricHistory(dir string, since, until time.Time, limit int) (MetricHistory, error) {
	out := MetricHistory{Samples: []HistorySample{}}
	now := time.Now()
	if until.IsZero() {
		until = now
	}
	if limit < 1 || limit > 1000 || since.After(until) || until.Year() > 2261 || until.Year() < 1970 || !since.IsZero() && since.Year() < 1970 {
		return out, ErrFilter
	}
	if earliest := now.Add(-7 * 24 * time.Hour); since.Before(earliest) {
		since = earliest
	}
	db, err := openReadOnlyFile(dir, "metrics.db")
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer db.Close()
	var exists int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='points'").Scan(&exists); err != nil || exists == 0 {
		return out, err
	}
	rows, err := db.Query("SELECT at_ns,sample FROM points WHERE at_ns BETWEEN ? AND ? AND length(sample)<=2048 ORDER BY at_ns DESC LIMIT ?", since.UnixNano(), until.UnixNano(), limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Samples) == limit {
			out.HasMore = true
			break
		}
		var at int64
		var raw []byte
		var p HistorySample
		if err = rows.Scan(&at, &raw); err != nil {
			return out, err
		}
		if json.Unmarshal(raw, &p) != nil || p.Interval < 100 || p.Interval > int64((1<<63-1)/time.Millisecond) {
			return out, errors.New("invalid metrics history")
		}
		p.At = time.Unix(0, at).UTC()
		p.Gap = false
		out.Samples = append(out.Samples, p)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	slices.Reverse(out.Samples)
	segment := 0
	for i := range out.Samples {
		p := &out.Samples[i]
		if i == 0 {
			segment++
		} else {
			prev := out.Samples[i-1]
			p.Gap = p.At.Sub(prev.At).Milliseconds()*2 > 3*max(prev.Interval, p.Interval)
			if p.Gap {
				out.Gaps++
				// 缺口后保留瞬时量，禁止把跨缺口的增量当作连续窗口。
				p.CPU, p.HostCPU, p.GCRate, p.GCPause, p.QPS, p.ErrorRatio = nil, nil, nil, nil, nil, nil
				p.Seconds, p.Completed, p.RateRejected, p.P95 = nil, nil, nil, nil
			}
			if p.Gap || p.Instance != prev.Instance || p.Instance == "" || p.RuntimeOK != prev.RuntimeOK {
				segment++
			}
		}
		if p.RuntimeOK {
			out.RuntimeSamples++
		}
		if p.CPU != nil || p.RSS != nil {
			out.ProcessSamples++
		}
		if p.HostCPU != nil || p.HostMemory != nil || p.LogDisk != nil || p.StateDisk != nil {
			out.SystemSamples++
		}
		p.Segment = segment
	}
	return out, nil
}

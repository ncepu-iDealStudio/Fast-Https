package agentview

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
)

type HistorySample struct {
	At             time.Time `json:"sampled_at"`
	Segment        int       `json:"segment"`
	Gap            bool      `json:"gap_before,omitempty"`
	Interval       int64     `json:"interval_ms"`
	Instance       string    `json:"instance,omitempty"`
	ServerInstance string    `json:"server_instance,omitempty"`
	RuntimeOK      bool      `json:"runtime_ok"`
	CPU            *float64  `json:"cpu_cores,omitempty"`
	RSS            *uint64   `json:"memory_bytes,omitempty"`
	HostCPU        *float64  `json:"cpu_busy_ratio,omitempty"`
	HostMemory     *float64  `json:"memory_used_ratio,omitempty"`
	LogDisk        *float64  `json:"log_disk_used_ratio,omitempty"`
	StateDisk      *float64  `json:"state_disk_used_ratio,omitempty"`
	Heap           *uint64   `json:"heap_inuse_bytes,omitempty"`
	Goroutines     *uint64   `json:"goroutines,omitempty"`
	GCRate         *float64  `json:"gc_cycles_per_second,omitempty"`
	GCPause        *float64  `json:"gc_pause_ratio,omitempty"`
	WindowSeconds  *float64  `json:"window_seconds,omitempty"`
	QPS            *float64  `json:"qps,omitempty"`
	RequestsDelta  *uint64   `json:"requests_delta,omitempty"`
	Completed      *uint64   `json:"completed_responses,omitempty"`
	Responses5xx   *uint64   `json:"responses_5xx,omitempty"`
	RejectedDelta  *uint64   `json:"rejected_delta,omitempty"`
	ErrorRatio     *float64  `json:"http_5xx_ratio,omitempty"`
	InBPS          *float64  `json:"in_bytes_per_second,omitempty"`
	OutBPS         *float64  `json:"out_bytes_per_second,omitempty"`
	P95MS          *float64  `json:"p95_le_ms,omitempty"`
	MaxFiniteMS    *float64  `json:"max_finite_ms,omitempty"`
	LatencySamples *uint64   `json:"latency_samples,omitempty"`
	SampleCount    int       `json:"sample_count,omitempty"`
}

type MetricHistory struct {
	Granularity    string          `json:"granularity"`
	Site           string          `json:"site,omitempty"`
	Samples        []HistorySample `json:"samples"`
	RuntimeSamples int             `json:"runtime_samples"`
	ProcessSamples int             `json:"process_samples"`
	SystemSamples  int             `json:"system_samples"`
	Gaps           int             `json:"gaps"`
	HasMore        bool            `json:"has_more"`
	EarliestAt     *time.Time      `json:"earliest_at,omitempty"`
	LatestAt       *time.Time      `json:"latest_at,omitempty"`
}

type MetricHistoryQuery struct {
	Since       time.Time
	Until       time.Time
	Limit       int
	Granularity string // "raw" (默认), "1m", "1h"
	Site        string // 可选：按站点键筛选，不存在时返回空集合，不回退到全实例
}

func ReadMetricHistory(dir string, since, until time.Time, limit int) (MetricHistory, error) {
	return ReadMetricHistoryQuery(dir, MetricHistoryQuery{
		Since:       since,
		Until:       until,
		Limit:       limit,
		Granularity: "raw",
	})
}

func ReadMetricHistoryQuery(dir string, q MetricHistoryQuery) (MetricHistory, error) {
	db, err := openReadOnlyFile(dir, "metrics.db")
	if os.IsNotExist(err) {
		gran := strings.ToLower(strings.TrimSpace(q.Granularity))
		if gran == "" {
			gran = "raw"
		}
		site := strings.TrimSpace(q.Site)
		if gran != "raw" && gran != "1m" && gran != "1h" {
			return MetricHistory{Granularity: gran, Site: site, Samples: []HistorySample{}}, ErrFilter
		}
		until := q.Until
		if until.IsZero() {
			until = time.Now()
		}
		if q.Limit < 1 || q.Limit > 1000 || q.Since.After(until) || until.Year() > 2261 || until.Year() < 1970 || (!q.Since.IsZero() && q.Since.Year() < 1970) {
			return MetricHistory{Granularity: gran, Site: site, Samples: []HistorySample{}}, ErrFilter
		}
		return MetricHistory{Granularity: gran, Site: site, Samples: []HistorySample{}}, nil
	}
	if err != nil {
		return MetricHistory{Samples: []HistorySample{}}, err
	}
	defer db.Close()
	return readMetricHistoryQueryDB(db, q)
}

func readMetricHistoryQueryDB(db *sql.DB, q MetricHistoryQuery) (MetricHistory, error) {
	gran := strings.ToLower(strings.TrimSpace(q.Granularity))
	if gran == "" {
		gran = "raw"
	}
	site := strings.TrimSpace(q.Site)
	var table, timeCol string
	var maxAge time.Duration
	switch gran {
	case "raw":
		table, timeCol, maxAge = "points", "at_ns", 7*24*time.Hour
		if site != "" {
			table = "site_points"
		}
	case "1m":
		table, timeCol, maxAge = "rollups_1m", "bucket_ns", 7*24*time.Hour
		if site != "" {
			table = "site_rollups_1m"
		}
	case "1h":
		table, timeCol, maxAge = "rollups_1h", "bucket_ns", 30*24*time.Hour
		if site != "" {
			table = "site_rollups_1h"
		}
	default:
		return MetricHistory{Granularity: gran, Site: site, Samples: []HistorySample{}}, ErrFilter
	}

	out := MetricHistory{Granularity: gran, Site: site, Samples: []HistorySample{}}
	now := time.Now()
	since, until, limit := q.Since, q.Until, q.Limit
	if until.IsZero() {
		until = now
	}
	if limit < 1 || limit > 1000 || since.After(until) || until.Year() > 2261 || until.Year() < 1970 || !since.IsZero() && since.Year() < 1970 {
		return out, ErrFilter
	}
	if earliest := now.Add(-maxAge); since.Before(earliest) {
		since = earliest
	}
	if db == nil {
		return out, nil
	}
	var err error
	var exists int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil || exists == 0 {
		return out, err
	}
	var minNS, maxNS sql.NullInt64
	if site != "" {
		err = db.QueryRow("SELECT MIN("+timeCol+"), MAX("+timeCol+") FROM "+table+" WHERE site_key=?", site).Scan(&minNS, &maxNS)
	} else {
		err = db.QueryRow("SELECT MIN("+timeCol+"), MAX("+timeCol+") FROM "+table).Scan(&minNS, &maxNS)
	}
	if err == nil {
		if minNS.Valid {
			t := time.Unix(0, minNS.Int64).UTC()
			out.EarliestAt = &t
		}
		if maxNS.Valid {
			t := time.Unix(0, maxNS.Int64).UTC()
			out.LatestAt = &t
		}
	}
	var rows *sql.Rows
	if site != "" {
		rows, err = db.Query("SELECT "+timeCol+",sample FROM "+table+" WHERE site_key=? AND "+timeCol+" BETWEEN ? AND ? AND length(sample)<=8192 ORDER BY "+timeCol+" DESC LIMIT ?", site, since.UnixNano(), until.UnixNano(), limit+1)
	} else {
		rows, err = db.Query("SELECT "+timeCol+",sample FROM "+table+" WHERE "+timeCol+" BETWEEN ? AND ? AND length(sample)<=8192 ORDER BY "+timeCol+" DESC LIMIT ?", since.UnixNano(), until.UnixNano(), limit+1)
	}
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
				if gran == "raw" {
					// 原始采样缺口后保留瞬时量，禁止把跨缺口的增量当作连续窗口。
					p.CPU, p.HostCPU, p.GCRate, p.GCPause, p.QPS, p.ErrorRatio = nil, nil, nil, nil, nil, nil
					p.InBPS, p.OutBPS, p.P95MS = nil, nil, nil
				}
			}
			if p.Gap || p.Instance != prev.Instance || p.ServerInstance != prev.ServerInstance || p.Instance == "" || p.RuntimeOK != prev.RuntimeOK {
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

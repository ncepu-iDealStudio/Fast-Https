package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	historyReserve = 64 << 20 // 低空间时优先保留事故、审计和最新观测的写入空间。
	historyRows    = 16384
	historyAge     = 7 * 24 * time.Hour
)

// 仅归档数值和已校验的实例标识。事件、URL、路径、模型输出不进入历史库。
type historyPoint struct {
	Generation   *uint64  `json:"config_generation,omitempty"`
	RateLimit    *int64   `json:"rate_limit,omitempty"`
	Burst        *int64   `json:"burst,omitempty"`
	Seconds      *float64 `json:"window_seconds,omitempty"`
	Completed    *uint64  `json:"completed_responses,omitempty"`
	RateRejected *int64   `json:"rate_rejected,omitempty"`
	P95          *float64 `json:"p95_le_ms,omitempty"`
	Interval     int64    `json:"interval_ms"`
	Instance     string   `json:"instance,omitempty"`
	RuntimeOK    bool     `json:"runtime_ok"`
	CPU          *float64 `json:"cpu_cores,omitempty"`
	RSS          *uint64  `json:"memory_bytes,omitempty"`
	HostCPU      *float64 `json:"cpu_busy_ratio,omitempty"`
	HostMemory   *float64 `json:"memory_used_ratio,omitempty"`
	LogDisk      *float64 `json:"log_disk_used_ratio,omitempty"`
	StateDisk    *float64 `json:"state_disk_used_ratio,omitempty"`
	Heap         *uint64  `json:"heap_inuse_bytes,omitempty"`
	Goroutines   *uint64  `json:"goroutines,omitempty"`
	GCRate       *float64 `json:"gc_cycles_per_second,omitempty"`
	GCPause      *float64 `json:"gc_pause_ratio,omitempty"`
	QPS          *float64 `json:"qps,omitempty"`
	ErrorRatio   *float64 `json:"http_5xx_ratio,omitempty"`
}
type historyRecord struct {
	at    int64
	point historyPoint
}

func summarize(s *liveSample) (historyRecord, bool) {
	var v struct {
		Process struct {
			At  time.Time `json:"sampled_at"`
			CPU *float64  `json:"cpu_cores"`
			RSS *uint64   `json:"memory_bytes"`
		} `json:"process"`
		System struct {
			At     time.Time `json:"sampled_at"`
			CPU    *float64  `json:"cpu_busy_ratio"`
			Memory struct {
				Used *float64 `json:"used_ratio"`
			} `json:"memory"`
			Disks []struct {
				Role string   `json:"role"`
				Used *float64 `json:"used_ratio"`
			} `json:"disks"`
		} `json:"system"`
		LastGo time.Time `json:"go_last_success_at"`
		Go     struct {
			Heap       *uint64 `json:"heap_inuse_bytes"`
			Goroutines *uint64 `json:"goroutines"`
		} `json:"go_runtime"`
		GC     historyPoint `json:"gc_window"`
		Server struct {
			Generation *uint64 `json:"config_generation"`
		} `json:"server"`
		Admission struct {
			Rate  *int64 `json:"rate"`
			Burst *int64 `json:"burst"`
		} `json:"admission"`
		Rates struct {
			QPS          *float64 `json:"qps"`
			ErrorRatio   *float64 `json:"http_5xx_ratio"`
			Seconds      *float64 `json:"window_seconds"`
			Completed    *uint64  `json:"completed_responses"`
			RateRejected *int64   `json:"rate_rejected"`
			Latency      struct {
				P95 *float64 `json:"p95_le_ms"`
			} `json:"latency"`
		} `json:"rates"`
	}
	if json.Unmarshal(s.source, &v) != nil {
		return historyRecord{}, false
	}
	nearby := func(t time.Time) bool { return !t.IsZero() && t.Sub(s.At).Abs().Milliseconds()/3 < s.Interval }
	p := historyPoint{Interval: s.Interval, RuntimeOK: s.Collection == "ok"}
	if p.RuntimeOK {
		p.QPS, p.ErrorRatio = v.Rates.QPS, v.Rates.ErrorRatio
		p.Generation, p.RateLimit, p.Burst = v.Server.Generation, v.Admission.Rate, v.Admission.Burst
		p.Seconds, p.Completed, p.RateRejected, p.P95 = v.Rates.Seconds, v.Rates.Completed, v.Rates.RateRejected, v.Rates.Latency.P95
		if t, err := time.Parse(time.RFC3339Nano, s.Server.Start); err == nil {
			p.Instance = fmt.Sprintf("%d@%s", s.Server.PID, t.UTC().Format(time.RFC3339Nano))
		}
		if nearby(v.LastGo) {
			p.Heap, p.Goroutines = v.Go.Heap, v.Go.Goroutines
			p.GCRate, p.GCPause = v.GC.GCRate, v.GC.GCPause
		}
	}
	if a, b, ok := strings.Cut(s.Process.Identity, ":"); ok && s.Process.State == "alive" && s.Process.PID > 0 && a == strconv.Itoa(s.Process.PID) && (!p.RuntimeOK || s.Server.PID == s.Process.PID) && nearby(v.Process.At) {
		if _, err := strconv.ParseInt(b, 10, 64); err == nil {
			p.Instance = s.Process.Identity
			p.CPU, p.RSS = v.Process.CPU, v.Process.RSS
		}
	}
	if nearby(v.System.At) {
		p.HostCPU, p.HostMemory = v.System.CPU, v.System.Memory.Used
		for _, disk := range v.System.Disks {
			switch disk.Role {
			case "logs":
				p.LogDisk = disk.Used
			case "state":
				p.StateDisk = disk.Used
			case "logs+state":
				p.LogDisk, p.StateDisk = disk.Used, disk.Used
			}
		}
	}
	return historyRecord{s.At.UnixNano(), p}, true
}

// 单独的队列和数据库。历史被锁或磁盘写满时不等待，不回滚事故或最新指标。
func (st *Store) startHistory(dir string) func() {
	return st.startHistoryWithSpace(dir, historyFreeBytes)
}

func (st *Store) startHistoryWithSpace(dir string, space func(string) (uint64, bool)) func() {
	queue := make(chan historyRecord, 16)
	done := make(chan struct{})
	st.history = queue
	go func() {
		defer close(done)
		var db *sql.DB
		var budget historyBudget
		defer func() {
			if db != nil {
				db.Close()
			}
		}()
		var lastWarning time.Time
		for record := range queue {
			var err error
			if free, ok := space(dir); ok && free < historyReserve {
				err = fmt.Errorf("less than 64 MiB available in state directory")
			} else if db == nil {
				db, err = openHistory(dir)
			}
			if err == nil {
				err = budget.write(db, record, time.Now())
				if err != nil && !sqliteBusy(err) {
					_ = db.Close()
					db = nil
					budget = historyBudget{}
				}
			}
			if err != nil && time.Since(lastWarning) > time.Minute {
				fmt.Fprintf(os.Stderr, "agent: metrics history unavailable: %v\n", err)
				lastWarning = time.Now()
			}
		}
	}()
	return func() { close(queue); <-done }
}

func openHistory(dir string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout=200; PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA page_size=4096; PRAGMA max_page_count=8192;
 CREATE TABLE IF NOT EXISTS points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// 只有一个历史写入者。启动和写满剩余名额时才重新计数，过期删除只会提前触发复查。
type historyBudget struct{ remaining int }

func (budget *historyBudget) write(db *sql.DB, record historyRecord, now time.Time) error {
	raw, err := json.Marshal(record.point)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoff := now.Add(-historyAge).UnixNano()
	if _, err = tx.Exec("DELETE FROM points WHERE at_ns < ?", cutoff); err != nil {
		return err
	}
	if record.at >= cutoff && record.at <= now.UnixNano() {
		if _, err = tx.Exec("INSERT OR IGNORE INTO points(at_ns,sample) VALUES(?,?)", record.at, string(raw)); err != nil {
			return err
		}
	}
	remaining := budget.remaining - 1
	if remaining < 0 {
		var n int
		if err = tx.QueryRow("SELECT count(*) FROM points").Scan(&n); err != nil {
			return err
		}
		remaining = historyRows - n
		if remaining < 0 {
			const batch = 128
			if _, err = tx.Exec("DELETE FROM points WHERE at_ns IN (SELECT at_ns FROM points ORDER BY at_ns LIMIT ?)", batch-remaining); err != nil {
				return err
			}
			remaining = batch
		}
	}
	if err = tx.Commit(); err == nil {
		budget.remaining = remaining
	}
	return err
}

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
	rollup1mAge    = 7 * 24 * time.Hour
	rollup1mRows   = 10080 // 7 天 * 1440 分钟
	rollup1hAge    = 30 * 24 * time.Hour
	rollup1hRows   = 720 // 30 天 * 24 小时
	siteRawRows    = 32768
	siteRollup1m   = 20480
	siteRollup1h   = 4096
	maxSitesPerRow = 256
)

// 仅归档数值和已校验的实例标识。事件、URL、路径、模型输出不进入历史库。
type historyPoint struct {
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
	InBytesDelta   *uint64   `json:"in_bytes_delta,omitempty"`
	OutBytesDelta  *uint64   `json:"out_bytes_delta,omitempty"`
	P95MS          *float64  `json:"p95_le_ms,omitempty"`
	MaxFiniteMS    *float64  `json:"max_finite_ms,omitempty"`
	LatencySamples *uint64   `json:"latency_samples,omitempty"`
	LatencyBounds  []float64 `json:"latency_bounds_ms,omitempty"`
	LatencyCounts  []uint64  `json:"latency_bucket_counts,omitempty"`
	SampleCount    int       `json:"sample_count,omitempty"`
}

// rollupState 在分钟/小时汇总表中同时保存可增量合并的分子/分母与直方图桶，
// 以及按汇总结果重算后的标准 HistorySample 字段（避免查询端重复计算，也禁止平均百分位）。
type rollupState struct {
	historyPoint
	RuntimeSamples int     `json:"runtime_samples,omitempty"`
	TrafficSeconds float64 `json:"traffic_window_seconds,omitempty"`
	CPUSum         float64 `json:"cpu_sum,omitempty"`
	CPUN           int     `json:"cpu_n,omitempty"`
	RSSSum         float64 `json:"rss_sum,omitempty"`
	RSSN           int     `json:"rss_n,omitempty"`
	HostCPUSum     float64 `json:"host_cpu_sum,omitempty"`
	HostCPUN       int     `json:"host_cpu_n,omitempty"`
	HostMemSum     float64 `json:"host_mem_sum,omitempty"`
	HostMemN       int     `json:"host_mem_n,omitempty"`
	LogDiskSum     float64 `json:"log_disk_sum,omitempty"`
	LogDiskN       int     `json:"log_disk_n,omitempty"`
	StateDiskSum   float64 `json:"state_disk_sum,omitempty"`
	StateDiskN     int     `json:"state_disk_n,omitempty"`
	HeapSum        float64 `json:"heap_sum,omitempty"`
	HeapN          int     `json:"heap_n,omitempty"`
	GoroutinesSum  float64 `json:"goroutines_sum,omitempty"`
	GoroutinesN    int     `json:"goroutines_n,omitempty"`
	GCRateSum      float64 `json:"gc_rate_sum,omitempty"`
	GCRateN        int     `json:"gc_rate_n,omitempty"`
	GCPauseSum     float64 `json:"gc_pause_sum,omitempty"`
	GCPauseN       int     `json:"gc_pause_n,omitempty"`
}

type siteHistoryRecord struct {
	siteKey string
	point   historyPoint
}

type historyRecord struct {
	at    int64
	point historyPoint
	sites []siteHistoryRecord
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
		GC    historyPoint `json:"gc_window"`
		Rates *struct {
			WindowSeconds *float64 `json:"window_seconds"`
			QPS           *float64 `json:"qps"`
			RequestsDelta *uint64  `json:"requests_delta"`
			Completed     *uint64  `json:"completed_responses"`
			Responses5xx  *uint64  `json:"responses_5xx"`
			RejectedDelta *uint64  `json:"rejected_delta"`
			ErrorRatio    *float64 `json:"http_5xx_ratio"`
			InBPS         *float64 `json:"in_bytes_per_second"`
			OutBPS        *float64 `json:"out_bytes_per_second"`
			InBytesDelta  *uint64  `json:"in_bytes_delta"`
			OutBytesDelta *uint64  `json:"out_bytes_delta"`
			Latency       *struct {
				Samples      uint64    `json:"samples"`
				P95          *float64  `json:"p95_le_ms"`
				MaxFiniteMS  float64   `json:"max_finite_ms"`
				Bounds       []float64 `json:"bounds_ms"`
				BucketCounts []uint64  `json:"bucket_counts"`
			} `json:"latency"`
		} `json:"rates"`
		Sites *struct {
			Sites []struct {
				SiteKey       string   `json:"site_key"`
				WindowSeconds *float64 `json:"window_seconds"`
				QPS           *float64 `json:"qps"`
				RequestsDelta *uint64  `json:"requests_delta"`
				Completed     *uint64  `json:"completed_responses"`
				Responses5xx  *uint64  `json:"responses_5xx"`
				RejectedDelta *uint64  `json:"rejected_delta"`
				ErrorRatio    *float64 `json:"http_5xx_ratio"`
				InBPS         *float64 `json:"in_bytes_per_second"`
				OutBPS        *float64 `json:"out_bytes_per_second"`
				InBytesDelta  *uint64  `json:"in_bytes_delta"`
				OutBytesDelta *uint64  `json:"out_bytes_delta"`
				Latency       *struct {
					Samples      uint64    `json:"samples"`
					P95          *float64  `json:"p95_le_ms"`
					MaxFiniteMS  float64   `json:"max_finite_ms"`
					Bounds       []float64 `json:"bounds_ms"`
					BucketCounts []uint64  `json:"bucket_counts"`
				} `json:"latency"`
			} `json:"sites"`
		} `json:"sites"`
	}
	if json.Unmarshal(s.source, &v) != nil {
		return historyRecord{}, false
	}
	nearby := func(t time.Time) bool { return !t.IsZero() && t.Sub(s.At).Abs().Milliseconds()/3 < s.Interval }
	p := historyPoint{Interval: s.Interval, RuntimeOK: s.Collection == "ok"}
	if p.RuntimeOK {
		if r := v.Rates; r != nil {
			p.WindowSeconds = r.WindowSeconds
			p.QPS, p.ErrorRatio = r.QPS, r.ErrorRatio
			p.RequestsDelta, p.Completed = r.RequestsDelta, r.Completed
			p.Responses5xx, p.RejectedDelta = r.Responses5xx, r.RejectedDelta
			p.InBPS, p.OutBPS = r.InBPS, r.OutBPS
			p.InBytesDelta, p.OutBytesDelta = r.InBytesDelta, r.OutBytesDelta
			if r.Latency != nil && r.Latency.Samples > 0 {
				samples := r.Latency.Samples
				p.LatencySamples = &samples
				p.P95MS = r.Latency.P95
				if r.Latency.MaxFiniteMS > 0 {
					mf := r.Latency.MaxFiniteMS
					p.MaxFiniteMS = &mf
				}
				if len(r.Latency.Bounds) > 0 && len(r.Latency.BucketCounts) == len(r.Latency.Bounds)+1 {
					p.LatencyBounds = append([]float64(nil), r.Latency.Bounds...)
					p.LatencyCounts = append([]uint64(nil), r.Latency.BucketCounts...)
				}
			}
		}
		if t, err := time.Parse(time.RFC3339Nano, s.Server.Start); err == nil {
			p.ServerInstance = fmt.Sprintf("%d@%s", s.Server.PID, t.UTC().Format(time.RFC3339Nano))
			p.Instance = p.ServerInstance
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
	var siteRecs []siteHistoryRecord
	if p.RuntimeOK && v.Sites != nil {
		for _, sr := range v.Sites.Sites {
			key := strings.TrimSpace(sr.SiteKey)
			if key == "" || len(siteRecs) >= maxSitesPerRow {
				continue
			}
			sp := historyPoint{
				Interval:       p.Interval,
				Instance:       p.Instance,
				ServerInstance: p.ServerInstance,
				RuntimeOK:      true,
				WindowSeconds:  sr.WindowSeconds,
				QPS:            sr.QPS,
				RequestsDelta:  sr.RequestsDelta,
				Completed:      sr.Completed,
				Responses5xx:   sr.Responses5xx,
				RejectedDelta:  sr.RejectedDelta,
				ErrorRatio:     sr.ErrorRatio,
				InBPS:          sr.InBPS,
				OutBPS:         sr.OutBPS,
				InBytesDelta:   sr.InBytesDelta,
				OutBytesDelta:  sr.OutBytesDelta,
			}
			if sr.Latency != nil && sr.Latency.Samples > 0 {
				samples := sr.Latency.Samples
				sp.LatencySamples = &samples
				sp.P95MS = sr.Latency.P95
				if sr.Latency.MaxFiniteMS > 0 {
					mf := sr.Latency.MaxFiniteMS
					sp.MaxFiniteMS = &mf
				}
				if len(sr.Latency.Bounds) > 0 && len(sr.Latency.BucketCounts) == len(sr.Latency.Bounds)+1 {
					sp.LatencyBounds = append([]float64(nil), sr.Latency.Bounds...)
					sp.LatencyCounts = append([]uint64(nil), sr.Latency.BucketCounts...)
				}
			}
			siteRecs = append(siteRecs, siteHistoryRecord{siteKey: key, point: sp})
		}
	}
	return historyRecord{at: s.At.UnixNano(), point: p, sites: siteRecs}, true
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
				if err != nil && sqliteFull(err) {
					// 触及页数上限时先独立提交紧急裁剪释放页面，再重试写入，避免永久陷入 SQLITE_FULL 死循环。
					if trimErr := trimHistoryEmergency(db); trimErr == nil {
						budget = historyBudget{}
						err = budget.write(db, record, time.Now())
					}
				}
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
	// 32768 * 4 KiB = 128 MiB，匹配 6 张历史表满额上限，避免多站点场景下频繁触发 SQLITE_FULL。
	_, err = db.Exec(`PRAGMA busy_timeout=200; PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA page_size=4096; PRAGMA max_page_count=32768;
 CREATE TABLE IF NOT EXISTS points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS rollups_1m(bucket_ns INTEGER NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,instance));
 CREATE TABLE IF NOT EXISTS rollups_1h(bucket_ns INTEGER NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,instance));
 CREATE TABLE IF NOT EXISTS site_points(at_ns INTEGER NOT NULL,site_key TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(at_ns,site_key));
 CREATE TABLE IF NOT EXISTS site_rollups_1m(bucket_ns INTEGER NOT NULL,site_key TEXT NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,site_key,instance));
 CREATE TABLE IF NOT EXISTS site_rollups_1h(bucket_ns INTEGER NOT NULL,site_key TEXT NOT NULL,instance TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(bucket_ns,site_key,instance));`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// 只有一个历史写入者。启动和写满剩余名额时才重新计数，过期删除只会提前触发复查。
type historyBudget struct {
	remaining     int
	siteRemaining int
}

func sqliteFull(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database or disk is full") || strings.Contains(msg, "sqlite_full")
}

// trimHistoryEmergency 在触发 SQLITE_FULL 时执行独立裁剪事务释放旧数据页，打破死循环。
func trimHistoryEmergency(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM site_points WHERE rowid IN (SELECT rowid FROM site_points ORDER BY at_ns LIMIT 2048)"); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM site_rollups_1m WHERE rowid IN (SELECT rowid FROM site_rollups_1m ORDER BY bucket_ns LIMIT 1024)"); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM points WHERE at_ns IN (SELECT at_ns FROM points ORDER BY at_ns LIMIT 512)"); err != nil {
		return err
	}
	if err = trimRollupTable(tx, "rollups_1m", rollup1mRows); err != nil {
		return err
	}
	if err = trimRollupTable(tx, "rollups_1h", rollup1hRows); err != nil {
		return err
	}
	if err = trimSiteTable(tx, "site_points", "at_ns", siteRawRows); err != nil {
		return err
	}
	if err = trimSiteTable(tx, "site_rollups_1m", "bucket_ns", siteRollup1m); err != nil {
		return err
	}
	if err = trimSiteTable(tx, "site_rollups_1h", "bucket_ns", siteRollup1h); err != nil {
		return err
	}
	return tx.Commit()
}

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
	if _, err = tx.Exec("DELETE FROM rollups_1m WHERE bucket_ns < ?", now.Add(-rollup1mAge).UnixNano()); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM rollups_1h WHERE bucket_ns < ?", now.Add(-rollup1hAge).UnixNano()); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM site_points WHERE at_ns < ?", cutoff); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM site_rollups_1m WHERE bucket_ns < ?", now.Add(-rollup1mAge).UnixNano()); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM site_rollups_1h WHERE bucket_ns < ?", now.Add(-rollup1hAge).UnixNano()); err != nil {
		return err
	}
	// 先裁剪腾出空间再插入，避免满表状态下先 INSERT 触发 SQLITE_FULL 回滚所有删除。
	remaining := budget.remaining - 1
	if remaining < 0 {
		var n int
		if err = tx.QueryRow("SELECT count(*) FROM points").Scan(&n); err != nil {
			return err
		}
		// 预留 1 行给本次即将写入的记录，确保插入后仍不超过 historyRows。
		remaining = historyRows - n - 1
		if remaining < 0 {
			const batch = 128
			if _, err = tx.Exec("DELETE FROM points WHERE at_ns IN (SELECT at_ns FROM points ORDER BY at_ns LIMIT ?)", batch-remaining); err != nil {
				return err
			}
			remaining = batch
		}
		if err = trimRollupTable(tx, "rollups_1m", rollup1mRows); err != nil {
			return err
		}
		if err = trimRollupTable(tx, "rollups_1h", rollup1hRows); err != nil {
			return err
		}
	}
	siteRemaining := budget.siteRemaining - len(record.sites)
	if len(record.sites) > 0 && siteRemaining < 0 {
		keep := siteRawRows - len(record.sites)
		if keep < 0 {
			keep = 0
		}
		if err = trimSiteTable(tx, "site_points", "at_ns", keep); err != nil {
			return err
		}
		if err = trimSiteTable(tx, "site_rollups_1m", "bucket_ns", siteRollup1m); err != nil {
			return err
		}
		if err = trimSiteTable(tx, "site_rollups_1h", "bucket_ns", siteRollup1h); err != nil {
			return err
		}
		var sn int
		if err = tx.QueryRow("SELECT count(*) FROM site_points").Scan(&sn); err != nil {
			return err
		}
		siteRemaining = siteRawRows - sn - len(record.sites)
		if siteRemaining < 0 {
			siteRemaining = 0
		}
	}
	inserted := false
	if record.at >= cutoff && record.at <= now.UnixNano() {
		res, err := tx.Exec("INSERT OR IGNORE INTO points(at_ns,sample) VALUES(?,?)", record.at, string(raw))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted = true
		}
	}
	if inserted {
		if err := upsertRollup(tx, "rollups_1m", time.Minute, record); err != nil {
			return err
		}
		if err := upsertRollup(tx, "rollups_1h", time.Hour, record); err != nil {
			return err
		}
		for _, sr := range record.sites {
			sraw, err := json.Marshal(sr.point)
			if err != nil {
				continue
			}
			if _, err = tx.Exec("INSERT OR IGNORE INTO site_points(at_ns,site_key,sample) VALUES(?,?,?)", record.at, sr.siteKey, string(sraw)); err != nil {
				return err
			}
			if err := upsertSiteRollup(tx, "site_rollups_1m", time.Minute, record.at, sr); err != nil {
				return err
			}
			if err := upsertSiteRollup(tx, "site_rollups_1h", time.Hour, record.at, sr); err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(); err == nil {
		budget.remaining = remaining
		budget.siteRemaining = siteRemaining
	}
	return err
}

func trimRollupTable(tx *sql.Tx, table string, maxRows int) error {
	return trimSiteTable(tx, table, "bucket_ns", maxRows)
}

func trimSiteTable(tx *sql.Tx, table, timeCol string, maxRows int) error {
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		return err
	}
	if n <= maxRows {
		return nil
	}
	excess := n - maxRows + 32
	_, err := tx.Exec("DELETE FROM "+table+" WHERE rowid IN (SELECT rowid FROM "+table+" ORDER BY "+timeCol+" LIMIT ?)", excess)
	return err
}

func upsertSiteRollup(tx *sql.Tx, table string, step time.Duration, atNS int64, sr siteHistoryRecord) error {
	stepNS := int64(step)
	bucketNS := (atNS / stepNS) * stepNS
	inst := sr.point.Instance
	var st rollupState
	var existing string
	err := tx.QueryRow("SELECT sample FROM "+table+" WHERE bucket_ns=? AND site_key=? AND instance=?", bucketNS, sr.siteKey, inst).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		_ = json.Unmarshal([]byte(existing), &st)
	}
	st.merge(sr.point, step.Milliseconds())
	encoded, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO "+table+"(bucket_ns,site_key,instance,sample) VALUES(?,?,?,?) ON CONFLICT(bucket_ns,site_key,instance) DO UPDATE SET sample=excluded.sample",
		bucketNS, sr.siteKey, inst, string(encoded))
	return err
}

func upsertRollup(tx *sql.Tx, table string, step time.Duration, record historyRecord) error {
	stepNS := int64(step)
	bucketNS := (record.at / stepNS) * stepNS
	inst := record.point.Instance
	var st rollupState
	var existing string
	err := tx.QueryRow("SELECT sample FROM "+table+" WHERE bucket_ns=? AND instance=?", bucketNS, inst).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		_ = json.Unmarshal([]byte(existing), &st)
	}
	st.merge(record.point, step.Milliseconds())
	encoded, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO "+table+"(bucket_ns,instance,sample) VALUES(?,?,?) ON CONFLICT(bucket_ns,instance) DO UPDATE SET sample=excluded.sample",
		bucketNS, inst, string(encoded))
	return err
}

func (r *rollupState) merge(p historyPoint, stepMS int64) {
	r.Interval = stepMS
	r.Instance = p.Instance
	if p.ServerInstance != "" {
		r.ServerInstance = p.ServerInstance
	}
	r.SampleCount++
	if p.RuntimeOK {
		r.RuntimeOK = true
		r.RuntimeSamples++
	}
	// 有效窗口与业务分子/分母累加：重算速率和错误率时严格使用总分子/总分母。
	if p.WindowSeconds != nil && *p.WindowSeconds > 0 {
		ws := *p.WindowSeconds
		if r.WindowSeconds == nil {
			v := ws
			r.WindowSeconds = &v
		} else {
			*r.WindowSeconds += ws
		}
		if p.RequestsDelta != nil {
			addUint64Ptr(&r.RequestsDelta, *p.RequestsDelta)
		} else if p.QPS != nil {
			addUint64Ptr(&r.RequestsDelta, uint64(*p.QPS*ws+0.5))
		}
		if p.Completed != nil {
			addUint64Ptr(&r.Completed, *p.Completed)
		}
		if p.Responses5xx != nil {
			addUint64Ptr(&r.Responses5xx, *p.Responses5xx)
		} else if p.Completed != nil && p.ErrorRatio != nil {
			addUint64Ptr(&r.Responses5xx, uint64(float64(*p.Completed)**p.ErrorRatio+0.5))
		}
		if p.RejectedDelta != nil {
			addUint64Ptr(&r.RejectedDelta, *p.RejectedDelta)
		}
		if p.InBytesDelta != nil || p.OutBytesDelta != nil {
			r.TrafficSeconds += ws
			if p.InBytesDelta != nil {
				addUint64Ptr(&r.InBytesDelta, *p.InBytesDelta)
			}
			if p.OutBytesDelta != nil {
				addUint64Ptr(&r.OutBytesDelta, *p.OutBytesDelta)
			}
		}
	}
	// 耗时直方图合并：只在桶上界一致时累加各桶计数，再按合并后的直方图重算 P95，绝不平均百分位。
	if p.LatencySamples != nil && *p.LatencySamples > 0 && len(p.LatencyBounds) > 0 && len(p.LatencyCounts) == len(p.LatencyBounds)+1 {
		if len(r.LatencyBounds) == 0 {
			r.LatencyBounds = append([]float64(nil), p.LatencyBounds...)
			r.LatencyCounts = append([]uint64(nil), p.LatencyCounts...)
			s := *p.LatencySamples
			r.LatencySamples = &s
			r.MaxFiniteMS = p.MaxFiniteMS
		} else if sameBounds(r.LatencyBounds, p.LatencyBounds) && len(r.LatencyCounts) == len(p.LatencyCounts) {
			for i := range r.LatencyCounts {
				r.LatencyCounts[i] += p.LatencyCounts[i]
			}
			addUint64Ptr(&r.LatencySamples, *p.LatencySamples)
		}
		if r.LatencySamples != nil && *r.LatencySamples > 0 {
			r.P95MS = computeHistogramP95(r.LatencyBounds, r.LatencyCounts, *r.LatencySamples)
		}
	}
	// 重新计算派生的窗口速率与错误率。
	if r.WindowSeconds != nil && *r.WindowSeconds > 0 {
		if r.RequestsDelta != nil {
			qps := float64(*r.RequestsDelta) / *r.WindowSeconds
			r.QPS = &qps
		}
		if r.Completed != nil && *r.Completed > 0 && r.Responses5xx != nil {
			ratio := float64(*r.Responses5xx) / float64(*r.Completed)
			r.ErrorRatio = &ratio
		}
	}
	if r.TrafficSeconds > 0 {
		if r.InBytesDelta != nil {
			v := float64(*r.InBytesDelta) / r.TrafficSeconds
			r.InBPS = &v
		}
		if r.OutBytesDelta != nil {
			v := float64(*r.OutBytesDelta) / r.TrafficSeconds
			r.OutBPS = &v
		}
	}
	// 瞬时/系统资源按有效样本求均值。
	r.CPU = addMeanFloat(&r.CPUSum, &r.CPUN, p.CPU)
	r.RSS = addMeanUint(&r.RSSSum, &r.RSSN, p.RSS)
	r.HostCPU = addMeanFloat(&r.HostCPUSum, &r.HostCPUN, p.HostCPU)
	r.HostMemory = addMeanFloat(&r.HostMemSum, &r.HostMemN, p.HostMemory)
	r.LogDisk = addMeanFloat(&r.LogDiskSum, &r.LogDiskN, p.LogDisk)
	r.StateDisk = addMeanFloat(&r.StateDiskSum, &r.StateDiskN, p.StateDisk)
	r.Heap = addMeanUint(&r.HeapSum, &r.HeapN, p.Heap)
	r.Goroutines = addMeanUint(&r.GoroutinesSum, &r.GoroutinesN, p.Goroutines)
	r.GCRate = addMeanFloat(&r.GCRateSum, &r.GCRateN, p.GCRate)
	r.GCPause = addMeanFloat(&r.GCPauseSum, &r.GCPauseN, p.GCPause)
}

func addUint64Ptr(dst **uint64, delta uint64) {
	if *dst == nil {
		v := delta
		*dst = &v
		return
	}
	**dst += delta
}

func addMeanFloat(sum *float64, n *int, v *float64) *float64 {
	if v != nil {
		*sum += *v
		*n++
	}
	if *n == 0 {
		return nil
	}
	avg := *sum / float64(*n)
	return &avg
}

func addMeanUint(sum *float64, n *int, v *uint64) *uint64 {
	if v != nil {
		*sum += float64(*v)
		*n++
	}
	if *n == 0 {
		return nil
	}
	avg := uint64(*sum/float64(*n) + 0.5)
	return &avg
}

func sameBounds(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func computeHistogramP95(bounds []float64, counts []uint64, total uint64) *float64 {
	if total == 0 || len(bounds) == 0 || len(counts) != len(bounds)+1 {
		return nil
	}
	rank := total - total/20
	for i, bound := range bounds {
		if counts[i] >= rank {
			b := bound
			return &b
		}
	}
	return nil
}

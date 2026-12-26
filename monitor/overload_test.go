package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeOverloadObs(at time.Time, kind FailKind, inst string, probe string, qps, p95, errRatio, procCPU, hostCPU, hostMem float64, completed uint64, activeReqs int64) (Observation, Latest) {
	obs := Observation{
		At:   at,
		Kind: kind,
		Process: ProcessSample{
			State:     "alive",
			PID:       100,
			Identity:  inst,
			SampledAt: at,
			CPUCores:  ptr(procCPU),
		},
		Probe: probe,
	}
	l := Latest{
		SchemaVersion: "1",
		SampledAt:     at,
		IntervalMS:    1000,
		Collection:    kind.String(),
		Process:       obs.Process,
		System: &SystemSample{
			SampledAt: at,
			CPURatio:  ptr(hostCPU),
			Memory:    &Capacity{Total: 4 << 30, Available: uint64((1 - hostMem) * float64(4<<30)), UsedRatio: hostMem},
		},
	}
	if kind == CollectOK {
		obs.Snapshot = Snapshot{
			SchemaVersion: SchemaVersion,
			ObservedAt:    at.Format(TimeFormat),
			Server:        ServerInfo{PID: 100, State: "running", StartedAt: "2026-12-25T00:00:00Z"},
			Requests:      RequestsInfo{Total: 1000, Active: activeReqs},
			Connections:   ConnectionsInfo{Active: activeReqs},
		}
		l.Server = &obs.Snapshot.Server
		l.Requests = &obs.Snapshot.Requests
		l.Connections = &obs.Snapshot.Connections
		l.Rates = &Rates{
			Completed:  completed,
			Seconds:    1,
			QPS:        qps,
			ErrorRatio: ptr(errRatio),
			Latency: &WindowLatency{
				Samples:     completed,
				P95:         ptr(p95),
				MaxFiniteMS: 5000,
			},
		}
	}
	return obs, l
}

func TestOverloadConfirmWindows1sAnd5s(t *testing.T) {
	if got := overloadConfirmForInterval(time.Second); got != 5 {
		t.Fatalf("1s confirm windows = %d, want 5", got)
	}
	if got := overloadConfirmForInterval(5 * time.Second); got != 3 {
		t.Fatalf("5s confirm windows = %d, want 3", got)
	}
	if got := overloadConfirmForInterval(2 * time.Second); got != 3 {
		t.Fatalf("2s confirm windows = %d, want 3", got)
	}
}

func TestOverloadHealthyHighThroughputAndShortBurstSuppressed(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Interval = Duration(time.Second)
	cfg.Cooldown = Duration(time.Second)
	eng := newEngine(cfg, nil)
	tr := newOverloadTracker(cfg)
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// 1. 健康高吞吐（200 QPS，P95=5ms，0% 5xx，高流量但质量正常）不应误报。
	for i := range 10 {
		obs, l := makeOverloadObs(base.Add(time.Duration(i)*time.Second), CollectOK, "100:1", "healthy", 200, 5, 0, 0.80, 0.70, 0.50, 200, 10)
		if st, evs := tr.Observe(obs, l, eng); len(evs) != 0 || (st != nil && st.State == "sustained") {
			t.Fatalf("healthy high throughput false positive at %d: st=%+v evs=%+v", i, st, evs)
		}
	}

	// 2. 3 秒短突发（不足 5 个 1s 窗口）不应误报。
	for i := 10; i < 13; i++ {
		obs, l := makeOverloadObs(base.Add(time.Duration(i)*time.Second), CollectOK, "100:1", "healthy", 180, 250, 0.12, 0.90, 0.90, 0.70, 180, 80)
		if _, evs := tr.Observe(obs, l, eng); len(evs) != 0 {
			t.Fatalf("short burst triggered event at %d: %+v", i, evs)
		}
	}
	// 突发后恢复
	obs, l := makeOverloadObs(base.Add(13*time.Second), CollectOK, "100:1", "healthy", 60, 5, 0, 0.20, 0.30, 0.50, 60, 2)
	if st, evs := tr.Observe(obs, l, eng); len(evs) != 0 || (st != nil && st.PressureStreak != 0) {
		t.Fatalf("burst did not reset: st=%+v evs=%+v", st, evs)
	}
}

func TestOverloadSustainedAndRecoveryAt1sAnd5s(t *testing.T) {
	for _, interval := range []time.Duration{time.Second, 5 * time.Second} {
		cfg := DefaultConfig()
		cfg.Interval = Duration(interval)
		cfg.Cooldown = Duration(time.Second)
		eng := newEngine(cfg, nil)
		tr := newOverloadTracker(cfg)
		wantConfirm := overloadConfirmForInterval(interval)
		base := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)

		var incidentID string
		fired := 0
		for i := range wantConfirm + 2 {
			obs, l := makeOverloadObs(base.Add(time.Duration(i)*interval), CollectOK, "100:1", "healthy", 150, 250, 0.10, 0.95, 0.90, 0.80, 150, 80)
			st, evs := tr.Observe(obs, l, eng)
			for _, ev := range evs {
				if ev.Type == EventHighLoad {
					fired++
					incidentID = ev.IncidentID
					if i != wantConfirm-1 {
						t.Fatalf("interval=%s fired at window %d, want %d", interval, i+1, wantConfirm)
					}
				}
			}
			if i >= wantConfirm-1 && (st == nil || st.State != "sustained" || st.MakingProgress == nil || !*st.MakingProgress) {
				t.Fatalf("interval=%s expected sustained with progress at %d: %+v", interval, i, st)
			}
		}
		if fired != 1 || incidentID == "" {
			t.Fatalf("interval=%s fired=%d id=%q", interval, fired, incidentID)
		}

		// 连续 2 个健康窗口后应发配对恢复事件
		recovered := 0
		for j := range 2 {
			at := base.Add(time.Duration(wantConfirm+2+j) * interval)
			obs, l := makeOverloadObs(at, CollectOK, "100:1", "healthy", 40, 5, 0, 0.15, 0.25, 0.50, 40, 2)
			_, evs := tr.Observe(obs, l, eng)
			for _, ev := range evs {
				if ev.Type == EventHighLoadRecovered {
					recovered++
					if ev.IncidentID != incidentID {
						t.Fatalf("recovery incident %q != %q", ev.IncidentID, incidentID)
					}
				}
			}
		}
		if recovered != 1 {
			t.Fatalf("interval=%s recovered=%d, want 1", interval, recovered)
		}
	}
}

func TestOverloadUpstreamOnlyDoesNotTriggerServerOverload(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Interval = Duration(time.Second)
	eng := newEngine(cfg, nil)
	tr := newOverloadTracker(cfg)
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	for i := range 6 {
		obs, l := makeOverloadObs(base.Add(time.Duration(i)*time.Second), CollectOK, "100:1", "healthy", 120, 300, 0.20, 0.10, 0.20, 0.40, 120, 100)
		l.Upstream = &UpstreamSummary{Healthy: 1, Unhealthy: 1, HTTP5xx: 1}
		if _, evs := tr.Observe(obs, l, eng); len(evs) != 0 {
			t.Fatalf("upstream-only fault triggered server overload: %+v", evs)
		}
	}
}

func TestOverloadPreOutageOutagePressureConflictAndRealHang(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Interval = Duration(time.Second)
	base := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)

	// 1. 失联前已持续过载，随后双通道失联 -> outage_pressure
	eng1 := newEngine(cfg, nil)
	tr1 := newOverloadTracker(cfg)
	for i := range 3 {
		obs, l := makeOverloadObs(base.Add(time.Duration(i)*time.Second), CollectOK, "100:1", "healthy", 150, 250, 0.10, 0.95, 0.90, 0.80, 150, 80)
		tr1.Observe(obs, l, eng1)
	}
	obsDown, lDown := makeOverloadObs(base.Add(3*time.Second), FailUnreachable, "100:1", "failed", 0, 0, 0, 0.10, 0.30, 0.60, 0, 0)
	st1, _ := tr1.Observe(obsDown, lDown, eng1)
	if st1 == nil || st1.State != "outage_pressure" || !st1.PreOutageOverload {
		t.Fatalf("pre-outage overload not flagged: %+v", st1)
	}

	// 2. 失联期间进程 CPU 居中（0.25 核）-> conflict
	eng2 := newEngine(cfg, nil)
	tr2 := newOverloadTracker(cfg)
	obsOK, lOK := makeOverloadObs(base, CollectOK, "100:1", "healthy", 30, 5, 0, 0.05, 0.10, 0.40, 30, 2)
	tr2.Observe(obsOK, lOK, eng2)
	obsConf, lConf := makeOverloadObs(base.Add(time.Second), FailUnreachable, "100:1", "failed", 0, 0, 0, 0.25, 0.35, 0.45, 0, 0)
	st2, _ := tr2.Observe(obsConf, lConf, eng2)
	if st2 == nil || st2.State != "conflict" {
		t.Fatalf("moderate outage CPU should be conflict, got %+v", st2)
	}

	// 3. 真实进程暂停（SIGSTOP：失联前正常，失联期进程 CPU=0，系统 CPU=5%）-> normal（放行卡死恢复）
	eng3 := newEngine(cfg, nil)
	tr3 := newOverloadTracker(cfg)
	tr3.Observe(obsOK, lOK, eng3)
	obsHang, lHang := makeOverloadObs(base.Add(time.Second), FailUnreachable, "100:1", "failed", 0, 0, 0, 0.0, 0.05, 0.40, 0, 0)
	st3, _ := tr3.Observe(obsHang, lHang, eng3)
	if st3 == nil || st3.State != "normal" || st3.PreOutageOverload {
		t.Fatalf("real hang wrongly flagged as overload/conflict: %+v", st3)
	}
}

func TestMemoryGrowthAcrossMultipleGCAndDiskLowRecovery(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Interval = Duration(time.Second)
	cfg.Cooldown = Duration(time.Second)
	eng := newEngine(cfg, nil)
	tr := newOverloadTracker(cfg)
	base := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)

	// 1. 跨越 4 轮 GC、RSS 每秒增 3 MiB、Heap 递增、系统可用内存递减 -> 第 5 窗口触发 memory_growth
	memFired := 0
	for i := range 5 {
		obs, l := makeOverloadObs(base.Add(time.Duration(i)*time.Second), CollectOK, "100:1", "healthy", 30, 5, 0, 0.10, 0.20, 0.40, 30, 2)
		rss := uint64((30 + i*3) << 20)
		heap := uint64((20 + i*2) << 20)
		gc := uint64(10 + i)
		obs.Process.MemoryBytes = &rss
		l.Process.MemoryBytes = &rss
		l.Go = &GoSample{HeapInUseBytes: &heap, GCCount: &gc}
		l.System.Memory.Available = uint64((2000 - i*5) << 20)
		st, evs := tr.Observe(obs, l, eng)
		for _, ev := range evs {
			if ev.Type == EventMemoryGrowth {
				memFired++
			}
		}
		if i == 4 && (st == nil || !st.MemoryGrowth) {
			t.Fatalf("expected MemoryGrowth on 5th window: %+v", st)
		}
	}
	if memFired != 1 {
		t.Fatalf("memFired = %d, want 1", memFired)
	}

	// 2. 磁盘低空间（连续 3 次）-> disk_low（带下降速率），随后 2 次恢复 -> disk_low_recovered
	var diskID string
	diskFired, diskRecovered := 0, 0
	for i := range 5 {
		at := base.Add(time.Duration(10+i) * time.Second)
		obs, l := makeOverloadObs(at, CollectOK, "100:1", "healthy", 10, 2, 0, 0.05, 0.10, 0.40, 10, 1)
		if i < 3 {
			avail := uint64((200 - i*10) << 20)
			l.System.Disks = []DiskSample{{Role: "logs+state", Capacity: Capacity{Total: 10 << 30, Available: avail, UsedRatio: 0.92 + float64(i)*0.01}}}
		} else {
			l.System.Disks = []DiskSample{{Role: "logs+state", Capacity: Capacity{Total: 10 << 30, Available: 3 << 30, UsedRatio: 0.70}}}
		}
		st, evs := tr.Observe(obs, l, eng)
		for _, ev := range evs {
			if ev.Type == EventDiskLow {
				diskFired++
				diskID = ev.IncidentID
				if st == nil || !st.DiskLow || st.DiskDropBPS == nil || *st.DiskDropBPS <= 0 {
					t.Fatalf("expected disk drop rate on disk_low: %+v", st)
				}
			}
			if ev.Type == EventDiskLowRecovered {
				diskRecovered++
				if ev.IncidentID != diskID {
					t.Fatalf("disk recovery id %q != %q", ev.IncidentID, diskID)
				}
			}
		}
	}
	if diskFired != 1 || diskRecovered != 1 {
		t.Fatalf("diskFired=%d diskRecovered=%d, want 1/1", diskFired, diskRecovered)
	}
}

// 用任务 6A 真实录制的 1s 窗口数据（含静态稳态、代理短突发、代理持续故障与恢复），
// 分别以 1s 原样与 5s 降采样回放，验证静态站点与短突发零误报、持续故障在资源承压下准确检出并恢复。
func TestOverloadReplayLoadSamples1sAnd5s(t *testing.T) {
	path := filepath.Join("testdata", "agent-load-samples.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Skipf("load samples fixture unavailable: %v", err)
	}
	defer f.Close()

	type row struct {
		Site       string   `json:"site"`
		Phase      string   `json:"phase"`
		Done       bool     `json:"done"`
		Second     float64  `json:"second"`
		QPS        float64  `json:"qps"`
		Responses  uint64   `json:"responses"`
		ErrorRatio *float64 `json:"error_ratio"`
		Samples    *uint64  `json:"samples"`
		P95        *float64 `json:"p95"`
		Overflow   bool     `json:"overflow"`
		RSS        uint64   `json:"rss"`
		Available  uint64   `json:"available"`
	}
	bySite := map[string][]row{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r row
		if json.Unmarshal(sc.Bytes(), &r) == nil && !r.Done && r.Site != "" {
			bySite[r.Site] = append(bySite[r.Site], r)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	replay := func(site string, rows []row, step int, interval time.Duration) (burstAlerts, faultAlerts, recoverAlerts int) {
		cfg := DefaultConfig()
		cfg.Interval = Duration(interval)
		cfg.Cooldown = Duration(time.Second)
		eng := newEngine(cfg, nil)
		tr := newOverloadTracker(cfg)
		base := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)

		idx := 0
		for i := 0; i < len(rows); i += step {
			r := rows[i]
			at := base.Add(time.Duration(idx) * interval)
			idx++
			errR := 0.0
			if r.ErrorRatio != nil {
				errR = *r.ErrorRatio
			}
			p95 := 1.0
			if r.P95 != nil {
				p95 = *r.P95
			}
			// 仅在代理故障/突发（错误率升高）时叠加高资源压力，验证 5 窗口过滤短突发、检出持续故障；
			// 静态健康高吞吐始终无质量恶化，不产生误报。
			hostCPU, procCPU := 0.30, 0.15
			if errR >= 0.05 {
				hostCPU, procCPU = 0.88, 0.80
			}
			obs, l := makeOverloadObs(at, CollectOK, "100:1", "healthy", r.QPS, p95, errR, procCPU, hostCPU, 0.50, r.Responses, 10)
			if r.Overflow {
				l.Rates.Latency.P95 = nil
			}
			_, evs := tr.Observe(obs, l, eng)
			for _, ev := range evs {
				switch ev.Type {
				case EventHighLoad:
					if r.Phase == "fault" {
						faultAlerts++
					} else {
						burstAlerts++
					}
				case EventHighLoadRecovered:
					recoverAlerts++
				}
			}
		}
		return
	}

	// 静态站点 1s 与 5s 均应 0 误报
	if b, f, _ := replay("static", bySite["static"], 1, time.Second); b != 0 || f != 0 {
		t.Fatalf("static 1s false positive: burst=%d fault=%d", b, f)
	}
	if b, f, _ := replay("static", bySite["static"], 5, 5*time.Second); b != 0 || f != 0 {
		t.Fatalf("static 5s false positive: burst=%d fault=%d", b, f)
	}
	// 代理站点 1s 回放：短突发（3s）0 误报，持续故障（12s）检出 1 次，恢复 1 次
	if b, f, rec := replay("proxy", bySite["proxy"], 1, time.Second); b != 0 || f != 1 || rec != 1 {
		t.Fatalf("proxy 1s replay: burst=%d fault=%d recover=%d, want 0/1/1", b, f, rec)
	}
	// 代理站点 5s 降采样回放：短突发（仅 1 样本）0 误报
	if b, _, _ := replay("proxy", bySite["proxy"], 5, 5*time.Second); b != 0 {
		t.Fatalf("proxy 5s replay false positive on burst: %d", b)
	}
}

func TestObserveDiskCatchesLowAvailableOnLowerRatioVolume(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Interval = Duration(time.Second)
	cfg.Cooldown = 0
	eng := newEngine(cfg, nil)
	tr := newOverloadTracker(cfg)
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	var fired bool
	for i := 0; i < diskConfirmStreak; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		obs, l := makeOverloadObs(at, CollectOK, "100:1", "healthy", 10, 5, 0, 0.1, 0.2, 0.4, 10, 1)
		l.System.Disks = []DiskSample{
			{Role: "logs", Capacity: Capacity{UsedRatio: 0.85, Available: 150 << 30}},  // 非低空间但 UsedRatio 更高
			{Role: "state", Capacity: Capacity{UsedRatio: 0.80, Available: 200 << 20}}, // 低于 256 MiB 阈值
		}
		_, evs := tr.Observe(obs, l, eng)
		for _, ev := range evs {
			if ev.Type == EventDiskLow {
				fired = true
			}
		}
	}
	if !fired {
		t.Fatal("expected EventDiskLow for state volume with 200 MiB available despite logs having higher UsedRatio")
	}
}

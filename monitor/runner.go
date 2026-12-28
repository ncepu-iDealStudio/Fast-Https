package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"time"
)

// Runner 驱动采集与落盘：采一次、交给规则引擎、写快照/事件/状态。
// 判定全在 Engine（rules.go），这里不重复任何规则。
type Runner struct {
	volumes  volumeProbe
	baseline resourceBaseline
	overload *overloadTracker
	lastGo   string
	cfg      Config
	col      *Collector
	sink     *Sink
	clk      Clock
	logger   *log.Logger
	engine   *Engine
	certs    *certChecker

	history           []Signal
	lastEventAt       string
	confirmedIdentity string
	previous          Snapshot
	lastSuccess       string
	lastObserved      time.Time
	lastServer        ServerInfo
}

// NewRunner 按配置组装采集器、规则引擎与落盘器。
// clk 与 logger 传 nil 时用系统时钟与标准错误。
func NewRunner(cfg Config, clk Clock, logger *log.Logger) *Runner {
	if clk == nil {
		clk = SystemClock()
	}
	if logger == nil {
		logger = log.New(os.Stderr, "monitor: ", log.LstdFlags)
	}
	r := &Runner{
		cfg:      cfg,
		clk:      clk,
		logger:   logger,
		col:      &Collector{URL: cfg.SnapshotURL, Timeout: cfg.Timeout.D()},
		sink:     &Sink{Dir: cfg.Dir, EventMaxBytes: cfg.EventMaxBytes, EventKeep: cfg.EventKeep},
		engine:   newEngine(cfg, nil),
		overload: newOverloadTracker(cfg),
		certs:    newCertChecker(cfg),
	}
	// 状态文件只保留端点摘要，切换采集目标时不能接续旧故障。
	var prev MonitorStatus
	if raw, err := os.ReadFile(r.sink.path(StatusFile)); err == nil && json.Unmarshal(raw, &prev) == nil &&
		(!prev.PlannedStop || cfg.plannedStop()) && prev.EndpointID == r.endpointID() && prev.Status == StatusUnhealthy && len(prev.IncidentID) == 32 {
		if _, err := hex.DecodeString(prev.IncidentID); err == nil {
			r.engine.unreachable = true
			r.engine.incidentID = prev.IncidentID
			r.engine.plannedStop = prev.PlannedStop
			r.lastEventAt = prev.LastEventAt
		}
	}
	return r
}
func (r *Runner) endpointID() string {
	return eventID(Event{Type: "endpoint", Message: r.cfg.SnapshotURL})
}

// RunOnce 采一次、判一次、落一次盘。返回采集结果与本轮产生的事件。
func (r *Runner) RunOnce(ctx context.Context) (Observation, []Event) {
	before := r.processSample()
	obs := r.col.Collect(ctx, r.clk.Now())
	if obs.Kind == CollectOK {
		if after := r.clk.Now(); after.After(obs.At) {
			obs.At = after
		}
		s := obs.Snapshot
		at, err := time.Parse(time.RFC3339Nano, s.ObservedAt)
		age := obs.At.Sub(at)
		same := r.lastServer.PID == s.Server.PID && r.lastServer.StartedAt == s.Server.StartedAt
		if err != nil || age > 3*r.cfg.Interval.D() || age < -r.cfg.Interval.D() || (same && !at.After(r.lastObserved)) {
			obs = Observation{At: obs.At, Kind: FailInvalidSample, Err: errors.New("stale or invalid runtime timestamp")}
		} else {
			r.lastObserved = at
			r.lastServer = s.Server
		}
	}
	obs.Process = r.verifyProcess(before, obs)
	if r.cfg.HealthPort > 0 && (obs.Kind != CollectOK || r.engine.unreachable) {
		obs.Probe = probeHealth(ctx, r.cfg.HealthPort, min(r.cfg.Timeout.D(), portProbeTimeout))
	}
	latest := r.latest(obs)
	r.resources(&latest)
	events := r.engine.Observe(obs)
	if r.overload == nil {
		r.overload = newOverloadTracker(r.cfg)
	}
	if ov, ovEvents := r.overload.Observe(obs, latest, r.engine); ov != nil || len(ovEvents) > 0 {
		latest.Overload = ov
		events = append(events, ovEvents...)
	}
	latest.Evidence = r.evidence(obs, latest)
	for i := range events {
		switch events[i].Type {
		case EventCollectError, EventUnreachable, EventRecovered, EventRestarted,
			EventHighLoad, EventHighLoadRecovered, EventDiskLow, EventDiskLowRecovered, EventMemoryGrowth:
			evCopy := *latest.Evidence
			if events[i].Type == EventRecovered {
				evCopy.IncidentID = events[i].IncidentID
				latest.Evidence.IncidentID = events[i].IncidentID
			}
			events[i].Evidence = &evCopy
		}
	}
	if err := r.sink.writeJSON("latest.json", latest); err != nil {
		r.logger.Printf("write latest: %v", err)
	}
	events = append(events, r.certs.Check(obs.At)...)

	if obs.Kind == CollectOK {
		if err := r.sink.AppendSnapshot(obs.Raw); err != nil {
			r.logger.Printf("append snapshot: %v", err)
		}
	}
	for _, ev := range events {
		if err := r.sink.AppendEvent(ev); err != nil {
			r.logger.Printf("append event: %v", err)
			continue
		}
		r.lastEventAt = ev.Time
	}
	if err := r.sink.WriteStatus(r.statusOf(obs)); err != nil {
		r.logger.Printf("write status: %v", err)
	}
	return obs, events
}

// Run 先立即采一次，之后按周期采集，直到 ctx 结束。
// 单元测试用 RunOnce 驱动，不会真的跑这个循环。
func (r *Runner) Run(ctx context.Context) error {
	r.RunOnce(ctx)
	ticker := time.NewTicker(r.cfg.Interval.D())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			r.RunOnce(ctx)
		}
	}
}

func (r *Runner) statusOf(obs Observation) MonitorStatus {
	st := MonitorStatus{
		Status:        StatusRunning,
		Version:       Version,
		PID:           os.Getpid(),
		Healthy:       true,
		LastCollectAt: obs.At.Format(TimeFormat),
		LastEventAt:   r.lastEventAt,
	}
	if obs.Kind != CollectOK || r.engine.unreachable {
		st.Status = StatusUnhealthy
		st.Healthy = false
		if obs.Kind != CollectOK {
			st.LastError = r.engine.FailureText(obs)
		} else {
			st.LastError = "awaiting two successful observations"
		}
		if r.engine.unreachable {
			st.PlannedStop = r.engine.plannedStop
			st.IncidentID = r.engine.incidentID
			st.EndpointID = r.endpointID()
		}
	}
	return st
}

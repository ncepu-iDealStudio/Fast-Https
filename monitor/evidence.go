package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// 只访问固定本机静态文件。拒绝代理、重定向和非预期内容，避免把登录页当成健康响应。
func probeHealth(ctx context.Context, port int, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/fast-https-health.txt", port), nil)
	if err != nil {
		return "invalid"
	}
	tr := &http.Transport{DisableKeepAlives: true, DisableCompression: true}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "failed"
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65))
	if resp.StatusCode != http.StatusOK || err != nil || len(body) > 64 || strings.TrimSpace(string(body)) != "fast-https-ok" {
		return "invalid"
	}
	return "healthy"
}

// Signal 只保留分类所需的本机读数，避免把请求内容或上游地址写到事件。
type Signal struct {
	At         time.Time        `json:"at"`
	Collection string           `json:"collection"`
	Instance   string           `json:"instance,omitempty"`
	Process    string           `json:"process"`
	Probe      string           `json:"probe,omitempty"`
	Memory     *uint64          `json:"memory_bytes,omitempty"`
	CPUCores   *float64         `json:"cpu_cores,omitempty"`
	HostCPU    *float64         `json:"cpu_busy_ratio,omitempty"`
	HostMemory *float64         `json:"memory_used_ratio,omitempty"`
	Rates      *Rates           `json:"rates,omitempty"`
	Upstream   *UpstreamSummary `json:"upstream,omitempty"`
}
type Evidence struct {
	HealthPort int             `json:"local_health_port,omitempty"`
	IncidentID string          `json:"incident_id,omitempty"`
	Intent     string          `json:"intent,omitempty"`
	IntervalMS int64           `json:"interval_ms"`
	History    []Signal        `json:"history"`
	Recovering bool            `json:"recovering,omitempty"`
	Overload   *OverloadStatus `json:"overload,omitempty"`
}

func signalRates(r *Rates) *Rates {
	if r == nil {
		return nil
	}
	cp := *r
	if r.Latency != nil {
		lat := *r.Latency
		lat.Bounds = nil
		lat.BucketCounts = nil
		cp.Latency = &lat
	}
	return &cp
}

func signalUpstream(u *UpstreamSummary) *UpstreamSummary {
	if u == nil {
		return nil
	}
	cp := *u
	cp.ActiveProbes = nil
	return &cp
}

func (r *Runner) evidence(obs Observation, l Latest) *Evidence {
	s := Signal{
		At:         obs.At,
		Collection: l.Collection,
		Process:    obs.Process.State,
		Instance:   obs.Process.Identity,
		Probe:      obs.Probe,
		Memory:     obs.Process.MemoryBytes,
		CPUCores:   l.Process.CPUCores,
		Rates:      signalRates(l.Rates),
		Upstream:   signalUpstream(l.Upstream),
	}
	if l.System != nil {
		s.HostCPU = l.System.CPURatio
		if l.System.Memory != nil {
			s.HostMemory = ptr(l.System.Memory.UsedRatio)
		}
	}
	if s.Collection == "ok" && s.Instance == "" {
		s.Instance = fmt.Sprintf("%d/%s", l.Server.PID, l.Server.StartedAt)
	}
	if n := len(r.history); n > 0 {
		prev := r.history[n-1]
		if !s.At.After(prev.At) || s.At.Sub(prev.At) > 3*r.cfg.Interval.D() {
			r.history = nil
		}
	}
	if len(r.history) == 3 {
		r.history = r.history[1:]
	}
	r.history = append(r.history, s)
	e := &Evidence{
		Intent:     r.cfg.ServiceIntent,
		IntervalMS: l.IntervalMS,
		History:    append([]Signal(nil), r.history...),
		Recovering: r.engine.unreachable && obs.Kind == CollectOK,
		Overload:   l.Overload,
	}
	if r.col.URL == DefaultSnapshotURL {
		e.HealthPort = r.cfg.HealthPort
	}
	if r.engine.unreachable || obs.Kind != CollectOK {
		e.IncidentID = r.engine.incidentID
	}
	return e
}

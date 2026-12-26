package main

import "time"

type ConnectionsInfo struct {
	Active   int64  `json:"active"`
	Accepted uint64 `json:"accepted_total"`
}

type Histogram struct {
	Unit    string  `json:"unit"`
	Count   *uint64 `json:"count"`
	Buckets []struct {
		Le    any     `json:"le"`
		Count *uint64 `json:"count"`
	} `json:"buckets"`
}

type UpstreamInfo struct {
	Nodes []struct {
		Health     string `json:"health"`
		Drained    bool   `json:"drained"`
		HTTPStatus int    `json:"last_http_status"`
	} `json:"upstreams"`
}

type UpstreamSummary struct {
	Healthy   int `json:"healthy"`
	Unhealthy int `json:"unhealthy"`
	Unknown   int `json:"unknown"`
	Drained   int `json:"drained"`
	HTTP5xx   int `json:"last_http_5xx"`
}

func (u *UpstreamInfo) summary() *UpstreamSummary {
	if u == nil {
		return nil
	}
	s := &UpstreamSummary{}
	for _, node := range u.Nodes {
		if node.Drained {
			s.Drained++
			continue
		}
		switch node.Health {
		case "healthy":
			s.Healthy++
		case "unhealthy":
			s.Unhealthy++
		default:
			s.Unknown++
		}
		if node.Health == "healthy" && node.HTTPStatus >= 500 && node.HTTPStatus < 600 {
			s.HTTP5xx++
		}
	}
	return s
}

// Latest 只包含本轮样本。采集失败时仍可单独报告已确认进程的内存。
type Latest struct {
	AdmissionWindows int              `json:"admission_windows,omitempty"`
	Admission        *Admission       `json:"admission,omitempty"`
	System           *SystemSample    `json:"system,omitempty"`
	Go               *GoSample        `json:"go_runtime,omitempty"`
	LastGo           string           `json:"go_last_success_at,omitempty"`
	GC               *GCWindow        `json:"gc_window,omitempty"`
	Overload         *OverloadStatus  `json:"overload,omitempty"`
	Evidence         *Evidence        `json:"evidence,omitempty"`
	SchemaVersion    string           `json:"schema_version"`
	SampledAt        time.Time        `json:"sampled_at"`
	IntervalMS       int64            `json:"interval_ms"`
	LastSuccess      string           `json:"last_success_at,omitempty"`
	Collection       string           `json:"collection"`
	Process          ProcessSample    `json:"process"`
	Server           *ServerInfo      `json:"server,omitempty"`
	Requests         *RequestsInfo    `json:"requests,omitempty"`
	Connections      *ConnectionsInfo `json:"connections,omitempty"`
	Listeners        []ListenerInfo   `json:"listeners,omitempty"`
	Traffic          *Traffic         `json:"traffic,omitempty"`
	Rates            *Rates           `json:"rates,omitempty"`
	Duration         *Histogram       `json:"request_duration,omitempty"`
	Upstream         *UpstreamSummary `json:"upstream,omitempty"`
}

func (r *Runner) latest(obs Observation) Latest {
	l := Latest{SchemaVersion: "1", SampledAt: obs.At, IntervalMS: r.cfg.Interval.D().Milliseconds(), Collection: obs.Kind.String(), Process: obs.Process, LastSuccess: r.lastSuccess}
	l.LastGo = r.lastGo
	s := obs.Snapshot
	if obs.Kind != CollectOK {
		r.previous = Snapshot{}
		r.admissionWindows = 0
		return l
	}
	l.Server = &s.Server
	l.Admission = s.Admission
	l.Requests = &s.Requests
	l.Connections = &s.Connections
	l.Listeners = s.Listeners
	l.Traffic = s.Traffic
	l.Rates = deriveRates(r.previous, s, r.cfg.Interval.D())
	// 调节建议只采用同配置、同实例的窗口，独立于事故告警与恢复计数。
	if l.Rates != nil && l.Rates.RateRejected != nil && s.Server.State == "running" && r.previous.Server.State == "running" {
		r.admissionWindows++
	} else {
		r.admissionWindows = 0
	}
	l.AdmissionWindows = r.admissionWindows
	if s.Go != nil {
		l.Go = s.Go
		r.lastGo = s.ObservedAt
		l.LastGo = r.lastGo
		if l.Rates != nil && l.Rates.Seconds < 3*r.cfg.Interval.D().Seconds() {
			l.GC = gcWindow(r.previous.Go, s.Go, l.Rates.Seconds)
		}
	}
	l.Duration = s.Duration
	l.Upstream = s.Upstream.summary()
	l.LastSuccess = obs.At.Format(time.RFC3339Nano)
	r.lastSuccess = l.LastSuccess
	r.previous = s
	return l
}

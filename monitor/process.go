package main

import (
	"net"
	"net/url"
	"time"
)

type ProcessSample struct {
	State       string    `json:"state"`
	PID         int       `json:"pid,omitempty"`
	Identity    string    `json:"identity,omitempty"`
	SampledAt   time.Time `json:"sampled_at"`
	Source      string    `json:"source,omitempty"`
	MemoryBytes *uint64   `json:"memory_bytes,omitempty"`
}

func (r *Runner) processSample() ProcessSample {
	p := ProcessSample{State: "unknown", SampledAt: r.clk.Now()}
	u, err := url.Parse(r.col.URL)
	if err != nil || !(net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost") {
		return p
	}
	pid, state, err := ReadPidFile(r.cfg.PidFile)
	if err != nil {
		return p
	}
	if state == PidAbsent {
		p.State = "absent"
		return p
	}
	// 权限不足也可能导致信号探测失败，不能据此断言进程已退出。
	if state != PidAlive {
		return p
	}
	sample, err := observeProcess(pid)
	if err != nil {
		return p
	}
	sample.SampledAt = p.SampledAt
	return sample
}

// 在请求两侧核对同一个本机进程。失联时只接受此前成功绑定过的实例。
func (r *Runner) verifyProcess(before ProcessSample, obs Observation) ProcessSample {
	after := r.processSample()
	if after.State != "alive" {
		r.confirmedIdentity = ""
		return after
	}
	valid := before.Identity == after.Identity && after.Identity != ""
	if obs.Kind == CollectOK {
		valid = valid && obs.Snapshot.Server.PID == after.PID && obs.Snapshot.Server.StartedAt != ""
	} else {
		valid = valid && r.confirmedIdentity == after.Identity
	}
	if !valid {
		r.confirmedIdentity = ""
		return ProcessSample{State: "unknown", SampledAt: after.SampledAt}
	}
	r.confirmedIdentity = after.Identity
	return after
}

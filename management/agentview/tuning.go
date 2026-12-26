package agentview

import (
	"strconv"
	"strings"
	"time"
)

type Admission struct {
	Rate     *int64 `json:"rate"`
	Burst    *int64 `json:"burst"`
	Rejected *int64 `json:"rejected_total"`
}

// Tuning 只描述一次隔离试验，不产生审批记录或可执行步骤。
type Tuning struct {
	Status        string    `json:"status"`
	Reason        string    `json:"reason"`
	ReadOnly      bool      `json:"read_only"`
	AgentStatus   string    `json:"agent_status"`
	MonitorStatus string    `json:"monitor_status"`
	At            string    `json:"sampled_at,omitempty"`
	Instance      string    `json:"instance,omitempty"`
	Generation    *uint64   `json:"config_generation,omitempty"`
	Windows       int       `json:"pressure_windows,omitempty"`
	Baseline      *Baseline `json:"baseline,omitempty"`
	Proposal      *Trial    `json:"proposal,omitempty"`
}

type Baseline struct {
	Seconds      float64  `json:"window_seconds"`
	QPS          float64  `json:"qps"`
	Completed    *uint64  `json:"completed_responses,omitempty"`
	RateRejected *int64   `json:"rate_rejected,omitempty"`
	P95          *float64 `json:"p95_le_ms,omitempty"`
	ErrorRatio   *float64 `json:"http_5xx_ratio,omitempty"`
}

type Trial struct {
	Target   string `json:"target"`
	Scope    string `json:"scope"`
	Current  int64  `json:"current"`
	Proposed int64  `json:"proposed"`
	Unit     string `json:"unit"`
	Risk     string `json:"risk"`
	Rollback string `json:"rollback"`
}

func Recommend(m Metrics) Tuning {
	out := Tuning{ReadOnly: true, Status: "unavailable", Reason: "no_fresh_sample", At: m.SampledAt, AgentStatus: m.AgentStatus, MonitorStatus: m.MonitorStatus}
	if m.AgentStatus != "online" || m.MonitorStatus != "fresh" || m.Collection != "ok" || m.ServiceMetrics == nil || m.ServiceState != "running" || m.Triage == nil {
		return out
	}
	p := m.Process
	at, err := time.Parse(time.RFC3339Nano, m.SampledAt)
	decision, err2 := time.Parse(time.RFC3339Nano, m.Triage.At)
	started, err3 := time.Parse(time.RFC3339Nano, m.Server.StartedAt)
	if err != nil || err2 != nil || err3 != nil || started.After(at) || decision.Sub(at).Abs() >= time.Millisecond || p == nil || p.PID != m.Server.PID || p.State != "alive" || p.SampledAt == "" || m.Server.Generation == nil {
		out.Reason = "unverified_instance"
		return out
	}
	pid, birth, ok := strings.Cut(p.Identity, ":")
	ticks, e := strconv.ParseUint(birth, 10, 64)
	if !ok || e != nil || ticks == 0 || pid != strconv.Itoa(p.PID) {
		out.Reason = "unverified_instance"
		return out
	}
	out.Instance = p.Identity
	out.Generation = m.Server.Generation
	out.Status = "observe"
	out.Reason = "no_local_pressure"
	if r := m.Rates; r != nil && r.Seconds > 0 && r.Seconds <= float64(m.IntervalMS)*0.0015 {
		b := &Baseline{Seconds: r.Seconds, QPS: r.QPS, Completed: r.Completed, RateRejected: r.RateRejected, ErrorRatio: r.ErrorRatio}
		if r.Latency != nil {
			b.P95 = r.Latency.P95
		}
		out.Baseline = b
	}
	o := m.Overload
	if o == nil {
		return out
	}
	out.Windows = o.PressureStreak
	switch m.Triage.Classification {
	case "disk_low":
		if o.DiskLow && m.System != nil {
			out.Proposal = diskTrial(m.System, o.DiskRole)
		}
		out.Reason = "check_disk"
	case "memory_growth":
		if o.MemoryGrowth {
			out.Reason = "profile_after_gc"
		}
	case "overload_sustained":
		if o.State != "sustained" || o.ConfirmWindows < 3 || o.PressureStreak < o.ConfirmWindows || o.MakingProgress == nil || !*o.MakingProgress || o.MemoryGrowth || o.DiskLow {
			out.Reason = "recheck_pressure"
			return out
		}
		if m.AdmissionWindows < o.ConfirmWindows || m.Upstream == nil {
			out.Reason = "incomplete_baseline"
			return out
		}
		if u := m.Upstream; u.Unhealthy > 0 || u.HTTP5xx > 0 || u.Unknown > 0 {
			out.Reason = "check_upstream"
			return out
		}
		b := out.Baseline
		a := m.Admission
		if b == nil || b.Completed == nil || *b.Completed < 20 || b.ErrorRatio == nil || *b.ErrorRatio < 0 || *b.ErrorRatio > 1 || b.QPS <= 0 || b.RateRejected == nil || *b.RateRejected < 0 || a == nil || a.Rate == nil || a.Burst == nil || a.Rejected == nil || *a.Rejected < *b.RateRejected {
			out.Reason = "incomplete_baseline"
			return out
		}
		// 仅为可撤销的压测起点。总 QPS 无法推导每个 IP 的正常峰值。
		out.Reason = "need_client_distribution"
		if *a.Rate >= 10 && *a.Burst > 0 && *b.RateRejected > 0 {
			out.Proposal = &Trial{Target: "http.servers_limit.limit", Scope: "全局每个客户端 IP，保持 burst 不变", Unit: "requests/s/IP", Current: *a.Rate, Proposed: *a.Rate - *a.Rate/10,
				Risk: "共享出口的正常用户可能被限流，仅在隔离环境单独试验。", Rollback: "拒绝率或 5xx 比例上升、P95 恶化、完成吞吐下降或压力恢复时还原原值。"}
		} else if m.Connections != nil && m.Connections.Active >= 256 {
			// Server 没有全局连接上限配置。只给压测端并发参考，不能作为服务器配置写入。
			n := m.Connections.Active
			out.Proposal = &Trial{Target: "load_test.connections", Scope: "隔离压测客户端，原值为观测到的活跃连接数", Unit: "connections", Current: n, Proposed: n - n/10,
				Risk: "长连接和 HTTP/2 多路复用会影响结果，不可直接作为服务端连接上限。", Rollback: "若完成吞吐下降、延迟或错误率恶化，结束试验并恢复原压测并发。"}
		}
	}
	if out.Proposal != nil {
		out.Status = "review"
		out.Reason = out.Proposal.Target
	}
	return out
}

func diskTrial(sys *SystemMetrics, role string) *Trial {
	if role != "logs" && role != "state" && role != "logs+state" {
		return nil
	}
	for _, d := range sys.Disks {
		if d.Role != role || d.Available == nil || d.Total == nil || *d.Total == 0 || *d.Available > *d.Total || *d.Total > 1<<63-1 {
			continue
		}
		// Monitor 要求可用空间严格超过当前卷的 15% 和 512 MiB。
		total := int64(*d.Total)
		target := max(int64(512<<20), total/100*15+total%100*15/100) + 1
		if int64(*d.Available) >= target {
			return nil
		}
		return &Trial{Target: "disk.available_bytes", Scope: role, Unit: "bytes", Current: int64(*d.Available), Proposed: target,
			Risk: "先核对配额和存储容量，禁止自动删除日志、审计或数据库文件。", Rollback: "连续两个窗口恢复后撤销扩容建议，已扩容的卷不自动缩容。"}
	}
	return nil
}

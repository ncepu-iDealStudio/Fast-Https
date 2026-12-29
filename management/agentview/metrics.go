package agentview

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"time"
)

// Metrics 只暴露本地观测协议的已知字段，不透传地址或任意 JSON。
type Metrics struct {
	Resources
	Recovery      *RecoveryMetrics  `json:"recovery,omitempty"`
	Triage        *IncidentDecision `json:"triage,omitempty"`
	AgentStatus   string            `json:"agent_status"`
	MonitorStatus string            `json:"monitor_status"`
	ServiceState  string            `json:"service_state"`
	SampledAt     string            `json:"sampled_at,omitempty"`
	LastSuccess   string            `json:"last_success_at,omitempty"`
	IntervalMS    int64             `json:"interval_ms,omitempty"`
	Collection    string            `json:"collection,omitempty"`
	Process       *ProcessMetrics   `json:"process,omitempty"`
	*ServiceMetrics
}

type RecoveryMetrics struct {
	DryRun    bool      `json:"dry_run"`
	Baseline  bool      `json:"baseline_verified,omitempty"`
	Unit      string    `json:"unit"`
	Decision  string    `json:"decision"`
	Reason    string    `json:"reason"`
	Incident  string    `json:"incident_id,omitempty"`
	Instance  string    `json:"instance,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Manager   struct {
		Available  bool   `json:"available"`
		Scope      string `json:"scope"`
		Active     string `json:"active_state,omitempty"`
		Sub        string `json:"sub_state,omitempty"`
		Result     string `json:"result,omitempty"`
		Busy       bool   `json:"job_pending"`
		PID        int    `json:"main_pid"`
		Restarts   int    `json:"restarts"`
		ExitCode   int    `json:"exec_main_code"`
		ExitStatus int    `json:"exec_main_status"`
	} `json:"manager"`
}

type IncidentDecision struct {
	At             string `json:"at"`
	Classification string `json:"classification"`
	Reason         string `json:"reason"`
	Action         string `json:"action"`
	BlockedReason  string `json:"blocked_reason"`
}
type ProcessMetrics struct {
	CPUCores    *float64 `json:"cpu_cores,omitempty"`
	State       string   `json:"state"`
	PID         int      `json:"pid,omitempty"`
	Identity    string   `json:"identity,omitempty"`
	SampledAt   string   `json:"sampled_at,omitempty"`
	MemoryBytes *uint64  `json:"memory_bytes,omitempty"`
	Source      string   `json:"source,omitempty"`
}

type ServiceMetrics struct {
	Server struct {
		PID       int    `json:"pid"`
		State     string `json:"state"`
		StartedAt string `json:"started_at"`
	} `json:"server"`
	Requests *struct {
		Total  *uint64 `json:"total"`
		Active int64   `json:"active"`
	} `json:"requests,omitempty"`
	Connections *struct {
		Accepted uint64 `json:"accepted_total"`
		Active   int64  `json:"active"`
		Rejected uint64 `json:"rejected_total,omitempty"`
	} `json:"connections,omitempty"`
	Listeners []struct {
		Port string `json:"port"`
		SSL  bool   `json:"ssl"`
		H2   bool   `json:"h2"`
	} `json:"listeners,omitempty"`
	Traffic *struct {
		InBytes  uint64 `json:"in_bytes_total"`
		OutBytes uint64 `json:"out_bytes_total"`
	} `json:"traffic,omitempty"`
	Rates *struct {
		Completed *uint64 `json:"completed_responses,omitempty"`
		Latency   *struct {
			Samples     uint64   `json:"samples"`
			P50         *float64 `json:"p50_le_ms,omitempty"`
			P95         *float64 `json:"p95_le_ms,omitempty"`
			P99         *float64 `json:"p99_le_ms,omitempty"`
			MaxFiniteMS float64  `json:"max_finite_ms"`
		} `json:"latency,omitempty"`
		Seconds       float64  `json:"window_seconds"`
		QPS           float64  `json:"qps"`
		RequestsDelta *uint64  `json:"requests_delta,omitempty"`
		Responses5xx  *uint64  `json:"responses_5xx,omitempty"`
		RejectedDelta *uint64  `json:"rejected_delta,omitempty"`
		InBPS         *float64 `json:"in_bytes_per_second,omitempty"`
		OutBPS        *float64 `json:"out_bytes_per_second,omitempty"`
		ErrorRatio    *float64 `json:"http_5xx_ratio,omitempty"`
	} `json:"rates,omitempty"`
	Duration *struct {
		Unit    string `json:"unit"`
		Count   uint64 `json:"count"`
		Buckets []struct {
			Le    any    `json:"le"`
			Count uint64 `json:"count"`
		} `json:"buckets"`
	} `json:"request_duration,omitempty"`
	Upstream *struct {
		Healthy         int `json:"healthy"`
		Unhealthy       int `json:"unhealthy"`
		Unknown         int `json:"unknown"`
		Drained         int `json:"drained"`
		HTTP5xx         int `json:"last_http_5xx"`
		ActiveHealthy   int `json:"active_healthy,omitempty"`
		ActiveUnhealthy int `json:"active_unhealthy,omitempty"`
		ActiveUnknown   int `json:"active_unknown,omitempty"`
		ActiveProbes    []struct {
			GroupKey         string `json:"group_key"`
			SiteKey          string `json:"site_key"`
			Location         string `json:"location"`
			Address          string `json:"address"`
			Scheme           string `json:"scheme"`
			Path             string `json:"path"`
			Status           string `json:"status"`
			LastHTTPStatus   int    `json:"last_http_status,omitempty"`
			LatencyMS        int64  `json:"latency_ms,omitempty"`
			Phase            string `json:"phase,omitempty"`
			Error            string `json:"error,omitempty"`
			ConsecutiveOK    int    `json:"consecutive_ok"`
			ConsecutiveFail  int    `json:"consecutive_fail"`
			LastCheckedAt    string `json:"last_checked_at,omitempty"`
			ConfigGeneration uint64 `json:"config_generation"`
		} `json:"active_probes,omitempty"`
	} `json:"upstream,omitempty"`
	Sites *SitesMetrics `json:"sites,omitempty"`
}

// SiteMetricsView 是单个站点的实时窗口指标视图。
type SiteMetricsView struct {
	SiteKey           string   `json:"site_key"`
	ServerName        string   `json:"server_name"`
	Port              string   `json:"port"`
	Upstreams         []string `json:"upstreams,omitempty"`
	ActiveRequests    int64    `json:"active_requests"`
	RequestsTotal     uint64   `json:"requests_total"`
	WindowSeconds     float64  `json:"window_seconds,omitempty"`
	RequestsDelta     uint64   `json:"requests_delta,omitempty"`
	QPS               *float64 `json:"qps,omitempty"`
	Completed         uint64   `json:"completed_responses,omitempty"`
	Responses5xx      uint64   `json:"responses_5xx,omitempty"`
	ErrorRatio        *float64 `json:"http_5xx_ratio,omitempty"`
	RejectedDelta     uint64   `json:"rejected_delta,omitempty"`
	InBPS             *float64 `json:"in_bytes_per_second,omitempty"`
	OutBPS            *float64 `json:"out_bytes_per_second,omitempty"`
	CacheHitsDelta    uint64   `json:"cache_hits_delta,omitempty"`
	CacheLookupsDelta uint64   `json:"cache_lookups_delta,omitempty"`
	CacheHitRatio     *float64 `json:"cache_hit_ratio,omitempty"`
	Latency           *struct {
		Samples     uint64   `json:"samples"`
		P50         *float64 `json:"p50_le_ms,omitempty"`
		P95         *float64 `json:"p95_le_ms,omitempty"`
		P99         *float64 `json:"p99_le_ms,omitempty"`
		MaxFiniteMS float64  `json:"max_finite_ms"`
	} `json:"latency,omitempty"`
}

// SitesMetrics 汇总 /runtime→Monitor→Agent 链路上的多站点实时表现。
type SitesMetrics struct {
	ConfigGeneration uint64            `json:"config_generation"`
	Truncated        bool              `json:"truncated,omitempty"`
	Sites            []SiteMetricsView `json:"sites"`
	Unattributed     *SiteMetricsView  `json:"unattributed,omitempty"`
}

func ReadMetrics(dir string) (Metrics, error) {
	st, err := ReadStatus(dir)
	out := Metrics{AgentStatus: st.Status, MonitorStatus: "unknown", ServiceState: "unknown"}
	if err != nil {
		return out, err
	}
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer db.Close()
	var exists int
	err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='agent_observation'").Scan(&exists)
	if err != nil || exists == 0 {
		return out, err
	}
	var raw string
	err = db.QueryRow("SELECT sample FROM agent_observation WHERE id=1 AND length(sample)<=65536").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	return decodeMetrics([]byte(raw), out, time.Now()), nil
}

func decodeMetrics(raw []byte, out Metrics, now time.Time) Metrics {
	var s struct {
		Recovery    *RecoveryMetrics  `json:"recovery"`
		Triage      *IncidentDecision `json:"triage"`
		Version     string            `json:"schema_version"`
		At          time.Time         `json:"sampled_at"`
		Interval    int64             `json:"interval_ms"`
		LastSuccess string            `json:"last_success_at"`
		Collection  string            `json:"collection"`
		Process     *ProcessMetrics   `json:"process"`
		ServiceMetrics
		Resources
	}
	if json.Unmarshal(raw, &s) != nil || s.Version != "1" || s.At.IsZero() || s.Interval < 100 || s.Collection == "" {
		return out
	}
	out.SampledAt = s.At.Format(time.RFC3339Nano)
	out.LastSuccess = s.LastSuccess
	out.LastGo = s.LastGo
	out.IntervalMS = s.Interval
	age := now.Sub(s.At)
	fresh := age >= 0 && age.Milliseconds()/3 < s.Interval
	if s.System != nil && resourceFresh(s.System.SampledAt, now, s.Interval) {
		out.System = s.System
	}
	if s.Process != nil && ((s.Process.SampledAt == "" && fresh) || resourceFresh(s.Process.SampledAt, now, s.Interval)) {
		out.Process = s.Process
	}
	if !fresh {
		out.MonitorStatus = "stale"
		return out
	}
	out.MonitorStatus = "fresh"
	out.Collection = s.Collection
	if s.Overload != nil && (s.Overload.State != "" && s.Overload.State != "normal" || s.Overload.MemoryGrowth || s.Overload.DiskLow) {
		out.Overload = s.Overload
	}
	if s.Collection == "ok" {
		if s.Server.PID <= 0 || s.Server.StartedAt == "" || s.Server.State == "" || s.Requests == nil || s.Requests.Total == nil {
			out.Collection = "invalid_sample"
			return out
		}
		out.ServiceState = s.Server.State
		out.ServiceMetrics = &s.ServiceMetrics
		if s.Go != nil && resourceFresh(s.LastGo, now, s.Interval) {
			out.Go = s.Go
			out.GC = s.GC
		}
	}
	out.Triage = s.Triage
	if p := s.Recovery; p != nil && (p.Unit == "fast-https.service" || p.Unit == "fast-https.exe") {
		if p.Decision == "request_approval" && !now.Before(p.ExpiresAt) {
			p.Decision, p.Reason = "escalate", "approval_expired"
		}
		out.Recovery = p
	}
	return out
}

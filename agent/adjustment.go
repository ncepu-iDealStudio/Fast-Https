package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

func (s *Store) migrateV14() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS agent_adjustment (
  adjustment_id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  mode TEXT NOT NULL,
  status TEXT NOT NULL,
  instance_id TEXT NOT NULL DEFAULT '',
  server_pid INTEGER NOT NULL DEFAULT 0,
  server_started_at TEXT NOT NULL DEFAULT '',
  config_generation INTEGER NOT NULL DEFAULT 0,
  detected_site TEXT NOT NULL DEFAULT '',
  target_scope TEXT NOT NULL,
  affected_sites_json TEXT NOT NULL DEFAULT '[]',
  scope_mismatch INTEGER NOT NULL DEFAULT 0,
  target_param TEXT NOT NULL,
  unit TEXT NOT NULL DEFAULT '',
  current_value_json TEXT NOT NULL DEFAULT '{}',
  proposed_value_json TEXT NOT NULL DEFAULT '{}',
  applied_value_json TEXT NOT NULL DEFAULT '{}',
  previous_overlay_active INTEGER NOT NULL DEFAULT 0,
  config_value_json TEXT NOT NULL DEFAULT '{}',
  duration_seconds INTEGER NOT NULL DEFAULT 0,
  evidence_window_seconds REAL NOT NULL DEFAULT 0,
  evidence_json TEXT NOT NULL DEFAULT '{}',
  benefit TEXT NOT NULL DEFAULT '',
  risk TEXT NOT NULL DEFAULT '',
  invalidation_condition TEXT NOT NULL DEFAULT '',
  revoke_condition TEXT NOT NULL DEFAULT '',
  source_task_id TEXT NOT NULL DEFAULT '',
  source_incident_id TEXT NOT NULL DEFAULT '',
  owner_token TEXT NOT NULL DEFAULT '',
  apply_operation_id TEXT NOT NULL DEFAULT '',
  revoke_operation_id TEXT NOT NULL DEFAULT '',
  plan_hash TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  expires_at TEXT NOT NULL DEFAULT '',
  applied_at TEXT NOT NULL DEFAULT '',
  observe_until TEXT NOT NULL DEFAULT '',
  revoked_at TEXT NOT NULL DEFAULT '',
  review_reason TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS agent_adjustment_status_idx ON agent_adjustment(status, updated_at);
CREATE INDEX IF NOT EXISTS agent_adjustment_target_idx ON agent_adjustment(target_param, status);
`)
	return err
}

const (
	adjKindRateLimit  = "global_rate_limit"
	adjKindMaxConns   = "max_connections"
	adjKindMemGrowth  = "memory_growth"
	adjKindDiskLow    = "disk_low"
	adjModeControl    = "controllable"
	adjModeAdvisory   = "advisory_only"
	defaultAdjDurSecs = 900 // 默认临时观察期 15 分钟
	minCredibleSample = 20
	minSustainedSecs  = 30.0
	minBadWindows     = 3
)

// AdjustmentValue 表示可对比的参数值（限流、连接数、内存/磁盘摘要等）。
type AdjustmentValue struct {
	Rate          int      `json:"rate,omitempty"`
	Burst         int      `json:"burst,omitempty"`
	OverlayActive bool     `json:"overlay_active,omitempty"`
	ActiveConns   int64    `json:"active_connections,omitempty"`
	RejectedDelta uint64   `json:"rejected_delta,omitempty"`
	DiskRole      string   `json:"disk_role,omitempty"`
	DiskAvailMiB  *float64 `json:"disk_avail_mib,omitempty"`
	DiskDropMiBPS *float64 `json:"disk_drop_mib_per_sec,omitempty"`
	ProcessRSSMiB *float64 `json:"process_rss_mib,omitempty"`
	HeapInuseMiB  *float64 `json:"heap_inuse_mib,omitempty"`
	Note          string   `json:"note,omitempty"`
}

// AdjustmentRecord 对应 agent_adjustment 表中的一条优化建议或调节记录。
type AdjustmentRecord struct {
	AdjustmentID          string          `json:"adjustment_id"`
	Kind                  string          `json:"kind"`
	Mode                  string          `json:"mode"`
	Status                string          `json:"status"`
	InstanceID            string          `json:"instance_id"`
	ServerPID             int             `json:"server_pid"`
	ServerStartedAt       string          `json:"server_started_at"`
	ConfigGeneration      uint64          `json:"config_generation"`
	DetectedSite          string          `json:"detected_site,omitempty"`
	TargetScope           string          `json:"target_scope"`
	AffectedSites         []string        `json:"affected_sites"`
	ScopeMismatch         bool            `json:"scope_mismatch"`
	TargetParam           string          `json:"target_param"`
	Unit                  string          `json:"unit"`
	CurrentValue          AdjustmentValue `json:"current_value"`
	ProposedValue         AdjustmentValue `json:"proposed_value"`
	AppliedValue          AdjustmentValue `json:"applied_value"`
	PreviousOverlayActive bool            `json:"previous_overlay_active"`
	ConfigValue           AdjustmentValue `json:"config_value"`
	DurationSeconds       int             `json:"duration_seconds"`
	EvidenceWindowSeconds float64         `json:"evidence_window_seconds"`
	EvidenceJSON          string          `json:"evidence_json"`
	Benefit               string          `json:"benefit"`
	Risk                  string          `json:"risk"`
	InvalidationCondition string          `json:"invalidation_condition"`
	RevokeCondition       string          `json:"revoke_condition"`
	SourceTaskID          string          `json:"source_task_id,omitempty"`
	SourceIncidentID      string          `json:"source_incident_id,omitempty"`
	OwnerToken            string          `json:"owner_token,omitempty"`
	ApplyOperationID      string          `json:"apply_operation_id,omitempty"`
	RevokeOperationID     string          `json:"revoke_operation_id,omitempty"`
	PlanHash              string          `json:"plan_hash"`
	CreatedAt             string          `json:"created_at"`
	UpdatedAt             string          `json:"updated_at"`
	ExpiresAt             string          `json:"expires_at,omitempty"`
	AppliedAt             string          `json:"applied_at,omitempty"`
	ObserveUntil          string          `json:"observe_until,omitempty"`
	RevokedAt             string          `json:"revoked_at,omitempty"`
	ReviewReason          string          `json:"review_reason,omitempty"`
	Note                  string          `json:"note,omitempty"`
}

// AdjustmentEvalInput 是 9E.1 规则生成建议的输入证据。
type AdjustmentEvalInput struct {
	InstanceID        string
	ServerPID         int
	ServerStartedAt   string
	ConfigGeneration  uint64
	DetectedSite      string   // 若仅单站点检测到异常则填入该站点键，触发 9E.7 作用域守卫
	AffectedSites     []string // 当前实例托管的全部站点键
	WindowSeconds     float64
	ConsecutiveBad    int
	Completed         uint64
	QPS               float64
	P95MS             *float64
	LatencyOverflow   bool
	ErrorRatio        float64
	RejectedDelta     uint64
	HostCPU           *float64
	HostMemory        *float64
	ProcessCPU        *float64
	ProcessRSSBytes   *uint64
	HeapInuseBytes    *uint64
	ActiveConns       int64
	UpstreamUnhealthy bool // 上游自身故障时不得误判为限流场景
	MemoryGrowth      bool
	DiskLow           bool
	DiskRole          string
	DiskAvailBytes    *uint64
	DiskDropBPS       *float64
	CurrentRate       int
	CurrentBurst      int
	OverlayActive     bool
	ConfigRate        int
	ConfigBurst       int
	SourceTaskID      string
	SourceIncidentID  string
	ApprovalTTL       time.Duration
}

// LiveControlSnapshot 表示运行时读取到的实例与安全限流状态（供 9E.6 启动核对使用）。
type LiveControlSnapshot struct {
	PID              int
	StartedAt        string
	ConfigGeneration uint64
	Rate             int
	Burst            int
	OverlayActive    bool
	ConfigRate       int
	ConfigBurst      int
	Owner            string
}

// AdjustmentReconcileResult 记录启动或手动核对每一条未终态调节的结论。
type AdjustmentReconcileResult struct {
	AdjustmentID string `json:"adjustment_id"`
	FromStatus   string `json:"from_status"`
	ToStatus     string `json:"to_status"`
	Reason       string `json:"reason"`
}

// EvaluateAdjustmentRecommendations 按 9E.1/9E.2/9E.7 规则生成优化建议。
// 严守负向约束：健康高流量、短时突发、上游故障不生成限流建议；缺可信基线不编造数值；
// 单站点异常不得直接转换为全局限流可执行计划（标记 scope_mismatch=true 且 advisory_only）。
func EvaluateAdjustmentRecommendations(in AdjustmentEvalInput, now time.Time) []AdjustmentRecord {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ttl := in.ApprovalTTL
	if ttl <= 0 {
		ttl = time.Duration(defaultConfig().ApprovalTTLSeconds) * time.Second
	}
	at := now.UTC().Format(time.RFC3339)
	expiresAt := now.Add(ttl).UTC().Format(time.RFC3339)

	sites := dedupeStrings(in.AffectedSites)
	if in.DetectedSite != "" && !containsString(sites, in.DetectedSite) {
		sites = append([]string{in.DetectedSite}, sites...)
	}

	var out []AdjustmentRecord

	resourcePressure := (in.HostCPU != nil && *in.HostCPU >= 0.80) ||
		(in.HostMemory != nil && *in.HostMemory >= 0.85) ||
		(in.ProcessCPU != nil && *in.ProcessCPU >= 0.75)
	qualityDegraded := in.LatencyOverflow ||
		(in.P95MS != nil && *in.P95MS >= 500) ||
		in.ErrorRatio >= 0.05
	sustained := in.WindowSeconds >= minSustainedSecs && in.ConsecutiveBad >= minBadWindows

	// 1. 临时限流建议：必须同时满足持续资源压力 + 业务质量恶化，且不是单纯上游故障。
	// 健康高吞吐（无资源压力或无质量恶化）和短时突发（窗口不足或连续轮次不足）一律只观察。
	if sustained && resourcePressure && qualityDegraded && !in.UpstreamUnhealthy {
		credibleBaseline := in.Completed >= minCredibleSample && in.QPS > 0
		scopeMismatch := strings.TrimSpace(in.DetectedSite) != ""
		mode := adjModeControl
		var proposed AdjustmentValue
		var benefit, risk string

		if !credibleBaseline {
			mode = adjModeAdvisory
			proposed = AdjustmentValue{Note: "缺少足够完成请求基线（需 >= 20 次完成响应且有效 QPS），不自动填写建议数值"}
			benefit = "等待有效业务基线补齐后再评估全局 per-IP 限流参数"
			risk = "无基线时估算限流数值可能导致误伤正常用户或无法缓解压力"
		} else {
			propRate, propBurst := computeProposedPerIPRate(in.CurrentRate, in.CurrentBurst, in.QPS)
			proposed = AdjustmentValue{Rate: propRate, Burst: propBurst}
			benefit = fmt.Sprintf("将全局单 IP 速率临时收敛至 %d req/s（burst %d），压制热点客户端冲击并保护实例余量", propRate, propBurst)
			risk = "全局每 IP 限流会作用于本实例托管的全部站点，热点代理出口或共享 NAT 场景可能抬升其他站点的拒绝量（429/403）"
		}
		if scopeMismatch {
			// 9E.7: 现有控制面仅支持全局 per-IP 限流，严禁把单站点异常建议直接当成单站点操作批准。
			mode = adjModeAdvisory
			risk = fmt.Sprintf("异常仅在站点 %s 检出，但当前控制面仅支持全局 per-IP 限流，会影响全部托管站点（%d 个）；必须先单独生成并重新确认全局作用域计划后才能批准",
				in.DetectedSite, max(1, len(sites)))
		}

		evBytes, _ := json.Marshal(map[string]any{
			"window_seconds":     in.WindowSeconds,
			"consecutive_bad":    in.ConsecutiveBad,
			"completed":          in.Completed,
			"qps":                round2(in.QPS),
			"p95_le_ms":          in.P95MS,
			"latency_overflow":   in.LatencyOverflow,
			"http_5xx_ratio":     in.ErrorRatio,
			"rejected_delta":     in.RejectedDelta,
			"host_cpu_ratio":     in.HostCPU,
			"host_memory_ratio":  in.HostMemory,
			"process_cpu_cores":  in.ProcessCPU,
			"credible_baseline":  credibleBaseline,
			"upstream_unhealthy": in.UpstreamUnhealthy,
		})
		rec := AdjustmentRecord{
			Kind:                  adjKindRateLimit,
			Mode:                  mode,
			Status:                "suggested",
			InstanceID:            in.InstanceID,
			ServerPID:             in.ServerPID,
			ServerStartedAt:       in.ServerStartedAt,
			ConfigGeneration:      in.ConfigGeneration,
			DetectedSite:          strings.TrimSpace(in.DetectedSite),
			TargetScope:           "global_per_ip",
			AffectedSites:         sites,
			ScopeMismatch:         scopeMismatch,
			TargetParam:           "global_per_ip_rate_limit",
			Unit:                  "req/s per IP + burst",
			CurrentValue:          AdjustmentValue{Rate: in.CurrentRate, Burst: in.CurrentBurst, OverlayActive: in.OverlayActive},
			ProposedValue:         proposed,
			PreviousOverlayActive: in.OverlayActive,
			ConfigValue:           AdjustmentValue{Rate: in.ConfigRate, Burst: in.ConfigBurst},
			DurationSeconds:       defaultAdjDurSecs,
			EvidenceWindowSeconds: in.WindowSeconds,
			EvidenceJSON:          string(evBytes),
			Benefit:               benefit,
			Risk:                  risk,
			InvalidationCondition: "实例重启、配置代次变更、审批超时（30 分钟）或原限流值被管理员改写时自动失效",
			RevokeCondition:       "观察期到期（15 分钟）、任一站点拒绝量异常激增、或持续压力解除后，经人工确认撤销并恢复继承磁盘配置",
			SourceTaskID:          in.SourceTaskID,
			SourceIncidentID:      in.SourceIncidentID,
			CreatedAt:             at,
			UpdatedAt:             at,
			ExpiresAt:             expiresAt,
		}
		rec.PlanHash = adjustmentPlanHash(rec)
		rec.AdjustmentID = "adj_" + rec.PlanHash[:12]
		out = append(out, rec)
	}

	// 2. 连接数上限建议（9E.2: 缺运行时控制入口，始终 advisory_only）。
	if sustained && resourcePressure && in.ActiveConns >= 200 {
		evBytes, _ := json.Marshal(map[string]any{
			"window_seconds":     in.WindowSeconds,
			"active_connections": in.ActiveConns,
			"rejected_delta":     in.RejectedDelta,
			"host_cpu_ratio":     in.HostCPU,
			"host_memory_ratio":  in.HostMemory,
		})
		rec := AdjustmentRecord{
			Kind:                  adjKindMaxConns,
			Mode:                  adjModeAdvisory,
			Status:                "suggested",
			InstanceID:            in.InstanceID,
			ServerPID:             in.ServerPID,
			ServerStartedAt:       in.ServerStartedAt,
			ConfigGeneration:      in.ConfigGeneration,
			DetectedSite:          strings.TrimSpace(in.DetectedSite),
			TargetScope:           "instance",
			AffectedSites:         sites,
			TargetParam:           "max_connections",
			Unit:                  "connections",
			CurrentValue:          AdjustmentValue{ActiveConns: in.ActiveConns, RejectedDelta: in.RejectedDelta},
			ProposedValue:         AdjustmentValue{Note: "数据面暂无运行时连接上限与既有连接处置控制面，仅提供观测与配置排查建议"},
			DurationSeconds:       0,
			EvidenceWindowSeconds: in.WindowSeconds,
			EvidenceJSON:          string(evBytes),
			Benefit:               "排查长连接堆积、Keep-Alive 超时与上游慢响应，避免文件描述符与内存耗尽",
			Risk:                  "直接硬切连接上限可能中断正常长连接与 WebSocket 会话，当前仅作建议不自动写入",
			InvalidationCondition: "活跃连接回落至正常水平或实例重启后失效",
			RevokeCondition:       "只读建议，未对运行中实例产生写入",
			SourceTaskID:          in.SourceTaskID,
			SourceIncidentID:      in.SourceIncidentID,
			CreatedAt:             at,
			UpdatedAt:             at,
			ExpiresAt:             expiresAt,
		}
		rec.PlanHash = adjustmentPlanHash(rec)
		rec.AdjustmentID = "adj_" + rec.PlanHash[:12]
		out = append(out, rec)
	}

	// 3. 内存持续增长建议（advisory_only，引导查看趋势曲线与缓存）。
	if in.MemoryGrowth {
		var rssMiB, heapMiB *float64
		if in.ProcessRSSBytes != nil {
			v := round2(float64(*in.ProcessRSSBytes) / (1 << 20))
			rssMiB = &v
		}
		if in.HeapInuseBytes != nil {
			v := round2(float64(*in.HeapInuseBytes) / (1 << 20))
			heapMiB = &v
		}
		evBytes, _ := json.Marshal(map[string]any{
			"memory_growth":      true,
			"process_rss_mib":    rssMiB,
			"heap_inuse_mib":     heapMiB,
			"active_connections": in.ActiveConns,
			"qps":                round2(in.QPS),
		})
		rec := AdjustmentRecord{
			Kind:                  adjKindMemGrowth,
			Mode:                  adjModeAdvisory,
			Status:                "suggested",
			InstanceID:            in.InstanceID,
			ServerPID:             in.ServerPID,
			ServerStartedAt:       in.ServerStartedAt,
			ConfigGeneration:      in.ConfigGeneration,
			TargetScope:           "instance",
			AffectedSites:         sites,
			TargetParam:           "memory_growth",
			Unit:                  "MiB",
			CurrentValue:          AdjustmentValue{ProcessRSSMiB: rssMiB, HeapInuseMiB: heapMiB, ActiveConns: in.ActiveConns},
			ProposedValue:         AdjustmentValue{Note: "前往「监控中心」查看内存/GC 曲线，并在「缓存区」核查缓存容量与热点长连接"},
			EvidenceWindowSeconds: in.WindowSeconds,
			EvidenceJSON:          string(evBytes),
			Benefit:               "及早定位缓存膨胀、长连接积压或内存泄漏，降低 OOM 风险",
			Risk:                  "不自动清理缓存或重启服务，避免影响业务连续性",
			InvalidationCondition: "多轮 GC 后 RSS 与堆占用趋于平稳或实例重启后失效",
			RevokeCondition:       "只读建议，未对运行中实例产生写入",
			SourceTaskID:          in.SourceTaskID,
			SourceIncidentID:      in.SourceIncidentID,
			CreatedAt:             at,
			UpdatedAt:             at,
			ExpiresAt:             expiresAt,
		}
		rec.PlanHash = adjustmentPlanHash(rec)
		rec.AdjustmentID = "adj_" + rec.PlanHash[:12]
		out = append(out, rec)
	}

	// 4. 磁盘空间不足建议（advisory_only，严禁自动删除文件）。
	if in.DiskLow {
		role := strings.TrimSpace(in.DiskRole)
		if role == "" {
			role = "logs+state"
		}
		var availMiB, dropMiBPS *float64
		if in.DiskAvailBytes != nil {
			v := round2(float64(*in.DiskAvailBytes) / (1 << 20))
			availMiB = &v
		}
		if in.DiskDropBPS != nil && *in.DiskDropBPS > 0 {
			v := round2(*in.DiskDropBPS / (1 << 20))
			dropMiBPS = &v
		}
		evBytes, _ := json.Marshal(map[string]any{
			"disk_low":          true,
			"disk_role":         role,
			"disk_avail_mib":    availMiB,
			"disk_drop_mib_sec": dropMiBPS,
		})
		rec := AdjustmentRecord{
			Kind:                  adjKindDiskLow,
			Mode:                  adjModeAdvisory,
			Status:                "suggested",
			InstanceID:            in.InstanceID,
			ServerPID:             in.ServerPID,
			ServerStartedAt:       in.ServerStartedAt,
			ConfigGeneration:      in.ConfigGeneration,
			TargetScope:           "volume:" + role,
			AffectedSites:         sites,
			TargetParam:           "disk_space",
			Unit:                  "MiB",
			CurrentValue:          AdjustmentValue{DiskRole: role, DiskAvailMiB: availMiB, DiskDropMiBPS: dropMiBPS},
			ProposedValue:         AdjustmentValue{Note: "前往「日志」或「缓存区」人工归档/清理旧文件，Agent 绝不自动删除磁盘文件"},
			EvidenceWindowSeconds: in.WindowSeconds,
			EvidenceJSON:          string(evBytes),
			Benefit:               "防止磁盘写满导致访问日志与状态库写入失败",
			Risk:                  "仅定位受影响卷和入口，不执行自动删文件以免误删审计或业务数据",
			InvalidationCondition: "对应卷可用空间恢复至安全阈值以上后失效",
			RevokeCondition:       "只读建议，未对磁盘或运行中实例产生写入",
			SourceTaskID:          in.SourceTaskID,
			SourceIncidentID:      in.SourceIncidentID,
			CreatedAt:             at,
			UpdatedAt:             at,
			ExpiresAt:             expiresAt,
		}
		rec.PlanHash = adjustmentPlanHash(rec)
		rec.AdjustmentID = "adj_" + rec.PlanHash[:12]
		out = append(out, rec)
	}

	return out
}

func computeProposedPerIPRate(currentRate, currentBurst int, observedQPS float64) (int, int) {
	if currentRate > 0 {
		nextRate := max(1, int(math.Round(float64(currentRate)*0.7)))
		if nextRate >= currentRate && currentRate > 1 {
			nextRate = currentRate - 1
		}
		baseBurst := currentBurst
		if baseBurst <= 0 {
			baseBurst = nextRate * 2
		}
		nextBurst := max(nextRate, int(math.Round(float64(baseBurst)*0.75)))
		return clampInt(nextRate, 1, 100000), clampInt(nextBurst, 1, 100000)
	}
	// 原先不限流：按观测吞吐保守估算每 IP 速率，避免激进一刀切。
	est := int(math.Round(observedQPS * 0.5))
	est = clampInt(est, 10, 5000)
	burst := clampInt(est*2, est, 10000)
	return est, burst
}

func adjustmentPlanHash(r AdjustmentRecord) string {
	cur, _ := json.Marshal(r.CurrentValue)
	prop, _ := json.Marshal(r.ProposedValue)
	sites, _ := json.Marshal(r.AffectedSites)
	raw, _ := json.Marshal(struct {
		Kind          string `json:"kind"`
		Mode          string `json:"mode"`
		InstanceID    string `json:"instance_id"`
		PID           int    `json:"server_pid"`
		StartedAt     string `json:"server_started_at"`
		ConfigGen     uint64 `json:"config_generation"`
		DetectedSite  string `json:"detected_site"`
		TargetScope   string `json:"target_scope"`
		AffectedSites string `json:"affected_sites"`
		ScopeMismatch bool   `json:"scope_mismatch"`
		TargetParam   string `json:"target_param"`
		Current       string `json:"current"`
		Proposed      string `json:"proposed"`
		Duration      int    `json:"duration"`
		TaskID        string `json:"source_task_id"`
	}{
		Kind:          r.Kind,
		Mode:          r.Mode,
		InstanceID:    r.InstanceID,
		PID:           r.ServerPID,
		StartedAt:     r.ServerStartedAt,
		ConfigGen:     r.ConfigGeneration,
		DetectedSite:  r.DetectedSite,
		TargetScope:   r.TargetScope,
		AffectedSites: string(sites),
		ScopeMismatch: r.ScopeMismatch,
		TargetParam:   r.TargetParam,
		Current:       string(cur),
		Proposed:      string(prop),
		Duration:      r.DurationSeconds,
		TaskID:        r.SourceTaskID,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SaveAdjustmentSuggestion 将一条优化建议写入 agent_adjustment；若同目标已有活动或未过期建议则跳过。
func (s *Store) SaveAdjustmentSuggestion(rec AdjustmentRecord, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if rec.PlanHash == "" {
		rec.PlanHash = adjustmentPlanHash(rec)
	}
	if rec.AdjustmentID == "" {
		rec.AdjustmentID = "adj_" + rec.PlanHash[:12]
	}
	at := now.UTC().Format(time.RFC3339)
	if rec.CreatedAt == "" {
		rec.CreatedAt = at
	}
	rec.UpdatedAt = at

	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// 先取得写锁并清理过期建议，进行中的操作仍保留给核对流程。
	if _, err := tx.Exec("UPDATE agent_adjustment SET status='expired',updated_at=? WHERE status='suggested' AND julianday(expires_at)<=julianday(?)", at, at); err != nil {
		return false, err
	}
	var existing int
	if err := tx.QueryRow(`
SELECT COUNT(*) FROM agent_adjustment
WHERE kind = ? AND target_scope = ? AND detected_site = ? AND instance_id = ?
  AND status IN ('suggested', 'executing', 'active', 'expired_pending_revoke', 'revoking')`,
		rec.Kind, rec.TargetScope, rec.DetectedSite, rec.InstanceID).Scan(&existing); err != nil {
		return false, err
	}
	if existing > 0 {
		return false, tx.Commit()
	}
	// 内容相同的过期计划也必须保留原始审计和操作编号。
	var expired bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM agent_adjustment WHERE adjustment_id=? AND status='expired')", rec.AdjustmentID).Scan(&expired); err != nil {
		return false, err
	}
	if expired {
		rec.AdjustmentID += fmt.Sprintf("_%d", now.UnixNano())
	}

	sitesRaw, _ := json.Marshal(nonNilStrings(rec.AffectedSites))
	curRaw, _ := json.Marshal(rec.CurrentValue)
	propRaw, _ := json.Marshal(rec.ProposedValue)
	appRaw, _ := json.Marshal(rec.AppliedValue)
	cfgRaw, _ := json.Marshal(rec.ConfigValue)
	sm := 0
	if rec.ScopeMismatch {
		sm = 1
	}
	prevOv := 0
	if rec.PreviousOverlayActive {
		prevOv = 1
	}
	res, err := tx.Exec(`
INSERT INTO agent_adjustment (
  adjustment_id, kind, mode, status, instance_id, server_pid, server_started_at, config_generation,
  detected_site, target_scope, affected_sites_json, scope_mismatch, target_param, unit,
  current_value_json, proposed_value_json, applied_value_json, previous_overlay_active, config_value_json,
  duration_seconds, evidence_window_seconds, evidence_json, benefit, risk, invalidation_condition, revoke_condition,
  source_task_id, source_incident_id, owner_token, apply_operation_id, revoke_operation_id, plan_hash,
  created_at, updated_at, expires_at, applied_at, observe_until, revoked_at, review_reason, note
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(adjustment_id) DO NOTHING`,
		rec.AdjustmentID, rec.Kind, rec.Mode, rec.Status, rec.InstanceID, rec.ServerPID, rec.ServerStartedAt, rec.ConfigGeneration,
		rec.DetectedSite, rec.TargetScope, string(sitesRaw), sm, rec.TargetParam, rec.Unit,
		string(curRaw), string(propRaw), string(appRaw), prevOv, string(cfgRaw),
		rec.DurationSeconds, rec.EvidenceWindowSeconds, rec.EvidenceJSON, rec.Benefit, rec.Risk, rec.InvalidationCondition, rec.RevokeCondition,
		rec.SourceTaskID, rec.SourceIncidentID, rec.OwnerToken, rec.ApplyOperationID, rec.RevokeOperationID, rec.PlanHash,
		rec.CreatedAt, rec.UpdatedAt, rec.ExpiresAt, rec.AppliedAt, rec.ObserveUntil, rec.RevokedAt, rec.ReviewReason, rec.Note)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, tx.Commit()
	}
	if err := appendAudit(tx, at, rec.SourceTaskID, "adjustment_suggested", map[string]any{
		"adjustment_id":  rec.AdjustmentID,
		"kind":           rec.Kind,
		"mode":           rec.Mode,
		"target_scope":   rec.TargetScope,
		"detected_site":  rec.DetectedSite,
		"scope_mismatch": rec.ScopeMismatch,
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ReconcileAdjustmentsOnStartup 在 Agent 启动时先读运行态再决定每条未终态调节的归宿（9E.6）。
// 跨 Server 重启绝不重放旧计划；reload 后核对覆盖是否保留；管理员改值后转人工且保留新值。
func (s *Store) ReconcileAdjustmentsOnStartup(live *LiveControlSnapshot, now time.Time) ([]AdjustmentReconcileResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	at := now.UTC().Format(time.RFC3339)

	rows, err := s.db.Query(`
SELECT adjustment_id, kind, status, server_pid, server_started_at, config_generation,
       current_value_json, proposed_value_json, applied_value_json, previous_overlay_active,
       owner_token, observe_until, source_task_id
FROM agent_adjustment
WHERE status IN ('executing', 'active', 'revoking', 'expired_pending_revoke')
ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	type openRow struct {
		id, kind, status, startedAt, owner, observeUntil, taskID string
		pid                                                      int
		configGen                                                uint64
		cur, prop, app                                           AdjustmentValue
		prevOverlay                                              bool
	}
	var list []openRow
	for rows.Next() {
		var r openRow
		var curRaw, propRaw, appRaw string
		var prevOv int
		if err := rows.Scan(&r.id, &r.kind, &r.status, &r.pid, &r.startedAt, &r.configGen,
			&curRaw, &propRaw, &appRaw, &prevOv, &r.owner, &r.observeUntil, &r.taskID); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(curRaw), &r.cur)
		_ = json.Unmarshal([]byte(propRaw), &r.prop)
		_ = json.Unmarshal([]byte(appRaw), &r.app)
		r.prevOverlay = prevOv != 0
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var results []AdjustmentReconcileResult
	for _, r := range list {
		nextStatus := r.status
		reason := ""
		updateConfigGen := false

		if live == nil {
			switch r.status {
			case "executing", "revoking":
				nextStatus = "review"
				reason = "state_unknown_runtime_unreachable"
			case "active":
				if isObserveExpired(r.observeUntil, now) {
					nextStatus = "expired_pending_revoke"
					reason = "observation_expired_pending_manual_revoke"
				}
			}
		} else if (r.pid > 0 && live.PID > 0 && live.PID != r.pid) || (r.startedAt != "" && live.StartedAt != "" && live.StartedAt != r.startedAt) {
			// 9E.6: 跨 Server 重启不得重放旧计划，直接标记 superseded。
			nextStatus = "superseded"
			reason = "server_restarted_old_plan_not_replayed"
		} else if r.kind == adjKindRateLimit {
			switch r.status {
			case "executing":
				if live.OverlayActive && live.Rate == r.prop.Rate && live.Burst == r.prop.Burst && (r.owner == "" || live.Owner == r.owner) {
					nextStatus = "active"
					reason = "verified_effective_after_restart"
				} else if live.Rate == r.cur.Rate && live.Burst == r.cur.Burst && live.OverlayActive == r.prevOverlay {
					nextStatus = "review"
					reason = "not_written_before_interrupt"
				} else {
					nextStatus = "review"
					reason = "state_uncertain_or_admin_modified"
				}
			case "active", "expired_pending_revoke":
				target := r.app
				if target.Rate == 0 {
					target = r.prop
				}
				if !live.OverlayActive || live.Rate != target.Rate || live.Burst != target.Burst || (r.owner != "" && live.Owner != r.owner) {
					nextStatus = "review"
					reason = "admin_modified_value_or_overlay_cleared"
				} else {
					if live.ConfigGeneration != r.configGen {
						updateConfigGen = true
						reason = "overlay_verified_across_reload"
					}
					if r.status == "active" && isObserveExpired(r.observeUntil, now) {
						nextStatus = "expired_pending_revoke"
						if reason == "" {
							reason = "observation_expired_pending_manual_revoke"
						}
					}
				}
			case "revoking":
				restored := (!r.prevOverlay && !live.OverlayActive) ||
					(r.prevOverlay && live.OverlayActive && live.Rate == r.cur.Rate && live.Burst == r.cur.Burst)
				if restored {
					nextStatus = "revoked"
					reason = "revoke_verified_after_restart"
				} else {
					nextStatus = "review"
					reason = "revoke_unconfirmed_manual_check_required"
				}
			}
		}

		if nextStatus == r.status && !updateConfigGen {
			continue
		}
		tx, err := s.db.Begin()
		if err != nil {
			return results, err
		}
		revokedAt := ""
		if nextStatus == "revoked" {
			revokedAt = at
		}
		newGen := r.configGen
		if updateConfigGen && live != nil {
			newGen = live.ConfigGeneration
		}
		res, err := tx.Exec(`
UPDATE agent_adjustment
SET status = ?, config_generation = ?, updated_at = ?, review_reason = CASE WHEN ? <> '' THEN ? ELSE review_reason END,
    revoked_at = CASE WHEN ? <> '' THEN ? ELSE revoked_at END
WHERE adjustment_id = ? AND status = ?`,
			nextStatus, newGen, at, reason, reason, revokedAt, revokedAt, r.id, r.status)
		if err != nil {
			_ = tx.Rollback()
			return results, err
		}
		if n, rerr := res.RowsAffected(); rerr != nil || n == 0 {
			_ = tx.Rollback()
			continue
		}
		if err := appendAudit(tx, at, r.taskID, "adjustment_reconcile", map[string]any{
			"adjustment_id": r.id,
			"from_status":   r.status,
			"to_status":     nextStatus,
			"reason":        reason,
		}); err != nil {
			_ = tx.Rollback()
			return results, err
		}
		if err := tx.Commit(); err != nil {
			return results, err
		}
		results = append(results, AdjustmentReconcileResult{
			AdjustmentID: r.id,
			FromStatus:   r.status,
			ToStatus:     nextStatus,
			Reason:       reason,
		})
	}
	return results, nil
}

func (s *Store) reconcileAdjustmentsFromRuntime(ctx context.Context, cfg Config) {
	live := fetchLiveControlFromRuntime(ctx, cfg.RuntimeURL)
	if _, err := s.ReconcileAdjustmentsOnStartup(live, time.Now().UTC()); err != nil {
		_ = s.Audit("adjustment_reconcile_failed", `{"reason":"startup_check_failed"}`, time.Now())
	}
}

type adjustmentRuntime struct {
	Server struct {
		PID              int     `json:"pid"`
		StartedAt        string  `json:"started_at"`
		ConfigGeneration *uint64 `json:"config_generation"`
	} `json:"server"`
	Safe *struct {
		GlobalRate    *int   `json:"global_rate"`
		GlobalBurst   *int   `json:"global_burst"`
		OverlayActive *bool  `json:"overlay_active"`
		ConfigRate    int    `json:"config_rate"`
		ConfigBurst   int    `json:"config_burst"`
		Owner         string `json:"owner"`
	} `json:"safe"`
}

func (r adjustmentRuntime) complete() bool {
	return r.Server.PID > 0 && r.Server.StartedAt != "" && r.Server.ConfigGeneration != nil &&
		r.Safe != nil && r.Safe.GlobalRate != nil && r.Safe.GlobalBurst != nil && r.Safe.OverlayActive != nil
}

func fetchLiveControlFromRuntime(ctx context.Context, runtimeURL string) *LiveControlSnapshot {
	if strings.TrimSpace(runtimeURL) == "" {
		return nil
	}
	raw, err := fetchRuntime(ctx, runtimeURL)
	if err != nil {
		return nil
	}
	var snap adjustmentRuntime
	if err := json.Unmarshal(raw, &snap); err != nil || !snap.complete() {
		return nil
	}
	return &LiveControlSnapshot{
		PID: snap.Server.PID, StartedAt: snap.Server.StartedAt, ConfigGeneration: *snap.Server.ConfigGeneration,
		Rate: *snap.Safe.GlobalRate, Burst: *snap.Safe.GlobalBurst, OverlayActive: *snap.Safe.OverlayActive,
		ConfigRate: snap.Safe.ConfigRate, ConfigBurst: snap.Safe.ConfigBurst, Owner: snap.Safe.Owner,
	}
}

// generateAdjustmentsForTask 在诊断保存过载/内存/磁盘任务后尝试生成对应优化建议。
func (s *Store) generateAdjustmentsForTask(task openTask, d Diagnosis, now time.Time, ttl time.Duration) {
	switch d.Classification {
	case "overload_sustained", "memory_growth", "disk_low":
	default:
		return
	}
	var doc struct {
		Runtime struct {
			adjustmentRuntime
			Connections struct {
				Active int64 `json:"active"`
			} `json:"connections"`
			Go struct {
				Heap uint64 `json:"heap_inuse_bytes"`
			} `json:"go_runtime"`
			Sites *struct {
				Sites []struct {
					SiteKey string `json:"site_key"`
				} `json:"sites"`
			} `json:"sites"`
			Upstream *struct {
				Upstreams []struct {
					Health  string `json:"health"`
					Drained bool   `json:"drained"`
				} `json:"upstreams"`
			} `json:"upstream"`
		} `json:"runtime"`
		Overload           *OverloadEvidence `json:"overload"`
		MonitorObservation *struct {
			Overload *OverloadEvidence `json:"overload"`
			Process  struct {
				MemoryBytes *uint64 `json:"memory_bytes"`
			} `json:"process"`
		} `json:"monitor_observation"`
	}
	_ = json.Unmarshal([]byte(task.context), &doc)
	var obsEv struct {
		Overload *OverloadEvidence `json:"overload"`
		Process  struct {
			MemoryBytes *uint64 `json:"memory_bytes"`
		} `json:"process"`
	}
	_ = json.Unmarshal([]byte(task.observation), &obsEv)
	ov := doc.Overload
	if ov == nil && doc.MonitorObservation != nil {
		ov = doc.MonitorObservation.Overload
	}
	if ov == nil {
		ov = obsEv.Overload
	}

	if task.startedAt != "" && doc.Runtime.Server.StartedAt != "" && task.startedAt != doc.Runtime.Server.StartedAt {
		return
	}
	in := AdjustmentEvalInput{
		ServerPID:        doc.Runtime.Server.PID,
		ServerStartedAt:  doc.Runtime.Server.StartedAt,
		ActiveConns:      doc.Runtime.Connections.Active,
		SourceTaskID:     task.taskID,
		SourceIncidentID: task.incidentID,
		ApprovalTTL:      ttl,
		MemoryGrowth:     d.Classification == "memory_growth",
		DiskLow:          d.Classification == "disk_low",
	}
	if doc.MonitorObservation != nil && doc.MonitorObservation.Process.MemoryBytes != nil && *doc.MonitorObservation.Process.MemoryBytes > 0 {
		v := *doc.MonitorObservation.Process.MemoryBytes
		in.ProcessRSSBytes = &v
	} else if obsEv.Process.MemoryBytes != nil && *obsEv.Process.MemoryBytes > 0 {
		v := *obsEv.Process.MemoryBytes
		in.ProcessRSSBytes = &v
	}
	if started, err := time.Parse(time.RFC3339Nano, in.ServerStartedAt); in.ServerPID > 0 && err == nil {
		in.InstanceID = fmt.Sprintf("%d@%s", in.ServerPID, started.UTC().Format(time.RFC3339Nano))
	}
	if doc.Runtime.Go.Heap > 0 {
		h := doc.Runtime.Go.Heap
		in.HeapInuseBytes = &h
	}
	if doc.Runtime.complete() {
		in.ConfigGeneration = *doc.Runtime.Server.ConfigGeneration
		in.CurrentRate = *doc.Runtime.Safe.GlobalRate
		in.CurrentBurst = *doc.Runtime.Safe.GlobalBurst
		in.OverlayActive = *doc.Runtime.Safe.OverlayActive
		in.ConfigRate = doc.Runtime.Safe.ConfigRate
		in.ConfigBurst = doc.Runtime.Safe.ConfigBurst
	}
	if doc.Runtime.Sites != nil {
		for _, st := range doc.Runtime.Sites.Sites {
			if k := strings.TrimSpace(st.SiteKey); k != "" {
				in.AffectedSites = append(in.AffectedSites, k)
			}
		}
	}
	if doc.Runtime.Upstream != nil {
		for _, u := range doc.Runtime.Upstream.Upstreams {
			if u.Drained {
				continue
			}
			if u.Health == "unhealthy" {
				in.UpstreamUnhealthy = true
				break
			}
		}
	}
	if ov != nil {
		in.WindowSeconds = ov.WindowSeconds
		if ov.PressureStreak >= minBadWindows {
			in.ConsecutiveBad = ov.PressureStreak
		} else if in.WindowSeconds >= minSustainedSecs {
			in.ConsecutiveBad = minBadWindows
		}
		// Monitor 确认高负载（default 5s*3=15s）后即发出 EventHighLoad，若确认窗口已达连续 3 轮，
		// 将持续窗折算到不低于最小确认门槛，避免默认 5s 周期下永远无法产出限流/连接数建议。
		if d.Classification == "overload_sustained" && in.ConsecutiveBad >= minBadWindows && in.WindowSeconds > 0 && in.WindowSeconds < minSustainedSecs {
			in.WindowSeconds = minSustainedSecs
		}
		if ov.QPS != nil {
			in.QPS = *ov.QPS
			if in.WindowSeconds > 0 {
				in.Completed = uint64(math.Round(*ov.QPS * in.WindowSeconds))
			}
		}
		in.P95MS = ov.P95MS
		in.LatencyOverflow = ov.LatencyOverflow
		if ov.ErrorRatio != nil {
			in.ErrorRatio = *ov.ErrorRatio
		}
		in.HostCPU = ov.HostCPU
		in.HostMemory = ov.HostMemory
		in.ProcessCPU = ov.ProcessCPU
		in.MemoryGrowth = in.MemoryGrowth || ov.MemoryGrowth
		in.DiskLow = in.DiskLow || ov.DiskLow
		in.DiskRole = ov.DiskRole
		in.DiskAvailBytes = ov.DiskAvailBytes
		in.DiskDropBPS = ov.DiskDropBPS
	}

	for _, rec := range EvaluateAdjustmentRecommendations(in, now) {
		if rec.Mode == adjModeControl && (in.InstanceID == "" || !doc.Runtime.complete()) {
			continue
		}
		_, _ = s.SaveAdjustmentSuggestion(rec, now)
	}
}

func isObserveExpired(observeUntil string, now time.Time) bool {
	if strings.TrimSpace(observeUntil) == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, observeUntil)
	if err != nil {
		return false
	}
	return !now.Before(t)
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

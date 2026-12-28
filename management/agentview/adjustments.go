package agentview

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// AdjustmentValue 与 agent/adjustment.go 对齐的参数值结构。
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

// AdjustmentItem 是优化建议与人工调节的只读视图。
type AdjustmentItem struct {
	AdjustmentID          string          `json:"adjustment_id"`
	Kind                  string          `json:"kind"`
	Mode                  string          `json:"mode"` // controllable | advisory_only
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
	Evidence              map[string]any  `json:"evidence,omitempty"`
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
	RemainingObserveSecs  int64           `json:"remaining_observe_seconds,omitempty"`
	Expired               bool            `json:"expired,omitempty"`
}

// AdjustmentPolicyView 描述当前手动调节授权状态与配置来源（默认只读）。
type AdjustmentPolicyView struct {
	AllowManualAdjustment bool   `json:"allow_manual_adjustment"`
	ConfigSource          string `json:"config_source"` // default | file | env | file+env
	ConfigPath            string `json:"config_path,omitempty"`
	MaintenanceActive     bool   `json:"maintenance_active"`
}

// EffectWindowSummary 是调节前/后单个同口径窗口的统计结果。
type EffectWindowSummary struct {
	Since         string   `json:"since"`
	Until         string   `json:"until"`
	Samples       int      `json:"samples"`
	Gaps          int      `json:"gaps"`
	CoverageRatio float64  `json:"coverage_ratio"`
	Completed     uint64   `json:"completed_responses"`
	QPSMean       *float64 `json:"qps_mean,omitempty"`
	RejectedTotal uint64   `json:"rejected_total"`
	P95MS         *float64 `json:"p95_le_ms,omitempty"`
	ErrorRatio    *float64 `json:"http_5xx_ratio,omitempty"`
	HostCPUMean   *float64 `json:"host_cpu_mean,omitempty"`
	HostMemMean   *float64 `json:"host_mem_mean,omitempty"`
	ProcCPUMean   *float64 `json:"proc_cpu_mean,omitempty"`
}

// SiteEffectComparison 展示 9E.7 观察期内单个站点的前后变化。
type SiteEffectComparison struct {
	SiteKey             string              `json:"site_key"`
	Before              EffectWindowSummary `json:"before"`
	After               EffectWindowSummary `json:"after"`
	CompletedDeltaRatio *float64            `json:"completed_delta_ratio,omitempty"`
	P95DeltaMS          *float64            `json:"p95_delta_ms,omitempty"`
	ErrorDeltaPoints    *float64            `json:"error_delta_points,omitempty"`
	RejectedDeltaDiff   int64               `json:"rejected_delta_diff"`
	Regressed           bool                `json:"regressed"`
	RegressionReason    string              `json:"regression_reason,omitempty"`
}

// AdjustmentEffectComparison 是 9E.4/9E.7 的同实例前后效果对照。
type AdjustmentEffectComparison struct {
	Available          bool                   `json:"available"`
	Comparable         bool                   `json:"comparable"`
	IncomparableReason string                 `json:"incomparable_reason,omitempty"`
	Verdict            string                 `json:"verdict"` // improved | tradeoff_warning | site_regression | inconclusive | pending
	Summary            string                 `json:"summary"`
	WindowSeconds      int64                  `json:"window_seconds"`
	InstanceID         string                 `json:"instance_id,omitempty"`
	Before             EffectWindowSummary    `json:"before"`
	After              EffectWindowSummary    `json:"after"`
	TrafficDeltaRatio  *float64               `json:"traffic_delta_ratio,omitempty"`
	P95DeltaMS         *float64               `json:"p95_delta_ms,omitempty"`
	ErrorDeltaPoints   *float64               `json:"error_delta_points,omitempty"`
	CPUDeltaPoints     *float64               `json:"cpu_delta_points,omitempty"`
	RejectedDeltaDiff  int64                  `json:"rejected_delta_diff"`
	RegressedSites     []string               `json:"regressed_sites,omitempty"`
	SiteComparisons    []SiteEffectComparison `json:"site_comparisons,omitempty"`
	ConcurrentChanges  []string               `json:"concurrent_changes,omitempty"`
}

// EnsureAdjustmentTable 确保 agent_adjustment 表存在（供 CLI 与视图复用）。
func EnsureAdjustmentTable(db *sql.DB) error {
	_, err := db.Exec(`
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

func resolveAgentConfigPath(configPath string) string {
	p := strings.TrimSpace(configPath)
	if p == "" {
		return "agent.json"
	}
	return p
}

// ReadAdjustmentPolicy 读取手动调节授权开关与维护状态（默认只读 allow=false）。
func ReadAdjustmentPolicy(configPath string) (AdjustmentPolicyView, error) {
	path := resolveAgentConfigPath(configPath)
	out := AdjustmentPolicyView{
		ConfigSource: "default",
		ConfigPath:   path,
	}
	hasEnv := false
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_ALLOW_MANUAL_ADJUSTMENT"))); v != "" {
		hasEnv = true
		out.AllowManualAdjustment = v == "1" || v == "true"
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MAINTENANCE"))); v == "1" || v == "true" {
		out.MaintenanceActive = true
	}
	hasFile := false
	if path != "" {
		raw, err := os.ReadFile(path)
		if err == nil {
			var doc struct {
				AllowManualAdjustment *bool `json:"allow_manual_adjustment"`
				MaintenanceActive     *bool `json:"maintenance_active"`
				EmergencyPaused       *bool `json:"emergency_paused"`
			}
			if jerr := json.Unmarshal(raw, &doc); jerr != nil {
				return out, jerr
			}
			if doc.AllowManualAdjustment != nil {
				hasFile = true
				out.AllowManualAdjustment = *doc.AllowManualAdjustment
			}
			if doc.MaintenanceActive != nil && *doc.MaintenanceActive {
				out.MaintenanceActive = true
			}
			if doc.EmergencyPaused != nil && *doc.EmergencyPaused {
				out.MaintenanceActive = true
			}
		} else if !os.IsNotExist(err) {
			return out, err
		}
	}
	switch {
	case hasFile && hasEnv:
		out.ConfigSource = "file+env"
	case hasFile:
		out.ConfigSource = "file"
	case hasEnv:
		out.ConfigSource = "env"
	}
	return out, nil
}

// SaveAdjustmentPolicy 原子更新 agent.json 中的 allow_manual_adjustment，不改写其他字段。
func SaveAdjustmentPolicy(configPath string, allow bool) (AdjustmentPolicyView, error) {
	path := resolveAgentConfigPath(configPath)
	if path == "" {
		return AdjustmentPolicyView{}, errors.New("agent config path is empty")
	}
	doc := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if jerr := json.Unmarshal(raw, &doc); jerr != nil {
			return AdjustmentPolicyView{}, fmt.Errorf("parse agent config: %w", jerr)
		}
	} else if !os.IsNotExist(err) {
		return AdjustmentPolicyView{}, err
	}
	doc["allow_manual_adjustment"] = allow
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return AdjustmentPolicyView{}, err
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return AdjustmentPolicyView{}, err
	}
	encoded = append(encoded, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return AdjustmentPolicyView{}, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return AdjustmentPolicyView{}, err
	}
	return ReadAdjustmentPolicy(path)
}

// ComputeAdjustmentPlanHash 与 agent/adjustment.go 保持完全一致的哈希规范。
func ComputeAdjustmentPlanHash(r AdjustmentItem) string {
	cur, _ := json.Marshal(r.CurrentValue)
	prop, _ := json.Marshal(r.ProposedValue)
	sitesSlice := r.AffectedSites
	if sitesSlice == nil {
		sitesSlice = []string{}
	}
	sites, _ := json.Marshal(sitesSlice)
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

// ListAdjustments 只读列出 agent_adjustment 记录。
func ListAdjustments(dir, status string, limit int) ([]AdjustmentItem, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		return nil, ErrFilter
	}
	query := adjustmentSelectColumns + " FROM agent_adjustment"
	var args []any
	if st := strings.TrimSpace(status); st != "" {
		query += " WHERE status = ?"
		args = append(args, st)
	}
	query += " ORDER BY updated_at DESC, created_at DESC LIMIT ?"
	return queryAdjustments(dir, query, append(args, limit)...)
}

// ActiveAdjustments 用于维护复核、紧急暂停和目标互斥，不能套用历史列表的分页限制。
func ActiveAdjustments(dir string) ([]AdjustmentItem, error) {
	return queryAdjustments(dir, adjustmentSelectColumns+` FROM agent_adjustment
 WHERE status IN ('active','expired_pending_revoke','executing','revoking')
 ORDER BY updated_at DESC, created_at DESC`)
}

func queryAdjustments(dir, query string, args ...any) ([]AdjustmentItem, error) {
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return []AdjustmentItem{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var exists int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_adjustment'").Scan(&exists); err != nil || exists == 0 {
		return []AdjustmentItem{}, err
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now().UTC()
	out := []AdjustmentItem{}
	for rows.Next() {
		item, err := scanAdjustmentRow(rows, now)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetAdjustment 只读获取单条优化建议或调节详情。
func GetAdjustment(dir, id string) (AdjustmentItem, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return AdjustmentItem{}, ErrNotFound
	}
	db, err := openReadOnly(dir)
	if os.IsNotExist(err) {
		return AdjustmentItem{}, ErrNotFound
	}
	if err != nil {
		return AdjustmentItem{}, err
	}
	defer db.Close()

	var exists int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_adjustment'`).Scan(&exists); err != nil || exists == 0 {
		return AdjustmentItem{}, ErrNotFound
	}

	row := db.QueryRow(adjustmentSelectColumns+` FROM agent_adjustment WHERE adjustment_id = ?`, id)
	item, err := scanAdjustmentRow(row, time.Now().UTC())
	if errors.Is(err, sql.ErrNoRows) {
		return AdjustmentItem{}, ErrNotFound
	}
	return item, err
}

const adjustmentSelectColumns = `
SELECT adjustment_id, kind, mode, status, instance_id, server_pid, server_started_at, config_generation,
       detected_site, target_scope, affected_sites_json, scope_mismatch, target_param, unit,
       current_value_json, proposed_value_json, applied_value_json, previous_overlay_active, config_value_json,
       duration_seconds, evidence_window_seconds, evidence_json, benefit, risk, invalidation_condition, revoke_condition,
       source_task_id, source_incident_id, owner_token, apply_operation_id, revoke_operation_id, plan_hash,
       created_at, updated_at, expires_at, applied_at, observe_until, revoked_at, review_reason, note`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAdjustmentRow(sc rowScanner, now time.Time) (AdjustmentItem, error) {
	var item AdjustmentItem
	var sitesRaw, curRaw, propRaw, appRaw, cfgRaw, evRaw string
	var sm, prevOv int
	if err := sc.Scan(
		&item.AdjustmentID, &item.Kind, &item.Mode, &item.Status, &item.InstanceID, &item.ServerPID, &item.ServerStartedAt, &item.ConfigGeneration,
		&item.DetectedSite, &item.TargetScope, &sitesRaw, &sm, &item.TargetParam, &item.Unit,
		&curRaw, &propRaw, &appRaw, &prevOv, &cfgRaw,
		&item.DurationSeconds, &item.EvidenceWindowSeconds, &evRaw, &item.Benefit, &item.Risk, &item.InvalidationCondition, &item.RevokeCondition,
		&item.SourceTaskID, &item.SourceIncidentID, &item.OwnerToken, &item.ApplyOperationID, &item.RevokeOperationID, &item.PlanHash,
		&item.CreatedAt, &item.UpdatedAt, &item.ExpiresAt, &item.AppliedAt, &item.ObserveUntil, &item.RevokedAt, &item.ReviewReason, &item.Note,
	); err != nil {
		return AdjustmentItem{}, err
	}
	item.ScopeMismatch = sm != 0
	item.PreviousOverlayActive = prevOv != 0
	_ = json.Unmarshal([]byte(sitesRaw), &item.AffectedSites)
	if item.AffectedSites == nil {
		item.AffectedSites = []string{}
	}
	_ = json.Unmarshal([]byte(curRaw), &item.CurrentValue)
	_ = json.Unmarshal([]byte(propRaw), &item.ProposedValue)
	_ = json.Unmarshal([]byte(appRaw), &item.AppliedValue)
	_ = json.Unmarshal([]byte(cfgRaw), &item.ConfigValue)
	if strings.TrimSpace(evRaw) != "" && evRaw != "{}" {
		_ = json.Unmarshal([]byte(evRaw), &item.Evidence)
	}
	if item.Status == "suggested" && item.ExpiresAt != "" {
		if exp, err := time.Parse(time.RFC3339, item.ExpiresAt); err == nil && !now.Before(exp) {
			item.Expired = true
		}
	}
	if (item.Status == "active" || item.Status == "expired_pending_revoke") && item.ObserveUntil != "" {
		if obs, err := time.Parse(time.RFC3339, item.ObserveUntil); err == nil {
			rem := int64(obs.Sub(now).Seconds())
			if rem < 0 {
				rem = 0
			}
			item.RemainingObserveSecs = rem
		}
	}
	return item, nil
}

// EvaluateEffectComparison 按 9E.4 与 9E.7 规则对比同实例调节前后的实例及逐站点业务效果。
func EvaluateEffectComparison(dir string, adj AdjustmentItem, now time.Time) AdjustmentEffectComparison {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := AdjustmentEffectComparison{
		Verdict:    "pending",
		InstanceID: adj.InstanceID,
		Summary:    "尚未应用该调整，暂无前后效果对照",
	}
	if strings.TrimSpace(adj.AppliedAt) == "" {
		return out
	}
	appliedAt, err := time.Parse(time.RFC3339, adj.AppliedAt)
	if err != nil {
		out.Verdict = "inconclusive"
		out.IncomparableReason = "applied_at_invalid"
		out.Summary = "暂时无法判断：应用时间格式无效"
		return out
	}
	endAt := now
	if adj.RevokedAt != "" {
		if rt, rerr := time.Parse(time.RFC3339, adj.RevokedAt); rerr == nil && rt.Before(endAt) {
			endAt = rt
		}
	}
	if adj.ObserveUntil != "" {
		if ot, oerr := time.Parse(time.RFC3339, adj.ObserveUntil); oerr == nil && ot.Before(endAt) {
			endAt = ot
		}
	}
	win := endAt.Sub(appliedAt)
	if win < 15*time.Second {
		out.Available = true
		out.Verdict = "inconclusive"
		out.IncomparableReason = "observation_window_too_short"
		out.Summary = "暂时无法判断：生效后观察时长不足 15 秒，请稍后复查"
		return out
	}
	if win > 30*time.Minute {
		win = 30 * time.Minute
	}
	beforeSince := appliedAt.Add(-win)
	beforeUntil := appliedAt.Add(-time.Nanosecond)
	afterSince := appliedAt
	afterUntil := appliedAt.Add(win)

	out.Available = true
	out.WindowSeconds = int64(win.Seconds())

	gran := "raw"
	if win > 15*time.Minute {
		gran = "1m"
	}

	// 复用同一个 metrics.db 只读连接，避免逐站点前后对照重复 open/close 上百次。
	var metricsDB *sql.DB
	if db, derr := openReadOnlyFile(dir, "metrics.db"); derr == nil {
		metricsDB = db
		defer metricsDB.Close()
	}

	beforeHist, _ := readMetricHistoryQueryDB(metricsDB, MetricHistoryQuery{Since: beforeSince, Until: beforeUntil, Limit: 1000, Granularity: gran})
	afterHist, _ := readMetricHistoryQueryDB(metricsDB, MetricHistoryQuery{Since: afterSince, Until: afterUntil, Limit: 1000, Granularity: gran})

	out.Before = summarizeEffectWindow(beforeHist.Samples, adj.InstanceID, beforeSince, beforeUntil)
	out.After = summarizeEffectWindow(afterHist.Samples, adj.InstanceID, afterSince, afterUntil)
	out.RejectedDeltaDiff = int64(out.After.RejectedTotal) - int64(out.Before.RejectedTotal)

	if out.Before.QPSMean != nil && *out.Before.QPSMean > 0 && out.After.QPSMean != nil {
		d := (*out.After.QPSMean - *out.Before.QPSMean) / *out.Before.QPSMean
		out.TrafficDeltaRatio = &d
	}
	if out.Before.P95MS != nil && out.After.P95MS != nil {
		d := *out.After.P95MS - *out.Before.P95MS
		out.P95DeltaMS = &d
	}
	if out.Before.ErrorRatio != nil && out.After.ErrorRatio != nil {
		d := (*out.After.ErrorRatio - *out.Before.ErrorRatio) * 100
		out.ErrorDeltaPoints = &d
	}
	if out.Before.HostCPUMean != nil && out.After.HostCPUMean != nil {
		d := (*out.After.HostCPUMean - *out.Before.HostCPUMean) * 100
		out.CPUDeltaPoints = &d
	}

	// 9E.7: 逐站点对照观察期内的延迟、完成量、错误率和拒绝量。
	sites := collectComparisonSitesDB(metricsDB, adj.AffectedSites, beforeSince, afterUntil)
	for _, sk := range sites {
		sb, _ := readMetricHistoryQueryDB(metricsDB, MetricHistoryQuery{Since: beforeSince, Until: beforeUntil, Limit: 1000, Granularity: gran, Site: sk})
		sa, _ := readMetricHistoryQueryDB(metricsDB, MetricHistoryQuery{Since: afterSince, Until: afterUntil, Limit: 1000, Granularity: gran, Site: sk})
		bSum := summarizeEffectWindow(sb.Samples, adj.InstanceID, beforeSince, beforeUntil)
		aSum := summarizeEffectWindow(sa.Samples, adj.InstanceID, afterSince, afterUntil)
		sc := SiteEffectComparison{
			SiteKey:           sk,
			Before:            bSum,
			After:             aSum,
			RejectedDeltaDiff: int64(aSum.RejectedTotal) - int64(bSum.RejectedTotal),
		}
		if bSum.Completed > 0 {
			r := (float64(aSum.Completed) - float64(bSum.Completed)) / float64(bSum.Completed)
			sc.CompletedDeltaRatio = &r
		}
		if bSum.P95MS != nil && aSum.P95MS != nil {
			d := *aSum.P95MS - *bSum.P95MS
			sc.P95DeltaMS = &d
		}
		if bSum.ErrorRatio != nil && aSum.ErrorRatio != nil {
			d := (*aSum.ErrorRatio - *bSum.ErrorRatio) * 100
			sc.ErrorDeltaPoints = &d
		}
		// 判定该站点是否出现负面影响（拒绝激增或 5xx 明显恶化）
		rejSurged := sc.RejectedDeltaDiff >= 5 && (bSum.RejectedTotal == 0 || float64(aSum.RejectedTotal) >= float64(bSum.RejectedTotal)*1.5)
		errWorsened := sc.ErrorDeltaPoints != nil && *sc.ErrorDeltaPoints >= 2.0
		if rejSurged {
			sc.Regressed = true
			sc.RegressionReason = fmt.Sprintf("拒绝量增加 +%d（%d → %d）", sc.RejectedDeltaDiff, bSum.RejectedTotal, aSum.RejectedTotal)
		} else if errWorsened {
			sc.Regressed = true
			sc.RegressionReason = fmt.Sprintf("5xx 比例上升 +%.1f%%", *sc.ErrorDeltaPoints)
		}
		if sc.Regressed {
			out.RegressedSites = append(out.RegressedSites, sk)
		}
		out.SiteComparisons = append(out.SiteComparisons, sc)
	}

	out.ConcurrentChanges = listConcurrentChanges(dir, adj.AdjustmentID, beforeSince, afterUntil)

	// 判定可比性与综合结论（绝不单凭 CPU 下降宣布改善！）
	if out.Before.Samples < 2 || out.After.Samples < 2 || out.Before.CoverageRatio < 0.3 || out.After.CoverageRatio < 0.3 {
		out.Comparable = false
		out.Verdict = "inconclusive"
		out.IncomparableReason = "insufficient_sample_coverage"
		out.Summary = "暂时无法判断：调节前后样本数或时间覆盖不足，请继续观察或核查采集缺口"
		return out
	}
	if out.TrafficDeltaRatio != nil && (*out.TrafficDeltaRatio < -0.55 || *out.TrafficDeltaRatio > 1.2) {
		out.Comparable = false
		out.Verdict = "inconclusive"
		out.IncomparableReason = "traffic_load_incomparable"
		out.Summary = fmt.Sprintf("暂时无法判断：前后流量变化 %.0f%%，负载不可比", *out.TrafficDeltaRatio*100)
		return out
	}

	out.Comparable = true
	if len(out.RegressedSites) > 0 {
		out.Verdict = "site_regression"
		out.Summary = fmt.Sprintf("发现其他站点受损（%s）：拒绝量或错误率上升，不能仅凭总体 CPU 下降判定改善，建议立即复核或撤销",
			strings.Join(out.RegressedSites, "、"))
		return out
	}
	rejSurge := out.RejectedDeltaDiff >= 10 && (out.Before.RejectedTotal == 0 || float64(out.After.RejectedTotal) >= float64(out.Before.RejectedTotal)*1.5)
	if rejSurge {
		out.Verdict = "tradeoff_warning"
		if out.CPUDeltaPoints != nil && *out.CPUDeltaPoints < -2 {
			out.Summary = fmt.Sprintf("CPU 下降 %.1f%%，但拒绝量激增 +%d（%d → %d），请权衡限流业务代价",
				math.Abs(*out.CPUDeltaPoints), out.RejectedDeltaDiff, out.Before.RejectedTotal, out.After.RejectedTotal)
		} else {
			out.Summary = fmt.Sprintf("调整后拒绝量上升 +%d（%d → %d），请确认是否误伤正常流量",
				out.RejectedDeltaDiff, out.Before.RejectedTotal, out.After.RejectedTotal)
		}
		return out
	}
	improved := (out.P95DeltaMS != nil && *out.P95DeltaMS <= -20) ||
		(out.ErrorDeltaPoints != nil && *out.ErrorDeltaPoints <= -1.0) ||
		(out.CPUDeltaPoints != nil && *out.CPUDeltaPoints <= -5.0)
	if improved {
		out.Verdict = "improved"
		out.Summary = "在可比流量下压力或延迟改善，且未观察到站点拒绝量激增；到期后请按流程复查并决定撤销"
	} else {
		out.Verdict = "inconclusive"
		out.Summary = "暂时无法判断：当前窗口内各项业务与资源指标变化尚不显著"
	}
	return out
}

func summarizeEffectWindow(samples []HistorySample, instanceID string, since, until time.Time) EffectWindowSummary {
	sum := EffectWindowSummary{
		Since: since.UTC().Format(time.RFC3339),
		Until: until.UTC().Format(time.RFC3339),
	}
	var filtered []HistorySample
	for _, s := range samples {
		if !s.RuntimeOK {
			continue
		}
		if instanceID != "" && s.Instance != instanceID && s.ServerInstance != instanceID {
			continue
		}
		filtered = append(filtered, s)
	}
	sum.Samples = len(filtered)
	if len(filtered) == 0 {
		return sum
	}
	var (
		qpsSum, hcpuSum, hmemSum, pcpuSum float64
		qpsN, hcpuN, hmemN, pcpuN         int
		total5xx                          uint64
		has5xx                            bool
		maxP95                            float64
		hasP95                            bool
		coveredSecs                       float64
	)
	for _, s := range filtered {
		if s.Gap {
			sum.Gaps++
		}
		if s.WindowSeconds != nil && *s.WindowSeconds > 0 {
			coveredSecs += *s.WindowSeconds
		} else if s.Interval > 0 {
			coveredSecs += float64(s.Interval) / 1000.0
		}
		if s.Completed != nil {
			sum.Completed += *s.Completed
		}
		if s.Responses5xx != nil {
			total5xx += *s.Responses5xx
			has5xx = true
		} else if s.Completed != nil && s.ErrorRatio != nil {
			total5xx += uint64(math.Round(float64(*s.Completed) * *s.ErrorRatio))
			has5xx = true
		}
		if s.RejectedDelta != nil {
			sum.RejectedTotal += *s.RejectedDelta
		}
		if s.QPS != nil {
			qpsSum += *s.QPS
			qpsN++
		}
		if s.P95MS != nil {
			if !hasP95 || *s.P95MS > maxP95 {
				maxP95 = *s.P95MS
				hasP95 = true
			}
		}
		if s.HostCPU != nil {
			hcpuSum += *s.HostCPU
			hcpuN++
		}
		if s.HostMemory != nil {
			hmemSum += *s.HostMemory
			hmemN++
		}
		if s.CPU != nil {
			pcpuSum += *s.CPU
			pcpuN++
		}
	}
	winSecs := until.Sub(since).Seconds()
	if winSecs > 0 {
		cov := coveredSecs / winSecs
		if cov > 1 {
			cov = 1
		}
		sum.CoverageRatio = math.Round(cov*1000) / 1000
	}
	if qpsN > 0 {
		v := math.Round((qpsSum/float64(qpsN))*100) / 100
		sum.QPSMean = &v
	}
	if hasP95 {
		v := math.Round(maxP95*100) / 100
		sum.P95MS = &v
	}
	if has5xx && sum.Completed > 0 {
		v := math.Round((float64(total5xx)/float64(sum.Completed))*10000) / 10000
		sum.ErrorRatio = &v
	}
	if hcpuN > 0 {
		v := math.Round((hcpuSum/float64(hcpuN))*10000) / 10000
		sum.HostCPUMean = &v
	}
	if hmemN > 0 {
		v := math.Round((hmemSum/float64(hmemN))*10000) / 10000
		sum.HostMemMean = &v
	}
	if pcpuN > 0 {
		v := math.Round((pcpuSum/float64(pcpuN))*1000) / 1000
		sum.ProcCPUMean = &v
	}
	return sum
}

func collectComparisonSitesDB(db *sql.DB, declared []string, since, until time.Time) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range declared {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if db != nil {
		rows, qerr := db.Query(`SELECT DISTINCT site_key FROM site_points WHERE at_ns >= ? AND at_ns <= ? ORDER BY site_key LIMIT 64`,
			since.UnixNano(), until.UnixNano())
		if qerr == nil {
			defer rows.Close()
			for rows.Next() {
				var sk string
				if rows.Scan(&sk) == nil {
					sk = strings.TrimSpace(sk)
					if sk != "" && !seen[sk] {
						seen[sk] = true
						out = append(out, sk)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func listConcurrentChanges(dir, selfID string, since, until time.Time) []string {
	db, err := openReadOnly(dir)
	if err != nil {
		return nil
	}
	defer db.Close()
	rows, err := db.Query(`
SELECT at, kind, IFNULL(payload_json, '') FROM agent_audit
WHERE at >= ? AND at <= ? AND kind IN ('approval', 'operation', 'adjustment_applied', 'adjustment_revoked', 'adjustment_reconcile')
ORDER BY at LIMIT 20`,
		since.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var at, kind, payload string
		if rows.Scan(&at, &kind, &payload) != nil {
			continue
		}
		if selfID != "" && strings.Contains(payload, selfID) && (kind == "adjustment_applied" || kind == "adjustment_revoked") {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s", at, kind))
	}
	return out
}

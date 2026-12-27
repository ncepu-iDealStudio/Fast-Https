/**
 * 9E 优化建议、人工调节与撤销纯逻辑（不依赖 Vue/DOM，直接在 Node 下单元测试）。
 */

export type AdjustmentKind = 'global_rate_limit' | 'max_connections' | 'memory_growth' | 'disk_low';
export type AdjustmentMode = 'controllable' | 'advisory_only';
export type AdjustmentStatus =
  | 'suggested'
  | 'ignored'
  | 'executing'
  | 'active'
  | 'expired_pending_revoke'
  | 'revoking'
  | 'revoked'
  | 'review'
  | 'superseded'
  | 'expired';

export type AdjustmentFilter = 'all' | 'suggested' | 'active' | 'review' | 'history';

export interface AdjustmentValue {
  rate?: number;
  burst?: number;
  overlay_active?: boolean;
  active_connections?: number;
  rejected_delta?: number;
  disk_role?: string;
  disk_avail_mib?: number;
  disk_drop_mib_per_sec?: number;
  process_rss_mib?: number;
  heap_inuse_mib?: number;
  note?: string;
}

export interface AdjustmentItem {
  adjustment_id: string;
  kind: AdjustmentKind | string;
  mode: AdjustmentMode | string;
  status: AdjustmentStatus | string;
  instance_id: string;
  server_pid: number;
  server_started_at: string;
  config_generation: number;
  detected_site?: string;
  target_scope: string;
  affected_sites: string[];
  scope_mismatch: boolean;
  target_param: string;
  unit: string;
  current_value: AdjustmentValue;
  proposed_value: AdjustmentValue;
  applied_value: AdjustmentValue;
  previous_overlay_active: boolean;
  config_value: AdjustmentValue;
  duration_seconds: number;
  evidence_window_seconds: number;
  evidence?: Record<string, unknown>;
  benefit: string;
  risk: string;
  invalidation_condition: string;
  revoke_condition: string;
  source_task_id?: string;
  source_incident_id?: string;
  owner_token?: string;
  apply_operation_id?: string;
  revoke_operation_id?: string;
  plan_hash: string;
  created_at: string;
  updated_at: string;
  expires_at?: string;
  applied_at?: string;
  observe_until?: string;
  revoked_at?: string;
  review_reason?: string;
  note?: string;
  remaining_observe_seconds?: number;
  expired?: boolean;
}

export interface AdjustmentPolicyView {
  allow_manual_adjustment: boolean;
  config_source: string;
  config_path?: string;
  maintenance_active: boolean;
}

export interface ControlCapability {
  kind: string;
  mode: string;
  scope: string;
  unit?: string;
  readable: boolean;
  previewable: boolean;
  mutable: boolean;
  verifiable: boolean;
  revocable: boolean;
  reason?: string;
}

export interface LiveControlState {
  ok: boolean;
  server: {
    pid: number;
    started_at: string;
    config_generation: number;
    version?: string;
    state: string;
  };
  rate_limit: {
    rate: number;
    burst: number;
    buckets: number;
    overlay_active: boolean;
    config_rate: number;
    config_burst: number;
    owner?: string;
  };
  connections: {
    active: number;
    accepted_total: number;
    closed_total: number;
    rejected_total: number;
  };
  capabilities: ControlCapability[];
}

export interface EffectWindowSummary {
  since: string;
  until: string;
  samples: number;
  gaps: number;
  coverage_ratio: number;
  completed_responses: number;
  qps_mean?: number;
  rejected_total: number;
  p95_le_ms?: number;
  http_5xx_ratio?: number;
  host_cpu_mean?: number;
  host_mem_mean?: number;
  proc_cpu_mean?: number;
}

export interface SiteEffectComparison {
  site_key: string;
  before: EffectWindowSummary;
  after: EffectWindowSummary;
  completed_delta_ratio?: number;
  p95_delta_ms?: number;
  error_delta_points?: number;
  rejected_delta_diff: number;
  regressed: boolean;
  regression_reason?: string;
}

export interface AdjustmentEffectComparison {
  available: boolean;
  comparable: boolean;
  incomparable_reason?: string;
  verdict: 'improved' | 'tradeoff_warning' | 'site_regression' | 'inconclusive' | 'pending' | string;
  summary: string;
  window_seconds: number;
  instance_id?: string;
  before: EffectWindowSummary;
  after: EffectWindowSummary;
  traffic_delta_ratio?: number;
  p95_delta_ms?: number;
  error_delta_points?: number;
  cpu_delta_points?: number;
  rejected_delta_diff: number;
  regressed_sites?: string[];
  site_comparisons?: SiteEffectComparison[];
  concurrent_changes?: string[];
}

export interface AdjustmentPreviewResult {
  adjustment: AdjustmentItem;
  policy: AdjustmentPolicyView;
  live_control?: LiveControlState;
  can_approve: boolean;
  block_reasons: string[];
  restore_plan: string;
}

/** 9E.3 / 9E.7: 前端审批入口守卫（与 CLI 校验一致，杜绝单站点建议误触全局控制）。 */
export function canApproveAdjustment(item: AdjustmentItem, policy?: AdjustmentPolicyView): boolean {
  if (!policy?.allow_manual_adjustment || policy.maintenance_active) return false;
  if (item.status !== 'suggested' || item.expired) return false;
  if (item.mode !== 'controllable' || item.kind !== 'global_rate_limit') return false;
  if (item.scope_mismatch) return false;
  if ((item.proposed_value.rate ?? 0) < 1 || (item.proposed_value.burst ?? 0) < 1) return false;
  return true;
}

export function canRevokeAdjustment(item: AdjustmentItem): boolean {
  return (
    item.kind === 'global_rate_limit' &&
    (item.status === 'active' || item.status === 'expired_pending_revoke' || item.status === 'review')
  );
}

export function isActiveAdjustment(item: AdjustmentItem): boolean {
  return (
    item.status === 'active' ||
    item.status === 'expired_pending_revoke' ||
    item.status === 'executing' ||
    item.status === 'revoking'
  );
}

/** 9E.6: 停用 Agent 前检查是否存在仍在生效或待核对的临时策略。 */
export function activeAdjustments(items: readonly AdjustmentItem[]): AdjustmentItem[] {
  return items.filter(isActiveAdjustment);
}

export function filterAdjustments(items: readonly AdjustmentItem[], filter: AdjustmentFilter): AdjustmentItem[] {
  if (filter === 'all') return [...items];
  if (filter === 'suggested') return items.filter((it) => it.status === 'suggested');
  if (filter === 'active') return items.filter(isActiveAdjustment);
  if (filter === 'review') return items.filter((it) => it.status === 'review' || it.status === 'expired_pending_revoke');
  return items.filter((it) => it.status === 'revoked' || it.status === 'ignored' || it.status === 'superseded' || it.status === 'expired');
}

export function formatRateValue(val?: AdjustmentValue): string {
  if (!val) return '—';
  if (val.note) return val.note;
  if ((val.rate ?? 0) > 0) {
    return `${val.rate} req/s / IP · burst ${val.burst ?? 0}`;
  }
  if (val.active_connections != null && val.active_connections > 0) {
    return `${val.active_connections} conns`;
  }
  if (val.process_rss_mib != null) {
    return `RSS ${val.process_rss_mib.toFixed(1)} MiB`;
  }
  if (val.disk_avail_mib != null) {
    return `${val.disk_role || 'disk'} ${val.disk_avail_mib.toFixed(1)} MiB`;
  }
  return 'unlimited (0)';
}

export function formatRemainingSecs(secs?: number): string {
  if (secs == null || secs <= 0) return '0s';
  const m = Math.floor(secs / 60);
  const s = secs % 60;
  return m > 0 ? `${m}m ${s}s` : `${s}s`;
}

export function formatSignedRatioPct(ratio?: number): string {
  if (ratio == null || !Number.isFinite(ratio)) return '—';
  const v = ratio * 100;
  return `${v > 0 ? '+' : ''}${v.toFixed(1)}%`;
}

export function formatSignedPoints(pts?: number): string {
  if (pts == null || !Number.isFinite(pts)) return '—';
  return `${pts > 0 ? '+' : ''}${pts.toFixed(1)}%`;
}

export function formatSignedMs(ms?: number): string {
  if (ms == null || !Number.isFinite(ms)) return '—';
  return `${ms > 0 ? '+' : ''}${ms.toFixed(0)} ms`;
}

/** 9E.7 回放辅助：即使整机 CPU 下降，只要任一站点出现拒绝激增或 5xx 恶化，不得判定为改善。 */
export function summarizeEffectRisk(effect?: AdjustmentEffectComparison | null): {
  tone: 'ok' | 'warn' | 'error' | 'muted';
  regressedSites: string[];
  needsRevokeHint: boolean;
} {
  if (!effect || !effect.available) {
    return { tone: 'muted', regressedSites: [], needsRevokeHint: false };
  }
  const sites = (effect.regressed_sites ?? []).filter(Boolean);
  if (effect.verdict === 'site_regression' || sites.length > 0) {
    return { tone: 'error', regressedSites: sites, needsRevokeHint: true };
  }
  if (effect.verdict === 'tradeoff_warning') {
    return { tone: 'warn', regressedSites: [], needsRevokeHint: true };
  }
  if (effect.verdict === 'improved') {
    return { tone: 'ok', regressedSites: [], needsRevokeHint: false };
  }
  return { tone: 'muted', regressedSites: [], needsRevokeHint: false };
}

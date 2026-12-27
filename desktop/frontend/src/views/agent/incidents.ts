/**
 * 9C 故障中心纯逻辑：事故归并、唯一待办去重计数、审批可用性判定与三类证据对照。
 * 本文件不依赖 Vue / DOM，可直接在 Node 24 下做单元测试。
 */

export interface TaskSummary {
  task_id: string;
  event_id: string;
  incident_id?: string;
  type: string;
  severity?: string;
  status: string;
  message?: string;
  plan_id?: string;
  approval?: string;
  updated_at: string;
}

export interface Analysis {
  status: string;
  possible_causes?: string[];
  missing_evidence?: string[];
  checks?: string[];
}

export interface AuditRecord {
  id: number;
  at: string;
  task_id?: string;
  event_id?: string;
  kind: string;
  details: Record<string, unknown>;
}

export interface TaskDetail extends TaskSummary {
  analysis?: Analysis;
  classification?: string;
  cause?: string;
  impact?: string;
  evidence?: string[];
  steps?: string;
  risk?: string;
  verify?: string;
  on_failure?: string;
  expires_at?: string;
  decision?: string;
  notes?: AuditRecord[];
}

export interface Escalation extends TaskSummary {
  classification?: string;
  cause?: string;
  impact?: string;
  evidence: string[];
  risk?: string;
  expires_at?: string;
  steps: string[];
  next_action: string;
}

export interface Approval {
  plan_id: string;
  status: string;
  reason: string;
  created_at: string;
  steps?: string;
  risk?: string;
  verify?: string;
  on_failure?: string;
  expires_at?: string;
}

export interface AlertRecord {
  id: number;
  target: string;
  incident_id: string;
  phase: string;
  kind: string;
  task_id: string;
  event_at: string;
  status: string;
  attempts: number;
  detail?: string;
}

export interface ActiveProbeResult {
  group_key: string;
  site_key: string;
  location: string;
  address: string;
  scheme: string;
  path: string;
  status: 'healthy' | 'unhealthy' | 'unknown' | string;
  last_http_status?: number;
  latency_ms?: number;
  phase?: string;
  error?: string;
  consecutive_ok: number;
  consecutive_fail: number;
  last_checked_at?: string;
  config_generation: number;
}

export interface ProbeOnceResult {
  address: string;
  scheme: string;
  path: string;
  ok: boolean;
  http_status?: number;
  latency_ms: number;
  phase: string;
  error?: string;
  checked_at: string;
}

export type IncidentBucket = 'active' | 'pending' | 'recovered' | 'closed';
export type IncidentFilter = 'all' | IncidentBucket;

export interface IncidentGroup {
  key: string;
  incidentId: string;
  primaryTaskId: string;
  type: string;
  severity: 'critical' | 'error' | 'warning' | 'info';
  status: string;
  bucket: IncidentBucket;
  message: string;
  impact: string;
  classification: string;
  planId: string;
  approvalStatus: string;
  expiresAt: string;
  nextAction: string;
  updatedAt: string;
  tasks: TaskSummary[];
}

const SEV_RANK: Record<string, number> = {
  critical: 0,
  error: 1,
  warning: 2,
  warn: 2,
  info: 3,
};

function normalizeSeverity(s?: string): 'critical' | 'error' | 'warning' | 'info' {
  if (s === 'critical') return 'critical';
  if (s === 'error') return 'error';
  if (s === 'warning' || s === 'warn') return 'warning';
  return 'info';
}

function isOpenStatus(status: string): boolean {
  return ['PENDING', 'EXECUTING', 'VERIFYING', 'WAITING_APPROVAL', 'WAITING_HUMAN', 'ESCALATED'].includes(status);
}

function isActiveApproval(status?: string): boolean {
  return status === 'pending' || status === 'executing' || status === 'review';
}

/** 统计需要人工处理的唯一事故数：同一 incident_id 的重复告警/事件只记 1。 */
export function uniqueAttentionCount(escalations: readonly Escalation[]): number {
  const keys = new Set<string>();
  for (const item of escalations) {
    keys.add(item.incident_id ? `inc:${item.incident_id}` : `task:${item.task_id}`);
  }
  return keys.size;
}

/** 按 incident_id 归并同一轮事故的任务、升级项与审批；缺少 incident_id 的旧记录保留独立项。 */
export function groupIncidents(
  tasks: readonly TaskSummary[],
  escalations: readonly Escalation[] = [],
  approvals: readonly Approval[] = [],
): IncidentGroup[] {
  const escByTask = new Map<string, Escalation>();
  for (const e of escalations) escByTask.set(e.task_id, e);
  const appByPlan = new Map<string, Approval>();
  for (const a of approvals) appByPlan.set(a.plan_id, a);

  const mergedTasks = new Map<string, TaskSummary>();
  for (const t of tasks) mergedTasks.set(t.task_id, t);
  for (const e of escalations) {
    if (!mergedTasks.has(e.task_id)) mergedTasks.set(e.task_id, e);
  }

  const buckets = new Map<string, TaskSummary[]>();
  for (const t of mergedTasks.values()) {
    const key = t.incident_id ? `inc:${t.incident_id}` : `task:${t.task_id}`;
    const list = buckets.get(key) ?? [];
    list.push(t);
    buckets.set(key, list);
  }

  const out: IncidentGroup[] = [];
  for (const [key, list] of buckets.entries()) {
    list.sort((a, b) => Date.parse(b.updated_at || '') - Date.parse(a.updated_at || '') || a.task_id.localeCompare(b.task_id));
    // 优先挑选仍有待审批或未关闭的任务作为主任务展示
    const primary =
      list.find((t) => isActiveApproval(t.approval)) ??
      list.find((t) => isOpenStatus(t.status)) ??
      list[0];
    const esc = list.map((t) => escByTask.get(t.task_id)).find(Boolean);
    const planId = primary.plan_id || esc?.plan_id || '';
    const approvalObj = planId ? appByPlan.get(planId) : undefined;
    const approvalStatus = approvalObj?.status || primary.approval || esc?.approval || '';
    const expiresAt = approvalObj?.expires_at || esc?.expires_at || '';

    let bestSev: 'critical' | 'error' | 'warning' | 'info' = 'info';
    for (const t of list) {
      const s = normalizeSeverity(t.severity || escByTask.get(t.task_id)?.severity);
      if ((SEV_RANK[s] ?? 3) < (SEV_RANK[bestSev] ?? 3)) bestSev = s;
    }

    const hasOpen = list.some((t) => isOpenStatus(t.status));
    const hasPending = isActiveApproval(approvalStatus) || list.some((t) => t.status === 'WAITING_APPROVAL');
    const hasRecoveredEvent = list.some((t) => t.type === 'recovered' || t.type === 'high_load_recovered' || t.type === 'disk_low_recovered');

    let bucket: IncidentBucket = 'closed';
    if (hasPending) bucket = 'pending';
    else if (hasOpen) bucket = 'active';
    else if (hasRecoveredEvent || list.some((t) => t.status === 'COMPLETED')) bucket = 'recovered';

    out.push({
      key,
      incidentId: primary.incident_id || '',
      primaryTaskId: primary.task_id,
      type: primary.type || esc?.type || 'unknown',
      severity: bestSev,
      status: primary.status,
      bucket,
      message: esc?.message || primary.message || primary.type || primary.task_id,
      impact: esc?.impact || '',
      classification: esc?.classification || '',
      planId,
      approvalStatus,
      expiresAt,
      nextAction: esc?.next_action || (hasPending ? (approvalStatus === 'pending' ? 'approve_or_reject' : 'reconcile') : hasOpen ? 'investigate' : 'none'),
      updatedAt: list[0].updated_at,
      tasks: list,
    });
  }

  // 待处理优先，其次按严重度与最近更新时间倒序
  const bucketRank: Record<IncidentBucket, number> = { pending: 0, active: 1, recovered: 2, closed: 3 };
  return out.sort((a, b) => {
    const br = bucketRank[a.bucket] - bucketRank[b.bucket];
    if (br !== 0) return br;
    const sr = (SEV_RANK[a.severity] ?? 3) - (SEV_RANK[b.severity] ?? 3);
    if (sr !== 0) return sr;
    return Date.parse(b.updatedAt || '') - Date.parse(a.updatedAt || '');
  });
}

export function filterIncidents(groups: readonly IncidentGroup[], filter: IncidentFilter): IncidentGroup[] {
  if (filter === 'all') return [...groups];
  return groups.filter((g) => g.bucket === filter);
}

export function isApprovalExpired(expiresAt?: string, nowMs = Date.now()): boolean {
  if (!expiresAt) return false;
  const ts = Date.parse(expiresAt);
  return Number.isFinite(ts) && ts <= nowMs;
}

export function canManualResolve(task: Pick<TaskDetail, 'status' | 'approval'>): boolean {
  if (task.status !== 'ESCALATED' && task.status !== 'WAITING_HUMAN') return false;
  return !isActiveApproval(task.approval);
}

export function parseDrainAction(steps?: string | string[]): { action: 'drain' | 'undrain'; address: string } | null {
  let list: string[] = [];
  if (Array.isArray(steps)) {
    list = steps;
  } else if (typeof steps === 'string' && steps.trim()) {
    try {
      const parsed = JSON.parse(steps);
      if (Array.isArray(parsed)) list = parsed.map(String);
    } catch {
      list = [steps];
    }
  }
  if (list.length !== 1) return null;
  const parts = list[0].trim().split(/\s+/);
  if (parts.length !== 3 || parts[0] !== 'upstream') return null;
  if (parts[1] !== 'drain' && parts[1] !== 'undrain') return null;
  return { action: parts[1], address: parts[2] };
}

export type EvidenceVerdict =
  | 'no_traffic_active_ok'
  | 'traffic_5xx_active_ok'
  | 'traffic_ok_active_fail'
  | 'both_failing'
  | 'healthy'
  | 'unknown';

/** 对照真实业务请求与主动健康探测结果，输出 9C 规范表对应的判断结论。 */
export function classifyEvidenceVerdict(
  passive: { healthy?: number; unhealthy?: number; http5xx?: number },
  active: { healthy?: number; unhealthy?: number },
): EvidenceVerdict {
  const pOk = (passive.healthy ?? 0) > 0;
  const pFail = (passive.unhealthy ?? 0) > 0;
  const p5xx = (passive.http5xx ?? 0) > 0;
  const aOk = (active.healthy ?? 0) > 0;
  const aFail = (active.unhealthy ?? 0) > 0;

  if (pFail && aFail) return 'both_failing';
  if (p5xx && aOk && !aFail) return 'traffic_5xx_active_ok';
  if (!pOk && !pFail && aOk && !aFail) return 'no_traffic_active_ok';
  if (pOk && !pFail && aFail) return 'traffic_ok_active_fail';
  if (pOk && !pFail && !p5xx && aOk && !aFail) return 'healthy';
  return 'unknown';
}

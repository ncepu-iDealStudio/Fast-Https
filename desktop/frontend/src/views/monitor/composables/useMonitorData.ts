import { agentControl, type AgentPanel } from '../../../services/api/agent';
import type { Metrics, TimelineEvent } from '../metrics';
import { computed, onUnmounted, ref } from 'vue';
import { runCommand } from '../../../services/api/command';
import { useOverviewStore } from '../../../stores/overview';

export interface RuntimeData {
  state?: string;
  pid?: number;
  uptime_seconds?: number;
  connections?: Record<string, number>;
  requests?: Record<string, number>;
  responses?: Record<string, number>;
  upstream?: Record<string, number>;
}

export interface MonitorStatus {
  pid?: number;
  status?: string;
  healthy?: boolean;
  version?: string;
  last_collect_at?: string;
  last_error?: string;
}

/** 与后端 monitor.Event 对齐：type / rule / severity / message / snapshot。 */
export interface MonitorEvent {
  time?: string;
  type?: string;
  rule?: string;
  severity?: string;
  message?: string;
  snapshot?: {
    state?: string;
    pid?: number;
    requests_total?: number;
    responses_5xx_total?: number;
    requests_delta?: number;
    responses_5xx_delta?: number;
  };
}

interface OperationItem {
  id?: string;
  operation_id?: string;
  command?: string;
  status?: string;
  created_at?: string;
  finished_at?: string;
}

interface AuditItem {
  id?: number;
  at?: string;
  created_at?: string;
  task_id?: string;
  event_id?: string;
  kind?: string;
  action?: string;
  resource?: string;
  details?: Record<string, unknown>;
}

function mapSeverity(s?: string): 'info' | 'warn' | 'err' {
  if (s === 'error' || s === 'critical') return 'err';
  if (s === 'warning' || s === 'warn') return 'warn';
  return 'info';
}

// 分开读取业务快照、采集状态和 Agent。任何一个来源断开时，其余来源仍可显示。
export function useMonitorData() {
  const ov = useOverviewStore();
  const snapshot = ref<RuntimeData | null>(null);
  const rt = computed(() => snapshot.value?.pid && snapshot.value.pid === ov.data?.pid ? snapshot.value : null);
  const monitor = ref<MonitorStatus | null>(null);
  const events = ref<MonitorEvent[]>([]);
  const timelineEvents = ref<TimelineEvent[]>([]);
  const panel = ref<AgentPanel>();
  const metrics = ref<Metrics>();
  const historyDir = computed(() => {
    const p = panel.value;
    if (!p || ['paths', 'config', 'version', 'missing'].includes(p.Problem)) return '';
    return p.StateDir;
  });
  let generation = 0;
  let loading = false;
  onUnmounted(() => { ++generation; });

  async function load(force = false) {
    if (loading && !force) return;
    const current = ++generation;
    loading = true;
    try {
      const [status, stats, st, ev, ops, p] = await Promise.all([
        runCommand(['runtime', 'status']).catch(() => null),
        runCommand(['runtime', 'stats']).catch(() => null),
        runCommand(['monitor', 'status']).catch(() => null),
        runCommand(['monitor', 'events', '--limit', '40']).catch(() => null),
        runCommand(['operation', 'list', '--limit', '20']).catch(() => null),
        agentControl('inspect').catch(() => undefined),
        ov.refresh(true).catch(() => null),
      ]);
      if (current !== generation) return;
      const base = status?.data as RuntimeData | undefined;
      const detail = stats?.data as RuntimeData | undefined;
      snapshot.value = base?.pid ? {
        ...base, responses: detail?.responses, upstream: detail?.upstream,
        requests: detail?.requests ?? base.requests,
      } : null;
      const m = st?.data as MonitorStatus | undefined;
      monitor.value = m ? {
        ...m, healthy: !!m.healthy && m.status !== 'stale' &&
          (p?.Monitor === 'managed' ? !!p.LastCollect && m.pid === p.MonitorPID : p?.Monitor === 'external'),
      } : null;
      const monEvents = (ev?.data as { events?: MonitorEvent[] } | undefined)?.events ?? [];
      events.value = monEvents;
      if (p?.AgentPID !== panel.value?.AgentPID || p?.ServerPID !== panel.value?.ServerPID ||
          p?.MonitorPID !== panel.value?.MonitorPID || p?.StateDir !== panel.value?.StateDir) metrics.value = undefined;
      panel.value = p;
      const [result, auditRes] = historyDir.value
        ? await Promise.all([
          runCommand(['agent', 'metrics', '--state-dir', historyDir.value]).catch(() => null),
          runCommand(['agent', 'audit', '--state-dir', historyDir.value, '--limit', '20']).catch(() => null),
        ])
        : [null, null];
      if (generation !== current) return;
      metrics.value = result?.data as Metrics | undefined;

      // 汇总三类带来源标识的时间线标记：Monitor 事件、管理员操作与 Agent 审计。
      const markers: TimelineEvent[] = [];
      for (const [i, item] of monEvents.entries()) {
        const ts = item.time ? Date.parse(item.time) : NaN;
        if (!Number.isFinite(ts) || !item.type) continue;
        markers.push({
          id: `mon-${i}-${ts}`,
          time: ts,
          source: 'monitor',
          kind: item.type,
          severity: mapSeverity(item.severity),
          label: item.type,
          detail: item.message || item.rule || item.type,
          pane: 'logs',
        });
      }
      const opItems = (ops?.data as { operations?: OperationItem[] } | undefined)?.operations ?? [];
      for (const item of opItems) {
        const stamp = item.finished_at || item.created_at;
        const ts = stamp ? Date.parse(stamp) : NaN;
        if (!Number.isFinite(ts) || !item.command) continue;
        markers.push({
          id: `op-${item.operation_id || item.id || ts}`,
          time: ts,
          source: 'operation',
          kind: item.command,
          severity: item.status === 'failed' || item.status === 'recovery_required' ? 'err' : 'info',
          label: item.command,
          detail: `${item.command} (${item.status || 'ok'})`,
          pane: 'audit',
        });
      }
      const auditItems = (auditRes?.data as { records?: AuditItem[] } | undefined)?.records ?? [];
      for (const item of auditItems) {
        const rawTime = item.at || item.created_at;
        const ts = rawTime ? Date.parse(rawTime) : NaN;
        if (!Number.isFinite(ts) || !item.kind) continue;
        const detailAction = typeof item.details?.action === 'string' ? item.details.action : item.action;
        const detailTarget = item.task_id || item.resource || '';
        markers.push({
          id: `agent-${item.id ?? ts}`,
          time: ts,
          source: 'agent',
          kind: item.kind,
          severity: item.kind === 'escalation' || item.kind === 'hang_restart' ? 'warn' : 'info',
          label: detailAction ? `${item.kind}:${detailAction}` : item.kind,
          detail: detailTarget ? `${item.kind} · ${detailTarget}` : item.kind,
          pane: 'agent',
        });
      }
      timelineEvents.value = markers;
    } finally {
      if (generation === current) loading = false;
    }
  }

  return { ov, rt, monitor, events, timelineEvents, panel, metrics, historyDir, load };
}

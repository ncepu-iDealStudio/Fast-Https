import { agentControl, type AgentPanel } from '../../../services/api/agent';
import type { Metrics } from '../metrics';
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

// 分开读取业务快照、采集状态和 Agent。任何一个来源断开时，其余来源仍可显示。
export function useMonitorData() {
  const ov = useOverviewStore();
  const snapshot = ref<RuntimeData | null>(null);
  const rt = computed(() => snapshot.value?.pid && snapshot.value.pid === ov.data?.pid ? snapshot.value : null);
  const monitor = ref<MonitorStatus | null>(null);
  const events = ref<MonitorEvent[]>([]);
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
      const [status, stats, st, ev, p] = await Promise.all([
        runCommand(['runtime', 'status']).catch(() => null),
        runCommand(['runtime', 'stats']).catch(() => null),
        runCommand(['monitor', 'status']).catch(() => null),
        runCommand(['monitor', 'events', '--limit', '8']).catch(() => null),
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
      events.value = (ev?.data as { events?: MonitorEvent[] } | undefined)?.events ?? [];
      if (p?.AgentPID !== panel.value?.AgentPID || p?.ServerPID !== panel.value?.ServerPID ||
          p?.MonitorPID !== panel.value?.MonitorPID || p?.StateDir !== panel.value?.StateDir) metrics.value = undefined;
      panel.value = p;
      const result = historyDir.value
        ? await runCommand(['agent', 'metrics', '--state-dir', historyDir.value]).catch(() => null)
        : null;
      if (generation === current) metrics.value = result?.data as Metrics | undefined;
    } finally {
      if (generation === current) loading = false;
    }
  }

  return { ov, rt, monitor, events, panel, metrics, historyDir, load };
}

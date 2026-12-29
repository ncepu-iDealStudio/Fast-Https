<script setup lang="ts">
/**
 * 监控中心（编排壳）：hero + 运行概览 + 组件健康 + 明细/事件双栏。
 * 概览 / 状态矩阵 / 运行快照 三页合并于此，一次拉齐所有数据。
 * 页面内不重复大标题——标题由顶栏与侧栏承担。
 */
import { computed, ref } from 'vue';
import { Activity, Globe, Database, ShieldCheck, ScrollText, Zap, AlertCircle, ArrowLeftRight, Timer, Cpu, MemoryStick, HardDrive, ArrowDownUp, Bot } from '@lucide/vue';
import { useI18n } from '../../composables/useI18n';
import { useAppStore, type PaneKey } from '../../stores/app';
import { startServer, stopServer, reloadServer } from '../../services/api/app';
import { messageOf } from '../../services/api/base';
import { usePolling } from '../../composables/usePolling';
import { useMonitorData } from './composables/useMonitorData';
import TrendPanel from './components/TrendPanel.vue';
import SiteMetrics from './components/SiteMetrics.vue';
import { visibleDisks, windowValues } from './metrics';
import HeroCard from './components/HeroCard.vue';
import MetricCards from './components/MetricCards.vue';
import type { MetricCard } from './components/MetricCards.vue';
import HealthPanel from './components/HealthPanel.vue';
import type { HealthCard } from './components/HealthPanel.vue';
import DetailPanel from './components/DetailPanel.vue';
import EventPanel from './components/EventPanel.vue';
import DiagnoseDialog from '../../components/common/DiagnoseDialog.vue';

const { t, lang } = useI18n();
const app = useAppStore();
const { ov, rt, monitor, events, timelineEvents, panel, metrics, historyDir, load } = useMonitorData();

const busy = ref(false);
const notice = ref('');
/** 健康检查弹窗开关 */
const diagOpen = ref(false);
const EVENT_LIMIT = 8;

const running = computed(() => ov.data?.running ?? false);

function durationText(seconds: number): string {
  const s = Number(seconds) || 0;
  if (s <= 0) return '';
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  if (h > 0) return `${h}h ${m}m ${String(sec).padStart(2, '0')}s`;
  if (m > 0) return `${m}m ${String(sec).padStart(2, '0')}s`;
  return `${sec}s`;
}

const portsText = computed(() => (ov.data?.ports ?? []).join('  ') || '');
const conns = computed(() => rt.value?.connections ?? {});
const reqs = computed(() => rt.value?.requests ?? {});
const resp = computed(() => rt.value?.responses ?? {});
const upstream = computed(() => rt.value?.upstream ?? {});

const dash = '—';
const short = (n?: number) => n == null ? dash : n.toLocaleString(undefined, { maximumFractionDigits: 2 });
const pct = (n?: number) => n == null ? dash : short(n * 100) + '%';
function bytes(n?: number) {
  if (n == null) return dash;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; ++i; }
  return short(n) + ' ' + units[i];
}
const agentLabel = computed(() => {
  const p = panel.value;
  if (!p) return t('metrics.unknown');
  if (p.Agent === 'managed') return p.Heartbeat === 'online' ? t('metrics.online') : t('agent.waitingBeat');
  return t(`agent.state.${p.Agent}`);
});
const lastSuccess = computed(() => {
  const stamp = metrics.value?.last_success_at || panel.value?.LastSample;
  return stamp ? new Date(stamp).toLocaleString(lang(), { hourCycle: 'h23' }) : dash;
});

const cards = computed<MetricCard[]>(() => {
  const p = panel.value;
  const m = metrics.value;
  const active = p?.Agent === 'managed' && p.Heartbeat === 'online';
  const win = windowValues(active ? m : undefined, ov.data?.pid, !!p?.Verified);
  const rates = win.rates;
  const unavailable = active ? t(`metrics.${win.reason}`) : agentLabel.value;
  const period = rates ? t('metrics.window', { n: short(rates.window_seconds) }) : unavailable;
  const system = active ? m?.system : undefined;
  const process = active && m?.process?.pid === ov.data?.pid ? m?.process : undefined;
  const disks = visibleDisks(system?.disks);
  const diskLabel = (role: string) => t(role === 'logs' ? 'metrics.logs' : role === 'state' ? 'metrics.state' : 'metrics.shared');
  const capacity = disks.map(d => pct(d.used_ratio)).join(' / ') || dash;
  const diskRoles = disks.map(d => diskLabel(d.role)).join(' / ');
  const hostMissing = active ? t('metrics.missing') : agentLabel.value;
  const transfer = rates?.in_bytes_per_second != null || rates?.out_bytes_per_second != null
    ? bytes(rates.in_bytes_per_second) + ' / ' + bytes(rates.out_bytes_per_second) : dash;
  return [
    { label: t('metrics.qps'), value: short(win.qps), sub: win.qps == null ? unavailable : period,
      subTone: 'muted', ico: Zap, tone: 'blue' },
    { label: t('runtime.stat.conn.active'), value: short(conns.value.active),
      sub: conns.value.active != null ? t('metrics.instant') : t('metrics.noSnapshot'),
      subTone: 'muted', ico: ArrowLeftRight, tone: 'green' },
    { label: t('metrics.p95'), value: win.p95 ?? dash, sub: win.p95 ? t('metrics.upper') : unavailable,
      subTone: 'muted', ico: Timer, tone: 'orange' },
    { label: t('metrics.errors'), value: pct(win.error),
      sub: win.error == null ? unavailable : t('metrics.completed', { n: short(rates?.completed_responses) }),
      subTone: win.error ? 'warn' : 'muted', ico: AlertCircle, tone: 'purple', warn: !!win.error },
    { label: t('metrics.cpu'), value: pct(system?.cpu_busy_ratio),
      sub: process?.cpu_cores != null ? t('metrics.cores', { n: short(process.cpu_cores) }) : hostMissing,
      subTone: 'muted', ico: Cpu, tone: 'blue' },
    { label: t('metrics.memory'), value: pct(system?.memory?.used_ratio),
      sub: process?.memory_bytes != null ? t('metrics.rss', { n: bytes(process.memory_bytes) }) : hostMissing,
      subTone: 'muted', ico: MemoryStick, tone: 'green' },
    { label: t('metrics.disk'), value: capacity, sub: diskRoles || hostMissing,
      subTone: 'muted', ico: HardDrive, tone: 'orange' },
    { label: t('metrics.io'), value: transfer, sub: transfer === dash ? unavailable : period,
      subTone: 'muted', ico: ArrowDownUp, tone: 'purple' },
  ];
});

const health = computed<HealthCard[]>(() => {
  const days = ov.data?.nearestCertDays;
  return [
    {
      title: t('nav.logs'), ico: ScrollText, ok: running.value,
      status: running.value ? t('monitor.normal') : t('status.stopped'),
      desc: portsText.value ? `${t('overview.metricPorts')} ${portsText.value}` : t('status.subStopped'),
      meta: running.value && ov.data?.pid ? `PID ${ov.data.pid}` : '',
      action: t('logs.openLog'), pane: 'logs',
    },
    {
      title: 'Monitor', ico: Activity, ok: !!monitor.value?.healthy,
      status: monitor.value?.healthy ? t('monitor.statusRunning') : monitor.value?.status === 'stale' ? t('monitor.statusStale') : t('agent.noSample'),
      desc: monitor.value?.healthy ? t('monitor.collectEnabled') : t('agent.checkMonitor'),
      meta: monitor.value?.last_collect_at
        ? `${t('monitor.lastCollect')} ${new Date(monitor.value.last_collect_at).toLocaleTimeString(lang())}`
        : '',
      action: t('agent.title'), pane: 'agent',
    },
    {
      title: 'Agent', ico: Bot, ok: !!panel.value?.Verified,
      status: agentLabel.value, desc: t('metrics.last'), meta: lastSuccess.value,
      action: t('agent.title'), pane: 'agent',
    },
    {
      title: t('nav.sites'), ico: Globe, ok: true, status: t('settings.current'),
      desc: t('monitor.sitesManaged', { n: ov.data?.siteCount ?? 0 }),
      meta: '',
      action: t('monitor.manageSites'), pane: 'sites',
    },
    {
      title: t('nav.cache'), ico: Database, ok: true, status: t('settings.current'),
      desc: t('monitor.cacheZones', { n: ov.data?.cacheZoneCount ?? 0 }),
      meta: '',
      action: t('monitor.manageCache'), pane: 'cache',
    },
    {
      title: t('nav.certs'), ico: ShieldCheck, ok: true, status: t('settings.current'),
      desc: t('monitor.certsConfigured', { n: ov.data?.tlsCount ?? 0 }),
      meta: days && days > 0 ? t('monitor.expireIn', { n: days }) : '',
      action: t('monitor.manageCerts'), pane: 'certs',
    },
  ];
});

async function toggleServer(): Promise<void> {
  busy.value = true;
  notice.value = '';
  try {
    if (running.value) await stopServer(); else await startServer();
  } catch (e) {
    notice.value = messageOf(e);
  } finally {
    busy.value = false;
    await load(true);
  }
}

async function reload(): Promise<void> {
  busy.value = true;
  notice.value = '';
  try {
    await reloadServer();
  } catch (e) {
    notice.value = messageOf(e);
  } finally {
    busy.value = false;
    await load(true);
  }
}

function go(pane: string): void {
  app.activate(pane as PaneKey);
}

const activeSites = computed(() => {
  const p = panel.value;
  const m = metrics.value;
  const active = p?.Agent === 'managed' && p.Heartbeat === 'online';
  if (!active || !p?.Verified || m?.monitor_status !== 'fresh' || m.collection !== 'ok') return undefined;
  if (!ov.data?.pid || ov.data.pid !== m.server?.pid) return undefined;
  return m.sites;
});

function selectSite(siteKey: string): void {
  app.selectedMonitorSite = siteKey;
}

function openSiteLogs(host: string): void {
  app.openLogsForHost(host);
}

// 监控中心常驻页面：每 5 秒刷新一次运行快照、健康状态与事件。
usePolling(() => { void load(); }, 5000, computed(() => true));
</script>

<template>
  <div class="monitor-page">
    <HeroCard
      :running="running"
      :pid="rt?.pid ?? ov.data?.pid"
      :uptime="durationText(rt?.uptime_seconds ?? ov.data?.uptimeSeconds ?? 0)"
      :ports="portsText"
      :monitor-healthy="!!monitor?.healthy"
      :agent-label="agentLabel" :agent-online="panel?.Heartbeat === 'online' && panel?.Agent === 'managed'"
      :busy="busy"
      @toggle="toggleServer" @reload="reload" @diagnose="diagOpen = true"
    />

    <p v-if="notice" class="notice notice--err">{{ notice }}</p>

    <div class="sec-head">
      <h2>{{ t('monitor.sectionOverview') }}</h2>
      <span class="sec-head__note">{{ t('metrics.last') }} · {{ lastSuccess }}</span>
    </div>
    <MetricCards :cards="cards" />
    <div class="metric-totals">
      <span>{{ t('metrics.totals') }}</span>
      <span>4xx <b>{{ short(resp['4xx_total']) }}</b></span>
      <span>5xx <b>{{ short(resp['5xx_total']) }}</b></span>
      <span>{{ t('metrics.rejected') }} <b>{{ short(conns.rejected_total) }}</b></span>
    </div>
    <TrendPanel
      :directory="historyDir"
      :instance="ov.data?.pid"
      :site="app.selectedMonitorSite"
      :timeline-events="timelineEvents"
      @open-pane="go"
      @clear-site="selectSite('')"
    />

    <div class="sec-head">
      <h2>{{ t('metrics.sites.section') }}</h2>
      <span class="sec-head__note">{{ t('metrics.sites.sectionNote') }}</span>
    </div>
    <SiteMetrics
      :summary="activeSites"
      :selected-site="app.selectedMonitorSite"
      @select-site="selectSite"
      @open-logs="openSiteLogs"
    />

    <div class="sec-head">
      <h2>{{ t('monitor.sectionHealth') }}</h2>
      <span class="sec-head__note">{{ t('monitor.sectionHealthNote') }}</span>
    </div>
    <HealthPanel :cards="health" @go="go" />

    <div class="monitor-bottom">
      <DetailPanel
        :conns="conns" :reqs="reqs" :resp="resp" :upstream="upstream"
        :title="t('monitor.sectionMetrics')" :note="t('monitor.processMetrics')"
      />
      <EventPanel
        :events="events.slice(0, EVENT_LIMIT)" :title="t('overview.eventsTitle')" :limit="EVENT_LIMIT"
      />
    </div>

    <DiagnoseDialog v-model:open="diagOpen" />
  </div>
</template>

/** 仅列出监控中心消费的 agent.metrics 字段。资源是否新鲜由 CLI 独立判定。 */
export interface Disk {
  role: string;
  used_ratio?: number;
}
export interface SiteMetrics {
  site_key: string;
  server_name: string;
  port: string;
  upstreams?: string[];
  active_requests: number;
  requests_total: number;
  window_seconds?: number;
  requests_delta?: number;
  qps?: number;
  completed_responses?: number;
  responses_5xx?: number;
  http_5xx_ratio?: number;
  rejected_delta?: number;
  in_bytes_per_second?: number;
  out_bytes_per_second?: number;
  cache_hits_delta?: number;
  cache_lookups_delta?: number;
  cache_hit_ratio?: number;
  latency?: { samples: number; p50_le_ms?: number; p95_le_ms?: number; p99_le_ms?: number; max_finite_ms?: number };
}
export interface SitesSummary {
  config_generation: number;
  truncated?: boolean;
  sites: SiteMetrics[];
  unattributed?: SiteMetrics;
}
export interface Metrics {
  agent_status?: string;
  monitor_status?: string;
  collection?: string;
  sampled_at?: string;
  last_success_at?: string;
  server?: { pid: number };
  process?: { pid?: number; memory_bytes?: number; cpu_cores?: number };
  system?: { cpu_busy_ratio?: number; memory?: { used_ratio?: number }; disks?: Disk[] };
  rates?: {
    window_seconds: number;
    qps?: number;
    completed_responses?: number;
    responses_5xx?: number;
    rejected_delta?: number;
    http_5xx_ratio?: number;
    in_bytes_per_second?: number;
    out_bytes_per_second?: number;
    latency?: { samples: number; p95_le_ms?: number; max_finite_ms?: number };
  };
  sites?: SitesSummary;
}

interface WindowValues {
  qps?: number;
  error?: number;
  p95?: string;
  rates?: Metrics['rates'];
  reason: 'first' | 'noResponses' | 'missing' | 'failed' | 'stale' | 'changed';
}
export function windowValues(m: Metrics | undefined, pid: number | undefined, verified: boolean): WindowValues {
  if (m?.monitor_status === 'stale') return { reason: 'stale' };
  if (m?.monitor_status !== 'fresh') return { reason: 'missing' };
  if (m.collection !== 'ok') return { reason: 'failed' };
  if (!verified || !pid || pid !== m.server?.pid) return { reason: 'changed' };
  const r = m.rates;
  if (!r || !(r.window_seconds > 0)) return { reason: 'first' };
  const latency = r.latency;
  let p95: string | undefined;
  if (latency && latency.samples > 0) {
    if (latency.p95_le_ms != null) p95 = '≤ ' + latency.p95_le_ms + ' ms';
    else if (latency.max_finite_ms != null) p95 = '> ' + latency.max_finite_ms + ' ms';
  }
  return {
    qps: r.qps, rates: r, p95,
    error: r.completed_responses === 0 ? undefined : r.http_5xx_ratio,
    reason: r.completed_responses === 0 ? 'noResponses' : 'missing',
  };
}

// 同卷由 Monitor 标记为 logs+state，不根据占用率相等推断卷身份。
export function visibleDisks(disks: Disk[] = []): Disk[] {
  const shared = disks.find(d => d.role === 'logs+state');
  return shared ? [shared] : disks.filter(d => d.role === 'logs' || d.role === 'state');
}

export type Metric =
  | 'qps'
  | 'p95_le_ms'
  | 'http_5xx_ratio'
  | 'in_bytes_per_second'
  | 'out_bytes_per_second'
  | 'cpu_busy_ratio'
  | 'memory_used_ratio'
  | 'cpu_cores'
  | 'memory_bytes';

export const SITE_METRICS: readonly Metric[] = [
  'qps',
  'p95_le_ms',
  'http_5xx_ratio',
  'in_bytes_per_second',
  'out_bytes_per_second',
];

export const ALL_METRICS: readonly Metric[] = [
  ...SITE_METRICS,
  'cpu_busy_ratio',
  'memory_used_ratio',
  'cpu_cores',
  'memory_bytes',
];

export type SiteSortKey = 'qps' | 'p95' | 'errors' | 'error_ratio';
export const LOW_SAMPLE_THRESHOLD = 20;

export function isLowSampleSite(site: SiteMetrics): boolean {
  const completed = site.completed_responses ?? 0;
  return completed > 0 && completed < LOW_SAMPLE_THRESHOLD;
}

export function formatSiteP95(site: SiteMetrics): string | undefined {
  const lat = site.latency;
  if (!lat || !(lat.samples > 0)) return undefined;
  if (lat.p95_le_ms != null) return '≤ ' + lat.p95_le_ms + ' ms';
  if (lat.max_finite_ms != null) return '> ' + lat.max_finite_ms + ' ms';
  return undefined;
}

function siteP95RankValue(site: SiteMetrics): number {
  const lat = site.latency;
  if (!lat || !(lat.samples > 0)) return -1;
  return lat.p95_le_ms != null ? lat.p95_le_ms : Number.POSITIVE_INFINITY;
}

export function sortSites(sites: readonly SiteMetrics[], sortBy: SiteSortKey): SiteMetrics[] {
  return [...sites].sort((a, b) => {
    let diff = 0;
    if (sortBy === 'qps') {
      diff = (b.qps ?? -1) - (a.qps ?? -1);
    } else if (sortBy === 'p95') {
      diff = siteP95RankValue(b) - siteP95RankValue(a);
    } else if (sortBy === 'errors') {
      diff = (b.responses_5xx ?? 0) - (a.responses_5xx ?? 0);
      if (diff === 0) diff = (b.http_5xx_ratio ?? -1) - (a.http_5xx_ratio ?? -1);
    } else if (sortBy === 'error_ratio') {
      diff = (b.http_5xx_ratio ?? -1) - (a.http_5xx_ratio ?? -1);
      if (diff === 0) diff = (b.responses_5xx ?? 0) - (a.responses_5xx ?? 0);
    }
    if (diff !== 0 && Number.isFinite(diff)) return diff;
    if (diff !== 0) return diff > 0 ? 1 : -1;
    const reqDiff = (b.requests_total ?? 0) - (a.requests_total ?? 0);
    if (reqDiff !== 0) return reqDiff;
    return a.site_key.localeCompare(b.site_key);
  });
}

export type Granularity = 'raw' | '1m' | '1h';

export function granularityForRange(spanMs: number): Granularity {
  if (spanMs <= 6 * 3600 * 1000) return 'raw';
  if (spanMs <= 7 * 86400 * 1000) return '1m';
  return '1h';
}

export interface TimelineEvent {
  id: string;
  time: number;
  source: 'monitor' | 'operation' | 'agent';
  kind: string;
  severity: 'info' | 'warn' | 'err';
  label: string;
  detail: string;
  pane: 'logs' | 'audit' | 'agent';
}

export function correlateEvents(events: TimelineEvent[], start: number, end: number): TimelineEvent[] {
  if (!events.length || !(end > start)) return [];
  return events
    .filter(e => Number.isFinite(e.time) && e.time >= start && e.time <= end)
    .sort((a, b) => a.time - b.time);
}

export interface Sample extends Partial<Record<Metric, number>> {
  sampled_at: string;
  interval_ms: number;
  runtime_ok: boolean;
  instance?: string;
  gap_before?: boolean;
  segment?: number;
  sample_count?: number;
}
export interface HistoryPage {
  granularity?: Granularity;
  samples: Sample[];
  has_more: boolean;
  earliest_at?: string;
  latest_at?: string;
}

/** 命令返回最新一页，页内升序且两端均包含。使用原始 RFC3339Nano 边界，
 * 保留相邻页重叠点的较早页版本，它有前一个样本，可正确判定断采。
 */
export async function readHistory(
  page: (until: string) => Promise<HistoryPage>, end: string, cancelled = () => false,
): Promise<Sample[]> {
  let cursor = end;
  const points = new Map<string, Sample>();
  while (!cancelled()) {
    const { samples, has_more } = await page(cursor);
    if (cancelled()) return [];
    const previousSize = points.size;
    for (const point of samples) points.set(point.sampled_at, point);
    if (!has_more) break;
    if (points.size === previousSize || samples[0].sampled_at === cursor || points.size > 16384) {
      throw new Error('Invalid metrics history cursor');
    }
    cursor = samples[0].sampled_at;
  }
  return Array.from(points.values()).sort((a, b) => Date.parse(a.sampled_at) - Date.parse(b.sampled_at));
}

export interface PlotPoint { time: number; value: number; move: boolean }
export function hasGap(p: Sample, prev?: Sample): boolean {
  if (p.gap_before || !prev) return !!p.gap_before;
  return Date.parse(p.sampled_at) - Date.parse(prev.sampled_at) >
    Math.max(p.interval_ms, prev.interval_ms) * 1.5;
}

export function seriesFor(samples: Sample[], metric: Metric): PlotPoint[] {
  const out: PlotPoint[] = [];
  const instantaneous = metric === 'memory_used_ratio' || metric === 'memory_bytes';
  const needsRuntime =
    metric === 'qps' ||
    metric === 'p95_le_ms' ||
    metric === 'http_5xx_ratio' ||
    metric === 'in_bytes_per_second' ||
    metric === 'out_bytes_per_second';
  let disconnected = true;
  for (const [i, p] of samples.entries()) {
    const previous = samples[i - 1];
    const time = Date.parse(p.sampled_at);
    const value = p[metric];
    const gap = hasGap(p, previous);
    if (!Number.isFinite(time) || (needsRuntime && !p.runtime_ok) || !Number.isFinite(value) || value == null || (gap && !instantaneous)) {
      disconnected = true;
      continue;
    }
    // segment 是各页的局部编号，跨页要比较实际的实例标识。
    const move = disconnected || !p.instance || p.instance !== previous?.instance || gap ||
      p.runtime_ok !== previous.runtime_ok;
    out.push({ time, value, move });
    disconnected = false;
  }
  return out;
}

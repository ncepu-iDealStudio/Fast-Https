import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  readHistory,
  seriesFor,
  windowValues,
  visibleDisks,
  hasGap,
  granularityForRange,
  correlateEvents,
  sortSites,
  isLowSampleSite,
  formatSiteP95,
  SITE_METRICS,
} from '../src/views/monitor/metrics.ts';

const at = n => new Date(1700000000000 + n * 1000).toISOString();
const point = n => ({ sampled_at: at(n), interval_ms: 1000, instance: 'A', runtime_ok: true, qps: n });
const current = { monitor_status: 'fresh', collection: 'ok', server: {pid: 42},
  rates: { qps: 0, window_seconds: 5, completed_responses: 0, latency: { samples: 0 } } };

test('零流量、无完成响应、首次采样与过期数据分别处理', () => {
  const result = windowValues(current, 42, true);
  assert.equal(result.qps, 0);
  assert.equal(result.error, undefined);
  assert.equal(result.reason, 'noResponses');
  assert.equal(windowValues({ ...current, rates: undefined }, 42, true).reason, 'first');
  assert.equal(windowValues({ ...current, monitor_status: 'stale' }, 42, true).qps, undefined);
  assert.equal(windowValues(current, 43, true).qps, undefined);
  assert.equal(windowValues(current, 42, false).qps, undefined);
  assert.equal(windowValues({ ...current, collection: 'timeout' }, 42, true).qps, undefined);
});

test('耗时桶上界和溢出分开，错误率直接使用窗口分数', () => {
  const rates = { ...current.rates, completed_responses: 60, http_5xx_ratio: .1,
    latency: { samples: 60, max_finite_ms: 5000 } };
  const overflow = windowValues({ ...current, rates }, 42, true);
  assert.equal(overflow.p95, '> 5000 ms');
  assert.equal(overflow.error, .1);
  rates.latency.p95_le_ms = 10;
  assert.equal(windowValues({ ...current, rates }, 42, true).p95, '≤ 10 ms');
  assert.equal(visibleDisks([{role:'logs+state',used_ratio:.2}]).length, 1);
  assert.equal(visibleDisks([{role:'logs',used_ratio:.2},{role:'state',used_ratio:.2}]).length, 2);
});

test('按纳秒原始时间翻页，保留首尾，重叠点使用带前序的结果', async () => {
  const points = Array.from({length:2002}, (_,i)=>point(i));
  const boundary = points[1002];
  boundary.sampled_at = boundary.sampled_at.replace('.000Z','.000000123Z');
  const cursors = [];
  const result = await readHistory(async until => {
    cursors.push(until);
    const all = points.slice(0, points.findIndex(p=>p.sampled_at===until)+1);
    const samples = all.slice(-1000).map(p=>({...p}));
    if (samples.at(-1)?.sampled_at===boundary.sampled_at) samples.at(-1).gap_before = true;
    return {samples, has_more:all.length>1000};
  },at(2001));
  assert.deepEqual(cursors,[at(2001),boundary.sampled_at,at(3)]);
  assert.equal(result.length,2002);
  assert.equal(result[1002].gap_before,true);
  assert.equal(result[0].qps,0);
  assert.equal(result.at(-1).qps,2001);
});

test('无数据与分页无进展不会无限轮询', async () => {
  assert.deepEqual(await readHistory(async()=>({samples:[],has_more:false}),at(2)),[]);
  await assert.rejects(readHistory(async()=>({samples:[point(1)],has_more:true}),at(2)));
});

test('跨重启、缺口、失败、缺失字段都断线，画图保留真实时间', () => {
  const data = [point(0),point(1),{...point(2),instance:'B'}, {...point(3),runtime_ok:false},
    point(4),{...point(7),gap_before:true},point(8),{...point(9),qps:undefined},point(10)];
  const line = seriesFor(data,'qps');
  assert.deepEqual(line.map(p=>p.time),[0,1,2,4,8,10].map(n=>Date.parse(at(n))));
  assert.deepEqual(line.map(p=>p.move),[true,false,true,true,true,true]);
});

test('原始数据缺少断采标记时按采样间隔复核，不把重启算作断采', () => {
  const data = [point(0), { ...point(1), instance:'B' }, point(5), point(6)];
  assert.equal(data.filter((p,i) => hasGap(p,data[i-1])).length,1);
  assert.deepEqual(seriesFor(data,'qps').map(p=>p.value),[0,1,6]);
  const points = data.map(p=>({...p,memory_bytes:1000}));
  assert.equal(seriesFor(points, 'memory_bytes').length,4);
  assert.equal(seriesFor(points, 'memory_bytes')[2].move,true);
});

test('新查询替代旧查询后立即停止翻页，丢弃未完成结果', async () => {
  let stale = false, calls = 0;
  const out = await readHistory(async () => {
    calls++;
    stale = true;
    return {samples:[point(1)],has_more:true};
  },at(2),()=>stale);
  assert.equal(calls,1);
  assert.deepEqual(out,[]);
});

test('业务接口失败时保留单独采集到的资源，切换状态时断线', () => {
  const samples = [point(0),point(1),point(2),point(3)].map((p,i)=>({
    ...p,runtime_ok:i===0||i===3,cpu_busy_ratio:i/10,memory_bytes:i
  }));
  assert.equal(seriesFor(samples,'qps').length,2);
  assert.deepEqual(seriesFor(samples,'cpu_busy_ratio').map(p=>p.move),[true,true,false,true]);
  assert.equal(seriesFor(samples,'memory_bytes').length,4);
});

test('按查询跨度选择聚合粒度，事件关联过滤并按时间排序', () => {
  assert.equal(granularityForRange(6 * 3600 * 1000), 'raw');
  assert.equal(granularityForRange(24 * 3600 * 1000), '1m');
  assert.equal(granularityForRange(7 * 86400 * 1000), '1m');
  assert.equal(granularityForRange(14 * 86400 * 1000), '1h');

  const correlated = correlateEvents([
    { id: '1', time: 500, source: 'monitor', kind: 'restarted', severity: 'warn', label: 'restarted', detail: 'restarted', pane: 'logs' },
    { id: '2', time: 2000, source: 'operation', kind: 'config.apply', severity: 'info', label: 'config.apply', detail: 'ok', pane: 'audit' },
    { id: '3', time: 1500, source: 'agent', kind: 'hang_restart', severity: 'warn', label: 'hang_restart', detail: 'deferred', pane: 'agent' },
    { id: '4', time: 5000, source: 'monitor', kind: 'high_load', severity: 'warn', label: 'high_load', detail: 'overload', pane: 'logs' },
  ], 1000, 3000);
  assert.deepEqual(correlated.map(e => e.id), ['3', '2']);
});

test('P95 与吞吐曲线受 runtime_ok 与缺口约束', () => {
  const samples = [
    { ...point(0), p95_le_ms: 10, in_bytes_per_second: 1024 },
    { ...point(1), runtime_ok: false, p95_le_ms: 25, in_bytes_per_second: 2048 },
    { ...point(2), p95_le_ms: 50, in_bytes_per_second: 4096 },
  ];
  assert.deepEqual(seriesFor(samples, 'p95_le_ms').map(p => [p.value, p.move]), [[10, true], [50, true]]);
  assert.deepEqual(seriesFor(samples, 'in_bytes_per_second').map(p => p.value), [1024, 4096]);
});

test('多站点排序支持 QPS、P95 溢出优先、5xx 数量/占比，并标记低样本站点', () => {
  const sites = [
    { site_key: 'web.example.com:443', server_name: 'web.example.com', port: '443', active_requests: 2, requests_total: 100, qps: 10, completed_responses: 100, responses_5xx: 0, http_5xx_ratio: 0, latency: { samples: 100, p95_le_ms: 10, max_finite_ms: 5000 } },
    { site_key: 'api.example.com:443', server_name: 'api.example.com', port: '443', active_requests: 4, requests_total: 60, qps: 6, completed_responses: 60, responses_5xx: 6, http_5xx_ratio: 0.1, latency: { samples: 60, p95_le_ms: 50, max_finite_ms: 5000 } },
    { site_key: 'slow.example.com:443', server_name: 'slow.example.com', port: '443', active_requests: 1, requests_total: 10, qps: 1, completed_responses: 5, responses_5xx: 2, http_5xx_ratio: 0.4, latency: { samples: 5, max_finite_ms: 5000 } },
  ];
  assert.deepEqual(sortSites(sites, 'qps').map(s => s.site_key), ['web.example.com:443', 'api.example.com:443', 'slow.example.com:443']);
  assert.deepEqual(sortSites(sites, 'p95').map(s => s.site_key), ['slow.example.com:443', 'api.example.com:443', 'web.example.com:443']);
  assert.deepEqual(sortSites(sites, 'errors').map(s => s.site_key), ['api.example.com:443', 'slow.example.com:443', 'web.example.com:443']);
  assert.deepEqual(sortSites(sites, 'error_ratio').map(s => s.site_key), ['slow.example.com:443', 'api.example.com:443', 'web.example.com:443']);

  assert.equal(isLowSampleSite(sites[2]), true);
  assert.equal(isLowSampleSite(sites[1]), false);
  assert.equal(formatSiteP95(sites[2]), '> 5000 ms');
  assert.equal(formatSiteP95(sites[1]), '≤ 50 ms');
  // 站点趋势仅包含可归属指标，不包含实例/主机资源指标
  assert.equal(SITE_METRICS.includes('cpu_busy_ratio'), false);
  assert.equal(SITE_METRICS.includes('memory_bytes'), false);
});

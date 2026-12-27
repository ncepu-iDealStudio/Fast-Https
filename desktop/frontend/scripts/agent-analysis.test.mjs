import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildReportArgs,
  formatSignedPct,
  formatSignedMs,
  hasOutboundLeak,
} from '../src/views/agent/analysis.ts';

test('单站点报告参数自动剔除 resources，预览模式绝不携带 --use-model', () => {
  const prevArgs = buildReportArgs({
    stateDir: '/state/agent',
    preset: '6h',
    baseline: 'last_week',
    site: 'api.example.com:443',
    incidentId: 'inc-123',
    sections: ['traffic', 'latency', 'errors', 'resources', 'incidents'],
    preview: true,
    useModel: true,
  });
  assert.equal(prevArgs.includes('--preview'), true);
  assert.equal(prevArgs.includes('--use-model'), false);
  const secIdx = prevArgs.indexOf('--sections');
  assert.equal(prevArgs[secIdx + 1].includes('resources'), false);

  const instArgs = buildReportArgs({
    stateDir: '/state/agent',
    preset: '7d',
    baseline: 'auto',
    sections: ['traffic', 'resources'],
    useModel: true,
  });
  assert.equal(instArgs.includes('--use-model'), true);
  assert.equal(instArgs[instArgs.indexOf('--sections') + 1], 'traffic,resources');
});

test('外发预览防泄露复核与差值格式化', () => {
  assert.equal(hasOutboundLeak({ site_alias: 'site_1', rule_class: 'normal' }, ['api.example.com:443', 'inc-999']), false);
  assert.equal(hasOutboundLeak({ site_alias: 'api.example.com:443' }, ['api.example.com:443']), true);
  assert.equal(formatSignedPct(0.253), '+25.3%');
  assert.equal(formatSignedPct(-0.1), '-10.0%');
  assert.equal(formatSignedMs(42), '+42 ms');
  assert.equal(formatSignedMs(-15), '-15 ms');
});

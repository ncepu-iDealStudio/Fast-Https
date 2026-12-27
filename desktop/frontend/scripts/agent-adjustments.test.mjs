import test from 'node:test';
import assert from 'node:assert/strict';
import {
  activeAdjustments,
  canApproveAdjustment,
  canRevokeAdjustment,
  summarizeEffectRisk,
} from '../src/views/agent/adjustments.ts';

const baseItem = {
  adjustment_id: 'adj_1',
  kind: 'global_rate_limit',
  mode: 'controllable',
  status: 'suggested',
  instance_id: '100@2026-12-27T10:00:00Z',
  server_pid: 100,
  server_started_at: '2026-12-27T10:00:00Z',
  config_generation: 1,
  target_scope: 'global_per_ip',
  affected_sites: ['api.example.com:443', 'admin.example.com:8443'],
  scope_mismatch: false,
  target_param: 'global_per_ip_rate_limit',
  unit: 'req/s per IP + burst',
  current_value: { rate: 40, burst: 20 },
  proposed_value: { rate: 15, burst: 8 },
  applied_value: {},
  previous_overlay_active: false,
  config_value: { rate: 40, burst: 20 },
  duration_seconds: 900,
  evidence_window_seconds: 120,
  benefit: 'test',
  risk: 'test',
  invalidation_condition: 'test',
  revoke_condition: 'test',
  plan_hash: 'abc',
  created_at: '2026-12-27T12:00:00Z',
  updated_at: '2026-12-27T12:00:00Z',
};

test('只读模式、维护期、单站点作用域不匹配、过期与只读建议均禁止批准', () => {
  const allowedPolicy = { allow_manual_adjustment: true, config_source: 'file', maintenance_active: false };
  const readOnlyPolicy = { allow_manual_adjustment: false, config_source: 'default', maintenance_active: false };
  const maintPolicy = { allow_manual_adjustment: true, config_source: 'file', maintenance_active: true };

  assert.equal(canApproveAdjustment(baseItem, allowedPolicy), true);
  assert.equal(canApproveAdjustment(baseItem, readOnlyPolicy), false);
  assert.equal(canApproveAdjustment(baseItem, maintPolicy), false);
  assert.equal(canApproveAdjustment({ ...baseItem, scope_mismatch: true }, allowedPolicy), false);
  assert.equal(canApproveAdjustment({ ...baseItem, mode: 'advisory_only' }, allowedPolicy), false);
  assert.equal(canApproveAdjustment({ ...baseItem, expired: true }, allowedPolicy), false);
  assert.equal(canApproveAdjustment({ ...baseItem, kind: 'max_connections', mode: 'advisory_only' }, allowedPolicy), false);
  assert.equal(canApproveAdjustment({ ...baseItem, proposed_value: {} }, allowedPolicy), false);
});

test('回放 API 延迟下降但管理后台拒绝量上升时点名受损站点并提示撤销', () => {
  const risk = summarizeEffectRisk({
    available: true,
    comparable: true,
    verdict: 'site_regression',
    summary: '发现其他站点受损（admin.example.com:8443）',
    window_seconds: 60,
    before: { since: '', until: '', samples: 12, gaps: 0, coverage_ratio: 1, completed_responses: 2400, rejected_total: 12 },
    after: { since: '', until: '', samples: 12, gaps: 0, coverage_ratio: 1, completed_responses: 2160, rejected_total: 144 },
    cpu_delta_points: -26,
    p95_delta_ms: -480,
    rejected_delta_diff: 132,
    regressed_sites: ['admin.example.com:8443'],
  });
  assert.equal(risk.tone, 'error');
  assert.deepEqual(risk.regressedSites, ['admin.example.com:8443']);
  assert.equal(risk.needsRevokeHint, true);
});

test('停用 Agent 前检出仍在生效或观察到期未撤销的临时策略', () => {
  const items = [
    { ...baseItem, adjustment_id: 'a1', status: 'active' },
    { ...baseItem, adjustment_id: 'a2', status: 'expired_pending_revoke' },
    { ...baseItem, adjustment_id: 'a3', status: 'revoked' },
    { ...baseItem, adjustment_id: 'a4', status: 'suggested' },
  ];
  const act = activeAdjustments(items);
  assert.deepEqual(act.map((x) => x.adjustment_id), ['a1', 'a2']);
  assert.equal(canRevokeAdjustment(items[0]), true);
  assert.equal(canRevokeAdjustment(items[1]), true);
  assert.equal(canRevokeAdjustment(items[2]), false);
});

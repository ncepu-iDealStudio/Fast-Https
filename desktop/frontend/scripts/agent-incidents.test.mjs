import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  uniqueAttentionCount,
  groupIncidents,
  filterIncidents,
  isApprovalExpired,
  canManualResolve,
  parseDrainAction,
  classifyEvidenceVerdict,
} from '../src/views/agent/incidents.ts';

test('角标唯一待办按 incident_id 去重，旧记录无 incident_id 保留独立项', () => {
  const escalations = [
    { task_id: 't1', event_id: 'e1', incident_id: 'inc-a', type: 'unreachable', status: 'ESCALATED', updated_at: '2026-12-27T01:00:00Z', evidence: [], steps: [], next_action: 'investigate' },
    { task_id: 't2', event_id: 'e2', incident_id: 'inc-a', type: 'unreachable', status: 'ESCALATED', updated_at: '2026-12-27T01:01:00Z', evidence: [], steps: [], next_action: 'investigate' },
    { task_id: 't3', event_id: 'e3', type: '5xx_ratio', status: 'WAITING_APPROVAL', updated_at: '2026-12-27T01:02:00Z', evidence: [], steps: [], next_action: 'approve_or_reject' },
    { task_id: 't4', event_id: 'e4', type: '5xx_ratio', status: 'WAITING_HUMAN', updated_at: '2026-12-27T01:03:00Z', evidence: [], steps: [], next_action: 'investigate' },
  ];
  assert.equal(uniqueAttentionCount(escalations), 3);
});

test('归并同轮事故任务，待审批优先排序并支持按状态桶筛选', () => {
  const tasks = [
    { task_id: 't1', event_id: 'e1', incident_id: 'inc-1', type: 'unreachable', severity: 'error', status: 'ESCALATED', updated_at: '2026-12-27T01:00:00Z' },
    { task_id: 't2', event_id: 'e2', incident_id: 'inc-1', type: 'recovered', severity: 'info', status: 'COMPLETED', updated_at: '2026-12-27T01:05:00Z' },
    { task_id: 't3', event_id: 'e3', incident_id: 'inc-2', type: '5xx_ratio', severity: 'warning', status: 'WAITING_APPROVAL', plan_id: 'p1', approval: 'pending', updated_at: '2026-12-27T01:02:00Z' },
    { task_id: 't4', event_id: 'e4', incident_id: 'inc-3', type: 'recovered', severity: 'info', status: 'COMPLETED', updated_at: '2026-12-27T01:06:00Z' },
  ];
  const groups = groupIncidents(tasks);
  assert.equal(groups.length, 3);
  assert.equal(groups[0].planId, 'p1');
  assert.equal(groups[0].bucket, 'pending');
  assert.equal(groups[1].incidentId, 'inc-1');
  assert.equal(groups[1].tasks.length, 2);
  assert.equal(groups[1].bucket, 'active');
  assert.equal(groups[2].bucket, 'recovered');
  assert.equal(filterIncidents(groups, 'pending').length, 1);
  assert.equal(filterIncidents(groups, 'recovered').length, 1);
});

test('审批过期判定、人工结案约束与步骤解析', () => {
  assert.equal(isApprovalExpired('2020-01-01T00:00:00Z', Date.parse('2026-12-27T00:00:00Z')), true);
  assert.equal(isApprovalExpired('2099-01-01T00:00:00Z', Date.parse('2026-12-27T00:00:00Z')), false);
  assert.equal(canManualResolve({ status: 'ESCALATED', approval: '' }), true);
  assert.equal(canManualResolve({ status: 'WAITING_HUMAN', approval: 'review' }), false);
  assert.equal(canManualResolve({ status: 'WAITING_APPROVAL', approval: 'pending' }), false);
  assert.deepEqual(parseDrainAction('["upstream drain 10.0.0.2:8080"]'), { action: 'drain', address: '10.0.0.2:8080' });
  assert.equal(parseDrainAction('["config apply"]'), null);
});

test('被动真实请求与主动健康探测三类证据对照表', () => {
  assert.equal(classifyEvidenceVerdict({}, { healthy: 1 }), 'no_traffic_active_ok');
  assert.equal(classifyEvidenceVerdict({ healthy: 1, http5xx: 1 }, { healthy: 1 }), 'traffic_5xx_active_ok');
  assert.equal(classifyEvidenceVerdict({ healthy: 1 }, { unhealthy: 1 }), 'traffic_ok_active_fail');
  assert.equal(classifyEvidenceVerdict({ unhealthy: 1 }, { unhealthy: 1 }), 'both_failing');
  assert.equal(classifyEvidenceVerdict({ healthy: 2 }, { healthy: 2 }), 'healthy');
});

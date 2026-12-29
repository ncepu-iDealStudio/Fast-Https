import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildPermissionSetArgs,
  isValidHealthPort,
  validatePermissionDraft,
} from '../src/views/agent/automation.ts';

test('健康端口校验拒绝 9088、9089 和非法端口', () => {
  assert.equal(isValidHealthPort(18080), true);
  assert.equal(isValidHealthPort(9088), false);
  assert.equal(isValidHealthPort(9089), false);
  assert.equal(isValidHealthPort(0), false);
  assert.equal(isValidHealthPort(70000), false);
});

test('read_only 预设不携带自动写入参数，controlled_auto 严格校验健康端口与区间', () => {
  const roArgs = buildPermissionSetArgs('/tmp/agent', {
    preset: 'read_only',
    allowManual: true,
    autoRestartHang: true,
    healthPort: 18080,
    autoRateLimit: true,
    autoRevokeRateLimit: true,
    autoDryRun: false,
    minRate: 5,
    maxRate: 5000,
    maxDurationSecs: 900,
    cooldownSecs: 600,
    maxPerHour: 2,
  });
  assert.equal(roArgs.includes('--auto-restart-hang=true'), false);
  assert.equal(roArgs.includes('--auto-rate-limit=true'), false);
  assert.equal(roArgs.includes('--preset'), true);

  assert.equal(validatePermissionDraft({
    preset: 'controlled_auto',
    allowManual: true,
    autoRestartHang: true,
    healthPort: 9088,
    autoRateLimit: false,
    autoRevokeRateLimit: false,
    autoDryRun: true,
    minRate: 5,
    maxRate: 5000,
    maxDurationSecs: 900,
    cooldownSecs: 600,
    maxPerHour: 2,
  }), 'invalid_health_port');

  assert.equal(validatePermissionDraft({
    preset: 'controlled_auto',
    allowManual: true,
    autoRestartHang: true,
    healthPort: 18080,
    autoRateLimit: true,
    autoRevokeRateLimit: true,
    autoDryRun: true,
    minRate: 10,
    maxRate: 500,
    maxDurationSecs: 900,
    cooldownSecs: 600,
    maxPerHour: 2,
  }), null);
});

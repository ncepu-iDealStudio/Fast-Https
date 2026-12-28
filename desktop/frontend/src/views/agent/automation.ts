/**
 * 9F 维护模式、恢复检查与按能力授权纯逻辑（不依赖 Vue/DOM，直接在 Node 下单元测试）。
 */

export type PermissionPreset = 'read_only' | 'manual_approval' | 'controlled_auto';
export type MaintenanceNotifyScope = 'suppress_non_critical' | 'suppress_all' | 'record_only';

export interface CapabilityPermission {
  id: string;
  mode: string;
  effective: boolean;
  source: string;
  can_auto_enable: boolean;
  note: string;
}

export interface AutoAdjustmentBounds {
  min_rate: number;
  max_rate: number;
  max_duration_seconds: number;
  cooldown_seconds: number;
  max_executions_per_hour: number;
}

export interface PermissionsView {
  desktop_session?: boolean;
  paused_by_environment?: boolean;
  preset: PermissionPreset | string;
  emergency_paused: boolean;
  allow_manual_adjustment: boolean;
  auto_restart_hang: boolean;
  health_port: number;
  auto_rate_limit: boolean;
  auto_revoke_rate_limit: boolean;
  auto_adjustment_dry_run: boolean;
  bounds: AutoAdjustmentBounds;
  config_source: string;
  config_path?: string;
  capabilities: CapabilityPermission[];
}

export interface MaintenanceRecord {
  maintenance_id: string;
  status: 'active' | 'pending_recheck' | 'ended' | string;
  target: string;
  reason: string;
  notify_scope: MaintenanceNotifyScope | string;
  started_at: string;
  ends_at: string;
  ended_at?: string;
  actor: string;
  pause_verified: boolean;
  post_check?: {
    checked_at?: string;
    server_running?: boolean;
    active_adjustments?: number;
    unmet_conditions?: string[];
    passed?: boolean;
    forced?: boolean;
  };
}

export interface MaintenanceStatusView {
  active: boolean;
  pending_recheck: boolean;
  automation_paused: boolean;
  current?: MaintenanceRecord;
  recent: MaintenanceRecord[];
  remaining_seconds?: number;
}

export interface HangAttemptRecord {
  scope: string;
  incident_id: string;
  created_at: string;
  outcome: string;
  decision?: string;
  reason?: string;
  unit?: string;
  instance?: string;
}

export interface EvidenceChannelView {
  channel: string;
  role: 'business_only' | 'server_hang_evidence' | string;
  status: string;
  detail: string;
}

export interface RecoveryStatusView {
  desktop_session?: boolean;
  auto_restart_hang: boolean;
  health_port: number;
  emergency_paused: boolean;
  maintenance_blocked: boolean;
  baseline_verified: boolean;
  current_decision?: string;
  current_reason?: string;
  cooldown_remaining_seconds: number;
  active_attempts: number;
  crash_supervisor_note: string;
  hang_recovery_note: string;
  disconnect_warning: string;
  channels: EvidenceChannelView[];
  recent_attempts: HangAttemptRecord[];
}

export interface RecoveryCheckItem {
  id: string;
  passed: boolean;
  detail: string;
  remediation?: string;
}

export interface RecoveryCheckResult {
  real_restarts: number;
  ready_for_hang_recovery: boolean;
  checks: RecoveryCheckItem[];
  prohibited_reasons: string[];
  crash_supervisor_note: string;
  hang_recovery_note: string;
  disconnect_warning: string;
}

export function isValidHealthPort(port: number): boolean {
  return Number.isInteger(port) && port >= 1 && port <= 65535 && port !== 9088 && port !== 9089;
}

export interface PermissionDraft {
  preset: PermissionPreset;
  allowManual: boolean;
  autoRestartHang: boolean;
  healthPort: number;
  autoRateLimit: boolean;
  autoRevokeRateLimit: boolean;
  minRate: number;
  maxRate: number;
  maxDurationSecs: number;
  cooldownSecs: number;
  maxPerHour: number;
}

/** 构造 `agent permissions set` 参数；模式切为 read_only 时不会误带自动开启项。 */
export function buildPermissionSetArgs(stateDir: string, draft: PermissionDraft): string[] {
  const args = ['agent', 'permissions', 'set', '--state-dir', stateDir, '--preset', draft.preset];
  if (draft.preset === 'controlled_auto') {
    args.push(
      `--allow-manual-adjustment=${draft.allowManual ? 'true' : 'false'}`,
      `--auto-restart-hang=${draft.autoRestartHang ? 'true' : 'false'}`,
      `--auto-rate-limit=${draft.autoRateLimit ? 'true' : 'false'}`,
      `--auto-revoke-rate-limit=${draft.autoRevokeRateLimit ? 'true' : 'false'}`,
      '--auto-dry-run=true',
      '--min-rate', String(draft.minRate),
      '--max-rate', String(draft.maxRate),
      '--max-duration', String(draft.maxDurationSecs),
      '--cooldown', String(draft.cooldownSecs),
      '--max-per-hour', String(draft.maxPerHour),
    );
    if (draft.healthPort > 0) {
      args.push('--health-port', String(draft.healthPort));
    }
  } else if (draft.preset === 'manual_approval' && draft.healthPort > 0) {
    args.push('--health-port', String(draft.healthPort));
  }
  args.push('--yes');
  return args;
}

export function validatePermissionDraft(draft: PermissionDraft): string | null {
  if (draft.preset === 'controlled_auto' && draft.autoRestartHang && !isValidHealthPort(draft.healthPort)) {
    return 'invalid_health_port';
  }
  if (draft.minRate < 1 || draft.maxRate < draft.minRate || draft.maxRate > 100000) {
    return 'invalid_rate_bounds';
  }
  if (draft.maxDurationSecs < 60 || draft.maxDurationSecs > 3600) {
    return 'invalid_duration';
  }
  if (draft.cooldownSecs < 60 || draft.cooldownSecs > 86400) {
    return 'invalid_cooldown';
  }
  if (draft.maxPerHour < 1 || draft.maxPerHour > 12) {
    return 'invalid_hourly_cap';
  }
  return null;
}

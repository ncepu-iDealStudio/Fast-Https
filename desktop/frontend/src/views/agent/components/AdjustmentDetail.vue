<script setup lang="ts">
/**
 * 9E 优化建议与人工调节详情：
 * - 并列展示「发现异常的站点」与「实际修改范围」及全体受影响站点（9E.7）
 * - 预览差异、确认批准、核对生效值（9E.3）
 * - 同实例前后业务效果与逐站点对照（9E.4 / 9E.7）
 * - 人工确认撤销与管理员改值冲突保护（9E.5）
 */
import { computed, onMounted, ref, watch } from 'vue';
import {
  AlertTriangle,
  ArrowLeft,
  CheckCircle2,
  GitFork,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
} from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import {
  canApproveAdjustment,
  canRevokeAdjustment,
  formatRateValue,
  formatRemainingSecs,
  formatSignedMs,
  formatSignedPoints,
  formatSignedRatioPct,
  summarizeEffectRisk,
  type AdjustmentEffectComparison,
  type AdjustmentItem,
  type AdjustmentPolicyView,
  type AdjustmentPreviewResult,
  type LiveControlState,
} from '../adjustments';

const props = defineProps<{
  stateDir: string;
  adjustmentId: string;
}>();

const emit = defineEmits<{
  back: [];
  changed: [];
  select: [adjustmentId: string];
}>();

const { t } = useI18n();
const loading = ref(false);
const busy = ref('');
const error = ref('');
const notice = ref('');

const item = ref<AdjustmentItem | null>(null);
const effect = ref<AdjustmentEffectComparison | null>(null);
const policy = ref<AdjustmentPolicyView | undefined>(undefined);
const liveControl = ref<LiveControlState | undefined>(undefined);
const preview = ref<AdjustmentPreviewResult | null>(null);
const approveDialog = ref(false);
const revokeDialog = ref(false);

const riskSummary = computed(() => summarizeEffectRisk(effect.value));
const canApprove = computed(() => (item.value ? canApproveAdjustment(item.value, policy.value) : false));
const canRevoke = computed(() => (item.value ? canRevokeAdjustment(item.value) : false));

async function load(): Promise<void> {
  if (!props.stateDir || !props.adjustmentId) return;
  loading.value = true;
  error.value = '';
  try {
    const res = await runCommand([
      'agent', 'adjustments', 'get', props.adjustmentId,
      '--state-dir', props.stateDir,
    ]);
    const data = res.data as {
      adjustment?: AdjustmentItem;
      effect?: AdjustmentEffectComparison;
      policy?: AdjustmentPolicyView;
      live_control?: LiveControlState;
    };
    item.value = data.adjustment ?? null;
    effect.value = data.effect ?? null;
    policy.value = data.policy;
    liveControl.value = data.live_control;
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    loading.value = false;
  }
}

onMounted(() => { void load(); });
watch(() => props.adjustmentId, () => {
  preview.value = null;
  notice.value = '';
  void load();
});

async function openApprovePreview(): Promise<void> {
  if (!item.value || busy.value) return;
  busy.value = 'preview';
  error.value = '';
  try {
    const res = await runCommand([
      'agent', 'adjustments', 'preview', item.value.adjustment_id,
      '--state-dir', props.stateDir,
    ]);
    preview.value = res.data as AdjustmentPreviewResult;
    approveDialog.value = true;
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function confirmApprove(): Promise<void> {
  if (!item.value || busy.value) return;
  busy.value = 'approve';
  error.value = '';
  notice.value = '';
  try {
    await runCommand([
      'agent', 'adjustments', 'approve', item.value.adjustment_id,
      '--state-dir', props.stateDir, '--yes',
    ]);
    approveDialog.value = false;
    preview.value = null;
    notice.value = t('agent.adj.approvedNotice');
    emit('changed');
    await load();
  } catch (e) {
    error.value = messageOf(e);
    approveDialog.value = false;
    await load();
  } finally {
    busy.value = '';
  }
}

async function confirmRevoke(): Promise<void> {
  if (!item.value || busy.value) return;
  busy.value = 'revoke';
  error.value = '';
  notice.value = '';
  try {
    await runCommand([
      'agent', 'adjustments', 'revoke', item.value.adjustment_id,
      '--state-dir', props.stateDir, '--yes',
    ]);
    revokeDialog.value = false;
    notice.value = t('agent.adj.revokedNotice');
    emit('changed');
    await load();
  } catch (e) {
    error.value = messageOf(e);
    revokeDialog.value = false;
    await load();
  } finally {
    busy.value = '';
  }
}

async function spawnGlobalPlan(): Promise<void> {
  if (!item.value || busy.value) return;
  busy.value = 'global';
  error.value = '';
  try {
    const res = await runCommand([
      'agent', 'adjustments', 'create-global', item.value.adjustment_id,
      '--state-dir', props.stateDir, '--yes',
    ]);
    const nextId = (res.data as { global_adjustment?: { adjustment_id?: string } } | undefined)?.global_adjustment?.adjustment_id;
    emit('changed');
    if (nextId) emit('select', nextId);
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

function fmtPct(ratio?: number): string {
  if (ratio == null || !Number.isFinite(ratio)) return '—';
  return `${(ratio * 100).toFixed(1)}%`;
}

function fmtMs(v?: number): string {
  if (v == null || !Number.isFinite(v)) return '—';
  return `${v.toFixed(0)} ms`;
}
</script>

<template>
  <div class="adj-detail">
    <div class="row">
      <FhButton size="small" @click="emit('back')">
        <ArrowLeft :size="14" />{{ t('agent.adj.back') }}
      </FhButton>
      <b class="grow mono">{{ adjustmentId }}</b>
      <FhButton size="small" :loading="loading" @click="load">
        <RefreshCw :size="13" />{{ t('agent.refresh') }}
      </FhButton>
    </div>

    <div v-if="error" class="warning" role="alert"><ShieldAlert :size="15" /><span>{{ error }}</span></div>
    <div v-if="notice" class="probe-once-res" role="status"><CheckCircle2 :size="14" class="good" /><span>{{ notice }}</span></div>

    <template v-if="item">
      <!-- 基本摘要与操作按钮 -->
      <section class="box">
        <div class="row">
          <span class="fault-pill fault-pill--info">{{ t(`agent.adj.status.${item.status}`) }}</span>
          <span class="fault-pill" :class="item.mode === 'controllable' ? 'fault-pill--ok' : ''">
            {{ item.mode === 'controllable' ? t('agent.adj.controllable') : t('agent.adj.advisoryOnly') }}
          </span>
          <b class="grow">{{ t(`agent.adj.kind.${item.kind}`) }}</b>
          <FhButton
            v-if="item.status === 'suggested' && item.kind === 'global_rate_limit' && !item.scope_mismatch"
            size="small"
            variant="primary"
            :loading="busy === 'preview'"
            :disabled="!!busy || !canApprove"
            @click="openApprovePreview"
          >
            <ShieldCheck :size="14" />{{ t('agent.adj.previewAndApprove') }}
          </FhButton>
          <FhButton
            v-if="!item.expired && item.scope_mismatch && item.status === 'suggested' && (item.proposed_value.rate ?? 0) > 0"
            size="small"
            variant="primary"
            :loading="busy === 'global'"
            :disabled="!!busy"
            @click="spawnGlobalPlan"
          >
            <GitFork :size="14" />{{ t('agent.adj.createGlobalPlan') }}
          </FhButton>
          <FhButton
            v-if="canRevoke"
            size="small"
            variant="primary"
            :disabled="!!busy"
            @click="revokeDialog = true"
          >
            <RotateCcw :size="14" />{{ t('agent.adj.revokeNow') }}
          </FhButton>
        </div>

        <div v-if="item.scope_mismatch" class="warning" role="alert">
          <AlertTriangle :size="15" />
          <span>{{ t('agent.adj.scopeMismatchExplain') }}</span>
        </div>
        <div v-if="item.status === 'expired_pending_revoke'" class="warning" role="status">
          <AlertTriangle :size="15" />
          <span>{{ t('agent.adj.expiredPendingRevokeHint') }}</span>
        </div>
        <div v-if="item.review_reason" class="warning" role="status">
          <AlertTriangle :size="15" />
          <span>{{ item.review_reason }}</span>
        </div>

        <!-- 9E.7 并列作用域与受影响站点 -->
        <div class="detail-grid">
          <div class="detail-card">
            <small>{{ t('agent.adj.detectedSite') }}</small>
            <b class="mono">{{ item.detected_site || t('agent.adj.instanceWide') }}</b>
            <small>{{ t('agent.adj.actualScope') }}: <span class="mono">{{ item.target_scope }}</span></small>
            <small>{{ t('agent.adj.affectedSites') }}: <span class="mono">{{ item.affected_sites.join(', ') || '—' }}</span></small>
          </div>
          <div class="detail-card">
            <small>{{ t('agent.adj.paramDiff') }} ({{ item.unit || item.target_param }})</small>
            <p class="mono">{{ t('agent.adj.currentVal') }}: {{ formatRateValue(item.current_value) }}</p>
            <p class="mono">{{ t('agent.adj.proposedVal') }}: {{ formatRateValue(item.proposed_value) }}</p>
            <p v-if="(item.applied_value.rate ?? 0) > 0" class="mono">
              {{ t('agent.adj.appliedVal') }}: {{ formatRateValue(item.applied_value) }}
            </p>
            <p class="mono">
              {{ t('agent.adj.diskConfig') }}: {{ formatRateValue(item.config_value) }}
            </p>
          </div>
        </div>

        <ul class="detail-list">
          <li><b>{{ t('agent.adj.benefit') }}：</b><span>{{ item.benefit }}</span></li>
          <li><b>{{ t('agent.adj.risk') }}：</b><span>{{ item.risk }}</span></li>
          <li><b>{{ t('agent.adj.invalidation') }}：</b><span>{{ item.invalidation_condition }}</span></li>
          <li><b>{{ t('agent.adj.revokeCond') }}：</b><span>{{ item.revoke_condition }}</span></li>
          <li>
            <b>{{ t('agent.adj.instanceMeta') }}：</b>
            <span class="mono">
              PID {{ item.server_pid || '—' }} · gen {{ item.config_generation }} ·
              {{ t('agent.adj.duration') }} {{ item.duration_seconds ? `${item.duration_seconds}s` : '—' }}
              <template v-if="item.status === 'active' || item.status === 'expired_pending_revoke'">
                · {{ t('agent.adj.remainingObserve') }} {{ formatRemainingSecs(item.remaining_observe_seconds) }}
              </template>
            </span>
          </li>
        </ul>
      </section>

      <!-- 9E.4 & 9E.7 同实例前后效果对照与逐站点对比 -->
      <section v-if="effect && effect.available" class="box">
        <div class="row">
          <b class="grow">{{ t('agent.adj.effectTitle') }}</b>
          <span
            class="fault-pill"
            :class="{
              'fault-pill--ok': riskSummary.tone === 'ok',
              'fault-pill--warning': riskSummary.tone === 'warn',
              'fault-pill--critical': riskSummary.tone === 'error',
            }"
          >
            {{ t(`agent.adj.verdict.${effect.verdict}`) }}
          </span>
          <small class="mono">{{ t('agent.adj.windowSecs', { n: effect.window_seconds }) }}</small>
        </div>

        <div
          v-if="riskSummary.tone === 'error' || riskSummary.tone === 'warn'"
          class="warning"
          role="alert"
        >
          <AlertTriangle :size="15" />
          <span class="grow">{{ effect.summary }}</span>
          <FhButton v-if="canRevoke" size="small" variant="primary" @click="revokeDialog = true">
            {{ t('agent.adj.revokeNow') }}
          </FhButton>
        </div>
        <p v-else>{{ effect.summary }}</p>

        <div class="adj-table-wrap">
          <table class="adj-table">
            <thead>
              <tr>
                <th>{{ t('agent.adj.colMetric') }}</th>
                <th>{{ t('agent.adj.colBefore') }}</th>
                <th>{{ t('agent.adj.colAfter') }}</th>
                <th>{{ t('agent.adj.colDelta') }}</th>
              </tr>
            </thead>
            <tbody class="mono">
              <tr>
                <td>{{ t('agent.adj.metricCompleted') }}</td>
                <td>{{ effect.before.completed_responses }}</td>
                <td>{{ effect.after.completed_responses }}</td>
                <td>{{ formatSignedRatioPct(effect.traffic_delta_ratio) }}</td>
              </tr>
              <tr>
                <td>{{ t('agent.adj.metricRejected') }}</td>
                <td>{{ effect.before.rejected_total }}</td>
                <td>{{ effect.after.rejected_total }}</td>
                <td>{{ effect.rejected_delta_diff > 0 ? `+${effect.rejected_delta_diff}` : effect.rejected_delta_diff }}</td>
              </tr>
              <tr>
                <td>P95</td>
                <td>{{ fmtMs(effect.before.p95_le_ms) }}</td>
                <td>{{ fmtMs(effect.after.p95_le_ms) }}</td>
                <td>{{ formatSignedMs(effect.p95_delta_ms) }}</td>
              </tr>
              <tr>
                <td>5xx</td>
                <td>{{ fmtPct(effect.before.http_5xx_ratio) }}</td>
                <td>{{ fmtPct(effect.after.http_5xx_ratio) }}</td>
                <td>{{ formatSignedPoints(effect.error_delta_points) }}</td>
              </tr>
              <tr>
                <td>Host CPU</td>
                <td>{{ fmtPct(effect.before.host_cpu_mean) }}</td>
                <td>{{ fmtPct(effect.after.host_cpu_mean) }}</td>
                <td>{{ formatSignedPoints(effect.cpu_delta_points) }}</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 9E.7 逐站点观察期对照 -->
        <template v-if="effect.site_comparisons?.length">
          <b>{{ t('agent.adj.siteImpactTitle') }}</b>
          <div class="adj-table-wrap">
            <table class="adj-table">
              <thead>
                <tr>
                  <th>{{ t('agent.adj.colSite') }}</th>
                  <th>P95</th>
                  <th>{{ t('agent.adj.metricCompleted') }}</th>
                  <th>5xx</th>
                  <th>{{ t('agent.adj.metricRejected') }}</th>
                  <th>{{ t('agent.adj.colSiteStatus') }}</th>
                </tr>
              </thead>
              <tbody class="mono">
                <tr v-for="sc in effect.site_comparisons" :key="sc.site_key" :class="{ 'is-regressed': sc.regressed }">
                  <td>{{ sc.site_key }}</td>
                  <td>{{ fmtMs(sc.before.p95_le_ms) }} → {{ fmtMs(sc.after.p95_le_ms) }}</td>
                  <td>{{ sc.before.completed_responses }} → {{ sc.after.completed_responses }}</td>
                  <td>{{ fmtPct(sc.before.http_5xx_ratio) }} → {{ fmtPct(sc.after.http_5xx_ratio) }}</td>
                  <td>{{ sc.before.rejected_total }} → {{ sc.after.rejected_total }}</td>
                  <td>
                    <span v-if="sc.regressed" class="fault-pill fault-pill--critical">{{ sc.regression_reason }}</span>
                    <span v-else class="fault-pill fault-pill--ok">{{ t('agent.adj.siteOk') }}</span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>

        <div v-if="effect.concurrent_changes?.length">
          <small>{{ t('agent.adj.concurrentChanges') }}: {{ effect.concurrent_changes.join(' · ') }}</small>
        </div>
      </section>
    </template>

    <!-- 9E.3 预览并批准确认框 -->
    <FhDialog
      :open="approveDialog"
      :title="t('agent.adj.approveTitle')"
      :description="t('agent.adj.approveDesc')"
      @update:open="(v) => { approveDialog = v; }"
    >
      <div v-if="preview" class="detail-confirm">
        <p><b>{{ t('agent.adj.detectedSite') }}：</b><span class="mono">{{ preview.adjustment.detected_site || t('agent.adj.instanceWide') }}</span></p>
        <p><b>{{ t('agent.adj.actualScope') }}：</b><span class="mono">{{ preview.adjustment.target_scope }}</span></p>
        <p><b>{{ t('agent.adj.affectedSites') }}：</b><span class="mono">{{ preview.adjustment.affected_sites.join(', ') || '—' }}</span></p>
        <p>
          <b>{{ t('agent.adj.paramDiff') }}：</b>
          <span class="mono">{{ formatRateValue(preview.adjustment.current_value) }} → {{ formatRateValue(preview.adjustment.proposed_value) }}</span>
        </p>
        <p><b>{{ t('agent.adj.restorePlan') }}：</b><span>{{ preview.restore_plan }}</span></p>
        <div v-if="preview.block_reasons.length" class="warning">
          <AlertTriangle :size="14" />
          <div>
            <div v-for="r in preview.block_reasons" :key="r">{{ r }}</div>
          </div>
        </div>
      </div>
      <template #footer>
        <FhButton :disabled="!!busy" @click="approveDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton
          variant="primary"
          :loading="busy === 'approve'"
          :disabled="!preview?.can_approve"
          @click="confirmApprove"
        >
          {{ t('agent.adj.confirmApprove') }}
        </FhButton>
      </template>
    </FhDialog>

    <!-- 9E.5 人工确认撤销弹窗 -->
    <FhDialog
      :open="revokeDialog"
      :title="t('agent.adj.revokeTitle')"
      :description="t('agent.adj.revokeDesc')"
      @update:open="(v) => { revokeDialog = v; }"
    >
      <div v-if="item" class="detail-confirm">
        <p>
          <b>{{ t('agent.adj.appliedVal') }}：</b>
          <span class="mono">{{ formatRateValue(item.applied_value.rate ? item.applied_value : item.proposed_value) }}</span>
        </p>
        <p>
          <b>{{ t('agent.adj.restoreTarget') }}：</b>
          <span class="mono">
            {{ item.previous_overlay_active ? formatRateValue(item.current_value) : `${t('agent.adj.inheritedConfig')} (${formatRateValue(item.config_value)})` }}
          </span>
        </p>
        <p>{{ t('agent.adj.adminGuardHint') }}</p>
      </div>
      <template #footer>
        <FhButton :disabled="!!busy" @click="revokeDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'revoke'" @click="confirmRevoke">
          {{ t('agent.adj.confirmRevoke') }}
        </FhButton>
      </template>
    </FhDialog>
  </div>
</template>

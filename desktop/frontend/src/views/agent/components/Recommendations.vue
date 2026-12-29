<script setup lang="ts">
/**
 * 9E 优化建议列表与能力矩阵：展示每类调节的可控边界、只读/人工批准授权状态、
 * 单站点作用域提示、生效中策略余时与直达监控/日志/缓存入口。
 */
import { computed, ref } from 'vue';
import {
  AlertTriangle,
  CheckCircle2,
  Eye,
  GitFork,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
} from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import type { PaneKey } from '../../../stores/app';
import {
  canApproveAdjustment,
  canRevokeAdjustment,
  filterAdjustments,
  formatRateValue,
  formatRemainingSecs,
  type AdjustmentFilter,
  type AdjustmentItem,
  type AdjustmentPolicyView,
  type ControlCapability,
  type LiveControlState,
} from '../adjustments';

const props = defineProps<{
  stateDir: string;
  items: AdjustmentItem[];
  policy?: AdjustmentPolicyView;
  capabilities: ControlCapability[];
  liveControl?: LiveControlState;
  loading: boolean;
}>();

const emit = defineEmits<{
  refresh: [];
  select: [adjustmentId: string];
  'open-pane': [pane: PaneKey];
}>();

const { t } = useI18n();
const filter = ref<AdjustmentFilter>('all');
const busy = ref('');
const notice = ref('');
const error = ref('');
const policyDialog = ref(false);
const pendingPolicyAllow = ref(false);
const globalConfirm = ref<AdjustmentItem | null>(null);
const ignoreConfirm = ref<AdjustmentItem | null>(null);

const filters: readonly AdjustmentFilter[] = ['all', 'suggested', 'active', 'review', 'history'];
const filtered = computed(() => filterAdjustments(props.items, filter.value));

function statusTone(status: string): string {
  switch (status) {
    case 'active':
      return 'fault-pill--info';
    case 'expired_pending_revoke':
    case 'review':
      return 'fault-pill--warning';
    case 'revoked':
      return 'fault-pill--ok';
    default:
      return '';
  }
}

function openPolicyToggle(): void {
  pendingPolicyAllow.value = !(props.policy?.allow_manual_adjustment ?? false);
  policyDialog.value = true;
}

async function savePolicy(): Promise<void> {
  if (busy.value) return;
  busy.value = 'policy';
  error.value = '';
  notice.value = '';
  try {
    await runCommand([
      'agent', 'adjustments', 'policy',
      `--allow-manual-adjustment=${pendingPolicyAllow.value ? 'true' : 'false'}`,
      '--yes',
    ]);
    policyDialog.value = false;
    notice.value = pendingPolicyAllow.value
      ? t('agent.adj.policyEnabledNotice')
      : t('agent.adj.policyDisabledNotice');
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function evaluateNow(): Promise<void> {
  if (busy.value || !props.stateDir) return;
  busy.value = 'evaluate';
  error.value = '';
  notice.value = '';
  try {
    const res = await runCommand(['agent', 'adjustments', 'evaluate', '--state-dir', props.stateDir]);
    const data = res.data as { created?: unknown[]; evaluated_rows?: number } | undefined;
    const n = data?.created?.length ?? 0;
    notice.value = t('agent.adj.evaluatedNotice', { rows: data?.evaluated_rows ?? 0, n });
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function reconcileAll(): Promise<void> {
  if (busy.value || !props.stateDir) return;
  busy.value = 'reconcile';
  error.value = '';
  notice.value = '';
  try {
    const res = await runCommand(['agent', 'adjustments', 'reconcile', '--state-dir', props.stateDir, '--yes']);
    const data = res.data as { changes?: unknown[] } | undefined;
    notice.value = t('agent.adj.reconciledNotice', { n: data?.changes?.length ?? 0 });
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function confirmCreateGlobal(): Promise<void> {
  const src = globalConfirm.value;
  if (!src || busy.value || !props.stateDir) return;
  busy.value = 'global';
  error.value = '';
  notice.value = '';
  try {
    const res = await runCommand([
      'agent', 'adjustments', 'create-global', src.adjustment_id,
      '--state-dir', props.stateDir, '--yes',
    ]);
    globalConfirm.value = null;
    const nextId = (res.data as { global_adjustment?: { adjustment_id?: string } } | undefined)?.global_adjustment?.adjustment_id;
    emit('refresh');
    if (nextId) emit('select', nextId);
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function confirmIgnore(): Promise<void> {
  const item = ignoreConfirm.value;
  if (!item || busy.value || !props.stateDir) return;
  busy.value = 'ignore';
  error.value = '';
  try {
    await runCommand([
      'agent', 'adjustments', 'ignore', item.adjustment_id,
      '--state-dir', props.stateDir, '--yes',
    ]);
    ignoreConfirm.value = null;
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}
</script>

<template>
  <div class="adj-page">
    <!-- 顶部策略与可控能力矩阵 -->
    <section class="box">
      <div class="row">
        <SlidersHorizontal :size="16" />
        <b class="grow">{{ t('agent.adj.title') }}</b>
        <span class="fault-pill" :class="policy?.allow_manual_adjustment ? 'fault-pill--info' : ''">
          {{ policy?.allow_manual_adjustment ? t('agent.adj.modeManual') : t('agent.adj.modeReadOnly') }}
        </span>
        <FhButton size="small" :disabled="!!busy" @click="openPolicyToggle">
          {{ policy?.allow_manual_adjustment ? t('agent.adj.switchReadOnly') : t('agent.adj.enableManual') }}
        </FhButton>
        <FhButton size="small" :loading="busy === 'evaluate'" :disabled="!!busy || !stateDir" @click="evaluateNow">
          <Sparkles :size="13" />{{ t('agent.adj.evaluate') }}
        </FhButton>
        <FhButton size="small" :loading="busy === 'reconcile'" :disabled="!!busy || !stateDir" @click="reconcileAll">
          <RefreshCw :size="13" />{{ t('agent.adj.reconcile') }}
        </FhButton>
      </div>
      <p>{{ t('agent.adj.desc') }}</p>

      <div v-if="policy?.maintenance_active" class="warning" role="status">
        <AlertTriangle :size="15" />
        <span>{{ t('agent.adj.maintenanceBlocked') }}</span>
      </div>

      <!-- 9E.2 能力矩阵与当前生效限流对照 -->
      <div class="adj-cap-grid">
        <div v-for="cap in capabilities" :key="cap.kind" class="adj-cap-card">
          <div class="row">
            <component :is="cap.mode === 'controllable' ? ShieldCheck : Eye" :size="14" />
            <b class="grow">{{ t(`agent.adj.kind.${cap.kind}`) }}</b>
            <span class="fault-pill" :class="cap.mode === 'controllable' ? 'fault-pill--ok' : ''">
              {{ cap.mode === 'controllable' ? t('agent.adj.controllable') : t('agent.adj.advisoryOnly') }}
            </span>
          </div>
          <small v-if="cap.unit" class="mono">{{ t('agent.adj.scopeLabel') }}: {{ cap.scope }} · {{ cap.unit }}</small>
          <small>{{ cap.reason }}</small>
        </div>
      </div>

      <div v-if="liveControl?.ok" class="probe-once-res">
        <span>{{ t('agent.adj.liveRateTitle') }}</span>
        <b class="mono">
          {{ liveControl.rate_limit.rate > 0 ? `${liveControl.rate_limit.rate} req/s / IP · burst ${liveControl.rate_limit.burst}` : t('agent.adj.unlimited') }}
        </b>
        <span class="fault-pill" :class="liveControl.rate_limit.overlay_active ? 'fault-pill--warning' : 'fault-pill--ok'">
          {{ liveControl.rate_limit.overlay_active ? t('agent.adj.overlayActive') : t('agent.adj.inheritedConfig') }}
        </span>
        <small class="mono">
          {{ t('agent.adj.diskConfig') }}:
          {{ liveControl.rate_limit.config_rate > 0 ? `${liveControl.rate_limit.config_rate}/${liveControl.rate_limit.config_burst}` : t('agent.adj.unlimited') }}
          · PID {{ liveControl.server.pid }} · gen {{ liveControl.server.config_generation }}
        </small>
      </div>
    </section>

    <div v-if="error" class="warning" role="alert"><ShieldAlert :size="15" /><span>{{ error }}</span></div>
    <div v-if="notice" class="probe-once-res" role="status"><CheckCircle2 :size="14" class="good" /><span>{{ notice }}</span></div>

    <!-- 筛选栏与列表 -->
    <section class="box">
      <div class="row">
        <div class="incident-filters grow">
          <button
            v-for="f in filters"
            :key="f"
            type="button"
            :aria-pressed="filter === f"
            @click="filter = f"
          >
            {{ t(`agent.adj.filter.${f}`) }}
          </button>
        </div>
        <small class="mono">{{ filtered.length }} / {{ items.length }}</small>
      </div>

      <p v-if="!filtered.length">{{ t('agent.adj.empty') }}</p>

      <div v-else class="adj-list">
        <article v-for="item in filtered" :key="item.adjustment_id" class="adj-card">
          <div class="row">
            <span class="fault-pill" :class="statusTone(item.status)">
              {{ t(`agent.adj.status.${item.status}`) }}
            </span>
            <span class="fault-pill" :class="item.mode === 'controllable' ? 'fault-pill--ok' : ''">
              {{ item.mode === 'controllable' ? t('agent.adj.controllable') : t('agent.adj.advisoryOnly') }}
            </span>
            <span v-if="item.scope_mismatch" class="fault-pill fault-pill--critical">
              {{ t('agent.adj.scopeMismatchBadge') }}
            </span>
            <span v-if="item.expired" class="fault-pill fault-pill--warning">
              {{ t('agent.adj.expiredBadge') }}
            </span>
            <b class="grow">{{ t(`agent.adj.kind.${item.kind}`) }}</b>
            <small class="mono">{{ item.adjustment_id }}</small>
          </div>

          <div class="adj-kv">
            <div>
              <small>{{ t('agent.adj.detectedSite') }}</small>
              <span class="mono">{{ item.detected_site || t('agent.adj.instanceWide') }}</span>
            </div>
            <div>
              <small>{{ t('agent.adj.actualScope') }}</small>
              <span class="mono">{{ item.target_scope }}</span>
            </div>
            <div>
              <small>{{ t('agent.adj.currentVal') }}</small>
              <span class="mono">{{ formatRateValue(item.current_value) }}</span>
            </div>
            <div>
              <small>{{ t('agent.adj.proposedVal') }}</small>
              <span class="mono">{{ formatRateValue(item.proposed_value) }}</span>
            </div>
          </div>

          <p v-if="item.benefit"><b>{{ t('agent.adj.benefit') }}：</b>{{ item.benefit }}</p>
          <p v-if="item.risk"><b>{{ t('agent.adj.risk') }}：</b>{{ item.risk }}</p>
          <p v-if="item.status === 'active' || item.status === 'expired_pending_revoke'" class="mono">
            {{ t('agent.adj.remainingObserve') }}: {{ formatRemainingSecs(item.remaining_observe_seconds) }}
            <span v-if="item.observe_until"> · {{ t('agent.adj.observeUntil') }} {{ item.observe_until }}</span>
          </p>
          <p v-if="item.review_reason" class="warning">
            <AlertTriangle :size="14" /><span>{{ item.review_reason }}</span>
          </p>

          <div class="row">
            <FhButton size="small" variant="primary" @click="emit('select', item.adjustment_id)">
              {{ canApproveAdjustment(item, policy) ? t('agent.adj.previewAndApprove') : t('agent.adj.inspectDetail') }}
            </FhButton>
            <FhButton
              v-if="!item.expired && item.scope_mismatch && item.status === 'suggested' && (item.proposed_value.rate ?? 0) > 0"
              size="small"
              :disabled="!!busy"
              @click="globalConfirm = item"
            >
              <GitFork :size="13" />{{ t('agent.adj.createGlobalPlan') }}
            </FhButton>
            <FhButton
              v-if="canRevokeAdjustment(item)"
              size="small"
              @click="emit('select', item.adjustment_id)"
            >
              {{ t('agent.adj.openRevoke') }}
            </FhButton>
            <FhButton
              v-if="item.status === 'suggested'"
              size="small"
              :disabled="!!busy"
              @click="ignoreConfirm = item"
            >
              {{ t('agent.adj.ignore') }}
            </FhButton>
            <FhButton
              v-if="item.kind === 'memory_growth'"
              size="small"
              @click="emit('open-pane', 'monitor')"
            >
              {{ t('agent.adj.gotoMonitor') }}
            </FhButton>
            <FhButton
              v-if="item.kind === 'memory_growth' || item.kind === 'disk_low'"
              size="small"
              @click="emit('open-pane', 'cache')"
            >
              {{ t('agent.adj.gotoCache') }}
            </FhButton>
            <FhButton
              v-if="item.kind === 'disk_low'"
              size="small"
              @click="emit('open-pane', 'logs')"
            >
              {{ t('agent.adj.gotoLogs') }}
            </FhButton>
          </div>
        </article>
      </div>
    </section>

    <!-- 授权开关确认弹窗 -->
    <FhDialog
      :open="policyDialog"
      :title="pendingPolicyAllow ? t('agent.adj.enableManual') : t('agent.adj.switchReadOnly')"
      :description="pendingPolicyAllow ? t('agent.adj.enableManualHint') : t('agent.adj.switchReadOnlyHint')"
      @update:open="(v) => { policyDialog = v; }"
    >
      <p class="mono">{{ t('agent.adj.policySource') }}: {{ policy?.config_source || 'default' }}</p>
      <template #footer>
        <FhButton :disabled="!!busy" @click="policyDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'policy'" @click="savePolicy">
          {{ t('common.ok') }}
        </FhButton>
      </template>
    </FhDialog>

    <!-- 9E.7 单独生成全局计划确认弹窗 -->
    <FhDialog
      :open="!!globalConfirm"
      :title="t('agent.adj.createGlobalPlan')"
      :description="t('agent.adj.createGlobalHint')"
      @update:open="(v) => { if (!v) globalConfirm = null; }"
    >
      <div v-if="globalConfirm" class="detail-confirm">
        <p><b>{{ t('agent.adj.detectedSite') }}：</b><span class="mono">{{ globalConfirm.detected_site }}</span></p>
        <p><b>{{ t('agent.adj.actualScope') }}：</b><span class="mono">{{ globalConfirm.target_scope }}</span></p>
        <p><b>{{ t('agent.adj.affectedSites') }}：</b><span class="mono">{{ globalConfirm.affected_sites.join(', ') || '—' }}</span></p>
        <p>{{ t('agent.adj.createGlobalNoAuto') }}</p>
      </div>
      <template #footer>
        <FhButton :disabled="!!busy" @click="globalConfirm = null">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'global'" @click="confirmCreateGlobal">
          {{ t('agent.adj.createGlobalConfirm') }}
        </FhButton>
      </template>
    </FhDialog>

    <!-- 忽略确认弹窗 -->
    <FhDialog
      :open="!!ignoreConfirm"
      :title="t('agent.adj.ignore')"
      :description="t('agent.adj.ignoreHint')"
      @update:open="(v) => { if (!v) ignoreConfirm = null; }"
    >
      <template #footer>
        <FhButton :disabled="!!busy" @click="ignoreConfirm = null">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'ignore'" @click="confirmIgnore">
          {{ t('agent.adj.ignore') }}
        </FhButton>
      </template>
    </FhDialog>
  </div>
</template>

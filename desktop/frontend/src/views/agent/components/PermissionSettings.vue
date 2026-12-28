<script setup lang="ts">
/**
 * 9F.1 按能力授权 + 9F.5 分项自动调节参数边界 + 9F.6 紧急停用。
 * 模式切换绝不批量放开未验证操作；撤销授权与紧急停用均列出进行中和待恢复的临时策略。
 */
import { computed, reactive, ref, watch } from 'vue';
import {
  AlertTriangle,
  CheckCircle2,
  OctagonAlert,
  Play,
  ShieldAlert,
  ShieldCheck,
} from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import type { AdjustmentItem } from '../adjustments';
import {
  buildPermissionSetArgs,
  validatePermissionDraft,
  type PermissionDraft,
  type PermissionPreset,
  type PermissionsView,
} from '../automation';

const props = defineProps<{
  desktopManaged: boolean;
  stateDir: string;
  permissions?: PermissionsView;
  activeAdjustments: AdjustmentItem[];
}>();

const emit = defineEmits<{
  refresh: [];
  'open-adjustment': [adjustmentId: string];
}>();

const { t } = useI18n();
const desktopSession = computed(() => props.desktopManaged || props.permissions?.desktop_session);
const capabilities = computed(() => (props.permissions?.capabilities ?? []).map(c => {
  if (!desktopSession.value || !['hang_restart', 'global_rate_limit_auto', 'global_rate_limit_auto_revoke'].includes(c.id)) return c;
  return { ...c, mode: 'desktop_read_only', effective: false, source: 'desktop_session', note: t('agent.perm.desktopOnly') };
}));
const busy = ref('');
const error = ref('');
const notice = ref('');
const saveDialog = ref(false);
const pauseDialog = ref(false);

const draft = reactive<PermissionDraft>({
  preset: 'read_only',
  allowManual: false,
  autoRestartHang: false,
  healthPort: 0,
  autoRateLimit: false,
  autoRevokeRateLimit: false,
  minRate: 5,
  maxRate: 5000,
  maxDurationSecs: 900,
  cooldownSecs: 600,
  maxPerHour: 2,
});

const savedDraft = ref('');
const editing = computed(() => savedDraft.value !== '' && JSON.stringify(draft) !== savedDraft.value);

function syncFromProps(p?: PermissionsView): void {
  if (!p) return;
  draft.preset = (p.preset === 'manual_approval' || p.preset === 'controlled_auto' ? p.preset : 'read_only');
  draft.allowManual = p.allow_manual_adjustment;
  draft.autoRestartHang = p.auto_restart_hang;
  draft.healthPort = p.health_port;
  draft.autoRateLimit = p.auto_rate_limit;
  draft.autoRevokeRateLimit = p.auto_revoke_rate_limit;
  draft.minRate = p.bounds?.min_rate || 5;
  draft.maxRate = p.bounds?.max_rate || 5000;
  draft.maxDurationSecs = p.bounds?.max_duration_seconds || 900;
  draft.cooldownSecs = p.bounds?.cooldown_seconds || 600;
  draft.maxPerHour = p.bounds?.max_executions_per_hour || 2;
  savedDraft.value = JSON.stringify(draft);
}

watch([() => props.stateDir, () => props.permissions], ([dir, permissions], [previous]) => {
  if (dir !== previous) savedDraft.value = '';
  if (!editing.value && !saveDialog.value) syncFromProps(permissions);
}, { immediate: true });

const validationErr = computed(() => validatePermissionDraft(draft));
const presets: readonly PermissionPreset[] = ['read_only', 'manual_approval', 'controlled_auto'];

function pickPreset(p: PermissionPreset): void {
  draft.preset = p;
  if (p === 'read_only') {
    draft.allowManual = false;
    draft.autoRestartHang = false;
    draft.autoRateLimit = false;
    draft.autoRevokeRateLimit = false;
  } else if (p === 'manual_approval') {
    draft.allowManual = true;
    draft.autoRestartHang = false;
    draft.autoRateLimit = false;
    draft.autoRevokeRateLimit = false;
  }
  // controlled_auto 不批量打开任何自动项，等待用户逐项勾选。
}

async function confirmSave(): Promise<void> {
  if (busy.value || !props.stateDir || validationErr.value) return;
  busy.value = 'save';
  error.value = '';
  notice.value = '';
  try {
    const result = await runCommand(buildPermissionSetArgs(props.stateDir, draft));
    syncFromProps((result.data as { permissions: PermissionsView }).permissions);
    saveDialog.value = false;
    notice.value = t('agent.perm.savedNotice');
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function confirmEmergencyToggle(): Promise<void> {
  if (busy.value || !props.stateDir) return;
  const nextPause = !(props.permissions?.emergency_paused ?? false);
  busy.value = 'pause';
  error.value = '';
  notice.value = '';
  try {
    const result = await runCommand([
      'agent', 'automation', nextPause ? 'pause' : 'resume',
      '--state-dir', props.stateDir, '--yes',
    ]);
    pauseDialog.value = false;
    const actual = (result.data as { permissions?: PermissionsView })?.permissions;
    if (actual?.emergency_paused !== nextPause) {
      error.value = actual?.paused_by_environment ? t('agent.perm.envPaused') : t('agent.perm.verifyPause');
      emit('refresh');
      return;
    }
    notice.value = nextPause ? t('agent.perm.pausedNotice') : t('agent.perm.resumedNotice');
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}
</script>

<template>
  <div class="perm-page">
    <!-- 9F.6 紧急停用横幅 -->
    <section class="box" :class="{ 'perm-emergency-on': permissions?.emergency_paused }">
      <div class="row">
        <OctagonAlert :size="16" class="fault-ico--warn" />
        <b class="grow">{{ t('agent.perm.emergencyTitle') }}</b>
        <span v-if="permissions" class="fault-pill" :class="permissions.emergency_paused ? 'fault-pill--critical' : 'fault-pill--ok'">
          {{ permissions?.emergency_paused ? t('agent.perm.emergencyActive') : t('agent.perm.emergencyNormal') }}
        </span>
        <FhButton
          size="small"
          :variant="permissions?.emergency_paused ? 'primary' : 'default'"
          :disabled="!!busy || !stateDir || permissions?.paused_by_environment"
          @click="pauseDialog = true"
        >
          <Play v-if="permissions?.emergency_paused" :size="13" />
          <OctagonAlert v-else :size="13" />
          {{ permissions?.emergency_paused ? t('agent.perm.resumeAuto') : t('agent.perm.pauseAuto') }}
        </FhButton>
      </div>
      <p>{{ t('agent.perm.emergencyDesc') }}</p>
      <p v-if="permissions?.paused_by_environment" class="warning">{{ t('agent.perm.envPaused') }}</p>

      <div v-if="activeAdjustments.length > 0" class="warning">
        <AlertTriangle :size="15" />
        <div class="grow">
          <b>{{ t('agent.perm.activePoliciesWarn', { n: activeAdjustments.length }) }}</b>
          <ul class="detail-list">
            <li v-for="adj in activeAdjustments" :key="adj.adjustment_id">
              <span class="mono">{{ adj.adjustment_id }}</span>
              <span>{{ adj.target_scope }} · {{ t(`agent.adj.status.${adj.status}`) }}</span>
              <FhButton size="small" @click="emit('open-adjustment', adj.adjustment_id)">
                {{ t('agent.adj.openRevoke') }}
              </FhButton>
            </li>
          </ul>
        </div>
      </div>
    </section>

    <div v-if="error" class="warning" role="alert"><ShieldAlert :size="15" /><span>{{ error }}</span></div>
    <div v-if="notice" class="probe-once-res" role="status"><CheckCircle2 :size="14" class="good" /><span>{{ notice }}</span></div>

    <!-- 9F.1 三档预设与逐项授权 -->
    <section class="box">
      <div class="row">
        <ShieldCheck :size="16" />
        <b class="grow">{{ t('agent.perm.title') }}</b>
        <small class="mono">{{ t('agent.perm.source') }}: {{ permissions?.config_source || 'default' }}</small>
      </div>
      <p>{{ t('agent.perm.desc') }}</p>

      <p v-if="desktopSession" class="warning">{{ t('agent.perm.desktopOnly') }}</p>
      <div class="perm-presets">
        <button
          v-for="p in presets"
          :key="p"
          type="button"
          class="perm-preset-card"
          :class="{ 'is-active': draft.preset === p }"
          @click="pickPreset(p)"
        >
          <b>{{ t(`agent.perm.preset.${p}`) }}</b>
          <small>{{ t(`agent.perm.presetDesc.${p}`) }}</small>
        </button>
      </div>

      <!-- 逐项能力开关（仅 controlled_auto 下开放勾选，每项独立授权） -->
      <div v-if="draft.preset === 'controlled_auto'" class="perm-toggles">
        <label>
          <input v-model="draft.allowManual" type="checkbox" />
          <span>{{ t('agent.perm.toggleManualRate') }}</span>
        </label>
        <label>
          <input v-model="draft.autoRestartHang" type="checkbox" />
          <span>{{ t('agent.perm.toggleAutoHang') }}</span>
        </label>
        <div v-if="draft.autoRestartHang" class="row">
          <label>
            {{ t('agent.perm.healthPort') }}
            <input v-model.number="draft.healthPort" type="number" min="1" max="65535" />
          </label>
          <small class="fault-ico--warn">{{ t('agent.perm.hangDisconnectWarn') }}</small>
        </div>

        <label>
          <input v-model="draft.autoRateLimit" type="checkbox" />
          <span>{{ t('agent.perm.toggleAutoRate') }}</span>
        </label>
        <label>
          <input v-model="draft.autoRevokeRateLimit" type="checkbox" />
          <span>{{ t('agent.perm.toggleAutoRevoke') }}</span>
        </label>
        <p>{{ t('agent.perm.toggleDryRun') }}</p>

        <!-- 9F.5 参数边界 -->
        <div class="perm-bounds">
          <label>{{ t('agent.perm.minRate') }} <input v-model.number="draft.minRate" type="number" min="1" max="100000" /></label>
          <label>{{ t('agent.perm.maxRate') }} <input v-model.number="draft.maxRate" type="number" min="1" max="100000" /></label>
          <label>{{ t('agent.perm.maxDuration') }} <input v-model.number="draft.maxDurationSecs" type="number" min="60" max="3600" /></label>
          <label>{{ t('agent.perm.cooldown') }} <input v-model.number="draft.cooldownSecs" type="number" min="60" max="86400" /></label>
          <label>{{ t('agent.perm.maxPerHour') }} <input v-model.number="draft.maxPerHour" type="number" min="1" max="12" /></label>
        </div>
      </div>

      <p v-if="validationErr" class="warning">
        <AlertTriangle :size="14" /><span>{{ t(`agent.perm.err.${validationErr}`) }}</span>
      </p>

      <div class="row">
        <FhButton size="small" :disabled="!!busy" @click="syncFromProps(permissions)">
          {{ t('common.cancel') }}
        </FhButton>
        <FhButton
          size="small"
          variant="primary"
          :disabled="!!busy || !stateDir || !!validationErr"
          @click="saveDialog = true"
        >
          {{ t('agent.perm.saveBtn') }}
        </FhButton>
      </div>
    </section>

    <!-- 实际生效能力明细表 -->
    <section v-if="permissions?.capabilities?.length" class="box">
      <b>{{ t('agent.perm.capMatrixTitle') }}</b>
      <div class="adj-table-wrap">
        <table class="adj-table">
          <thead>
            <tr>
              <th>{{ t('agent.perm.colCap') }}</th>
              <th>{{ t('agent.perm.colMode') }}</th>
              <th>{{ t('agent.perm.colSource') }}</th>
              <th>{{ t('agent.perm.colNote') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="c in capabilities" :key="c.id">
              <td class="mono">{{ t(`agent.perm.cap.${c.id}`) }}</td>
              <td>
                <span class="fault-pill" :class="c.effective ? 'fault-pill--info' : ''">
                  {{ t(`agent.perm.capMode.${c.mode}`) }}
                </span>
              </td>
              <td class="mono">{{ c.source }}</td>
              <td>{{ c.note }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <!-- 保存授权确认框 -->
    <FhDialog
      :open="saveDialog"
      :title="t('agent.perm.saveConfirmTitle')"
      :description="t('agent.perm.saveConfirmDesc')"
      @update:open="(v) => { saveDialog = v; }"
    >
      <div class="detail-confirm">
        <p><b>{{ t('agent.perm.colMode') }}：</b><span class="mono">{{ t(`agent.perm.preset.${draft.preset}`) }}</span></p>
        <p v-if="draft.preset === 'controlled_auto' && draft.autoRestartHang" class="warning">
          <AlertTriangle :size="14" /><span>{{ t('agent.perm.hangDisconnectWarn') }}</span>
        </p>
      </div>
      <template #footer>
        <FhButton :disabled="!!busy" @click="saveDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'save'" @click="confirmSave">{{ t('common.ok') }}</FhButton>
      </template>
    </FhDialog>

    <!-- 紧急暂停/恢复确认框 -->
    <FhDialog
      :open="pauseDialog"
      :title="permissions?.emergency_paused ? t('agent.perm.resumeAuto') : t('agent.perm.pauseAuto')"
      :description="permissions?.emergency_paused ? t('agent.perm.resumeDesc') : t('agent.perm.pauseDesc')"
      @update:open="(v) => { pauseDialog = v; }"
    >
      <template #footer>
        <FhButton :disabled="!!busy" @click="pauseDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'pause'" @click="confirmEmergencyToggle">
          {{ t('common.ok') }}
        </FhButton>
      </template>
    </FhDialog>
  </div>
</template>

<script setup lang="ts">
/**
 * 9F.2 恢复检查清单（零真实重启）+ 9F.3 计划维护 + 9F.4 卡死恢复状态 + 9F.7 四通道隔离证据。
 */
import { computed, ref } from 'vue';
import {
  AlertTriangle,
  CheckCircle2,
  ClipboardCheck,
  ShieldAlert,
  Wrench,
  XCircle,
} from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import FhSelect from '../../../components/ui/FhSelect.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import { formatRemainingSecs } from '../adjustments';
import type {
  MaintenanceNotifyScope,
  MaintenanceStatusView,
  RecoveryCheckResult,
  RecoveryStatusView,
} from '../automation';

const props = defineProps<{
  desktopManaged: boolean;
  stateDir: string;
  maintenance?: MaintenanceStatusView;
  recovery?: RecoveryStatusView;
}>();

const emit = defineEmits<{
  refresh: [];
}>();

const { t } = useI18n();
const busy = ref('');
const error = ref('');
const notice = ref('');

// 9F.3 计划维护表单
const mntTarget = ref('instance');
const mntReason = ref('');
const mntDuration = ref(30);
const mntNotifyScope = ref<MaintenanceNotifyScope>('suppress_non_critical');
const startMntDialog = ref(false);
const endMntDialog = ref(false);
const forceEnd = ref(false);

const targetOptions = computed(() => [
  { value: 'instance', label: t('agent.rec.mntTargetInstance') },
]);

const notifyOptions = computed(() => [
  { value: 'suppress_non_critical', label: t('agent.rec.notifySuppressNonCrit') },
  { value: 'suppress_all', label: t('agent.rec.notifySuppressAll') },
  { value: 'record_only', label: t('agent.rec.notifyRecordOnly') },
]);

// 9F.2 模拟检查清单结果（真实重启次数恒为 0）
const checkResult = ref<RecoveryCheckResult | null>(null);

async function runDryCheck(): Promise<void> {
  if (busy.value || !props.stateDir) return;
  busy.value = 'check';
  error.value = '';
  try {
    const res = await runCommand(['agent', 'recovery', 'check', '--state-dir', props.stateDir]);
    checkResult.value = res.data as RecoveryCheckResult;
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function confirmStartMaintenance(): Promise<void> {
  if (busy.value || !props.stateDir || !mntReason.value.trim()) return;
  busy.value = 'start_mnt';
  error.value = '';
  notice.value = '';
  try {
    await runCommand([
      'agent', 'maintenance', 'start',
      '--state-dir', props.stateDir,
      '--target', mntTarget.value,
      '--reason', mntReason.value.trim(),
      '--duration-minutes', String(mntDuration.value),
      '--notify-scope', mntNotifyScope.value,
      '--yes',
    ]);
    startMntDialog.value = false;
    mntReason.value = '';
    notice.value = t('agent.rec.mntStartedNotice');
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}

async function confirmEndMaintenance(): Promise<void> {
  if (busy.value || !props.stateDir) return;
  busy.value = 'end_mnt';
  error.value = '';
  notice.value = '';
  try {
    const args = ['agent', 'maintenance', 'end', '--state-dir', props.stateDir, '--yes'];
    if (forceEnd.value) args.push('--force');
    const res = await runCommand(args);
    const data = res.data as { post_check?: { passed?: boolean; unmet_conditions?: string[] } } | undefined;
    endMntDialog.value = false;
    forceEnd.value = false;
    if (data?.post_check && !data.post_check.passed) {
      notice.value = t('agent.rec.mntRecheckPendingNotice');
    } else {
      notice.value = t('agent.rec.mntEndedNotice');
    }
    emit('refresh');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    busy.value = '';
  }
}
</script>

<template>
  <div class="rec-page">
    <div v-if="error" class="warning" role="alert"><ShieldAlert :size="15" /><span>{{ error }}</span></div>
    <div v-if="notice" class="probe-once-res" role="status"><CheckCircle2 :size="14" class="good" /><span>{{ notice }}</span></div>

    <!-- 9F.3 计划维护卡片 -->
    <section class="box">
      <div class="row">
        <Wrench :size="16" />
        <b class="grow">{{ t('agent.rec.mntTitle') }}</b>
        <span
          class="fault-pill"
          :class="maintenance?.active ? 'fault-pill--warning' : maintenance?.pending_recheck ? 'fault-pill--critical' : 'fault-pill--ok'"
        >
          {{
            maintenance?.active
              ? t('agent.rec.mntStatusActive')
              : maintenance?.pending_recheck
                ? t('agent.rec.mntStatusRecheck')
                : t('agent.rec.mntStatusNone')
          }}
        </span>
      </div>
      <p>{{ t('agent.rec.mntDesc') }}</p>

      <template v-if="maintenance?.current">
        <div class="detail-card">
          <div class="row">
            <b class="mono">{{ maintenance.current.maintenance_id }}</b>
            <span class="mono">{{ maintenance.current.target }}</span>
            <span class="grow">{{ maintenance.current.reason }}</span>
            <small v-if="maintenance.active" class="mono">
              {{ t('agent.rec.mntRemaining') }}: {{ formatRemainingSecs(maintenance.remaining_seconds) }}
            </small>
          </div>
          <small class="mono">
            {{ maintenance.current.started_at }} → {{ maintenance.current.ends_at }} · {{ maintenance.current.notify_scope }}
          </small>
          <div v-if="maintenance.current.post_check?.unmet_conditions?.length" class="warning">
            <AlertTriangle :size="14" />
            <div>
              <div v-for="u in maintenance.current.post_check.unmet_conditions" :key="u">{{ u }}</div>
            </div>
          </div>
          <div class="row">
            <FhButton size="small" variant="primary" :disabled="!!busy" @click="forceEnd = false; endMntDialog = true">
              {{ t('agent.rec.mntEndBtn') }}
            </FhButton>
            <FhButton
              v-if="maintenance.pending_recheck"
              size="small"
              :disabled="!!busy"
              @click="forceEnd = true; endMntDialog = true"
            >
              {{ t('agent.rec.mntForceEndBtn') }}
            </FhButton>
          </div>
        </div>
      </template>

      <template v-else>
        <div class="row">
          <label>
            {{ t('agent.rec.mntTarget') }}
            <FhSelect v-model="mntTarget" :options="targetOptions" :aria-label="t('agent.rec.mntTarget')" />
          </label>
          <label>
            {{ t('agent.rec.mntDuration') }}
            <input v-model.number="mntDuration" type="number" min="1" max="1440" />
          </label>
          <label>
            {{ t('agent.rec.mntNotify') }}
            <FhSelect v-model="mntNotifyScope" :options="notifyOptions" :aria-label="t('agent.rec.mntNotify')" />
          </label>
        </div>
        <div class="row">
          <input
            v-model="mntReason"
            class="grow"
            type="text"
            :placeholder="t('agent.rec.mntReasonPh')"
          />
          <FhButton
            size="small"
            variant="primary"
            :disabled="!!busy || !stateDir || !mntReason.trim() || mntDuration < 1 || mntDuration > 1440"
            @click="startMntDialog = true"
          >
            {{ t('agent.rec.mntStartBtn') }}
          </FhButton>
        </div>
      </template>
    </section>

    <!-- 9F.2 & 9F.4 卡死恢复检查清单与状态 -->
    <section class="box">
      <div class="row">
        <ClipboardCheck :size="16" />
        <b class="grow">{{ t('agent.rec.title') }}</b>
        <span v-if="desktopManaged || recovery?.desktop_session" class="fault-pill">{{ t('agent.rec.desktopOnly') }}</span>
        <span v-else-if="recovery?.emergency_paused || recovery?.maintenance_blocked" class="fault-pill">{{ t('agent.rec.hangPaused') }}</span>
        <span v-else-if="recovery" class="fault-pill" :class="recovery.auto_restart_hang ? 'fault-pill--info' : ''">
          {{ recovery?.auto_restart_hang ? t('agent.rec.hangEnabled') : t('agent.rec.hangDisabled') }}
        </span>
        <FhButton size="small" variant="primary" :loading="busy === 'check'" :disabled="!!busy || !stateDir" @click="runDryCheck">
          <ClipboardCheck :size="13" />{{ t('agent.rec.runCheck') }}
        </FhButton>
      </div>

      <div v-if="recovery" class="detail-grid">
        <div class="detail-card">
          <b>{{ t('agent.rec.crashTitle') }}</b>
          <small>{{ recovery.crash_supervisor_note }}</small>
        </div>
        <div class="detail-card">
          <b>{{ t('agent.rec.hangTitle') }}</b>
          <small>{{ desktopManaged || recovery.desktop_session ? t('agent.perm.desktopOnly') : recovery.hang_recovery_note }}</small>
        </div>
      </div>

      <div v-if="recovery" class="warning">
        <AlertTriangle :size="15" />
        <span>{{ recovery.disconnect_warning }}</span>
      </div>

      <div v-if="recovery" class="probe-once-res mono">
        <span>health_port: {{ recovery.health_port || '—' }}</span>
        <span>baseline: {{ recovery.baseline_verified ? 'OK' : 'UNVERIFIED' }}</span>
        <span>cooldown: {{ formatRemainingSecs(recovery.cooldown_remaining_seconds) }}</span>
        <span v-if="recovery.current_reason">state: {{ recovery.current_decision }} ({{ recovery.current_reason }})</span>
      </div>

      <!-- 模拟检查清单输出 -->
      <div v-if="checkResult" class="rec-check-box">
        <div class="row">
          <b class="grow">{{ t('agent.rec.checkResultTitle') }}</b>
          <span class="fault-pill fault-pill--ok mono">real_restarts = {{ checkResult.real_restarts }}</span>
          <span class="fault-pill" :class="checkResult.ready_for_hang_recovery ? 'fault-pill--ok' : 'fault-pill--warning'">
            {{ checkResult.ready_for_hang_recovery ? t('agent.rec.ready') : t('agent.rec.notReady') }}
          </span>
        </div>
        <div v-for="ck in checkResult.checks" :key="ck.id" class="probe-item">
          <CheckCircle2 v-if="ck.passed" :size="14" class="good" />
          <XCircle v-else :size="14" class="fault-ico--warn" />
          <b class="mono">{{ t(`agent.rec.chk.${ck.id}`) }}</b>
          <span class="grow">{{ ck.detail }}</span>
          <small v-if="!ck.passed && ck.remediation">{{ ck.remediation }}</small>
        </div>
      </div>

      <!-- 最近卡死恢复记录 -->
      <template v-if="recovery?.recent_attempts?.length">
        <b>{{ t('agent.rec.attemptsTitle') }}</b>
        <div class="adj-table-wrap">
          <table class="adj-table">
            <thead>
              <tr>
                <th>{{ t('agent.rec.colTime') }}</th>
                <th>{{ t('agent.rec.colIncident') }}</th>
                <th>{{ t('agent.rec.colOutcome') }}</th>
                <th>{{ t('agent.rec.colReason') }}</th>
              </tr>
            </thead>
            <tbody class="mono">
              <tr v-for="att in recovery.recent_attempts" :key="att.scope + att.incident_id">
                <td>{{ att.created_at }}</td>
                <td>{{ att.incident_id }}</td>
                <td>{{ att.outcome }}</td>
                <td>{{ att.reason || '—' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>
    </section>

    <!-- 9F.7 四类隔离证据通道对照 -->
    <section v-if="recovery?.channels?.length" class="box">
      <b>{{ t('agent.rec.channelsTitle') }}</b>
      <p>{{ t('agent.rec.channelsDesc') }}</p>
      <div class="adj-cap-grid">
        <div v-for="ch in recovery.channels" :key="ch.channel" class="adj-cap-card">
          <div class="row">
            <b class="grow">{{ t(`agent.rec.ch.${ch.channel}`) }}</b>
            <span class="fault-pill" :class="ch.role === 'server_hang_evidence' ? 'fault-pill--info' : ''">
              {{ ch.role === 'server_hang_evidence' ? t('agent.rec.roleHang') : t('agent.rec.roleBusiness') }}
            </span>
          </div>
          <small>{{ ch.detail }}</small>
        </div>
      </div>
    </section>

    <!-- 进入维护确认弹窗 -->
    <FhDialog
      :open="startMntDialog"
      :title="t('agent.rec.mntStartConfirmTitle')"
      :description="t('agent.rec.mntStartConfirmDesc')"
      @update:open="(v) => { startMntDialog = v; }"
    >
      <div class="detail-confirm">
        <p><b>{{ t('agent.rec.mntTarget') }}：</b><span class="mono">{{ mntTarget }}</span></p>
        <p><b>{{ t('agent.rec.mntDuration') }}：</b><span class="mono">{{ mntDuration }} min</span></p>
        <p><b>{{ t('agent.rec.mntReasonLabel') }}：</b><span>{{ mntReason }}</span></p>
      </div>
      <template #footer>
        <FhButton :disabled="!!busy" @click="startMntDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'start_mnt'" @click="confirmStartMaintenance">
          {{ t('common.ok') }}
        </FhButton>
      </template>
    </FhDialog>

    <!-- 退出维护确认弹窗 -->
    <FhDialog
      :open="endMntDialog"
      :title="forceEnd ? t('agent.rec.mntForceEndBtn') : t('agent.rec.mntEndBtn')"
      :description="forceEnd ? t('agent.rec.mntForceEndDesc') : t('agent.rec.mntEndDesc')"
      @update:open="(v) => { endMntDialog = v; }"
    >
      <template #footer>
        <FhButton :disabled="!!busy" @click="endMntDialog = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy === 'end_mnt'" @click="confirmEndMaintenance">
          {{ t('common.ok') }}
        </FhButton>
      </template>
    </FhDialog>
  </div>
</template>

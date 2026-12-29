<script setup lang="ts">
/**
 * 9C.2–9C.4 事故详情、审批确认、中断核对、人工结案与备注。
 * 按「影响 → 事实证据 → 规则判断 → AI 分析（只读） → 审批与操作 → 人工备注 → 审计时间线」顺序呈现。
 */
import { computed, ref, watch } from 'vue';
import { ArrowLeft, CheckCircle2, ClipboardList, MessageSquarePlus, ScrollText, ShieldAlert } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import {
  canManualResolve,
  isApprovalExpired,
  parseDrainAction,
  type AuditRecord,
  type TaskDetail,
} from '../incidents';

const props = defineProps<{
  stateDir: string;
  taskId: string;
}>();

const emit = defineEmits<{
  back: [];
  changed: [];
  'open-pane': [pane: 'logs' | 'monitor' | 'audit'];
  analyze: [incidentId: string];
}>();

const { t } = useI18n();
const detail = ref<TaskDetail | null>(null);
const audits = ref<AuditRecord[]>([]);
const loading = ref(false);
const error = ref('');
const actionMsg = ref('');
const busy = ref(false);

const confirmAction = ref<'approve' | 'reject' | 'reconcile' | 'resolve-ok' | 'resolve-fp' | null>(null);
const noteText = ref('');
const noteBusy = ref(false);

async function load(): Promise<void> {
  if (!props.stateDir || !props.taskId) return;
  loading.value = true;
  error.value = '';
  try {
    const [taskRes, auditRes] = await Promise.all([
      runCommand(['agent', 'task', 'get', props.taskId, '--state-dir', props.stateDir]),
      runCommand(['agent', 'audit', '--task-id', props.taskId, '--state-dir', props.stateDir, '--limit', '50']).catch(() => null),
    ]);
    detail.value = taskRes.data as TaskDetail;
    audits.value = ((auditRes?.data as { records?: AuditRecord[] } | undefined)?.records) ?? [];
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    loading.value = false;
  }
}

watch(() => [props.stateDir, props.taskId], () => { void load(); }, { immediate: true });

const drainStep = computed(() => parseDrainAction(detail.value?.steps));
const expired = computed(() => isApprovalExpired(detail.value?.expires_at));
const canApprove = computed(() =>
  !!detail.value?.plan_id && detail.value?.approval === 'pending' && !!drainStep.value && !expired.value,
);
const canReject = computed(() =>
  !!detail.value?.plan_id && (detail.value?.approval === 'pending' || detail.value?.approval === 'review'),
);
const canReconcile = computed(() =>
  !!detail.value?.plan_id && (detail.value?.approval === 'executing' || detail.value?.approval === 'review'),
);
const resolvable = computed(() => (detail.value ? canManualResolve(detail.value) : false));

async function executeConfirmed(): Promise<void> {
  const act = confirmAction.value;
  const d = detail.value;
  if (!act || !d || !props.stateDir) return;
  busy.value = true;
  error.value = '';
  actionMsg.value = '';
  try {
    if (act === 'approve' && d.plan_id) {
      await runCommand(['agent', 'approve', d.plan_id, '--state-dir', props.stateDir, '--yes']);
      actionMsg.value = t('agent.fault.approvedDone');
    } else if (act === 'reject' && d.plan_id) {
      await runCommand(['agent', 'reject', d.plan_id, '--state-dir', props.stateDir, '--yes']);
      actionMsg.value = t('agent.fault.rejectedDone');
    } else if (act === 'reconcile' && d.plan_id) {
      await runCommand(['agent', 'reconcile', d.plan_id, '--state-dir', props.stateDir, '--yes']);
      actionMsg.value = t('agent.fault.reconciledDone');
    } else if (act === 'resolve-ok' || act === 'resolve-fp') {
      const outcome = act === 'resolve-ok' ? 'resolved' : 'false-positive';
      await runCommand(['agent', 'resolve', d.task_id, '--outcome', outcome, '--state-dir', props.stateDir, '--yes']);
      actionMsg.value = t('agent.fault.resolvedDone');
    }
    confirmAction.value = null;
    await load();
    emit('changed');
  } catch (e) {
    error.value = messageOf(e);
    confirmAction.value = null;
  } finally {
    busy.value = false;
  }
}

async function addNote(): Promise<void> {
  const text = noteText.value.trim();
  if (!text || !detail.value || !props.stateDir || noteBusy.value) return;
  noteBusy.value = true;
  error.value = '';
  try {
    await runCommand(['agent', 'note', detail.value.task_id, '--text', text, '--state-dir', props.stateDir, '--yes']);
    noteText.value = '';
    await load();
    emit('changed');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    noteBusy.value = false;
  }
}
</script>

<template>
  <section class="box incident-detail">
    <div class="row">
      <FhButton size="small" @click="emit('back')">
        <ArrowLeft :size="13" /> {{ t('agent.fault.backList') }}
      </FhButton>
      <b class="grow mono">{{ taskId }}</b>
      <FhButton size="small" @click="emit('open-pane', 'logs')"><ScrollText :size="13" /> {{ t('nav.logs') }}</FhButton>
      <FhButton size="small" @click="emit('open-pane', 'monitor')">{{ t('monitor.center') }}</FhButton>
      <FhButton size="small" @click="emit('analyze', detail?.incident_id || taskId)">{{ t('agent.tab.analysis') }}</FhButton>
      <FhButton size="small" @click="emit('open-pane', 'audit')"><ClipboardList :size="13" /> {{ t('nav.audit') }}</FhButton>
    </div>

    <p v-if="error" class="warning" role="alert">{{ error }}</p>
    <p v-if="actionMsg" class="good">{{ actionMsg }}</p>
    <p v-if="loading && !detail" class="muted">{{ t('metrics.loading') }}</p>

    <template v-if="detail">
      <div class="detail-grid">
        <div class="detail-card">
          <small>{{ t('agent.fault.sectionImpact') }}</small>
          <p>{{ detail.impact || detail.message || '—' }}</p>
          <div class="row">
            <span class="fault-pill fault-pill--info">{{ detail.status }}</span>
            <span class="mono muted">{{ detail.type }}</span>
            <span v-if="detail.incident_id" class="mono muted">#{{ detail.incident_id }}</span>
          </div>
        </div>

        <div class="detail-card">
          <small>{{ t('agent.fault.sectionRule') }}</small>
          <p><b>{{ detail.classification || '—' }}</b> · {{ detail.cause || detail.decision || '—' }}</p>
          <ul v-if="detail.evidence?.length" class="detail-list">
            <li v-for="(item, idx) in detail.evidence" :key="idx">{{ item }}</li>
          </ul>
        </div>
      </div>

      <div v-if="detail.analysis" class="detail-card">
        <small>{{ t('agent.fault.sectionAI') }} ({{ detail.analysis.status }})</small>
        <template v-if="detail.analysis.status === 'success'">
          <p v-if="detail.analysis.possible_causes?.length"><b>{{ t('agent.fault.aiCauses') }}</b>：{{ detail.analysis.possible_causes.join('；') }}</p>
          <p v-if="detail.analysis.missing_evidence?.length"><b>{{ t('agent.fault.aiMissing') }}</b>：{{ detail.analysis.missing_evidence.join('；') }}</p>
          <p v-if="detail.analysis.checks?.length"><b>{{ t('agent.fault.aiChecks') }}</b>：{{ detail.analysis.checks.join('；') }}</p>
        </template>
      </div>

      <div class="detail-card">
        <div class="row">
          <ShieldAlert :size="15" />
          <b class="grow">{{ t('agent.fault.sectionActions') }}</b>
          <span v-if="detail.approval" class="fault-pill fault-pill--warning">
            {{ t(`agent.fault.approval.${detail.approval}`) }}
          </span>
        </div>
        <template v-if="detail.plan_id">
          <p class="mono">
            {{ detail.plan_id }} · {{ drainStep ? `${drainStep.action} ${drainStep.address}` : detail.steps || '—' }}
          </p>
          <p v-if="detail.risk">{{ t('agent.fault.risk') }}：{{ detail.risk }}</p>
          <p v-if="detail.expires_at" :class="{ warning: expired }">
            {{ t('agent.fault.expiresAt') }}：{{ detail.expires_at }}
            <template v-if="expired"> ({{ t('agent.fault.expiredHint') }})</template>
          </p>
          <div class="row">
            <FhButton v-if="detail.approval === 'pending'" size="small" variant="primary" :disabled="!canApprove || busy" @click="confirmAction = 'approve'">
              {{ t('agent.fault.approveBtn') }}
            </FhButton>
            <FhButton v-if="canReconcile" size="small" variant="primary" :disabled="busy" @click="confirmAction = 'reconcile'">
              {{ t('agent.fault.reconcileBtn') }}
            </FhButton>
            <FhButton v-if="canReject" size="small" :disabled="busy" @click="confirmAction = 'reject'">
              {{ t('agent.fault.rejectBtn') }}
            </FhButton>
          </div>
          <small>{{ t('agent.fault.verifyNotice') }}</small>
        </template>
        <div v-if="resolvable" class="row">
          <FhButton size="small" :disabled="busy" @click="confirmAction = 'resolve-ok'">
            <CheckCircle2 :size="13" /> {{ t('agent.fault.resolveOk') }}
          </FhButton>
          <FhButton size="small" :disabled="busy" @click="confirmAction = 'resolve-fp'">
            {{ t('agent.fault.resolveFp') }}
          </FhButton>
        </div>
      </div>

      <div class="detail-card">
        <div class="row"><MessageSquarePlus :size="15" /><b>{{ t('agent.fault.notesTitle') }}</b></div>
        <ul v-if="detail.notes?.length" class="detail-list">
          <li v-for="n in detail.notes" :key="n.id">
            <span class="mono muted">{{ n.at }}</span>
            <span class="fault-pill fault-pill--info">{{ String(n.details?.actor || 'local') }}</span>
            <span>{{ String(n.details?.note || '') }}</span>
          </li>
        </ul>
        <p v-else class="muted">{{ t('agent.fault.notesEmpty') }}</p>
        <div class="row">
          <input
            v-model="noteText" class="grow" maxlength="500"
            :placeholder="t('agent.fault.notePh')" :aria-label="t('agent.fault.notePh')"
            @keydown.enter.prevent="addNote"
          />
          <FhButton size="small" :loading="noteBusy" :disabled="!noteText.trim()" @click="addNote">
            {{ t('agent.fault.noteAdd') }}
          </FhButton>
        </div>
      </div>

      <div class="detail-card">
        <b>{{ t('agent.fault.auditTimeline') }}</b>
        <ul v-if="audits.length" class="detail-list">
          <li v-for="a in audits" :key="a.id">
            <span class="mono muted">{{ a.at }}</span>
            <span class="fault-pill fault-pill--info">{{ a.kind }}</span>
            <span class="mono">{{ JSON.stringify(a.details) }}</span>
          </li>
        </ul>
        <p v-else class="muted">{{ t('audit.empty') }}</p>
      </div>
    </template>

    <FhDialog
      :open="!!confirmAction"
      :title="confirmAction ? t(`agent.fault.confirmTitle.${confirmAction}`) : ''"
      :description="confirmAction ? t(`agent.fault.confirmBody.${confirmAction}`) : ''"
      @update:open="(v: boolean) => { if (!v) confirmAction = null; }"
    >
      <div v-if="detail && confirmAction === 'approve'" class="detail-confirm">
        <p class="mono">{{ drainStep ? `${drainStep.action} ${drainStep.address}` : detail.steps }}</p>
        <p v-if="detail.risk">{{ t('agent.fault.risk') }}：{{ detail.risk }}</p>
        <p v-if="detail.verify">{{ t('agent.fault.verify') }}：{{ detail.verify }}</p>
        <p v-if="detail.expires_at">{{ t('agent.fault.expiresAt') }}：{{ detail.expires_at }}</p>
      </div>
      <template #footer>
        <FhButton @click="confirmAction = null">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="busy" @click="executeConfirmed">{{ t('agent.fault.confirmSubmit') }}</FhButton>
      </template>
    </FhDialog>
  </section>
</template>

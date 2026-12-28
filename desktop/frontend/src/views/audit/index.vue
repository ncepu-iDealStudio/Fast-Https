<script setup lang="ts">
/** 操作记录：完整的管理操作审计 + Agent 审计来源筛选，保留配置版本回滚语义。 */
import { computed, ref } from 'vue';
import { useI18n } from '../../composables/useI18n';
import { usePolling } from '../../composables/usePolling';
import FhSelect from '../../components/ui/FhSelect.vue';
import { agentControl } from '../../services/api/agent';
import { runCommand } from '../../services/api/command';
import OpsTable from '../operations/components/OpsTable.vue';
import OpsDetail from '../operations/components/OpsDetail.vue';
import DiffDialog from '../operations/components/DiffDialog.vue';
import { useOperations, type Operation, type OpChange } from '../operations/composables/useOperations';
import type { AuditRecord } from '../agent/incidents';

const source = ref<'operations' | 'agent'>('operations');
const status = ref('');
const { rows, loading, error, load, loadMore } = useOperations(
  () => (status.value ? ['--status', status.value] : []),
);
const agentAudits = ref<AuditRecord[]>([]);
const agentLoading = ref(false);
const openId = ref('');
const diffDialog = ref<{ version: string; changes: OpChange[] } | null>(null);

const STATUSES = ['succeeded', 'failed', 'running', 'recovery_required', 'unknown'] as const;
const STATUS_LABEL: Record<string, string> = {
  succeeded: 'ops.succeeded', failed: 'ops.failed', running: 'ops.running',
  recovery_required: 'ops.recoveryRequired', unknown: 'status.unknown',
};

const { t } = useI18n();

function statusLabel(s: string): string {
  return t(STATUS_LABEL[s] ?? s);
}
const statusOptions = computed(() => [
  { value: '', label: t('ops.filterAll') },
  ...STATUSES.map((s) => ({ value: s, label: statusLabel(s) })),
]);
function onStatusValue(val: string): void {
  status.value = val;
  void load();
}

async function loadAgentAudits(): Promise<void> {
  agentLoading.value = true;
  try {
    const p = await agentControl('inspect').catch(() => undefined);
    if (!p?.StateDir) {
      agentAudits.value = [];
      return;
    }
    const res = await runCommand(['agent', 'audit', '--state-dir', p.StateDir, '--limit', '100']).catch(() => null);
    agentAudits.value = ((res?.data as { records?: AuditRecord[] } | undefined)?.records) ?? [];
  } finally {
    agentLoading.value = false;
  }
}

function switchSource(next: 'operations' | 'agent'): void {
  source.value = next;
  if (next === 'agent') void loadAgentAudits();
}

function opVersion(op: Operation): string {
  const v = op.result?.version ?? op.version;
  return typeof v === 'string' ? v : '';
}

function toggleDetail(id: string): void {
  openId.value = openId.value === id ? '' : id;
}
function toggleDiff(op: Operation): void {
  if (!Array.isArray(op.result?.changes)) return;
  diffDialog.value = {
    version: opVersion(op) || op.command || '',
    changes: op.result.changes as OpChange[],
  };
}

usePolling(() => {
  if (source.value === 'agent') void loadAgentAudits();
  else void load(false);
}, 10000, computed(() => true));
</script>

<template>
  <div class="main__body ops-page">
    <div class="agent-tabs" role="tablist">
      <button type="button" role="tab" :aria-selected="source === 'operations'" @click="switchSource('operations')">
        {{ t('audit.sourceOperations') }}
      </button>
      <button type="button" role="tab" :aria-selected="source === 'agent'" @click="switchSource('agent')">
        {{ t('audit.sourceAgent') }}
      </button>
    </div>

    <p v-if="error && source === 'operations'" class="notice notice--err">{{ error }}</p>

    <OpsTable
      v-if="source === 'operations'"
      mode="audit" :rows="rows" :loading="loading" :open-id="openId" :filtered="!!status"
      @toggle="toggleDetail" @more="loadMore" @diff="toggleDiff"
    >
      <template #toolbar>
        <FhSelect
          :model-value="status"
          :options="statusOptions"
          :title="t('common.status')"
          trigger-class="ops-filter"
          @update:model-value="onStatusValue"
        />
      </template>
      <template #detail="{ op }">
        <OpsDetail audit v-if="openId === op.operation_id" :op="op" />
      </template>
    </OpsTable>

    <section v-else class="box">
      <p v-if="agentLoading && !agentAudits.length" class="muted">{{ t('metrics.loading') }}</p>
      <p v-else-if="!agentAudits.length" class="muted">{{ t('audit.empty') }}</p>
      <div v-else class="site-metrics__table-wrap">
        <table class="site-metrics__table">
          <thead>
            <tr>
              <th>{{ t('logs.colTime') }}</th>
              <th>{{ t('logs.colKind') }}</th>
              <th>{{ t('agent.notify.colIncident') }}</th>
              <th>{{ t('audit.colActor') }}</th>
              <th>{{ t('ops.detail') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="a in agentAudits" :key="a.id">
              <td class="mono">{{ a.at }}</td>
              <td><span class="fault-pill fault-pill--info">{{ a.kind }}</span></td>
              <td class="mono">{{ a.task_id || a.event_id || '—' }}</td>
              <td class="mono">{{ String(a.details?.actor || 'local') }}</td>
              <td class="mono">{{ JSON.stringify(a.details ?? {}) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <DiffDialog
      :open="!!diffDialog"
      :version="diffDialog?.version ?? ''"
      :changes="diffDialog?.changes ?? []"
      @update:open="(v: boolean) => { if (!v) diffDialog = null; }"
    />
  </div>
</template>

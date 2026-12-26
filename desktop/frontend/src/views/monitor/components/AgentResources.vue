<script setup lang="ts">
import { computed, ref } from 'vue';
import { useI18n } from '../../../composables/useI18n';
import { usePolling } from '../../../composables/usePolling';
import { runCommand } from '../../../services/api/command';
import { observationState, seriesPath, type AgentSample, type Field, type Point } from '../composables/agentResources';

const { t } = useI18n();
const sample = ref<AgentSample | null>(null);
const points = ref<Point[]>([]);
const pending = ref(false);
const failed = ref(false);
const historyFailed = ref(false);
const limit = ref(60);
const state = computed(() => failed.value ? 'failed' : observationState(sample.value));
const plan = computed(() => state.value === 'review' ? sample.value?.tuning?.proposal : null);
const metrics = computed(() => {
  const m = sample.value;
  const row = (key: Field, label: string, value: number | undefined, scale: number, unit: string) => ({
    key, label, path: seriesPath(points.value, key),
    text: value == null ? '—' : (value * scale).toFixed(key === 'cpu_cores' ? 2 : 1) + unit,
  });
  return [
    row('cpu_cores', t('agent.processCPU'), m?.process?.cpu_cores, 1, t('agent.cores')),
    row('memory_bytes', t('agent.resident'), m?.process?.memory_bytes, 1 / 1048576, ' MiB'),
    row('cpu_busy_ratio', t('agent.hostCPU'), m?.system?.cpu_busy_ratio, 100, '%'),
    row('memory_used_ratio', t('agent.hostMemory'), m?.system?.memory?.used_ratio, 100, '%'),
  ];
});

async function refresh() {
  if (pending.value) return;
  pending.value = true;
  try {
    const [live, history] = await Promise.allSettled([
      runCommand(['agent', 'metrics']),
      runCommand(['agent', 'metrics', 'history', '--limit', String(limit.value)]),
    ]);
    failed.value = live.status === 'rejected';
    sample.value = live.status === 'fulfilled' ? live.value.data as AgentSample : null;
    historyFailed.value = history.status === 'rejected';
    points.value = history.status === 'fulfilled' ? (history.value.data as { samples?: Point[] })?.samples ?? [] : [];
  } finally {
    pending.value = false;
  }
}
usePolling(() => { void refresh(); }, 5000, computed(() => true));
</script>

<template>
  <section class="agent-resources pane">
    <div class="pane__head">
      <h3>{{ t('agent.resources') }}</h3>
      <span class="agent-state">{{ t(`agent.state.${state}`) }}</span>
      <span class="agent-time" v-if="sample?.sampled_at">{{ new Date(sample.sampled_at).toLocaleTimeString() }}</span>
      <select v-model.number="limit" :aria-label="t('agent.range')" :disabled="pending" @change="refresh">
        <option v-for="n in [30, 60, 180]" :key="n" :value="n">{{ t('agent.samples', { n }) }}</option>
      </select>
    </div>
    <div v-if="points.length || sample?.sampled_at" class="agent-grid">
      <div v-for="line in metrics" :key="line.key" class="agent-measure">
        <span>{{ line.label }}</span>
        <strong>{{ line.text }}</strong>
        <svg v-if="line.path" viewBox="0 0 140 34" preserveAspectRatio="none" aria-hidden="true">
          <path :d="line.path" fill="none" stroke="currentColor" stroke-width="1.7" vector-effect="non-scaling-stroke" />
        </svg>
      </div>
    </div>
    <p v-if="historyFailed">{{ t('agent.historyError') }}</p>
    <p v-else-if="points.length">{{ t('agent.rangeNote', { count: points.length, gaps: points.filter(p => p.gap_before).length, start: new Date(points[0].sampled_at).toLocaleString(), end: new Date(points[points.length - 1].sampled_at).toLocaleString() }) }}</p>
    <p v-else-if="!pending">{{ t('agent.empty') }}</p>
    <details v-if="plan" :key="plan.target">
      <summary>{{ t('agent.trial') }} · {{ plan.target }} · {{ plan.current }} → {{ plan.proposed }} {{ plan.unit }}</summary>
      <p>{{ plan.scope }} · {{ plan.risk }}</p>
      <p>{{ t('agent.rollback') }} · {{ plan.rollback }}</p>
    </details>
  </section>
</template>

<style scoped>
.agent-resources { flex: none; }
.agent-state { background: var(--accent-soft); color: var(--accent); border-radius: var(--radius-pill); padding: 3px 9px; font-size: 11px; }
.agent-time, p { font-size: 11px; color: var(--muted); }
select { margin-left: auto; padding: 3px 8px; border: 1px solid var(--line); border-radius: var(--radius-md); background: var(--bg); color: inherit; font-size: 11px; }
.agent-grid { display: grid; grid-template-columns: repeat(4, minmax(0,1fr)); }
.agent-measure { display: grid; gap: 5px; padding: 3px 16px; font-size: 11px; color: var(--muted); }
.agent-measure + .agent-measure { border-left: 1px solid var(--line); }
strong { font-size: 17px; font-variant-numeric: tabular-nums; color: var(--text); }
svg { width: 100%; height: 34px; color: var(--accent); }
.agent-measure:nth-child(even) svg { color: #169c69; }
p { margin: 4px 16px 12px; }
details { padding: 10px 16px; border-top: 1px solid var(--line); font-size: 12px; }
summary { cursor: pointer; color: var(--accent); }
details p { margin: 6px 0 0; }
@media (max-width: 900px) { .agent-grid { grid-template-columns: repeat(2, minmax(0,1fr)); gap: 8px; } }
</style>

<script setup lang="ts">
import { computed, onUnmounted, ref, shallowRef, watch } from 'vue';
import { RefreshCw } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhSelect from '../../../components/ui/FhSelect.vue';
import { useI18n } from '../../../composables/useI18n';
import { usePolling } from '../../../composables/usePolling';
import { runCommand } from '../../../services/api/command';
import {
  ALL_METRICS,
  SITE_METRICS,
  correlateEvents,
  granularityForRange,
  hasGap,
  readHistory,
  seriesFor,
  type Granularity,
  type HistoryPage,
  type Metric,
  type Sample,
  type TimelineEvent,
} from '../metrics';

const props = defineProps<{
  directory: string;
  instance?: number;
  site?: string;
  timelineEvents?: TimelineEvent[];
}>();
const emit = defineEmits<{
  'open-pane': [pane: string];
  'clear-site': [];
}>();

const { t, lang } = useI18n();
const metric = ref<Metric>('qps');
const choices = computed<readonly Metric[]>(() => (props.site ? SITE_METRICS : ALL_METRICS));
const metricOptions = computed(() => choices.value.map((key) => ({ value: key, label: t(`metrics.plot.${key}`) })));
const minutes = ref(15);
const now = Date.now();
const localInput = (ms: number) => new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 16);
const from = ref(localInput(now - 3600000));
const to = ref(localInput(now));
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const range = ref({ start: now - 900000, end: now });
const activeGranularity = ref<Granularity>('raw');
const samples = shallowRef<Sample[]>([]);
const loading = ref(false);
const pending = ref(false);
const error = ref('');
const cursor = ref<number>();
const selectedEvent = ref<TimelineEvent | null>(null);
let revision = 0;

function clear() {
  ++revision;
  samples.value = [];
  cursor.value = undefined;
  selectedEvent.value = null;
  loading.value = false;
  pending.value = false;
  error.value = '';
}
onUnmounted(clear);
watch(() => props.site, (site) => {
  if (site && !SITE_METRICS.includes(metric.value)) metric.value = 'qps';
});
watch([() => props.directory, () => props.instance, () => props.site, minutes], () => {
  clear();
  if (props.directory) void refresh();
});
watch([from, to], () => {
  if (!minutes.value) {
    clear();
    pending.value = true;
  }
});
watch(metric, () => { cursor.value = undefined; });

async function refresh() {
  const dir = props.directory;
  if (!dir || loading.value) return;
  const end = minutes.value ? Date.now() : Date.parse(to.value);
  const start = minutes.value ? end - minutes.value * 60000 : Date.parse(from.value);
  const span = end - start;
  if (!Number.isFinite(start) || !Number.isFinite(end) || start >= end || end > Date.now() ||
    span > 30 * 86400000) {
    error.value = 'invalid';
    return;
  }
  const gran = granularityForRange(span);
  const current = ++revision;
  loading.value = true;
  pending.value = false;
  error.value = '';
  try {
    const data = await readHistory(async until => {
      const args = [
        'agent', 'metrics', 'history', '--state-dir', dir,
        '--granularity', gran,
        '--since', new Date(start).toISOString(),
        '--until', until,
        '--limit', '1000',
      ];
      if (props.site) args.push('--site', props.site);
      const result = await runCommand(args);
      return result.data as HistoryPage;
    }, new Date(end).toISOString(), () => current !== revision);
    if (current !== revision) return;
    activeGranularity.value = gran;
    samples.value = data;
    range.value = { start, end };
    cursor.value = undefined;
    selectedEvent.value = null;
  } catch {
    if (current === revision) {
      samples.value = [];
      error.value = 'queryFailed';
    }
  } finally {
    if (current === revision) loading.value = false;
  }
}
usePolling(() => void refresh(), 60000, computed(() => !!props.directory && minutes.value > 0));

const line = computed(() => seriesFor(samples.value, metric.value));
const gaps = computed(() => samples.value.filter((s, i, all) => hasGap(s, all[i - 1])).length);
const markers = computed(() => correlateEvents(props.timelineEvents ?? [], range.value.start, range.value.end));

const valueText = (v: number) => {
  const n = (x: number) => x.toLocaleString(undefined, { maximumFractionDigits: 2 });
  if (metric.value.endsWith('_ratio')) return n(v * 100) + '%';
  if (metric.value === 'memory_bytes') return n(v / 1048576) + ' MiB';
  if (metric.value === 'p95_le_ms') return '≤ ' + n(v) + ' ms';
  if (metric.value === 'in_bytes_per_second' || metric.value === 'out_bytes_per_second') {
    if (v >= 1048576) return n(v / 1048576) + ' MiB/s';
    if (v >= 1024) return n(v / 1024) + ' KiB/s';
    return n(v) + ' B/s';
  }
  return n(v);
};
const title = computed(() => t(`metrics.plot.${metric.value}`));
const chosen = computed(() => line.value[cursor.value ?? line.value.length - 1]);
const peak = computed(() => line.value.reduce((n, p) => Math.max(n, p.value), 0));
const top = computed(() => peak.value || (metric.value === 'memory_bytes' ? 1048576 : 1));
const x = (time: number) => 1000 * (time - range.value.start) / (range.value.end - range.value.start);
const y = (value: number) => 149 - 140 * value / top.value;
// 每一段以独立的子路径开始。孤立样本也画一个点，避免断采两侧被错误连接。
const path = computed(() => line.value.map((p, i, points) => {
  const start = p.move ? 'M' : 'L';
  const dot = p.move && (i === points.length - 1 || points[i + 1].move) ? 'h0.01' : '';
  return start + x(p.time).toFixed(3) + ',' + y(p.value).toFixed(2) + dot;
}).join(' '));
function hover(e: PointerEvent) {
  if (!line.value.length) return;
  const box = (e.currentTarget as Element).getBoundingClientRect();
  const target = (e.clientX - box.left) / box.width * 1000;
  let a = 0;
  let b = line.value.length - 1;
  while (a < b) {
    const mid = (a + b) >> 1;
    if (x(line.value[mid].time) < target) a = mid + 1;
    else b = mid;
  }
  if (a > 0 && target - x(line.value[a - 1].time) < x(line.value[a].time) - target) a--;
  cursor.value = a;
}
function step(n: number) {
  cursor.value = Math.max(0, Math.min(line.value.length - 1, (cursor.value ?? line.value.length - 1) + n));
}
function stamp(ms: number) { return new Date(ms).toLocaleString(lang(), { hourCycle: 'h23' }); }
const ticks = computed(() => [0, .25, .5, .75, 1].map(part => {
  const r = range.value;
  const date = new Date(r.start + part * (r.end - r.start));
  const hm = date.toLocaleTimeString(lang(), { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
  return r.end - r.start >= 86400000 ? (date.getMonth() + 1) + '/' + date.getDate() + ' ' + hm : hm;
}));
</script>

<template>
  <div class="sec-head">
    <h2>{{ t('metrics.trends') }}</h2>
    <span class="sec-head__note">{{ t(`metrics.granularity.${activeGranularity}`) }} · {{ zone }}</span>
  </div>
  <section class="trends">
    <div v-if="site" class="trends__site-bar">
      <span class="trends__site-chip mono">{{ t('metrics.sites.filtering', { site }) }}</span>
      <span class="trends__site-hint">{{ t('metrics.sites.resourceHostOnly') }}</span>
      <button type="button" class="trends__event-link" @click="emit('clear-site')">
        {{ t('metrics.sites.showAll') }}
      </button>
    </div>
    <div class="trends__tools">
      <FhSelect
        :model-value="metric"
        :options="metricOptions"
        :aria-label="t('metrics.trends')"
        @update:model-value="(v) => { metric = v as Metric; }"
      />
      <div class="trends__ranges">
        <button v-for="n in [15, 60, 360, 1440, 10080, 0]" :key="n" :aria-pressed="minutes === n"
          @click="minutes = n">{{ t(`metrics.range.${n}`) }}</button>
      </div>
      <FhButton size="small" :loading="loading" :disabled="!directory" @click="refresh">
        <RefreshCw :size="13" /> {{ t(minutes ? 'metrics.refresh' : 'metrics.query') }}
      </FhButton>
    </div>
    <div v-if="!minutes" class="trends__tools">
      <label>{{ t('metrics.from') }} <input v-model="from" type="datetime-local" /></label>
      <label>{{ t('metrics.to') }} <input v-model="to" type="datetime-local" /></label>
    </div>
    <p v-if="error" class="trends__empty" role="alert">{{ t(`metrics.${error}`) }}</p>
    <p v-else-if="pending && directory" class="trends__empty">{{ t('metrics.pending') }}</p>
    <p v-else-if="!line.length || !chosen" class="trends__empty">
      {{ t(!directory ? 'metrics.unavailable' : loading ? 'metrics.loading' : samples.length ? 'metrics.noValues' : 'metrics.empty') }}
    </p>
    <template v-else>
      <div class="trends__readout">
        <b>{{ valueText(chosen.value) }}</b> {{ stamp(chosen.time) }}
        <span>{{ t('metrics.peak') }} {{ valueText(peak) }}</span>
      </div>
      <div class="trends__chart">
        <div class="trends__axis">
          <span>{{ valueText(top) }}</span><span>{{ valueText(top / 2) }}</span><span>0</span>
        </div>
        <div class="trends__plot" tabindex="0" role="slider" :aria-label="title"
          :aria-valuemin="1" :aria-valuemax="line.length" :aria-valuenow="(cursor ?? line.length - 1) + 1"
          :aria-valuetext="stamp(chosen.time) + ' ' + valueText(chosen.value)"
          @pointermove="hover" @pointerleave="cursor = undefined"
          @keydown.left.prevent="step(-1)" @keydown.right.prevent="step(1)"
          @keydown.home.prevent="cursor = 0" @keydown.end.prevent="cursor = line.length - 1">
          <svg viewBox="0 0 1000 158" preserveAspectRatio="none" aria-hidden="true">
            <path d="M0 9H1000 M0 79H1000 M0 149H1000" stroke="var(--line-strong)" stroke-dasharray="4 4" />
            <path v-for="ev in markers" :key="'ln-' + ev.id"
              :d="'M' + x(ev.time).toFixed(2) + ' 9V149'"
              :stroke="ev.severity === 'err' ? 'var(--err, #dc2626)' : ev.severity === 'warn' ? 'var(--warn)' : 'var(--muted)'"
              stroke-opacity="0.45" stroke-dasharray="2 3" />
            <path :d="path" stroke="var(--accent)" stroke-linecap="round" stroke-linejoin="round"
              stroke-width="2" vector-effect="non-scaling-stroke" fill="none" />
            <path :d="'M'+x(chosen.time)+' 9V149'" stroke="var(--muted)" stroke-dasharray="2 4" />
          </svg>
          <button v-for="ev in markers" :key="ev.id" type="button"
            class="trends__marker" :class="'trends__marker--' + ev.severity"
            :style="{ left: (x(ev.time) / 10).toFixed(2) + '%' }"
            :title="stamp(ev.time) + ' · ' + ev.detail"
            @click.stop="selectedEvent = ev" />
          <i :style="{ left: x(chosen.time)/10 + '%', top: y(chosen.value)/158*100 + '%' }" />
        </div>
        <div class="trends__ticks"><span v-for="(tick,i) in ticks" :key="i">{{ tick }}</span></div>
      </div>
      <div v-if="selectedEvent" class="trends__event-bar">
        <span class="trends__src">{{ t(`metrics.eventSource.${selectedEvent.source}`) }}</span>
        <b>{{ selectedEvent.label }}</b>
        <span>{{ stamp(selectedEvent.time) }}</span>
        <span class="trends__event-detail">{{ selectedEvent.detail }}</span>
        <button type="button" class="trends__event-link" @click="emit('open-pane', selectedEvent.pane)">
          {{ t('metrics.eventInspect') }}
        </button>
      </div>
    </template>
    <div v-if="samples.length" class="trends__foot">
      <span>{{ t('metrics.summary', { n: line.length, total: samples.length, gaps }) }}</span>
      <span>{{ t('metrics.coverage') }} {{ stamp(Date.parse(samples[0].sampled_at)) }} – {{ stamp(Date.parse(samples[samples.length - 1].sampled_at)) }}</span>
    </div>
  </section>
</template>

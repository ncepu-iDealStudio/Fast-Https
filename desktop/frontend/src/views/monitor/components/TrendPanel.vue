<script setup lang="ts">
import { computed, onUnmounted, ref, shallowRef, watch } from 'vue';
import { RefreshCw } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import { useI18n } from '../../../composables/useI18n';
import { usePolling } from '../../../composables/usePolling';
import { runCommand } from '../../../services/api/command';
import { hasGap, readHistory, seriesFor, type Metric, type Sample, type HistoryPage } from '../metrics';

const props = defineProps<{ directory: string; instance?: number }>();
const { t, lang } = useI18n();
const metric = ref<Metric>('qps');
const choices: Metric[] = ['qps', 'http_5xx_ratio', 'cpu_busy_ratio', 'memory_used_ratio', 'cpu_cores', 'memory_bytes'];
const minutes = ref(15);
const now = Date.now();
const localInput = (ms: number) => new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 16);
const from = ref(localInput(now - 3600000));
const to = ref(localInput(now));
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const range = ref({ start: now - 900000, end: now });
const samples = shallowRef<Sample[]>([]);
const loading = ref(false);
const pending = ref(false);
const error = ref('');
const cursor = ref<number>();
let revision = 0;

function clear() {
  ++revision;
  samples.value = [];
  cursor.value = undefined;
  loading.value = false;
  pending.value = false;
  error.value = '';
}
onUnmounted(clear);
watch([() => props.directory, () => props.instance, minutes], () => {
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
  if (!Number.isFinite(start) || !Number.isFinite(end) || start >= end || end > Date.now() ||
    end - start > 7 * 86400000) {
    error.value = 'invalid';
    return;
  }
  const current = ++revision;
  loading.value = true;
  pending.value = false;
  error.value = '';
  try {
    const data = await readHistory(async until => {
      const result = await runCommand(['agent', 'metrics', 'history', '--state-dir', dir,
        '--since', new Date(start).toISOString(), '--until', until, '--limit', '1000']);
      return result.data as HistoryPage;
    }, new Date(end).toISOString(), () => current !== revision);
    if (current !== revision) return;
    samples.value = data;
    range.value = { start, end };
    cursor.value = undefined;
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
const gaps = computed(() => samples.value.filter((s, i, all) => hasGap(s, all[i-1])).length);
const valueText = (v: number) => {
  const n = (x: number) => x.toLocaleString(undefined, { maximumFractionDigits: 2 });
  if (metric.value.endsWith('_ratio')) return n(v * 100) + '%';
  if (metric.value === 'memory_bytes') return n(v / 1048576) + ' MiB';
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
    <span class="sec-head__note">{{ t('metrics.raw') }} · {{ zone }}</span>
  </div>
  <section class="trends">
    <div class="trends__tools">
      <select v-model="metric" :aria-label="t('metrics.trends')">
        <option v-for="key in choices" :key="key" :value="key">{{ t(`metrics.plot.${key}`) }}</option>
      </select>
      <div class="trends__ranges">
        <button v-for="n in [15, 60, 360, 0]" :key="n" :aria-pressed="minutes === n"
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
            <path :d="path" stroke="var(--accent)" stroke-linecap="round" stroke-linejoin="round"
              stroke-width="2" vector-effect="non-scaling-stroke" fill="none" />
            <path :d="'M'+x(chosen.time)+' 9V149'" stroke="var(--muted)" stroke-dasharray="2 4" />
          </svg>
          <i :style="{ left: x(chosen.time)/10 + '%', top: y(chosen.value)/158*100 + '%' }" />
        </div>
        <div class="trends__ticks"><span v-for="(tick,i) in ticks" :key="i">{{ tick }}</span></div>
      </div>
    </template>
    <div v-if="samples.length" class="trends__foot">
      <span>{{ t('metrics.summary', { n: line.length, total: samples.length, gaps }) }}</span>
      <span>{{ t('metrics.coverage') }} {{ stamp(Date.parse(samples[0].sampled_at)) }} – {{ stamp(Date.parse(samples[samples.length - 1].sampled_at)) }}</span>
    </div>
  </section>
</template>

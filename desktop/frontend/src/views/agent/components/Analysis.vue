<script setup lang="ts">
/**
 * 9D.3–9D.7 历史趋势分析报告：
 * - 无模型模式下完全可用，本地独立计算对比基线、覆盖率与规则结论；
 * - 调用模型前强制预览实际脱敏外发载荷与本地临时代号映射，取消则请求数为零；
 * - 重复提交同一请求复用 report_id；历史报告落盘可随时回查。
 */
import { computed, ref, watch } from 'vue';
import { BarChart3, Eye, FileText, RefreshCw, Sparkles } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import FhSelect from '../../../components/ui/FhSelect.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import {
  buildReportArgs,
  formatSignedMs,
  formatSignedPct,
  hasOutboundLeak,
  type BaselineMode,
  type ReportPreset,
  type ReportSection,
  type ReportSummary,
  type TrendReport,
} from '../analysis';

const props = defineProps<{
  stateDir: string;
  initialSite?: string;
  initialIncidentId?: string;
}>();

const emit = defineEmits<{
  'open-monitor-site': [siteKey: string];
}>();

const { t } = useI18n();
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;

const preset = ref<ReportPreset>('1h');
const baseline = ref<BaselineMode>('auto');
const presetOptions = computed(() => [
  { value: '1h', label: t('agent.analysis.preset.1h') },
  { value: '6h', label: t('agent.analysis.preset.6h') },
  { value: 'today', label: t('agent.analysis.preset.today') },
  { value: '7d', label: t('agent.analysis.preset.7d') },
]);
const baselineOptions = computed(() => [
  { value: 'auto', label: t('agent.analysis.base.auto') },
  { value: 'last_week', label: t('agent.analysis.base.last_week') },
  { value: 'previous', label: t('agent.analysis.base.previous') },
  { value: 'none', label: t('agent.analysis.base.none') },
]);
const site = ref(props.initialSite ?? '');
const incidentId = ref(props.initialIncidentId ?? '');
const allSections: ReportSection[] = ['traffic', 'latency', 'errors', 'resources', 'incidents'];
const sections = ref<ReportSection[]>([...allSections]);

const reports = ref<ReportSummary[]>([]);
const currentReport = ref<TrendReport | null>(null);
const previewReport = ref<TrendReport | null>(null);
const previewOpen = ref(false);
const loading = ref(false);
const error = ref('');
const notice = ref('');

watch(() => props.initialSite, (v) => { if (v !== undefined) site.value = v; });
watch(() => props.initialIncidentId, (v) => { if (v !== undefined) incidentId.value = v; });

async function loadList(): Promise<void> {
  if (!props.stateDir) {
    reports.value = [];
    return;
  }
  try {
    const res = await runCommand(['agent', 'reports', 'list', '--state-dir', props.stateDir, '--limit', '20']);
    reports.value = ((res.data as { reports?: ReportSummary[] } | undefined)?.reports) ?? [];
  } catch {
    reports.value = [];
  }
}

watch(() => props.stateDir, () => { void loadList(); }, { immediate: true });

function toggleSection(sec: ReportSection): void {
  if (sections.value.includes(sec)) {
    if (sections.value.length > 1) sections.value = sections.value.filter((x) => x !== sec);
  } else {
    sections.value = [...sections.value, sec];
  }
}

async function runReport(mode: 'local' | 'preview' | 'model'): Promise<void> {
  if (!props.stateDir || loading.value) return;
  loading.value = true;
  error.value = '';
  notice.value = '';
  try {
    const args = buildReportArgs({
      stateDir: props.stateDir,
      preset: preset.value,
      baseline: baseline.value,
      site: site.value,
      incidentId: incidentId.value,
      sections: sections.value,
      timezone: zone,
      preview: mode === 'preview',
      useModel: mode === 'model',
    });
    const res = await runCommand(args);
    const data = res.data as { preview?: boolean; reused?: boolean; report: TrendReport };
    if (mode === 'preview') {
      previewReport.value = data.report;
      previewOpen.value = true;
    } else {
      previewOpen.value = false;
      previewReport.value = null;
      currentReport.value = data.report;
      if (data.reused) notice.value = t('agent.analysis.reused');
      await loadList();
    }
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    loading.value = false;
  }
}

async function openSaved(reportId: string): Promise<void> {
  if (!props.stateDir || loading.value) return;
  loading.value = true;
  error.value = '';
  notice.value = '';
  try {
    const res = await runCommand(['agent', 'reports', 'get', reportId, '--state-dir', props.stateDir]);
    currentReport.value = res.data as TrendReport;
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    loading.value = false;
  }
}

const previewLeak = computed(() => {
  const p = previewReport.value;
  if (!p) return false;
  return hasOutboundLeak(p.outbound_preview.payload, [site.value, incidentId.value]);
});

const dash = '—';
const num = (v?: number) => (v == null ? dash : v.toLocaleString(undefined, { maximumFractionDigits: 2 }));
const pct = (v?: number) => (v == null ? dash : (v * 100).toFixed(2) + '%');
</script>

<template>
  <div class="fault-overview">
    <section class="box">
      <div class="row">
        <BarChart3 :size="16" />
        <b class="grow">{{ t('agent.analysis.title') }}</b>
        <span class="muted">{{ zone }}</span>
      </div>
      <p>{{ t('agent.analysis.desc') }}</p>

      <div class="row">
        <label>
          <span>{{ t('agent.analysis.range') }}</span>
          <FhSelect
            :model-value="preset"
            :options="presetOptions"
            :aria-label="t('agent.analysis.range')"
            @update:model-value="(v) => { preset = v as ReportPreset; }"
          />
        </label>
        <label>
          <span>{{ t('agent.analysis.baseline') }}</span>
          <FhSelect
            :model-value="baseline"
            :options="baselineOptions"
            :aria-label="t('agent.analysis.baseline')"
            @update:model-value="(v) => { baseline = v as BaselineMode; }"
          />
        </label>
        <label>
          <span>{{ t('agent.analysis.site') }}</span>
          <input v-model="site" class="mono" :placeholder="t('agent.analysis.sitePh')" />
        </label>
        <label>
          <span>{{ t('agent.analysis.incident') }}</span>
          <input v-model="incidentId" class="mono" :placeholder="t('agent.analysis.incidentPh')" />
        </label>
      </div>

      <div class="row">
        <small>{{ t('agent.analysis.sections') }}</small>
        <label v-for="sec in allSections" :key="sec" class="notify-check">
          <input
            type="checkbox"
            :checked="sections.includes(sec) && !(site.trim() && sec === 'resources')"
            :disabled="!!site.trim() && sec === 'resources'"
            @change="toggleSection(sec)"
          />
          <span>{{ t(`agent.analysis.sec.${sec}`) }}</span>
        </label>
      </div>

      <div class="row">
        <FhButton size="small" variant="primary" :loading="loading" :disabled="!stateDir" @click="runReport('local')">
          <FileText :size="13" /> {{ t('agent.analysis.runLocal') }}
        </FhButton>
        <FhButton size="small" :loading="loading" :disabled="!stateDir" @click="runReport('preview')">
          <Eye :size="13" /> {{ t('agent.analysis.previewAI') }}
        </FhButton>
      </div>

      <p v-if="error" class="warning" role="alert">{{ error }}</p>
      <p v-if="notice" class="good">{{ notice }}</p>
    </section>

    <section v-if="currentReport" class="box">
      <div class="row">
        <b class="grow mono">{{ currentReport.report_id }} · {{ currentReport.rule_findings.classification }}</b>
        <span class="fault-pill fault-pill--info">{{ currentReport.granularity }}</span>
        <span class="fault-pill" :class="currentReport.comparable ? 'fault-pill--ok' : 'fault-pill--warning'">
          {{ currentReport.comparable ? t('agent.analysis.comparable') : t('agent.analysis.incomparable') }}
        </span>
        <FhButton
          v-if="currentReport.site" size="small"
          @click="emit('open-monitor-site', currentReport.site)"
        >
          {{ t('agent.analysis.backCurve') }}
        </FhButton>
      </div>

      <p>{{ currentReport.rule_findings.summary }}</p>
      <p v-if="!currentReport.comparable && currentReport.incomparable_reason" class="warning">
        {{ currentReport.incomparable_reason }}
      </p>

      <div class="detail-grid">
        <div class="detail-card">
          <small>{{ t('agent.analysis.currentStats') }}</small>
          <div class="mono">
            QPS {{ num(currentReport.current.qps_mean) }} ({{ t('metrics.peak') }} {{ num(currentReport.current.qps_peak) }}) ·
            P95 {{ num(currentReport.current.p95_max_ms) }} ms · 5xx {{ pct(currentReport.current.http_5xx_ratio) }}
          </div>
          <small class="mono">
            {{ t('agent.analysis.coverageMeta', {
              n: currentReport.current.samples,
              cov: Math.round(currentReport.current.coverage_ratio * 100),
              gaps: currentReport.current.gaps,
              sw: currentReport.current.instance_switches,
            }) }}
          </small>
        </div>
        <div class="detail-card">
          <small>{{ t('agent.analysis.deltaStats') }}</small>
          <div v-if="currentReport.deltas" class="mono">
            QPS {{ formatSignedPct(currentReport.deltas.qps_delta_ratio) }} ·
            P95 {{ formatSignedMs(currentReport.deltas.p95_delta_ms) }} ·
            5xx {{ formatSignedPct(currentReport.deltas.error_delta_points) }}
          </div>
          <div v-else class="muted">{{ t('agent.analysis.noBaselineDelta') }}</div>
          <small v-if="currentReport.rule_findings.onset_at" class="mono">
            {{ t('agent.analysis.onset') }}: {{ currentReport.rule_findings.onset_at }}
          </small>
        </div>
      </div>

      <div class="detail-grid">
        <div class="detail-card">
          <small>{{ t('agent.fault.sectionRule') }}</small>
          <ul class="detail-list">
            <li v-for="(r, i) in currentReport.rule_findings.reasons" :key="'r' + i">{{ r }}</li>
          </ul>
          <template v-if="currentReport.rule_findings.missing_evidence.length">
            <small>{{ t('agent.fault.aiMissing') }}</small>
            <ul class="detail-list">
              <li v-for="(m, i) in currentReport.rule_findings.missing_evidence" :key="'m' + i">{{ m }}</li>
            </ul>
          </template>
          <small>{{ t('agent.fault.aiChecks') }}</small>
          <ul class="detail-list">
            <li v-for="(c, i) in currentReport.rule_findings.checks" :key="'c' + i">{{ c }}</li>
          </ul>
        </div>

        <div class="detail-card">
          <div class="row">
            <Sparkles :size="14" />
            <small class="grow">{{ t('agent.fault.sectionAI') }} ({{ currentReport.model_result.status }})</small>
          </div>
          <p v-if="currentReport.model_result.divergence" class="warning">
            {{ currentReport.model_result.divergence }}
          </p>
          <template v-if="currentReport.model_result.status === 'success'">
            <ul v-if="currentReport.model_result.possible_causes?.length" class="detail-list">
              <li v-for="(c, i) in currentReport.model_result.possible_causes" :key="'mc' + i">{{ c }}</li>
            </ul>
            <ul v-if="currentReport.model_result.checks?.length" class="detail-list">
              <li v-for="(c, i) in currentReport.model_result.checks" :key="'mk' + i">{{ c }}</li>
            </ul>
          </template>
          <p v-else class="muted">{{ t('agent.analysis.modelNotUsed') }}</p>
          <small v-if="currentReport.outbound_preview.pseudonym_map" class="mono">
            {{ t('agent.analysis.pseudonymLocal') }}: {{ JSON.stringify(currentReport.outbound_preview.pseudonym_map) }}
          </small>
        </div>
      </div>
    </section>

    <section class="box">
      <div class="row">
        <b class="grow">{{ t('agent.analysis.savedTitle') }}</b>
        <FhButton size="small" :disabled="!stateDir" @click="loadList">
          <RefreshCw :size="12" /> {{ t('ops.refresh') }}
        </FhButton>
      </div>
      <p v-if="!reports.length" class="muted">{{ t('agent.analysis.savedEmpty') }}</p>
      <div v-else class="incident-rows">
        <button
          v-for="r in reports" :key="r.report_id" type="button"
          class="incident-row"
          :class="{ 'is-selected': currentReport?.report_id === r.report_id }"
          @click="openSaved(r.report_id)"
        >
          <span class="fault-pill fault-pill--info">{{ r.granularity }}</span>
          <div class="incident-row__main">
            <div class="incident-row__top">
              <b class="mono">{{ r.report_id }}</b>
              <span>{{ r.classification || r.status }}</span>
              <span class="fault-pill">{{ r.model_status }}</span>
            </div>
            <div class="incident-row__meta mono">
              <span>{{ r.since_at }} → {{ r.until_at }}</span>
              <span v-if="r.site">{{ r.site }}</span>
            </div>
          </div>
        </button>
      </div>
    </section>

    <FhDialog
      :open="previewOpen"
      :title="t('agent.analysis.previewTitle')"
      :description="t('agent.analysis.previewDesc')"
      @update:open="(v: boolean) => { previewOpen = v; if (!v) previewReport = null; }"
    >
      <div v-if="previewReport" class="detail-confirm">
        <p v-if="previewLeak" class="warning">{{ t('agent.analysis.leakWarn') }}</p>
        <p v-if="previewReport.outbound_preview.pseudonym_map" class="mono">
          {{ t('agent.analysis.pseudonymLocal') }}: {{ JSON.stringify(previewReport.outbound_preview.pseudonym_map) }}
        </p>
        <pre class="analysis-json mono">{{ JSON.stringify(previewReport.outbound_preview.payload, null, 2) }}</pre>
      </div>
      <template #footer>
        <FhButton @click="previewOpen = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="loading" :disabled="previewLeak" @click="runReport('model')">
          {{ t('agent.analysis.confirmSendAI') }}
        </FhButton>
      </template>
    </FhDialog>
  </div>
</template>

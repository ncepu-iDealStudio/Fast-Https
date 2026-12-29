<script setup lang="ts">
/**
 * 9C.1 故障概览与三类证据对照：突出最高影响故障、待确认数量、最近检查时间与只读健康手测。
 */
import { computed, ref } from 'vue';
import { Activity, AlertTriangle, CheckCircle2, Play, RefreshCw, ShieldAlert } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhSelect from '../../../components/ui/FhSelect.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import type { AgentPanel } from '../../../services/api/agent';
import {
  classifyEvidenceVerdict,
  type ActiveProbeResult,
  type IncidentGroup,
  type ProbeOnceResult,
} from '../incidents';

export interface UpstreamMetricsSummary {
  healthy?: number;
  unhealthy?: number;
  unknown?: number;
  drained?: number;
  last_http_5xx?: number;
  active_healthy?: number;
  active_unhealthy?: number;
  active_unknown?: number;
  active_probes?: ActiveProbeResult[];
}

const props = defineProps<{
  panel?: AgentPanel;
  incidents: IncidentGroup[];
  attentionCount: number;
  upstream?: UpstreamMetricsSummary;
  checking: boolean;
}>();

const emit = defineEmits<{
  refresh: [];
  inspect: [taskId: string];
  'open-tab': [tab: 'incidents' | 'notifications' | 'setup'];
}>();

const { t } = useI18n();

const activeCount = computed(() => props.incidents.filter((g) => g.bucket === 'active').length);
const pendingCount = computed(() => props.incidents.filter((g) => g.bucket === 'pending').length);
const recoveredCount = computed(() => props.incidents.filter((g) => g.bucket === 'recovered').length);
const topIncident = computed(() =>
  props.incidents.find((g) => g.bucket === 'pending' || g.bucket === 'active') ?? null,
);
const monitorUnavailable = computed(() =>
  !props.panel || props.panel.Monitor === 'stopped' || props.panel.Collection !== 'ok' && !props.panel.LastSample,
);

const activeProbes = computed(() => props.upstream?.active_probes ?? []);
const verdict = computed(() => classifyEvidenceVerdict(
  {
    healthy: props.upstream?.healthy,
    unhealthy: props.upstream?.unhealthy,
    http5xx: props.upstream?.last_http_5xx,
  },
  {
    healthy: props.upstream?.active_healthy,
    unhealthy: props.upstream?.active_unhealthy,
  },
));

// 单次只读手测（9C.6：不保存配置、不改变定时计数、不触发告警）
const probeAddr = ref('');
const probePath = ref('/health');
const probeScheme = ref<'http' | 'https'>('http');
const schemeOptions = [
  { value: 'http', label: 'http' },
  { value: 'https', label: 'https' },
] as const;
const probeBusy = ref(false);
const probeResult = ref<ProbeOnceResult | null>(null);
const probeErr = ref('');

async function runManualProbe(): Promise<void> {
  const addr = probeAddr.value.trim();
  const path = probePath.value.trim() || '/health';
  if (!addr || probeBusy.value) return;
  probeBusy.value = true;
  probeErr.value = '';
  try {
    const res = await runCommand([
      'upstream', 'probe', addr,
      '--scheme', probeScheme.value,
      '--path', path,
      '--timeout-ms', '1000',
    ]);
    probeResult.value = res.data as ProbeOnceResult;
  } catch (e) {
    probeErr.value = e instanceof Error ? e.message : String(e);
    probeResult.value = null;
  } finally {
    probeBusy.value = false;
  }
}
</script>

<template>
  <div class="fault-overview">
    <div v-if="monitorUnavailable" class="warning" role="status">
      <AlertTriangle :size="15" />
      <span>{{ t('agent.fault.monitorDisconnected') }}</span>
    </div>

    <div class="fault-kpis">
      <button type="button" class="fault-kpi" :class="{ 'is-warn': activeCount > 0 }" @click="emit('open-tab', 'incidents')">
        <span class="fault-kpi__label">{{ t('agent.fault.kpiActive') }}</span>
        <b class="mono">{{ activeCount }}</b>
      </button>
      <button type="button" class="fault-kpi" :class="{ 'is-warn': pendingCount > 0 }" @click="emit('open-tab', 'incidents')">
        <span class="fault-kpi__label">{{ t('agent.fault.kpiPending') }}</span>
        <b class="mono">{{ pendingCount }}</b>
      </button>
      <button type="button" class="fault-kpi" @click="emit('open-tab', 'incidents')">
        <span class="fault-kpi__label">{{ t('agent.fault.kpiRecovered') }}</span>
        <b class="mono">{{ recoveredCount }}</b>
      </button>
      <div class="fault-kpi">
        <span class="fault-kpi__label">{{ t('agent.fault.kpiAttention') }}</span>
        <b class="mono">{{ attentionCount }}</b>
      </div>
    </div>

    <section class="box fault-focus">
      <div class="row">
        <ShieldAlert v-if="topIncident" :size="18" class="fault-ico--warn" />
        <CheckCircle2 v-else :size="18" class="good" />
        <b class="grow">
          {{ topIncident ? t('agent.fault.topTitle') : t('agent.fault.allClear') }}
        </b>
        <FhButton size="small" :loading="checking" @click="emit('refresh')">
          <RefreshCw :size="13" /> {{ t('agent.fault.checkNow') }}
        </FhButton>
      </div>
      <template v-if="topIncident">
        <div class="fault-focus__meta">
          <span class="fault-pill" :class="'fault-pill--' + topIncident.severity">{{ topIncident.severity }}</span>
          <span class="mono">{{ topIncident.type }}</span>
          <span v-if="topIncident.incidentId" class="mono muted">#{{ topIncident.incidentId.slice(0, 12) }}</span>
          <span class="muted">{{ topIncident.updatedAt }}</span>
        </div>
        <p>{{ topIncident.impact || topIncident.message }}</p>
        <div class="row">
          <span class="muted grow">{{ t(`agent.fault.next.${topIncident.nextAction}`) }}</span>
          <FhButton size="small" variant="primary" @click="emit('inspect', topIncident.primaryTaskId)">
            {{ t('agent.fault.inspect') }}
          </FhButton>
        </div>
      </template>
      <template v-else>
        <p>{{ t('agent.fault.allClearHint', { time: panel?.LastSample || panel?.LastCollect || '—' }) }}</p>
      </template>
    </section>

    <section class="box">
      <div class="row">
        <Activity :size="16" />
        <b class="grow">{{ t('agent.probe.title') }}</b>
        <span class="fault-pill fault-pill--info">{{ t(`agent.probe.verdict.${verdict}`) }}</span>
      </div>
      <p>{{ t('agent.probe.desc') }}</p>

      <div class="probe-split">
        <div class="probe-card">
          <small>{{ t('agent.probe.passive') }}</small>
          <div class="mono">
            {{ t('agent.probe.passiveSummary', {
              ok: upstream?.healthy ?? 0,
              fail: upstream?.unhealthy ?? 0,
              unknown: upstream?.unknown ?? 0,
              drained: upstream?.drained ?? 0,
              e5xx: upstream?.last_http_5xx ?? 0,
            }) }}
          </div>
        </div>
        <div class="probe-card">
          <small>{{ t('agent.probe.scheduled') }}</small>
          <div class="mono" v-if="activeProbes.length">
            {{ t('agent.probe.activeSummary', {
              ok: upstream?.active_healthy ?? 0,
              fail: upstream?.active_unhealthy ?? 0,
              unknown: upstream?.active_unknown ?? 0,
            }) }}
          </div>
          <div v-else class="muted">{{ t('agent.probe.disabled') }}</div>
        </div>
      </div>

      <div v-if="activeProbes.length" class="probe-list">
        <div v-for="p in activeProbes" :key="p.group_key + '|' + p.address" class="probe-item">
          <span class="fault-pill" :class="p.status === 'healthy' ? 'fault-pill--ok' : p.status === 'unhealthy' ? 'fault-pill--error' : 'fault-pill--info'">
            {{ p.status }}
          </span>
          <b class="mono">{{ p.address }}</b>
          <span class="mono muted">{{ p.site_key }} {{ p.location }} · {{ p.path }}</span>
          <span class="mono muted">
            {{ p.last_http_status ? `HTTP ${p.last_http_status}` : p.phase || '—' }} · {{ p.latency_ms ?? 0 }}ms
          </span>
        </div>
      </div>

      <div class="probe-manual">
        <small>{{ t('agent.probe.manualTitle') }}</small>
        <div class="row">
          <FhSelect
            :model-value="probeScheme"
            :options="schemeOptions"
            :aria-label="t('agent.probe.scheme')"
            mono
            @update:model-value="(v) => { probeScheme = v === 'https' ? 'https' : 'http'; }"
          />
          <input v-model="probeAddr" class="mono" :placeholder="t('agent.probe.addrPh')" :aria-label="t('agent.probe.addrPh')" />
          <input v-model="probePath" class="mono" :placeholder="'/health'" :aria-label="t('agent.probe.pathPh')" />
          <FhButton size="small" :loading="probeBusy" :disabled="!probeAddr.trim()" @click="runManualProbe">
            <Play :size="12" /> {{ t('agent.probe.testOnce') }}
          </FhButton>
        </div>
        <p v-if="probeErr" class="warning">{{ probeErr }}</p>
        <div v-if="probeResult" class="probe-once-res">
          <span class="fault-pill" :class="probeResult.ok ? 'fault-pill--ok' : 'fault-pill--error'">
            {{ probeResult.ok ? 'OK' : 'FAIL' }}
          </span>
          <span class="mono">{{ probeResult.scheme }}://{{ probeResult.address }}{{ probeResult.path }}</span>
          <span class="mono">HTTP {{ probeResult.http_status || '—' }} · {{ probeResult.latency_ms }}ms · {{ probeResult.phase }}</span>
          <span v-if="probeResult.error" class="muted">{{ probeResult.error }}</span>
        </div>
      </div>
    </section>
  </div>
</template>

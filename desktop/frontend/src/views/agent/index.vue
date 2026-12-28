<script setup lang="ts">
import { computed, ref } from 'vue';
import { Activity, Bot, HardDrive, RefreshCw, Server } from '@lucide/vue';
import FhButton from '../../components/ui/FhButton.vue';
import FhDialog from '../../components/ui/FhDialog.vue';
import { useI18n } from '../../composables/useI18n';
import { usePolling } from '../../composables/usePolling';
import { useAppStore, type PaneKey } from '../../stores/app';
import { agentControl, type AgentPanel, type AgentAction } from '../../services/api/agent';
import { runCommand } from '../../services/api/command';
import { messageOf } from '../../services/api/base';
import { openConfigDir } from '../../services/api/app';
import Overview, { type UpstreamMetricsSummary } from './components/Overview.vue';
import IncidentList from './components/IncidentList.vue';
import IncidentDetail from './components/IncidentDetail.vue';
import NotificationSettings from './components/NotificationSettings.vue';
import Analysis from './components/Analysis.vue';
import ModelSettings from './components/ModelSettings.vue';
import Recommendations from './components/Recommendations.vue';
import AdjustmentDetail from './components/AdjustmentDetail.vue';
import RecoverySettings from './components/RecoverySettings.vue';
import PermissionSettings from './components/PermissionSettings.vue';
import type {
  MaintenanceStatusView,
  PermissionsView,
  RecoveryStatusView,
} from './automation';
import {
  activeAdjustments,
  type AdjustmentItem,
  type AdjustmentPolicyView,
  type ControlCapability,
  type LiveControlState,
} from './adjustments';
import {
  groupIncidents,
  uniqueAttentionCount,
  type AlertRecord,
  type Approval,
  type Escalation,
  type IncidentFilter,
  type TaskSummary,
} from './incidents';

type AgentTab = 'overview' | 'incidents' | 'recommendations' | 'recovery' | 'analysis' | 'model' | 'notifications' | 'setup';

const { t, te } = useI18n();
const app = useAppStore();
const panel = ref<AgentPanel>();
const tab = ref<AgentTab>('overview');
const recoverySubTab = ref<'recovery' | 'permissions'>('recovery');
const incidentFilter = ref<IncidentFilter>('all');
const selectedTaskId = ref('');
const selectedAdjustmentId = ref('');
const analysisSite = ref('');
const analysisIncident = ref('');

const tasks = ref<TaskSummary[]>([]);
const escalations = ref<Escalation[]>([]);
const approvals = ref<Approval[]>([]);
const alerts = ref<AlertRecord[]>([]);
const upstream = ref<UpstreamMetricsSummary | undefined>(undefined);
const adjustments = ref<AdjustmentItem[]>([]);
const adjustmentPolicy = ref<AdjustmentPolicyView | undefined>(undefined);
const adjustmentCaps = ref<ControlCapability[]>([]);
const liveControl = ref<LiveControlState | undefined>(undefined);
const permissions = ref<PermissionsView | undefined>(undefined);
const maintenance = ref<MaintenanceStatusView | undefined>(undefined);
const recoveryStatus = ref<RecoveryStatusView | undefined>(undefined);

const busy = ref('');
const error = ref('');
const preview = ref(false);
const confirm = ref<'restart' | 'stop'>();
const seconds = ref(5);
const auto = ref(false);
const dirty = ref(false);
const keepInterval = computed(() => seconds.value * 1000 === panel.value?.IntervalMS);
const managed = computed(() => panel.value?.Agent === 'managed');
const issue = computed(() => error.value || panel.value?.Problem);
const checking = ref(false);

const incidents = computed(() => groupIncidents(tasks.value, escalations.value, approvals.value));
const attentionCount = computed(() => uniqueAttentionCount(escalations.value));
const allActive = ref<AdjustmentItem[]>();
const activeUnknown = ref(false);
const activeAdjList = computed(() => allActive.value ?? activeAdjustments(adjustments.value));

const components = computed(() => {
  const p = panel.value;
  if (!p) return [];
  return [
    { name: 'Server', icon: Server, state: p.Server, pid: p.ServerPID },
    { name: 'Monitor', icon: Activity, state: p.Monitor, pid: p.MonitorPID },
    { name: 'Agent', icon: Bot, state: p.Agent, pid: p.AgentPID },
  ];
});
const progress = computed(() => {
  const p = panel.value;
  if (p?.Verified) return 'verified';
  if (!managed.value) return 'setup';
  if (!p?.LastCollect) return 'noSample';
  return p.Heartbeat === 'online' ? 'waitingSample' : 'waitingBeat';
});
function duration(ms: number) {
  return ms ? t('agent.seconds', { n: ms / 1000 }) : '—';
}
function reset(p: AgentPanel) {
  seconds.value = p.IntervalMS ? p.IntervalMS / 1000 : 5;
  auto.value = p.Auto;
  dirty.value = false;
  preview.value = false;
}

async function loadFaultData(stateDir: string, current: number): Promise<void> {
  if (!stateDir) {
    tasks.value = [];
    escalations.value = [];
    approvals.value = [];
    alerts.value = [];
    upstream.value = undefined;
    adjustments.value = [];
    allActive.value = undefined;
    activeUnknown.value = false;
    permissions.value = undefined;
    maintenance.value = undefined;
    recoveryStatus.value = undefined;
    app.setAgentAttentionCount(0);
    return;
  }
  const [tRes, eRes, aRes, alRes, mRes, adjRes, autoRes] = await Promise.all([
    runCommand(['agent', 'tasks', '--state-dir', stateDir]).catch(() => null),
    runCommand(['agent', 'escalations', '--state-dir', stateDir]).catch(() => null),
    runCommand(['agent', 'approvals', '--state-dir', stateDir]).catch(() => null),
    runCommand(['agent', 'alerts', '--state-dir', stateDir, '--limit', '50']).catch(() => null),
    runCommand(['agent', 'metrics', '--state-dir', stateDir]).catch(() => null),
    runCommand(['agent', 'adjustments', 'list', '--state-dir', stateDir]).catch(() => null),
    runCommand(['agent', 'automation', 'status', '--state-dir', stateDir]).catch(() => null),
  ]);
  if (current !== generation) return;
  tasks.value = ((tRes?.data as { tasks?: TaskSummary[] } | undefined)?.tasks) ?? [];
  escalations.value = ((eRes?.data as { escalations?: Escalation[] } | undefined)?.escalations) ?? [];
  approvals.value = ((aRes?.data as { approvals?: Approval[] } | undefined)?.approvals) ?? [];
  alerts.value = ((alRes?.data as { alerts?: AlertRecord[] } | undefined)?.alerts) ?? [];
  upstream.value = (mRes?.data as { upstream?: UpstreamMetricsSummary } | undefined)?.upstream;
  const adjData = adjRes?.data as {
    adjustments?: AdjustmentItem[];
    policy?: AdjustmentPolicyView;
    capabilities?: ControlCapability[];
    live_control?: LiveControlState;
  } | undefined;
  adjustmentPolicy.value = adjData?.policy;
  adjustmentCaps.value = adjData?.capabilities ?? [];
  liveControl.value = adjData?.live_control;
  const autoData = autoRes?.data as {
    active_adjustments?: AdjustmentItem[];
    permissions?: PermissionsView;
    maintenance?: MaintenanceStatusView;
    recovery?: RecoveryStatusView;
  } | undefined;
  allActive.value = autoData?.active_adjustments;
  activeUnknown.value = !allActive.value;
  const history = adjData?.adjustments ?? [];
  // 近期列表有分页上限，旧的活动项仍需在建议页提供详情和撤销入口。
  if (allActive.value) {
    const activeIds = new Set(allActive.value.map(item => item.adjustment_id));
    adjustments.value = [...allActive.value, ...history.filter(item => !activeIds.has(item.adjustment_id))];
  } else {
    adjustments.value = history;
  }
  permissions.value = autoData?.permissions;
  maintenance.value = autoData?.maintenance;
  recoveryStatus.value = autoData?.recovery;
  app.setAgentAttentionCount(uniqueAttentionCount(escalations.value));
}

let generation = 0;
async function inspect(manual = false) {
  if (busy.value || checking.value || preview.value || confirm.value) return;
  const current = ++generation;
  checking.value = true;
  try {
    const p = await agentControl('inspect');
    if (current !== generation) return;
    panel.value = p;
    if (manual || error.value === 'failed') error.value = '';
    if (!dirty.value) reset(p);
    // 未启用时自动切到托管设置页；已启用后默认保持用户所在页签
    if (!p.Verified && p.Agent !== 'managed' && tab.value === 'overview' && !tasks.value.length) {
      tab.value = 'setup';
    }
    const dir = p.Problem && ['paths', 'config', 'version', 'missing'].includes(p.Problem) ? '' : p.StateDir;
    await loadFaultData(dir, current);
  } catch {
    if (current === generation) error.value = 'failed';
  } finally {
    checking.value = false;
  }
}
usePolling(() => void inspect(), 5000, computed(() => app.pane === 'agent'));

async function run(action: AgentAction) {
  if (busy.value || !panel.value) return;
  ++generation;
  busy.value = action;
  error.value = '';
  confirm.value = undefined;
  try {
    const p = await agentControl(action, keepInterval.value ? -1 : seconds.value, auto.value, panel.value.Revision);
    panel.value = p;
    if (action === 'preview') preview.value = true;
    else reset(p);
  } catch (e) {
    const code = messageOf(e);
    error.value = te('agent.error.' + code) ? code : 'failed';
    preview.value = false;
    try { panel.value = await agentControl('inspect'); } catch { /* 保留上次结果与错误提示 */ }
  } finally {
    busy.value = '';
  }
}

function inspectTask(taskId: string): void {
  selectedTaskId.value = taskId;
  tab.value = 'incidents';
}

function openPane(pane: PaneKey): void {
  app.activate(pane);
}

function openAnalysis(ctx: { site?: string; incidentId?: string }): void {
  analysisSite.value = ctx.site ?? '';
  analysisIncident.value = ctx.incidentId ?? '';
  tab.value = 'analysis';
}

function openMonitorForSite(siteKey: string): void {
  app.openMonitorForSite(siteKey);
}
</script>

<template>
  <div class="main__body agent-page">
    <div class="row">
      <strong class="grow" :class="{ good: panel?.Verified && !issue }">{{ t(`agent.${progress}`) }}</strong>
      <FhButton size="small" :disabled="!!busy || preview" :loading="checking" @click="inspect(true)">
        <RefreshCw :size="14" />{{ t('agent.refresh') }}
      </FhButton>
      <FhButton size="small" @click="app.activate('monitor')">{{ t('agent.sites') }}</FhButton>
    </div>

    <div class="agent-tabs" role="tablist">
      <button type="button" role="tab" :aria-selected="tab === 'overview'" @click="tab = 'overview'">
        {{ t('agent.tab.overview') }}
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'incidents'" @click="tab = 'incidents'">
        {{ t('agent.tab.incidents') }}
        <span v-if="attentionCount > 0" class="agent-tab__badge mono">{{ attentionCount }}</span>
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'recommendations'" @click="tab = 'recommendations'">
        {{ t('agent.tab.recommendations') }}
        <span v-if="activeAdjList.length > 0" class="agent-tab__badge mono">{{ activeAdjList.length }}</span>
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'recovery'" @click="tab = 'recovery'">
        {{ t('agent.tab.recovery') }}
        <span v-if="permissions?.emergency_paused || maintenance?.automation_paused" class="agent-tab__badge mono">!</span>
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'analysis'" @click="tab = 'analysis'">
        {{ t('agent.tab.analysis') }}
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'model'" @click="tab = 'model'">
        {{ t('agent.tab.model') }}
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'notifications'" @click="tab = 'notifications'">
        {{ t('agent.tab.notifications') }}
      </button>
      <button type="button" role="tab" :aria-selected="tab === 'setup'" @click="tab = 'setup'">
        {{ t('agent.tab.setup') }}
      </button>
    </div>

    <div v-if="issue" role="alert" class="warning">{{ t(`agent.error.${issue}`) }}</div>

    <div v-if="activeUnknown" role="alert" class="warning">{{ t('agent.adj.activeUnknown') }}</div>

    <Overview
      v-if="tab === 'overview'"
      :panel="panel"
      :incidents="incidents"
      :attention-count="attentionCount"
      :upstream="upstream"
      :checking="checking"
      @refresh="inspect(true)"
      @inspect="inspectTask"
      @open-tab="(next) => { tab = next; }"
    />

    <template v-else-if="tab === 'incidents'">
      <IncidentDetail
        v-if="selectedTaskId && panel?.StateDir"
        :state-dir="panel.StateDir"
        :task-id="selectedTaskId"
        @back="selectedTaskId = ''"
        @changed="inspect(true)"
        @open-pane="openPane"
        @analyze="(inc) => openAnalysis({ incidentId: inc })"
      />
      <IncidentList
        v-else
        :incidents="incidents"
        :filter="incidentFilter"
        :selected-task-id="selectedTaskId"
        @update:filter="(f) => { incidentFilter = f; }"
        @select="(id) => { selectedTaskId = id; }"
      />
    </template>

    <template v-else-if="tab === 'recommendations'">
      <AdjustmentDetail
        v-if="selectedAdjustmentId && panel?.StateDir"
        :state-dir="panel.StateDir"
        :adjustment-id="selectedAdjustmentId"
        @back="selectedAdjustmentId = ''"
        @changed="inspect(true)"
        @select="(id) => { selectedAdjustmentId = id; }"
      />
      <Recommendations
        v-else
        :state-dir="panel?.StateDir || ''"
        :items="adjustments"
        :policy="adjustmentPolicy"
        :capabilities="adjustmentCaps"
        :live-control="liveControl"
        :loading="checking"
        @refresh="inspect(true)"
        @select="(id) => { selectedAdjustmentId = id; }"
        @open-pane="openPane"
      />
    </template>

    <template v-else-if="tab === 'recovery'">
      <div class="incident-filters">
        <button
          type="button"
          :aria-pressed="recoverySubTab === 'recovery'"
          @click="recoverySubTab = 'recovery'"
        >
          {{ t('agent.rec.subRecovery') }}
        </button>
        <button
          type="button"
          :aria-pressed="recoverySubTab === 'permissions'"
          @click="recoverySubTab = 'permissions'"
        >
          {{ t('agent.rec.subPermissions') }}
        </button>
      </div>
      <RecoverySettings
        :desktop-managed="managed"
        v-if="recoverySubTab === 'recovery'"
        :state-dir="panel?.StateDir || ''"
        :maintenance="maintenance"
        :recovery="recoveryStatus"
        @refresh="inspect(true)"
      />
      <PermissionSettings
        :desktop-managed="managed"
        v-else
        :state-dir="panel?.StateDir || ''"
        :permissions="permissions"
        :active-adjustments="activeAdjList"
        @refresh="inspect(true)"
        @open-adjustment="(id) => { selectedAdjustmentId = id; tab = 'recommendations'; }"
      />
    </template>

    <Analysis
      v-else-if="tab === 'analysis'"
      :state-dir="panel?.StateDir || ''"
      :initial-site="analysisSite"
      :initial-incident-id="analysisIncident"
      @open-monitor-site="openMonitorForSite"
    />

    <ModelSettings v-else-if="tab === 'model'" />

    <NotificationSettings
      v-else-if="tab === 'notifications'"
      :panel="panel"
      :alerts="alerts"
    />

    <template v-else-if="tab === 'setup' && panel">
      <div class="processes">
        <div v-for="item in components" :key="item.name" class="box">
          <div class="row"><component :is="item.icon" :size="17" /><b>{{ item.name }}</b></div>
          <div class="row">
            <span :class="{ good: item.state === 'managed' }">{{ t(`agent.state.${item.state}`) }}</span>
            <small v-if="item.pid" class="mono">PID {{ item.pid }}</small>
          </div>
        </div>
      </div>
      <section v-if="managed" class="box">
        <div class="row">
          <b class="grow">{{ t('agent.rules') }}</b>
          <FhButton size="small" :disabled="!!busy || preview || !panel.Ready" @click="confirm = 'restart'">{{ t('agent.restart') }}</FhButton>
          <FhButton size="small" :disabled="!!busy || preview" @click="confirm = 'stop'">{{ t('agent.stop') }}</FhButton>
        </div>
        <p>{{ t('agent.lastCollect') }} {{ panel.LastCollect || '—' }} · {{ t('agent.lastSample') }} {{ panel.LastSample || '—' }}</p>
        <p>{{ t('agent.backend') }}</p>
      </section>
      <section v-if="panel.IntervalMS" class="box">
        <b>{{ t(managed ? 'agent.settings' : 'agent.select') }}</b>
        <div v-if="!managed" class="row">
          <label v-for="name in ['collect', 'history', 'rules']" :key="name">
            <input type="checkbox" checked disabled /> {{ t(`agent.${name}`) }}
          </label>
        </div>
        <p>{{ t('agent.local') }}</p>
        <p v-if="panel.Model || panel.Alerts || panel.Recovery" class="warning">
          {{ t('agent.override') }}
          <b v-if="panel.Alerts">{{ t('agent.alerts') }} </b>
          <b v-if="panel.Model">{{ t('agent.model') }} </b>
          <b v-if="panel.Recovery">{{ t('agent.recovery') }}</b>
        </p>
        <div v-if="!preview" class="row">
          <label>{{ t('agent.interval') }}
            <input v-model.number="seconds" type="number" min="1" max="30" step="1" :disabled="!!busy || !panel.Ready" @input="dirty = true" />
          </label>
          <label><input v-model="auto" type="checkbox" :disabled="!!busy || !panel.Ready" @change="dirty = true" /> {{ t('agent.auto') }}</label>
        </div>
        <p>{{ t(panel.Configured ? 'agent.file' : 'agent.defaults') }} {{ duration(panel.IntervalMS) }} · {{ t(panel.Auto ? 'agent.on' : 'agent.off') }}
          <span v-if="preview" class="change"> → {{ duration(panel.NextMS) }} · {{ t(panel.NextAuto ? 'agent.on' : 'agent.off') }}</span>
        </p>
        <p>{{ t('agent.active') }} {{ duration(panel.EffectiveMS) }}</p>
        <template v-if="preview">
          <b class="good">{{ t('agent.checked') }}</b>
          <p>{{ t(panel.EffectiveMS && panel.NextMS !== panel.EffectiveMS ? 'agent.reload' : 'agent.keep') }}</p>
        </template>
        <div class="row">
          <FhButton v-if="preview || dirty" :disabled="!!busy" @click="reset(panel)">{{ t('common.cancel') }}</FhButton>
          <FhButton v-if="!preview" variant="primary" :loading="busy === 'preview'"
            :disabled="!!busy || !panel.Ready || (!keepInterval && (!Number.isInteger(seconds) || seconds < 1 || seconds > 30))"
            @click="run('preview')">{{ t('agent.preview') }}</FhButton>
          <FhButton v-else variant="primary" :loading="!!busy" @click="run(managed ? 'save' : 'enable')">
            {{ t(managed ? 'agent.save' : 'agent.enable') }}
          </FhButton>
        </div>
      </section>
      <section class="box">
        <div class="row"><HardDrive :size="17" /><b class="grow">{{ t('agent.storage') }}
          {{ panel.StateDir ? (panel.StorageBytes / 1048576).toFixed(2) + ' MiB' : '—' }}</b>
          <FhButton size="small" @click="openConfigDir(panel.Base).catch(() => error = 'failed')">{{ t('agent.open') }}</FhButton>
        </div>
        <p class="mono">{{ panel.Base }}</p>
        <p v-if="panel.MonitorDir" class="mono">Monitor · {{ panel.MonitorDir }}</p>
        <p v-if="panel.StateDir" class="mono">Agent · {{ panel.StateDir }}</p>
        <small>{{ t('agent.disk') }}</small>
      </section>
    </template>

    <FhDialog :open="!!confirm" :title="confirm ? t(`agent.${confirm}`) : ''"
      :description="t(confirm === 'restart' ? 'agent.restartHint' : 'agent.stopHint')" @update:open="confirm = undefined">
      <p v-if="confirm === 'stop' && panel?.Auto">{{ t('agent.resume') }}</p>
      <div v-if="confirm === 'stop' && activeUnknown" class="warning">{{ t('agent.adj.activeUnknown') }}</div>
      <div v-if="confirm === 'stop' && activeAdjList.length > 0" class="warning">
        <div>
          <b>{{ t('agent.adj.stopActiveWarn', { n: activeAdjList.length }) }}</b>
          <ul class="detail-list">
            <li v-for="adj in activeAdjList" :key="adj.adjustment_id">
              <span class="mono">{{ adj.adjustment_id }}</span>
              <span>{{ adj.target_scope }} · {{ t(`agent.adj.status.${adj.status}`) }}</span>
              <FhButton size="small" @click="confirm = undefined; selectedAdjustmentId = adj.adjustment_id; tab = 'recommendations'">
                {{ t('agent.adj.openRevoke') }}
              </FhButton>
            </li>
          </ul>
        </div>
      </div>
      <template #footer>
        <FhButton @click="confirm = undefined">{{ t('common.cancel') }}</FhButton>
        <FhButton v-if="confirm" variant="primary" @click="run(confirm)">{{ t(`agent.${confirm}`) }}</FhButton>
      </template>
    </FhDialog>
  </div>
</template>

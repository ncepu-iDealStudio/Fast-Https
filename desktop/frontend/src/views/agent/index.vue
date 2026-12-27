<script setup lang="ts">
import { computed, ref } from 'vue';
import { Activity, Bot, HardDrive, RefreshCw, Server } from '@lucide/vue';
import FhButton from '../../components/ui/FhButton.vue';
import FhDialog from '../../components/ui/FhDialog.vue';
import { useI18n } from '../../composables/useI18n';
import { usePolling } from '../../composables/usePolling';
import { useAppStore } from '../../stores/app';
import { agentControl, type AgentPanel, type AgentAction } from '../../services/api/agent';
import { messageOf } from '../../services/api/base';
import { openConfigDir } from '../../services/api/app';

const { t, te } = useI18n();
const app = useAppStore();
const panel = ref<AgentPanel>();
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
    <div v-if="issue" role="alert" class="warning">{{ t(`agent.error.${issue}`) }}</div>
    <template v-if="panel">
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
      <template #footer>
        <FhButton @click="confirm = undefined">{{ t('common.cancel') }}</FhButton>
        <FhButton v-if="confirm" variant="primary" @click="run(confirm)">{{ t(`agent.${confirm}`) }}</FhButton>
      </template>
    </FhDialog>
  </div>
</template>

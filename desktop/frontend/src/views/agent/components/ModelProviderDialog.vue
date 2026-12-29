<script setup lang="ts">
/**
 * 自定义/预设模型供应商配置弹窗：
 * 支持协议分段切换（OpenAI 兼容 / OpenAI Responses / Anthropic 兼容 / Gemini 兼容）、
 * 快捷预设、协议自动检测、拉取可用模型清单、API 密钥显示/保留/清除、保存前无业务连通测试，
 * 密钥仅通过 stdin JSON 传递，绝不进入进程参数或回显原文。
 */
import { computed, ref, watch } from 'vue';
import { Eye, EyeOff, PlugZap, Radar, RefreshCw, Trash2 } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import {
  MODEL_PROTOCOLS,
  PROVIDER_PRESETS,
  type ModelDetectResult,
  type ModelFetchResult,
  type ModelProtocol,
  type ModelSettingsView,
  type ModelTestResult,
  type ProviderPreset,
} from '../analysis';

const props = defineProps<{
  open: boolean;
  slot: 'local' | 'external';
  settings: ModelSettingsView | null;
}>();

const emit = defineEmits<{
  'update:open': [v: boolean];
  saved: [view: ModelSettingsView];
}>();

const { t } = useI18n();

const providerName = ref('');
const protocol = ref<ModelProtocol>('openai');
const baseUrl = ref('');
const apiKey = ref('');
const showKey = ref(false);
const clearSavedKey = ref(false);
const modelId = ref('');

const fetchedModels = ref<string[]>([]);
const detecting = ref(false);
const fetching = ref(false);
const testing = ref(false);
const saving = ref(false);
const statusMsg = ref('');
const errorMsg = ref('');
const testResult = ref<ModelTestResult | null>(null);

const hasSavedKey = computed(() => {
  const s = props.settings;
  if (!s) return false;
  return props.slot === 'local' ? s.local_key_source === 'file' : s.external_key_source === 'file';
});

const savedKeySource = computed(() => {
  const s = props.settings;
  if (!s) return 'none';
  return props.slot === 'local' ? s.local_key_source : s.external_key_source;
});

function hydrate(): void {
  const s = props.settings;
  const isLocal = props.slot === 'local';
  providerName.value = (isLocal ? s?.local_provider_name : s?.external_provider_name) || '';
  const p = (isLocal ? s?.local_protocol : s?.external_protocol) || 'openai';
  protocol.value = (MODEL_PROTOCOLS.some((x) => x.id === p) ? p : 'openai') as ModelProtocol;
  baseUrl.value = (isLocal ? s?.local_url : s?.external_url) || '';
  modelId.value = (isLocal ? s?.local_model : s?.external_model) || '';
  apiKey.value = '';
  showKey.value = false;
  clearSavedKey.value = false;
  fetchedModels.value = [];
  statusMsg.value = '';
  errorMsg.value = '';
  testResult.value = null;
}

watch(() => [props.open, props.slot], ([isOpen]) => {
  if (isOpen) hydrate();
}, { immediate: true });

function applyPreset(preset: ProviderPreset): void {
  providerName.value = preset.name;
  protocol.value = preset.protocol;
  baseUrl.value = preset.baseUrl;
  if (!modelId.value.trim()) modelId.value = preset.sampleModel;
  errorMsg.value = '';
  statusMsg.value = '';
}

function keyPayload(): { key_mode: 'set' | 'keep' | 'clear'; api_key?: string } {
  if (clearSavedKey.value) return { key_mode: 'clear' };
  if (apiKey.value.trim()) return { key_mode: 'set', api_key: apiKey.value.trim() };
  return { key_mode: 'keep' };
}

async function detectProtocol(): Promise<void> {
  if (!baseUrl.value.trim() || detecting.value) return;
  detecting.value = true;
  errorMsg.value = '';
  statusMsg.value = '';
  try {
    const payload = {
      target: props.slot,
      url: baseUrl.value.trim(),
      ...keyPayload(),
    };
    const res = await runCommand(['agent', 'model', 'detect', '--stdin-json', JSON.stringify(payload)]);
    const data = res.data as ModelDetectResult;
    if (data.detected && data.protocol) {
      if (MODEL_PROTOCOLS.some((x) => x.id === data.protocol)) {
        protocol.value = data.protocol as ModelProtocol;
      }
      if (data.models?.length) {
        fetchedModels.value = data.models;
        if (!modelId.value.trim()) modelId.value = data.models[0];
      }
      statusMsg.value = t('agent.model.detectOk', {
        proto: t(`agent.model.proto.${protocol.value}`),
        n: data.models?.length ?? 0,
      });
    } else {
      errorMsg.value = data.error || t('agent.model.detectFail');
    }
  } catch (e) {
    errorMsg.value = messageOf(e);
  } finally {
    detecting.value = false;
  }
}

async function fetchModels(): Promise<void> {
  if (!baseUrl.value.trim() || fetching.value) return;
  fetching.value = true;
  errorMsg.value = '';
  statusMsg.value = '';
  try {
    const payload = {
      target: props.slot,
      protocol: protocol.value,
      url: baseUrl.value.trim(),
      ...keyPayload(),
    };
    const res = await runCommand(['agent', 'model', 'fetch', '--stdin-json', JSON.stringify(payload)]);
    const data = res.data as ModelFetchResult;
    fetchedModels.value = data.models ?? [];
    if (fetchedModels.value.length > 0 && !modelId.value.trim()) {
      modelId.value = fetchedModels.value[0];
    }
    statusMsg.value = t('agent.model.fetchOk', { n: fetchedModels.value.length, ms: data.latency_ms });
  } catch (e) {
    errorMsg.value = messageOf(e);
  } finally {
    fetching.value = false;
  }
}

async function testCurrent(): Promise<void> {
  if (!baseUrl.value.trim() || !modelId.value.trim() || testing.value) return;
  testing.value = true;
  errorMsg.value = '';
  testResult.value = null;
  try {
    const payload = {
      target: props.slot,
      protocol: protocol.value,
      url: baseUrl.value.trim(),
      model: modelId.value.trim(),
      ...keyPayload(),
    };
    const args = ['agent', 'model', 'test', '--stdin-json', JSON.stringify(payload)];
    if (props.slot === 'external') args.push('--yes');
    const res = await runCommand(args);
    testResult.value = res.data as ModelTestResult;
  } catch (e) {
    errorMsg.value = messageOf(e);
  } finally {
    testing.value = false;
  }
}

async function save(): Promise<void> {
  if (saving.value) return;
  saving.value = true;
  errorMsg.value = '';
  try {
    const payload = {
      slot: props.slot,
      provider_name: providerName.value.trim(),
      protocol: protocol.value,
      url: baseUrl.value.trim(),
      model: modelId.value.trim(),
      ...keyPayload(),
    };
    const res = await runCommand(['agent', 'model', 'save', '--yes', '--stdin-json', JSON.stringify(payload)]);
    emit('saved', res.data as ModelSettingsView);
    emit('update:open', false);
  } catch (e) {
    errorMsg.value = messageOf(e);
  } finally {
    saving.value = false;
  }
}

async function clearSlot(): Promise<void> {
  baseUrl.value = '';
  modelId.value = '';
  providerName.value = '';
  apiKey.value = '';
  clearSavedKey.value = true;
  await save();
}
</script>

<template>
  <FhDialog
    :open="open"
    :title="slot === 'local' ? t('agent.model.dialogLocal') : t('agent.model.dialogExternal')"
    :description="t('agent.model.dialogDesc')"
    width="660px"
    @update:open="(v: boolean) => emit('update:open', v)"
  >
    <div class="provider-form">
      <div class="provider-presets">
        <span class="provider-form__label">{{ t('agent.model.presets') }}</span>
        <div class="provider-presets__chips">
          <button
            v-for="p in PROVIDER_PRESETS" :key="p.id" type="button"
            class="provider-chip"
            :class="{ 'is-active': baseUrl.trim() === p.baseUrl && protocol === p.protocol }"
            @click="applyPreset(p)"
          >
            {{ p.name }}
          </button>
        </div>
      </div>

      <div class="provider-row">
        <label class="provider-form__label" for="mp-name">{{ t('agent.model.providerName') }}</label>
        <input
          id="mp-name" v-model="providerName" class="provider-input"
          :placeholder="t('agent.model.providerNamePh')"
        />
      </div>

      <div class="provider-row">
        <span class="provider-form__label">{{ t('agent.model.protocol') }}</span>
        <div class="provider-proto-bar" role="radiogroup" :aria-label="t('agent.model.protocol')">
          <button
            v-for="proto in MODEL_PROTOCOLS" :key="proto.id" type="button"
            role="radio" :aria-checked="protocol === proto.id"
            :class="{ 'is-active': protocol === proto.id }"
            @click="protocol = proto.id"
          >
            {{ t(proto.labelKey) }}
          </button>
        </div>
      </div>

      <div class="provider-row">
        <label class="provider-form__label" for="mp-url">Base URL</label>
        <div class="provider-inline">
          <input
            id="mp-url" v-model="baseUrl" class="provider-input mono"
            placeholder="https://.../v1"
          />
          <FhButton size="small" :loading="detecting" :disabled="!baseUrl.trim()" @click="detectProtocol">
            <Radar :size="13" /> {{ t('agent.model.detectBtn') }}
          </FhButton>
        </div>
      </div>

      <div class="provider-row">
        <label class="provider-form__label" for="mp-key">{{ t('agent.model.apiKey') }}</label>
        <div class="provider-col">
          <div class="provider-inline">
            <input
              id="mp-key" v-model="apiKey" class="provider-input mono"
              :type="showKey ? 'text' : 'password'"
              :disabled="clearSavedKey"
              :placeholder="hasSavedKey ? t('agent.model.keyKeepPh') : t('agent.model.keyPh')"
              autocomplete="off"
            />
            <FhButton size="small" type="button" @click="showKey = !showKey">
              <EyeOff v-if="showKey" :size="13" />
              <Eye v-else :size="13" />
              {{ showKey ? t('agent.model.hideKey') : t('agent.model.showKey') }}
            </FhButton>
          </div>
          <div class="provider-key-meta">
            <small>{{ t('agent.model.keySource') }}: <b class="mono">{{ savedKeySource }}</b></small>
            <label v-if="hasSavedKey" class="provider-clear-key">
              <input v-model="clearSavedKey" type="checkbox" />
              <span>{{ t('agent.model.clearSavedKey') }}</span>
            </label>
          </div>
        </div>
      </div>

      <div class="provider-row">
        <label class="provider-form__label" for="mp-model">{{ t('agent.model.name') }}</label>
        <div class="provider-col">
          <div class="provider-inline">
            <input
              id="mp-model" v-model="modelId" class="provider-input mono"
              :placeholder="t('agent.model.modelPh')"
            />
            <FhButton size="small" :loading="fetching" :disabled="!baseUrl.trim()" @click="fetchModels">
              <RefreshCw :size="13" /> {{ t('agent.model.fetchBtn') }}
            </FhButton>
            <FhButton size="small" :loading="testing" :disabled="!baseUrl.trim() || !modelId.trim()" @click="testCurrent">
              <PlugZap :size="13" /> {{ t('agent.model.testBtn') }}
            </FhButton>
          </div>

          <div v-if="fetchedModels.length" class="provider-models-box">
            <button
              v-for="m in fetchedModels" :key="m" type="button"
              class="provider-model-chip mono"
              :class="{ 'is-active': modelId.trim() === m }"
              @click="modelId = m"
            >
              {{ m }}
            </button>
          </div>
        </div>
      </div>

      <p v-if="statusMsg" class="good">{{ statusMsg }}</p>
      <p v-if="errorMsg" class="warning" role="alert">{{ errorMsg }}</p>
      <div v-if="testResult" class="probe-once-res">
        <span class="fault-pill" :class="testResult.ok ? 'fault-pill--ok' : 'fault-pill--error'">
          {{ testResult.ok ? 'OK' : 'FAIL' }}
        </span>
        <span class="mono">{{ testResult.protocol }} · {{ testResult.model }} · {{ testResult.latency_ms }}ms</span>
        <span v-if="testResult.error" class="muted">{{ testResult.error }}</span>
      </div>
    </div>

    <template #footer>
      <FhButton
        v-if="slot === 'local' ? settings?.local_url : settings?.external_url"
        size="small" :disabled="saving"
        @click="clearSlot"
      >
        <Trash2 :size="13" /> {{ t('agent.model.removeSlot') }}
      </FhButton>
      <span class="grow" />
      <FhButton @click="emit('update:open', false)">{{ t('common.cancel') }}</FhButton>
      <FhButton variant="primary" :loading="saving" :disabled="!!baseUrl.trim() && !modelId.trim()" @click="save">
        {{ t('agent.model.saveBtn') }}
      </FhButton>
    </template>
  </FhDialog>
</template>

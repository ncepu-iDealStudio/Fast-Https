<script setup lang="ts">
/**
 * 9D.1 模型连接与隐私设置：
 * 支持可视化配置主/备用多协议供应商（OpenAI 兼容 / OpenAI Responses / Anthropic 兼容 / Gemini 兼容）、
 * 拉取模型清单、保存前连通测试与隐私开关（model_analysis / model_disabled），绝不回显密钥原文。
 */
import { onMounted, ref } from 'vue';
import { Lock, Play, RefreshCw, Settings2, ShieldAlert } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import ModelProviderDialog from './ModelProviderDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import { runCommand } from '../../../services/api/command';
import { messageOf } from '../../../services/api/base';
import type { ModelSettingsView, ModelTestResult } from '../analysis';

const { t, te } = useI18n();
const settings = ref<ModelSettingsView | null>(null);
const loading = ref(false);
const savingFlags = ref(false);
const testing = ref(false);
const error = ref('');
const notice = ref('');
const testResult = ref<ModelTestResult | null>(null);
const confirmExt = ref(false);
const editSlot = ref<'local' | 'external' | null>(null);

function protoLabel(p?: string): string {
  const k = `agent.model.proto.${p || 'openai'}`;
  return te(k) ? t(k) : (p || 'openai');
}

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    const res = await runCommand(['agent', 'model', 'status']);
    settings.value = res.data as ModelSettingsView;
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    loading.value = false;
  }
}

async function saveFlag(patch: { model_analysis?: boolean; model_disabled?: boolean }): Promise<void> {
  if (savingFlags.value) return;
  savingFlags.value = true;
  error.value = '';
  notice.value = '';
  try {
    const payload = { slot: 'flags', ...patch };
    const res = await runCommand(['agent', 'model', 'save', '--yes', '--stdin-json', JSON.stringify(payload)]);
    settings.value = res.data as ModelSettingsView;
    notice.value = t('agent.model.savedNotice');
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    savingFlags.value = false;
  }
}

async function testTarget(target: 'local' | 'external'): Promise<void> {
  confirmExt.value = false;
  testing.value = true;
  error.value = '';
  try {
    const args = ['agent', 'model', 'test', '--target', target];
    if (target === 'external') args.push('--yes');
    const res = await runCommand(args);
    testResult.value = res.data as ModelTestResult;
  } catch (e) {
    error.value = messageOf(e);
  } finally {
    testing.value = false;
  }
}

function onProviderSaved(view: ModelSettingsView): void {
  settings.value = view;
  notice.value = t('agent.model.savedNotice');
}

onMounted(() => { void load(); });
</script>

<template>
  <div class="fault-overview">
    <section class="box">
      <div class="row">
        <Lock :size="16" />
        <b class="grow">{{ t('agent.model.title') }}</b>
        <FhButton size="small" :loading="loading" @click="load">
          <RefreshCw :size="12" /> {{ t('ops.refresh') }}
        </FhButton>
      </div>
      <p>{{ t('agent.model.privacyNote') }}</p>

      <p v-if="error" class="warning" role="alert">{{ error }}</p>
      <p v-if="notice" class="good">{{ notice }}</p>

      <template v-if="settings">
        <div v-if="settings.model_disabled" class="good">
          {{ t('agent.model.disabledActive') }}
        </div>
        <div v-else-if="settings.explain_still_active" class="warning" role="status">
          <ShieldAlert :size="15" />
          <span>{{ t('agent.model.explainWarn') }}</span>
        </div>

        <div class="detail-grid">
          <div class="detail-card">
            <div class="row">
              <small class="grow">{{ t('agent.model.localTitle') }}</small>
              <span v-if="settings.local_url" class="fault-pill fault-pill--info">{{ protoLabel(settings.local_protocol) }}</span>
            </div>
            <b v-if="settings.local_provider_name">{{ settings.local_provider_name }}</b>
            <p class="mono">{{ settings.local_url || t('agent.model.notSet') }}</p>
            <small class="mono">
              {{ t('agent.model.name') }}: {{ settings.local_model || '—' }} ·
              {{ t('agent.model.keySource') }}: {{ settings.local_key_source }}
            </small>
            <div class="row">
              <FhButton size="small" variant="primary" @click="editSlot = 'local'">
                <Settings2 :size="12" /> {{ t('agent.model.configure') }}
              </FhButton>
              <FhButton
                size="small" :loading="testing"
                :disabled="!settings.local_url || settings.model_disabled"
                @click="testTarget('local')"
              >
                <Play :size="12" /> {{ t('agent.model.testLocal') }}
              </FhButton>
            </div>
          </div>

          <div class="detail-card">
            <div class="row">
              <small class="grow">{{ t('agent.model.externalTitle') }}</small>
              <span v-if="settings.external_url" class="fault-pill fault-pill--info">{{ protoLabel(settings.external_protocol) }}</span>
            </div>
            <b v-if="settings.external_provider_name">{{ settings.external_provider_name }}</b>
            <p class="mono">{{ settings.external_url || t('agent.model.notSet') }}</p>
            <small class="mono">
              {{ t('agent.model.name') }}: {{ settings.external_model || '—' }} ·
              {{ t('agent.model.keySource') }}: {{ settings.external_key_source }}
            </small>
            <div class="row">
              <FhButton size="small" variant="primary" @click="editSlot = 'external'">
                <Settings2 :size="12" /> {{ t('agent.model.configure') }}
              </FhButton>
              <FhButton
                size="small" :loading="testing"
                :disabled="!settings.external_url || settings.model_disabled"
                @click="confirmExt = true"
              >
                <Play :size="12" /> {{ t('agent.model.testExternal') }}
              </FhButton>
            </div>
          </div>
        </div>

        <div class="detail-card">
          <div class="row">
            <label class="notify-check">
              <input
                type="checkbox"
                :checked="settings.model_analysis"
                :disabled="savingFlags || settings.model_disabled"
                @change="saveFlag({ model_analysis: !settings.model_analysis })"
              />
              <span>{{ t('agent.model.structured') }}</span>
            </label>
            <label class="notify-check">
              <input
                type="checkbox"
                :checked="settings.model_disabled"
                :disabled="savingFlags"
                @change="saveFlag({ model_disabled: !settings.model_disabled })"
              />
              <span>{{ t('agent.model.hardDisable') }}</span>
            </label>
            <span class="grow" />
            <span class="fault-pill fault-pill--info">{{ t('agent.model.source') }}: {{ settings.config_source }}</span>
            <span class="fault-pill">{{ t('agent.model.structured') }}: {{ settings.model_analysis ? t('common.on') : t('common.off') }}</span>
            <span class="fault-pill">{{ t('agent.model.hardDisable') }}: {{ settings.model_disabled ? t('common.on') : t('common.off') }}</span>
          </div>
        </div>

        <div v-if="testResult" class="probe-once-res">
          <span class="fault-pill" :class="testResult.ok ? 'fault-pill--ok' : 'fault-pill--error'">
            {{ testResult.ok ? 'OK' : 'FAIL' }}
          </span>
          <span class="mono">{{ testResult.target }} · {{ testResult.protocol || 'openai' }} · {{ testResult.model || '—' }} · {{ testResult.latency_ms }}ms</span>
          <span v-if="testResult.error" class="muted">{{ testResult.error }}</span>
        </div>
      </template>
    </section>

    <ModelProviderDialog
      :open="!!editSlot"
      :slot="editSlot || 'local'"
      :settings="settings"
      @update:open="(v: boolean) => { if (!v) editSlot = null; }"
      @saved="onProviderSaved"
    />

    <FhDialog
      :open="confirmExt"
      :title="t('agent.model.confirmExtTitle')"
      :description="t('agent.model.confirmExtDesc')"
      @update:open="(v: boolean) => { confirmExt = v; }"
    >
      <p class="mono">{"ping":"fast-https-connectivity-check"}</p>
      <template #footer>
        <FhButton @click="confirmExt = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" :loading="testing" @click="testTarget('external')">
          {{ t('agent.model.confirmExtBtn') }}
        </FhButton>
      </template>
    </FhDialog>
  </div>
</template>

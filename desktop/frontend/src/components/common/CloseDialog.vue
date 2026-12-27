<script setup lang="ts">
import { ref, watch } from 'vue';
import { agentControl } from '../../services/api/agent';
import { messageOf, service } from '../../services/api/base';
import { useI18n } from '../../composables/useI18n';
import FhDialog from '../ui/FhDialog.vue';
import FhButton from '../ui/FhButton.vue';
import { hideWindow, quitApp } from '../../services/api/app';

const props = defineProps<{ open: boolean }>();
const emit = defineEmits<{ 'update:open': [v: boolean] }>();
const { t } = useI18n();
const independent = ref(false);
const busy = ref(false);
const failure = ref('');
watch(() => props.open, async (open, _, cleanup) => {
  independent.value = false;
  failure.value = '';
  let current = true;
  cleanup(() => { current = false; });
  if (!open) return;
  try {
    const p = await agentControl('inspect');
    if (current) independent.value = p.Verified;
  } catch { /* 未验证时仅允许隐藏或受控停止。 */ }
}, { immediate: true });

function toTray(): void {
  emit('update:open', false);
  void hideWindow();
}
async function quit(onlyConsole: boolean) {
  busy.value = true;
  try {
    if (onlyConsole) await service.QuitConsole();
    else await quitApp();
  } catch (e) {
    failure.value = t('dialog.close.quitFailed', { msg: messageOf(e) });
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <FhDialog
    :open="open" :title="t('dialog.close.title')" :description="t('agent.scope')"
    width="600px" @update:open="(v: boolean) => !busy && emit('update:open', v)"
  >
    <p v-if="independent" class="dialog-hint">{{ t('agent.leave') }}</p>
    <p v-if="failure" role="alert">{{ failure }}</p>

    <template #footer>
      <FhButton :disabled="busy" @click="emit('update:open', false)">{{ t('common.cancel') }}</FhButton>
      <FhButton :disabled="busy" @click="toTray">{{ t('dialog.close.hide') }}</FhButton>
      <FhButton v-if="independent" :disabled="busy" @click="quit(true)">{{ t('agent.exit') }}</FhButton>
      <FhButton :disabled="busy" variant="primary" @click="quit(false)">{{ t('agent.quit') }}</FhButton>
    </template>
  </FhDialog>
</template>

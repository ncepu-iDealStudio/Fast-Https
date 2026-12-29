<script setup lang="ts">
/** 关闭窗口时的确认：隐藏到托盘，或退出；退出时可勾选一并停止服务。 */
import { ref, watch } from 'vue';
import { agentControl } from '../../services/api/agent';
import { useI18n } from '../../composables/useI18n';
import FhDialog from '../ui/FhDialog.vue';
import FhButton from '../ui/FhButton.vue';
import { hideWindow, quitApp } from '../../services/api/app';
import { messageOf, service } from '../../services/api/base';

const props = defineProps<{ open: boolean }>();
const emit = defineEmits<{ 'update:open': [v: boolean] }>();
const { t } = useI18n();
const independent = ref(false);
const busy = ref(false);
const failure = ref('');

// 默认不勾选：退出管理端不动服务是安全默认值，勾选才连服务一起停。
const stopServices = ref(false);

watch(() => props.open, async (open, _, cleanup) => {
  // 每次打开都重置，避免上一次勾过的选项被带到下一次，误停正在提供服务的实例。
  stopServices.value = false;
  failure.value = '';
  independent.value = false;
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

async function quit(onlyConsole: boolean): Promise<void> {
  busy.value = true;
  failure.value = '';
  try {
    if (onlyConsole) await service.QuitConsole();
    else await quitApp(stopServices.value);
    emit('update:open', false);
  } catch (e) {
    // 停服失败时后端不会退出进程，这里把原因留在弹窗里让用户决定重试或取消勾选。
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
    <p v-if="failure" role="alert" class="notice notice--err">{{ failure }}</p>

    <label class="check-field">
      <input v-model="stopServices" type="checkbox" />
      <span>{{ t('dialog.close.stopServices') }}</span>
    </label>
    <small class="field-note">{{ t('dialog.close.stopHint') }}</small>

    <template #footer>
      <FhButton :disabled="busy" @click="emit('update:open', false)">{{ t('common.cancel') }}</FhButton>
      <FhButton :disabled="busy" @click="toTray">{{ t('dialog.close.hide') }}</FhButton>
      <FhButton v-if="independent" :disabled="busy" @click="quit(true)">{{ t('agent.exit') }}</FhButton>
      <FhButton :disabled="busy" variant="primary" @click="quit(false)">{{ t('agent.quit') }}</FhButton>
    </template>
  </FhDialog>
</template>

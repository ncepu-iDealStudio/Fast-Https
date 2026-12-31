<script setup lang="ts">
/** 关闭窗口时的确认：隐藏到托盘、仅退出管理端或退出并停服。 */
import { ref, watch } from 'vue';
import { useI18n } from '../../composables/useI18n';
import FhDialog from '../ui/FhDialog.vue';
import FhButton from '../ui/FhButton.vue';
import { hideWindow, quitApp } from '../../services/api/app';
import { messageOf } from '../../services/api/base';

const props = defineProps<{ open: boolean }>();
const emit = defineEmits<{ 'update:open': [v: boolean] }>();
const { t } = useI18n();
const busy = ref(false);
const failure = ref('');

watch(() => props.open, () => { failure.value = ''; });

function toTray(): void {
  emit('update:open', false);
  void hideWindow();
}

async function quit(stopServices: boolean): Promise<void> {
  busy.value = true;
  failure.value = '';
  try {
    await quitApp(stopServices);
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
    <p v-if="failure" role="alert" class="notice notice--err">{{ failure }}</p>

    <template #footer>
      <FhButton :disabled="busy" @click="emit('update:open', false)">{{ t('common.cancel') }}</FhButton>
      <FhButton :disabled="busy" @click="toTray">{{ t('dialog.close.hide') }}</FhButton>
      <FhButton :disabled="busy" variant="primary" @click="quit(false)">{{ t('agent.exit') }}</FhButton>
      <FhButton :disabled="busy" @click="quit(true)">{{ t('agent.quit') }}</FhButton>
    </template>
  </FhDialog>
</template>

import { defineStore } from 'pinia';
import { ref } from 'vue';
import type { Overview } from '../types/model';
import { getOverview } from '../services/api/overview';
import { messageOf } from '../services/api/base';

export const useOverviewStore = defineStore('overview', () => {
  const data = ref<Overview | null>(null);
  const loading = ref(false);
  const error = ref('');
  let requested = 0;
  let applied = 0;
  let foreground = 0;

  /**
   * silent=true 用于 2 秒轮询：只更新数据，不碰 loading——
   * 否则按钮每 2 秒闪一次 spinner，重载这类手动按钮看起来像在自动执行。
   */
  async function refresh(silent = false): Promise<void> {
    const id = ++requested;
    if (!silent) {
      foreground = id;
      loading.value = true;
    }
    error.value = '';
    try {
      const next = await getOverview();
      if (id < applied) return;
      applied = id;
      data.value = next;
      error.value = '';
    } catch (e) {
      if (id < applied) return;
      applied = id;
      error.value = messageOf(e);
    } finally {
      if (id === foreground) loading.value = false;
    }
  }

  return { data, loading, error, refresh };
});

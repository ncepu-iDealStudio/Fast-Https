<script setup lang="ts">
/**
 * 9C.5 通知设置与投递队列：
 * 明确区分「桌面系统通知」与「Agent 外部渠道（local / feishu）」，支持测试前预览与投递状态核查。
 */
import { ref } from 'vue';
import { Bell, Send } from '@lucide/vue';
import FhButton from '../../../components/ui/FhButton.vue';
import FhDialog from '../../../components/ui/FhDialog.vue';
import { useI18n } from '../../../composables/useI18n';
import type { AgentPanel } from '../../../services/api/agent';
import type { AlertRecord } from '../incidents';

defineProps<{
  panel?: AgentPanel;
  alerts: AlertRecord[];
}>();

const { t } = useI18n();
const DESKTOP_NOTIFY_KEY = 'fast-https.desktopNotify';
const SUBS_KEY = 'fast-https.notifyEvents';

const ALL_EVENTS = [
  'unreachable',
  'stuck_suspected',
  'high_load',
  'disk_low',
  'certificate_expiring',
  'approval_pending',
  'recovered',
] as const;

const desktopEnabled = ref(localStorage.getItem(DESKTOP_NOTIFY_KEY) === '1');
const subscribed = ref<string[]>(loadSubs());
const previewOpen = ref(false);
const testNotice = ref('');

function loadSubs(): string[] {
  try {
    const raw = localStorage.getItem(SUBS_KEY);
    if (raw) {
      const arr = JSON.parse(raw);
      if (Array.isArray(arr)) return arr.map(String);
    }
  } catch { /* ignore */ }
  return [...ALL_EVENTS];
}

function toggleDesktop(): void {
  desktopEnabled.value = !desktopEnabled.value;
  localStorage.setItem(DESKTOP_NOTIFY_KEY, desktopEnabled.value ? '1' : '0');
}

function toggleEvent(ev: string): void {
  const next = subscribed.value.includes(ev)
    ? subscribed.value.filter((x) => x !== ev)
    : [...subscribed.value, ev];
  subscribed.value = next;
  localStorage.setItem(SUBS_KEY, JSON.stringify(next));
}

async function sendDesktopTest(): Promise<void> {
  previewOpen.value = false;
  if (typeof Notification === 'undefined') {
    testNotice.value = t('agent.notify.testBanner');
    return;
  }
  try {
    const perm = Notification.permission === 'granted' ? 'granted' : await Notification.requestPermission();
    if (perm === 'granted') {
      new Notification('Fast-Https', { body: t('agent.notify.testPayload') });
      testNotice.value = t('agent.notify.testSent');
    } else {
      testNotice.value = t('agent.notify.testDenied');
    }
  } catch {
    testNotice.value = t('agent.notify.testBanner');
  }
}
</script>

<template>
  <div class="notify-settings">
    <section class="box">
      <div class="row">
        <Bell :size="16" />
        <b class="grow">{{ t('agent.notify.desktopTitle') }}</b>
        <FhButton size="small" @click="previewOpen = true">
          <Send :size="12" /> {{ t('agent.notify.testBtn') }}
        </FhButton>
      </div>
      <p>{{ t('agent.notify.channelDistinction') }}</p>
      <label>
        <input type="checkbox" :checked="desktopEnabled" @change="toggleDesktop" />
        <span>{{ t('agent.notify.desktopToggle') }}</span>
      </label>
      <p v-if="testNotice" class="good">{{ testNotice }}</p>

      <div class="notify-events">
        <small>{{ t('agent.notify.eventsTitle') }}</small>
        <div class="row">
          <label v-for="ev in ALL_EVENTS" :key="ev" class="notify-check">
            <input type="checkbox" :checked="subscribed.includes(ev)" @change="toggleEvent(ev)" />
            <span>{{ t(`agent.notify.event.${ev}`) }}</span>
          </label>
        </div>
      </div>
    </section>

    <section class="box">
      <b>{{ t('agent.notify.externalTitle') }}</b>
      <p>{{ panel?.Alerts ? t('agent.notify.externalConfigured') : t('agent.notify.externalOff') }}</p>
      <small>{{ t('agent.notify.externalPrivacy') }}</small>
    </section>

    <section class="box">
      <b>{{ t('agent.notify.queueTitle') }}</b>
      <p v-if="!alerts.length" class="muted">{{ t('agent.notify.queueEmpty') }}</p>
      <div v-else class="site-metrics__table-wrap">
        <table class="site-metrics__table">
          <thead>
            <tr>
              <th>{{ t('logs.colTime') }}</th>
              <th>{{ t('agent.notify.colChannel') }}</th>
              <th>{{ t('agent.notify.colIncident') }}</th>
              <th>{{ t('agent.notify.colPhase') }}</th>
              <th>{{ t('common.status') }}</th>
              <th class="is-num">{{ t('agent.notify.colAttempts') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="a in alerts" :key="a.id">
              <td class="mono">{{ a.event_at }}</td>
              <td class="mono">{{ a.target }}</td>
              <td class="mono">{{ a.incident_id.slice(0, 12) }} · {{ a.kind }}</td>
              <td>{{ a.phase }}</td>
              <td>
                <span class="fault-pill" :class="a.status === 'sent' ? 'fault-pill--ok' : a.status === 'failed' || a.status === 'unknown' ? 'fault-pill--error' : 'fault-pill--info'">
                  {{ t(`agent.notify.status.${a.status}`) }}
                </span>
              </td>
              <td class="is-num mono">{{ a.attempts }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <FhDialog
      :open="previewOpen"
      :title="t('agent.notify.previewTitle')"
      :description="t('agent.notify.previewDesc')"
      @update:open="(v: boolean) => { previewOpen = v; }"
    >
      <p><b>{{ t('agent.notify.previewTarget') }}</b>：{{ t('agent.notify.desktopTitle') }}</p>
      <p class="mono">{{ t('agent.notify.testPayload') }}</p>
      <template #footer>
        <FhButton @click="previewOpen = false">{{ t('common.cancel') }}</FhButton>
        <FhButton variant="primary" @click="sendDesktopTest">{{ t('agent.notify.sendNow') }}</FhButton>
      </template>
    </FhDialog>
  </div>
</template>

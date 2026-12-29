<script setup lang="ts">
/**
 * 9C.2 归并事故列表：按状态筛选（处理中 / 待确认 / 已恢复 / 已关闭 / 全部），点选进入详情。
 */
import { computed } from 'vue';
import { ChevronRight } from '@lucide/vue';
import { useI18n } from '../../../composables/useI18n';
import { filterIncidents, type IncidentFilter, type IncidentGroup } from '../incidents';

const props = defineProps<{
  incidents: IncidentGroup[];
  filter: IncidentFilter;
  selectedTaskId?: string;
}>();

const emit = defineEmits<{
  'update:filter': [f: IncidentFilter];
  select: [taskId: string];
}>();

const { t } = useI18n();
const filters: IncidentFilter[] = ['all', 'pending', 'active', 'recovered', 'closed'];
const visible = computed(() => filterIncidents(props.incidents, props.filter));

function countFor(f: IncidentFilter): number {
  return filterIncidents(props.incidents, f).length;
}
</script>

<template>
  <section class="box incident-list">
    <div class="row">
      <b class="grow">{{ t('agent.fault.listTitle') }}</b>
      <div class="incident-filters" role="group" :aria-label="t('agent.fault.filterLabel')">
        <button
          v-for="f in filters" :key="f" type="button"
          :aria-pressed="filter === f"
          @click="emit('update:filter', f)"
        >
          {{ t(`agent.fault.filter.${f}`) }} ({{ countFor(f) }})
        </button>
      </div>
    </div>

    <p v-if="!visible.length" class="muted">{{ t('agent.fault.empty') }}</p>

    <div v-else class="incident-rows">
      <button
        v-for="g in visible" :key="g.key" type="button"
        class="incident-row"
        :class="{ 'is-selected': selectedTaskId === g.primaryTaskId }"
        @click="emit('select', g.primaryTaskId)"
      >
        <span class="fault-pill" :class="'fault-pill--' + g.severity">{{ g.severity }}</span>
        <div class="incident-row__main">
          <div class="incident-row__top">
            <b class="mono">{{ g.type }}</b>
            <span class="fault-pill fault-pill--info">{{ g.status }}</span>
            <span v-if="g.approvalStatus" class="fault-pill fault-pill--warning">{{ t(`agent.fault.approval.${g.approvalStatus}`) }}</span>
            <span v-if="g.tasks.length > 1" class="muted">{{ t('agent.fault.mergedCount', { n: g.tasks.length }) }}</span>
          </div>
          <div class="incident-row__desc">{{ g.impact || g.message }}</div>
          <div class="incident-row__meta mono">
            <span>{{ g.primaryTaskId }}</span>
            <span v-if="g.incidentId">incident {{ g.incidentId.slice(0, 12) }}</span>
            <span>{{ g.updatedAt }}</span>
          </div>
        </div>
        <ChevronRight :size="15" class="muted" />
      </button>
    </div>
  </section>
</template>

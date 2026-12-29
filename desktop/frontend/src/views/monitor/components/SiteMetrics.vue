<script setup lang="ts">
/**
 * 站点级实时表现与排行：供监控中心与站点页复用。
 * 支持按 QPS / P95 / 5xx 数量 / 5xx 错误率排序，展示低样本提示、缓存命中率、未归属请求与截断提示。
 */
import { computed, ref } from 'vue';
import { Activity, AlertTriangle, ScrollText } from '@lucide/vue';
import { useI18n } from '../../../composables/useI18n';
import {
  formatSiteP95,
  isLowSampleSite,
  sortSites,
  type SiteMetrics,
  type SiteSortKey,
  type SitesSummary,
} from '../metrics';

const props = withDefaults(defineProps<{
  summary?: SitesSummary;
  selectedSite?: string;
  compact?: boolean;
  title?: string;
}>(), {
  selectedSite: '',
  compact: false,
  title: '',
});

const emit = defineEmits<{
  'select-site': [siteKey: string];
  'open-logs': [host: string];
}>();

const { t } = useI18n();
const sortBy = ref<SiteSortKey>('qps');
const sortKeys: SiteSortKey[] = ['qps', 'p95', 'errors', 'error_ratio'];

const sortedSites = computed(() => sortSites(props.summary?.sites ?? [], sortBy.value));
const unattributed = computed(() => props.summary?.unattributed);

const dash = '—';
const short = (n?: number) => (n == null ? dash : n.toLocaleString(undefined, { maximumFractionDigits: 2 }));
const pct = (n?: number) => (n == null ? dash : short(n * 100) + '%');

function cacheText(s: SiteMetrics): string {
  if (!s.cache_lookups_delta || s.cache_hit_ratio == null) return t('metrics.sites.cacheNA');
  return `${pct(s.cache_hit_ratio)} (${s.cache_hits_delta ?? 0}/${s.cache_lookups_delta})`;
}

function errorDetail(s: SiteMetrics): string {
  if (!s.completed_responses) return dash;
  return `${s.responses_5xx ?? 0}/${s.completed_responses}`;
}

function onSelect(siteKey: string): void {
  emit('select-site', props.selectedSite === siteKey ? '' : siteKey);
}
</script>

<template>
  <section class="site-metrics" :class="{ 'site-metrics--compact': compact }">
    <div class="site-metrics__head">
      <div class="site-metrics__title">
        <h3>{{ title || t('metrics.sites.title') }}</h3>
        <span v-if="summary" class="site-metrics__count">{{ t('metrics.sites.count', { n: summary.sites.length }) }}</span>
      </div>
      <div v-if="sortedSites.length > 1" class="site-metrics__sort" role="group" :aria-label="t('metrics.sites.sortLabel')">
        <button
          v-for="k in sortKeys" :key="k" type="button"
          :aria-pressed="sortBy === k"
          @click="sortBy = k"
        >{{ t(`metrics.sites.sort.${k}`) }}</button>
      </div>
    </div>

    <p v-if="summary?.truncated" class="site-metrics__warn" role="status">
      <AlertTriangle :size="14" /> {{ t('metrics.sites.truncated') }}
    </p>

    <p v-if="!sortedSites.length" class="site-metrics__empty">
      {{ t('metrics.sites.empty') }}
    </p>

    <div v-else class="site-metrics__table-wrap">
      <table class="site-metrics__table">
        <thead>
          <tr>
            <th>{{ t('metrics.sites.colSite') }}</th>
            <th class="is-num">{{ t('metrics.sites.colActive') }}</th>
            <th class="is-num">{{ t('metrics.sites.colQps') }}</th>
            <th class="is-num">{{ t('metrics.sites.colP95') }}</th>
            <th class="is-num">{{ t('metrics.sites.col5xx') }}</th>
            <th class="is-num">{{ t('metrics.sites.colRejected') }}</th>
            <th class="is-num">{{ t('metrics.sites.colCache') }}</th>
            <th class="is-act">{{ t('metrics.sites.colActions') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="s in sortedSites" :key="s.site_key"
            class="site-metrics__row"
            :class="{
              'is-selected': selectedSite === s.site_key,
              'is-warn': (s.responses_5xx ?? 0) > 0,
            }"
            @click="onSelect(s.site_key)"
          >
            <td>
              <div class="site-metrics__name">
                <b class="mono">{{ s.server_name || s.site_key }}</b>
                <span v-if="s.port" class="site-metrics__port mono">:{{ s.port }}</span>
              </div>
              <div v-if="s.upstreams?.length" class="site-metrics__upstreams mono">
                {{ s.upstreams.slice(0, 2).join(', ') }}<template v-if="s.upstreams.length > 2"> +{{ s.upstreams.length - 2 }}</template>
              </div>
            </td>
            <td class="is-num mono">{{ short(s.active_requests) }}</td>
            <td class="is-num mono">{{ short(s.qps) }}</td>
            <td class="is-num mono">{{ formatSiteP95(s) ?? dash }}</td>
            <td class="is-num mono">
              <span :class="{ 'site-metrics__err': (s.responses_5xx ?? 0) > 0 }">
                {{ s.http_5xx_ratio != null ? pct(s.http_5xx_ratio) : dash }}
              </span>
              <span class="site-metrics__sub">{{ errorDetail(s) }}</span>
              <span v-if="isLowSampleSite(s)" class="site-metrics__low" :title="t('metrics.sites.lowSampleTip')">
                {{ t('metrics.sites.lowSample') }}
              </span>
            </td>
            <td class="is-num mono">{{ short(s.rejected_delta ?? 0) }}</td>
            <td class="is-num mono">{{ cacheText(s) }}</td>
            <td class="is-act" @click.stop>
              <button
                type="button" class="site-metrics__btn"
                :class="{ 'is-active': selectedSite === s.site_key }"
                :title="t('metrics.sites.inspectTrend')"
                @click="onSelect(s.site_key)"
              >
                <Activity :size="12" /> {{ selectedSite === s.site_key ? t('metrics.sites.selected') : t('metrics.sites.trend') }}
              </button>
              <button
                v-if="s.server_name" type="button" class="site-metrics__btn"
                :title="t('metrics.sites.viewLogs')"
                @click="emit('open-logs', s.server_name)"
              >
                <ScrollText :size="12" /> {{ t('metrics.sites.logs') }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <div v-if="unattributed" class="site-metrics__unattributed">
      <span>{{ t('metrics.sites.unattributed') }}</span>
      <span class="mono">{{ t('metrics.sites.colQps') }}: {{ short(unattributed.qps) }}</span>
      <span class="mono">{{ t('metrics.sites.colRejected') }}: {{ short(unattributed.rejected_delta ?? 0) }}</span>
      <span class="mono">{{ t('metrics.sites.totalReqs') }}: {{ short(unattributed.requests_total) }}</span>
    </div>
  </section>
</template>

<script setup lang="ts">
export interface MetricCard {
  label: string;
  value: number | string;
  sub: string;
  subTone: 'ok' | 'warn' | 'muted';
  ico: unknown;
  tone: 'blue' | 'green' | 'orange' | 'purple';
  warn?: boolean;
}
defineProps<{ cards: MetricCard[] }>();

</script>

<template>
  <div class="metric-grid">
    <div
      v-for="(c, i) in cards" :key="c.label"
      class="mcard" :class="[`mcard--${c.tone}`, { 'mcard--warn': c.warn }]"
      :style="{ '--i': i }"
    >
      <div class="mcard__top">
        <span class="mcard__ico" :class="`ico-${c.tone}`">
          <component :is="c.ico" :size="14" />
        </span>
        <span class="mcard__label">{{ c.label }}</span>
      </div>
      <div class="mcard__val" :class="{ 'mcard__val--compact': String(c.value).length > 10 }">{{ c.value }}</div>
      <span class="mcard__sub" :class="`is-${c.subTone}`">{{ c.sub }}</span>
    </div>
  </div>
</template>

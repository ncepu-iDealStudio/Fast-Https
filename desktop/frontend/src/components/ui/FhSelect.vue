<script setup lang="ts">
/**
 * 统一风格下拉选择器：基于 Reka UI headless Select 原语（键盘导航、定位、无障碍由它负责），
 * 外观沿用 .account-menu 的毛玻璃浮层与设计令牌，替代突兀的系统原生 select 弹框。
 * 内部自动把空字符串值映射为哨兵常量，兼容 Reka UI SelectItem 不允许空值字符串的限制。
 */
import { computed } from 'vue';
import {
  SelectContent,
  SelectItem,
  SelectItemIndicator,
  SelectItemText,
  SelectPortal,
  SelectRoot,
  SelectTrigger,
  SelectValue,
  SelectViewport,
} from 'reka-ui';
import { Check, ChevronDown } from '@lucide/vue';

export interface SelectOption {
  value: string;
  label: string;
}

const EMPTY_VALUE = '__fh_select_empty__';

const props = withDefaults(defineProps<{
  modelValue: string;
  options: readonly SelectOption[];
  ariaLabel?: string;
  title?: string;
  disabled?: boolean;
  mono?: boolean;
  fullWidth?: boolean;
  triggerClass?: string;
}>(), {
  ariaLabel: '',
  title: '',
  disabled: false,
  mono: false,
  fullWidth: false,
  triggerClass: '',
});

const emit = defineEmits<{
  'update:modelValue': [value: string];
  'update:open': [open: boolean];
}>();

const internalValue = computed(() => (props.modelValue === '' ? EMPTY_VALUE : props.modelValue));
const mappedOptions = computed(() =>
  props.options.map((opt) => ({
    rawValue: opt.value,
    itemValue: opt.value === '' ? EMPTY_VALUE : opt.value,
    label: opt.label,
  })),
);
const selectedLabel = computed(
  () => props.options.find((opt) => opt.value === props.modelValue)?.label ?? '',
);

function onChange(v: unknown): void {
  const s = String(v ?? '');
  emit('update:modelValue', s === EMPTY_VALUE ? '' : s);
}
</script>

<template>
  <SelectRoot
    :model-value="internalValue"
    :disabled="disabled"
    @update:model-value="onChange"
    @update:open="(v: boolean) => emit('update:open', v)"
  >
    <SelectTrigger
      class="fh-select__trigger"
      :class="[{ mono, 'fh-select__trigger--full': fullWidth }, triggerClass]"
      :aria-label="ariaLabel || title || undefined"
      :title="title || undefined"
    >
      <SelectValue>{{ selectedLabel }}</SelectValue>
      <ChevronDown :size="13" class="fh-select__arrow" aria-hidden="true" />
    </SelectTrigger>
    <SelectPortal>
      <SelectContent class="fh-select__content" position="popper" :side-offset="5" align="start">
        <SelectViewport class="fh-select__viewport">
          <SelectItem
            v-for="opt in mappedOptions"
            :key="opt.itemValue"
            :value="opt.itemValue"
            class="fh-select__item"
            :class="{ mono }"
          >
            <SelectItemText>{{ opt.label }}</SelectItemText>
            <SelectItemIndicator class="fh-select__check">
              <Check :size="13" />
            </SelectItemIndicator>
          </SelectItem>
        </SelectViewport>
      </SelectContent>
    </SelectPortal>
  </SelectRoot>
</template>

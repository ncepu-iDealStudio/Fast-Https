<script setup lang="ts">
/**
 * 统一风格下拉选择器：基于 Reka UI headless Select 原语（键盘导航、定位、无障碍由它负责），
 * 外观沿用 .account-menu 的毛玻璃浮层与设计令牌，替代突兀的系统原生 select 弹框。
 */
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

withDefaults(defineProps<{
  modelValue: string;
  options: readonly SelectOption[];
  ariaLabel?: string;
  disabled?: boolean;
  mono?: boolean;
}>(), {
  ariaLabel: '',
  disabled: false,
  mono: false,
});

const emit = defineEmits<{ 'update:modelValue': [value: string] }>();
</script>

<template>
  <SelectRoot
    :model-value="modelValue"
    :disabled="disabled"
    @update:model-value="(v) => emit('update:modelValue', String(v))"
  >
    <SelectTrigger class="fh-select__trigger" :class="{ mono }" :aria-label="ariaLabel">
      <SelectValue />
      <ChevronDown :size="13" class="fh-select__arrow" aria-hidden="true" />
    </SelectTrigger>
    <SelectPortal>
      <SelectContent class="fh-select__content" position="popper" :side-offset="5" align="start">
        <SelectViewport class="fh-select__viewport">
          <SelectItem
            v-for="opt in options"
            :key="opt.value"
            :value="opt.value"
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

<script setup>
import AppIcon from './AppIcon.vue'

defineProps({
  modelValue: { type: String, default: '' },
  placeholder: { type: String, default: '搜索…' },
  ariaLabel: { type: String, default: '搜索' },
  compact: { type: Boolean, default: false },
})

const emit = defineEmits(['update:modelValue'])
</script>

<template>
  <div class="search-wrap">
    <AppIcon name="search" :size="14" class="search-wrap__icon" />
    <input
      :value="modelValue"
      class="input search-wrap__input"
      :class="{
        'search-wrap__input--compact': compact,
        'search-wrap__input--clearable': Boolean(modelValue),
      }"
      :placeholder="placeholder"
      :aria-label="ariaLabel"
      @input="emit('update:modelValue', $event.target.value)"
    >
    <button
      v-if="modelValue"
      type="button"
      class="search-wrap__clear"
      aria-label="清空搜索"
      title="清空搜索"
      @click="emit('update:modelValue', '')"
    >
      <AppIcon name="close" :size="12" />
    </button>
  </div>
</template>

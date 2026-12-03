<script setup>
const props = defineProps({
  modelValue: { type: Boolean, required: true },
  title: { type: String, required: true },
  description: { type: String, default: '' },
  ariaLabel: { type: String, default: '' },
})

const emit = defineEmits(['update:modelValue'])

function toggle() {
  emit('update:modelValue', !props.modelValue)
}
</script>

<template>
  <div class="toggle-row">
    <div>
      <div class="toggle-row__title">{{ title }}</div>
      <div v-if="description" class="toggle-row__desc">{{ description }}</div>
    </div>
    <button
      type="button"
      class="toggle"
      :class="{ 'toggle--on': modelValue }"
      role="switch"
      :aria-checked="modelValue"
      :aria-label="ariaLabel || title"
      @click="toggle"
    >
      <span class="toggle__thumb" />
    </button>
  </div>
</template>

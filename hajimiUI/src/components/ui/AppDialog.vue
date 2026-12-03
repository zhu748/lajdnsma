<script setup>
import { ref } from 'vue'
import { useOverlayBehavior } from '@/composables/useOverlayBehavior'

const props = defineProps({
  modelValue: Boolean,
  title: { type: String, required: true },
  busy: Boolean,
  width: { type: String, default: '480px' },
})

const emit = defineEmits(['update:modelValue'])
const panel = ref(null)

const { tryClose: close } = useOverlayBehavior({
  isOpen: () => props.modelValue,
  panelRef: panel,
  onClose: () => emit('update:modelValue', false),
  isBusy: () => props.busy,
  autoFocusInput: true,
})
</script>

<template>
  <div v-if="modelValue" class="modal-overlay" @click.self="close">
    <div
      ref="panel"
      class="modal"
      :style="{ maxWidth: width }"
      role="dialog"
      aria-modal="true"
      :aria-label="title"
      :aria-busy="busy"
      tabindex="-1"
    >
      <slot :close="close" />
    </div>
  </div>
</template>

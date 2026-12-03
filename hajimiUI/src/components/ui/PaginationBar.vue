<script setup>
import AppIcon from './AppIcon.vue'

defineProps({
  page: { type: Number, required: true },
  totalPages: { type: Number, required: true },
  totalItems: { type: Number, default: null },
  prevLabel: { type: String, default: '上一页' },
  nextLabel: { type: String, default: '下一页' },
  iconOnly: { type: Boolean, default: false },
})

const emit = defineEmits(['update:page'])
</script>

<template>
  <div v-if="totalPages > 1" class="card__footer row row--between">
    <span class="text-muted" style="font-size: var(--fs-xs);">
      第 {{ page }} / {{ totalPages }} 页<template v-if="totalItems != null"> · 共 {{ totalItems }} 条</template>
    </span>
    <div class="row">
      <button
        type="button"
        class="btn btn--secondary btn--xs"
        :aria-label="prevLabel"
        :disabled="page <= 1"
        @click="emit('update:page', page - 1)"
      >
        <AppIcon name="chevron-left" :size="13" />
        <span v-if="!iconOnly">{{ prevLabel }}</span>
      </button>
      <button
        type="button"
        class="btn btn--secondary btn--xs"
        :aria-label="nextLabel"
        :disabled="page >= totalPages"
        @click="emit('update:page', page + 1)"
      >
        <span v-if="!iconOnly">{{ nextLabel }}</span>
        <AppIcon name="chevron-right" :size="13" />
      </button>
    </div>
  </div>
</template>

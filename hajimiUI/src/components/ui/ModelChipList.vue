<script setup>
import AppIcon from './AppIcon.vue'

defineProps({
  standard: { type: Array, required: true },
  search: { type: Array, required: true },
  copiedModel: { type: String, default: '' },
  showCopyIcon: { type: Boolean, default: false },
  emptyTitle: { type: String, default: '未加载模型' },
  emptyDesc: { type: String, default: '请检查 API 密钥配置。' },
})

const emit = defineEmits(['select'])
</script>

<template>
  <div>
    <div v-if="standard.length" class="model-chip-group">
      <div class="model-chip-group__label">标准模型（{{ standard.length }}）</div>
      <div class="model-chip-grid">
        <button
          v-for="m in standard"
          :key="m"
          type="button"
          class="model-chip mono"
          title="点击复制模型名"
          @click="emit('select', m)"
        >
          <span>{{ m }}</span>
          <AppIcon
            v-if="showCopyIcon"
            :name="copiedModel === m ? 'check' : 'copy'"
            :size="12"
            class="model-chip__icon"
          />
        </button>
      </div>
    </div>

    <div v-if="search.length" class="model-chip-group">
      <div class="model-chip-group__label">联网搜索模型（{{ search.length }}）</div>
      <div class="model-chip-grid">
        <button
          v-for="m in search"
          :key="m"
          type="button"
          class="model-chip model-chip--accent mono"
          title="点击复制模型名"
          @click="emit('select', m)"
        >
          <span>{{ m }}</span>
          <AppIcon
            v-if="showCopyIcon"
            :name="copiedModel === m ? 'check' : 'copy'"
            :size="12"
            class="model-chip__icon"
          />
        </button>
      </div>
    </div>

    <div v-if="!standard.length && !search.length" class="empty-state" style="padding: 28px 16px;">
      <div class="empty-state__icon"><AppIcon name="inbox" :size="18" /></div>
      <div class="empty-state__title">{{ emptyTitle }}</div>
      <div class="empty-state__desc">{{ emptyDesc }}</div>
    </div>
  </div>
</template>

<style scoped>
.model-chip-group + .model-chip-group {
  margin-top: 18px;
  padding-top: 18px;
  border-top: 1px solid var(--border-subtle);
}

.model-chip-group__label {
  font-size: var(--fs-xs);
  font-weight: var(--fw-semibold);
  color: var(--text-muted);
  margin-bottom: 10px;
}

.model-chip-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.model-chip {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 6px 11px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--r-md);
  font-size: var(--fs-xs);
  color: var(--text);
  transition: all var(--dur-fast) var(--ease-out);
}

.model-chip:hover {
  border-color: var(--border-strong);
  background: var(--bg-subtle);
  color: var(--text-strong);
}

.model-chip--accent {
  background: var(--accent-subtle);
  border-color: var(--accent-border);
  color: var(--accent-strong);
}

.model-chip__icon {
  opacity: 0.5;
}

.model-chip:hover .model-chip__icon {
  opacity: 1;
}
</style>

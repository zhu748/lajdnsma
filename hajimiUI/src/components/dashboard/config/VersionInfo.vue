<script setup>
import { useDashboardStore } from '../../../stores/dashboard'
import { computed } from 'vue'

const dashboardStore = useDashboardStore()

const localVersion = computed(() => dashboardStore.config.localVersion || '—')
const remoteVersion = computed(() => dashboardStore.config.remoteVersion || '—')
const hasUpdate = computed(() => dashboardStore.config.hasUpdate)
</script>

<template>
  <div class="card">
    <div class="card__header">
      <div>
        <div class="card__title">版本信息</div>
        <div class="card__subtitle">当前运行的网关构建版本与上游发布状态。</div>
      </div>
      <span v-if="hasUpdate" class="pill pill--warning">
        <span class="pill__dot" />
        有可用更新
      </span>
      <span v-else-if="localVersion !== '—'" class="pill pill--success">
        <span class="pill__dot" />
        已是最新
      </span>
    </div>
    <div class="version-grid">
      <div class="version-cell">
        <div class="version-cell__label">当前版本</div>
        <div class="version-cell__value mono tabular">{{ localVersion }}</div>
      </div>
      <div class="version-cell">
        <div class="version-cell__label">最新版本</div>
        <div class="version-cell__value mono tabular">{{ remoteVersion }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.version-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.version-cell {
  padding: 16px 20px;
  border-right: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.version-cell:last-child {
  border-right: none;
}

.version-cell__label {
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.version-cell__value {
  font-size: var(--fs-lg);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

@media (max-width: 540px) {
  .version-grid {
    grid-template-columns: 1fr;
  }
  .version-cell {
    border-right: none;
    border-bottom: 1px solid var(--border-subtle);
  }
  .version-cell:last-child {
    border-bottom: none;
  }
}
</style>

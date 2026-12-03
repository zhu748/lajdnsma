<script setup>
import AppIcon from '@/components/ui/AppIcon.vue'

defineProps({
  currentLabel: { type: String, required: true },
  debugMode: { type: Boolean, default: false },
  debugSaving: { type: Boolean, default: false },
  enableVertex: { type: Boolean, default: false },
  modeSaving: { type: Boolean, default: false },
  isDarkMode: { type: Boolean, default: false },
  isRefreshing: { type: Boolean, default: false },
})

const emit = defineEmits([
  'open-menu',
  'toggle-debug',
  'toggle-vertex',
  'toggle-dark',
  'refresh',
  'lock',
])
</script>

<template>
  <header class="topbar">
    <div class="topbar__left">
      <button
        type="button"
        class="btn btn--ghost btn--sm btn--icon topbar__menu"
        aria-label="打开导航菜单"
        @click="emit('open-menu')"
      >
        <AppIcon name="menu" :size="17" />
      </button>
      <div class="topbar-crumb">
        <span class="topbar-crumb__root">工作台</span>
        <span class="topbar-crumb__sep">/</span>
        <span class="topbar-crumb__current">{{ currentLabel }}</span>
      </div>
    </div>

    <div class="topbar__actions">
      <button
        type="button"
        class="btn btn--secondary btn--sm topbar-toggle"
        :class="{ 'topbar-toggle--warn': debugMode }"
        :disabled="debugSaving"
        :title="debugMode ? '关闭调试抓包模式' : '开启调试抓包模式（完整抓取上游请求与模型回复，仅下载查看）'"
        @click="emit('toggle-debug')"
      >
        <AppIcon name="bug" :size="13" />
        <span>调试</span>
        <span class="topbar-toggle__state">{{ debugMode ? '开' : '关' }}</span>
      </button>

      <button
        type="button"
        class="btn btn--secondary btn--sm topbar-toggle"
        :class="{ 'topbar-toggle--active': enableVertex }"
        :disabled="modeSaving"
        :title="enableVertex ? '切换回 AI Studio 模式' : '切换至 Vertex AI 模式'"
        @click="emit('toggle-vertex')"
      >
        <span>Vertex</span>
        <span class="topbar-toggle__state">{{ enableVertex ? '开' : '关' }}</span>
      </button>

      <button
        type="button"
        class="btn btn--ghost btn--sm btn--icon"
        :aria-label="isDarkMode ? '切换浅色模式' : '切换深色模式'"
        :title="isDarkMode ? '切换浅色模式' : '切换深色模式'"
        @click="emit('toggle-dark')"
      >
        <AppIcon :name="isDarkMode ? 'sun' : 'moon'" :size="15" />
      </button>

      <button
        type="button"
        class="btn btn--ghost btn--sm btn--icon"
        :class="{ 'btn--spinning': isRefreshing }"
        title="刷新数据"
        aria-label="刷新数据"
        :disabled="isRefreshing"
        @click="emit('refresh')"
      >
        <AppIcon name="refresh" :size="15" class="refresh-icon" />
      </button>

      <button
        type="button"
        class="btn btn--ghost btn--sm"
        title="锁定并清除此浏览器登录状态"
        @click="emit('lock')"
      >
        锁定
      </button>
    </div>
  </header>
</template>

<style scoped>
.topbar {
  position: sticky;
  top: 0;
  z-index: 40;
  height: var(--header-h);
  padding: 0 28px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  background: color-mix(in srgb, var(--bg) 86%, transparent);
  backdrop-filter: saturate(140%) blur(12px);
  border-bottom: 1px solid var(--border-subtle);
}

.topbar__left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.topbar__menu {
  display: none;
}

.topbar-crumb {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: var(--fs-sm);
  white-space: nowrap;
}

.topbar-crumb__root {
  color: var(--text-subtle);
}

.topbar-crumb__sep {
  color: var(--border-strong);
}

.topbar-crumb__current {
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.topbar__actions {
  display: flex;
  align-items: center;
  gap: 6px;
}

.topbar-toggle {
  gap: 6px;
}

.topbar-toggle__state {
  padding: 1px 6px;
  border-radius: var(--r-full);
  background: var(--bg-subtle);
  color: var(--text-muted);
  font-size: 10px;
  font-weight: var(--fw-semibold);
}

.topbar-toggle--active {
  border-color: var(--accent-border);
  background: var(--accent-subtle);
  color: var(--accent-strong);
}

.topbar-toggle--active .topbar-toggle__state {
  background: var(--accent);
  color: var(--accent-contrast);
}

.topbar-toggle--warn {
  border-color: color-mix(in srgb, var(--warning) 40%, transparent);
  background: var(--warning-subtle);
  color: var(--warning-strong);
}

.topbar-toggle--warn .topbar-toggle__state {
  background: var(--warning);
  color: #ffffff;
}

.btn--spinning .refresh-icon {
  animation: spin 0.9s linear infinite;
}

@keyframes spin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

@media (max-width: 1024px) {
  .topbar__menu {
    display: inline-flex;
  }

  .topbar {
    padding: 0 16px;
  }
}

@media (max-width: 640px) {
  .topbar {
    padding: 0 12px;
    gap: 8px;
  }

  .topbar-crumb {
    display: none;
  }

  .topbar__actions {
    gap: 4px;
  }

  .topbar-toggle {
    padding: 0 8px;
  }
}

@media (max-width: 400px) {
  .topbar {
    padding: 0 8px;
    gap: 4px;
  }

  .topbar__actions {
    gap: 2px;
  }

  .topbar-toggle {
    padding: 0 7px;
    gap: 4px;
    font-size: 11px;
  }

  .topbar-toggle__state {
    padding: 1px 5px;
  }
}
</style>

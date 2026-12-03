<script setup>
import AppIcon from '@/components/ui/AppIcon.vue'
import BrandLockup from './BrandLockup.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useDeployStatus } from '@/composables/useDeployStatus'
import { timeOnly } from '@/services/format'

defineProps({
  navGroups: { type: Array, required: true },
  activeView: { type: String, required: true },
  mobileOpen: { type: Boolean, default: false },
  activeRequestsCount: { type: Number, default: 0 },
  debugMode: { type: Boolean, default: false },
  enableVertex: { type: Boolean, default: false },
  keyCount: { type: Number, default: 0 },
  lastError: { type: String, default: '' },
  lastUpdated: { type: [Date, String, Number], default: null },
})

const emit = defineEmits(['navigate', 'close'])

const dashboardStore = useDashboardStore()
const {
  deploy,
  compactBranchLabel,
  statusText,
  statusTone,
  tooltipTitle,
  checkDeploy,
} = useDeployStatus(dashboardStore)
</script>

<template>
  <div v-if="mobileOpen" class="sidebar-backdrop" @click="emit('close')" />

  <aside class="sidebar" :class="{ 'sidebar--open': mobileOpen }">
    <div class="sidebar__brand">
      <BrandLockup stacked />
      <button
        type="button"
        class="btn btn--ghost btn--sm btn--icon sidebar__close"
        aria-label="关闭导航菜单"
        @click="emit('close')"
      >
        <AppIcon name="close" :size="16" />
      </button>
    </div>

    <nav aria-label="控制台导航" class="sidebar-groups">
      <div v-for="group in navGroups" :key="group.title" class="sidebar-group">
        <div class="sidebar__section-label">{{ group.title }}</div>
        <div class="sidebar-nav">
          <button
            v-for="item in group.items"
            :key="item.id"
            type="button"
            class="sidebar-nav__item"
            :class="{ 'sidebar-nav__item--active': activeView === item.id }"
            :aria-current="activeView === item.id ? 'page' : undefined"
            @click="emit('navigate', item.id)"
          >
            <AppIcon :name="item.icon" :size="15" class="sidebar-nav__icon" />
            <span class="sidebar-nav__label">{{ item.label }}</span>

            <span
              v-if="item.id === 'monitor' && activeRequestsCount > 0"
              class="nav-badge nav-badge--accent tabular"
            >
              {{ activeRequestsCount }}
            </span>
            <span
              v-else-if="item.id === 'monitor' && debugMode"
              class="nav-dot nav-dot--warning"
              title="调试抓包录制中"
            />
            <span v-else-if="item.id === 'keys'" class="nav-badge tabular">
              {{ enableVertex ? 'Vertex' : keyCount }}
            </span>
          </button>
        </div>
      </div>
    </nav>

    <div class="sidebar__spacer" />

    <div class="sidebar-status">
      <div class="sidebar-status__row">
        <span class="status-ring" :class="lastError ? 'status-ring--warn' : 'status-ring--ok'">
          <span class="status-dot" />
        </span>
        <span class="sidebar-status__state">{{ lastError ? '连接异常' : '服务在线' }}</span>
        <span class="sidebar-status__backend mono">{{ enableVertex ? 'Vertex AI' : 'AI Studio' }}</span>
      </div>
      <div class="sidebar-status__meta">
        <span>{{ lastUpdated ? `同步于 ${timeOnly(lastUpdated)}` : '等待首次同步' }}</span>
      </div>
      <div class="sidebar-status__deploy">
        <button
          type="button"
          class="sidebar-status__branch"
          :title="tooltipTitle"
          :disabled="deploy.loading"
          @click="checkDeploy"
        >
          <AppIcon name="git-branch" :size="11" />
          <span class="mono">{{ compactBranchLabel }}</span>
        </button>
        <span
          v-if="statusText"
          class="sidebar-status__deploy-state"
          :class="`sidebar-status__deploy-state--${statusTone}`"
        >{{ statusText }}</span>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.sidebar {
  width: var(--sidebar-w);
  flex-shrink: 0;
  position: sticky;
  top: 0;
  height: 100vh;
  height: 100dvh;
  display: flex;
  flex-direction: column;
  padding: 18px 13px 16px;
  background: var(--grad-sidebar);
  border-right: 1px solid var(--border);
  z-index: 60;
}

.sidebar__brand {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 2px 8px 18px;
  border-bottom: 1px solid var(--border-subtle);
  margin-bottom: 14px;
}

.sidebar__close {
  display: none;
}

.sidebar-groups {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.sidebar__section-label {
  font-size: 10px;
  font-weight: var(--fw-semibold);
  color: var(--text-subtle);
  padding: 0 10px 7px;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

.sidebar-nav {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.sidebar-nav__item {
  position: relative;
  width: 100%;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 11px;
  border-radius: var(--r-md);
  color: var(--text-muted);
  font-size: var(--fs-base);
  font-weight: var(--fw-medium);
  text-align: left;
  transition: background var(--dur-fast) var(--ease-out),
    color var(--dur-fast) var(--ease-out),
    box-shadow var(--dur-fast) var(--ease-out);
}

.sidebar-nav__item::before {
  content: '';
  position: absolute;
  left: 0;
  top: 50%;
  transform: translateY(-50%) scaleY(0);
  width: 3px;
  height: 16px;
  border-radius: var(--r-full);
  background: var(--accent);
  transition: transform var(--dur-base) var(--ease-out);
}

.sidebar-nav__item:hover {
  background: color-mix(in srgb, var(--bg-elevated) 60%, transparent);
  color: var(--text-strong);
}

.sidebar-nav__item--active {
  background: var(--bg-elevated);
  color: var(--text-strong);
  box-shadow: var(--surface-highlight), var(--shadow-sm);
}

.sidebar-nav__item--active::before {
  transform: translateY(-50%) scaleY(1);
}

.sidebar-nav__item--active .sidebar-nav__icon {
  color: var(--accent);
}

.sidebar-nav__label {
  flex: 1;
  min-width: 0;
}

.nav-badge {
  padding: 1px 7px;
  border-radius: var(--r-full);
  background: var(--bg-muted);
  color: var(--text-muted);
  font-size: 10px;
  font-weight: var(--fw-medium);
}

.nav-badge--accent {
  background: var(--accent-subtle);
  color: var(--accent-strong);
  border: 1px solid var(--accent-border);
}

.nav-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
}

.nav-dot--warning {
  background: var(--warning);
}

.sidebar__spacer {
  flex: 1;
}

.sidebar-status {
  margin-top: 14px;
  padding: 12px 13px;
  border-radius: var(--r-lg);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  box-shadow: var(--surface-highlight), var(--shadow-xs);
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.sidebar-status__row {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: var(--fs-xs);
}

.status-ring {
  width: 14px;
  height: 14px;
  border-radius: 50%;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.status-ring--ok {
  background: var(--success-subtle);
  color: var(--success);
}

.status-ring--warn {
  background: var(--warning-subtle);
  color: var(--warning);
}

.status-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
}

.sidebar-status__state {
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.sidebar-status__backend {
  margin-left: auto;
  padding: 1px 6px;
  border-radius: var(--r-sm);
  background: var(--bg-subtle);
  font-size: 10px;
  color: var(--text-muted);
}

.sidebar-status__meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 11px;
  color: var(--text-subtle);
  padding-left: 22px;
}

.sidebar-status__deploy {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
  padding-left: 22px;
  min-width: 0;
}

.sidebar-status__branch {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  max-width: 100%;
  min-width: 0;
  padding: 2px 6px;
  border-radius: var(--r-sm);
  border: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
  color: var(--text-muted);
  font-size: 11px;
  line-height: 1.4;
  cursor: pointer;
  transition: color 0.15s ease, border-color 0.15s ease, background 0.15s ease;
}

.sidebar-status__branch span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sidebar-status__branch:hover:not(:disabled) {
  color: var(--text-strong);
  border-color: var(--border);
  background: var(--bg-elevated);
}

.sidebar-status__branch:disabled {
  opacity: 0.6;
  cursor: progress;
}

.sidebar-status__deploy-state {
  font-size: 11px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.sidebar-status__deploy-state--ok {
  color: var(--success-strong);
}

.sidebar-status__deploy-state--warn {
  color: var(--danger-strong);
}

.sidebar-status__deploy-state--muted {
  color: var(--text-subtle);
}

.sidebar-backdrop {
  display: none;
}

@media (max-width: 1024px) {
  .sidebar-backdrop {
    display: block;
    position: fixed;
    inset: 0;
    z-index: 70;
    background: rgba(24, 20, 16, 0.36);
    backdrop-filter: blur(2px);
  }

  .sidebar {
    position: fixed;
    left: 0;
    top: 0;
    bottom: 0;
    z-index: 80;
    transform: translateX(-100%);
    transition: transform var(--dur-base) var(--ease-out);
    box-shadow: var(--shadow-xl);
  }

  .sidebar--open {
    transform: translateX(0);
  }

  .sidebar__close {
    display: inline-flex;
  }
}
</style>

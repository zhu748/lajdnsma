<script setup>
import { ref, onMounted, computed, defineAsyncComponent } from 'vue'
import TrafficTrends from '@/components/dashboard/TrafficTrends.vue'
import RuntimeOverview from '@/components/dashboard/RuntimeOverview.vue'
import RequestActivity from '@/components/dashboard/RequestActivity.vue'
import StatusSection from '@/components/dashboard/StatusSection.vue'
import StatusStats from '@/components/dashboard/status/StatusStats.vue'
import ModelCatalogCard from '@/components/dashboard/ModelCatalogCard.vue'
import ProtocolEndpoints from '@/components/dashboard/ProtocolEndpoints.vue'
import LogSection from '@/components/dashboard/LogSection.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import AppSidebar from '@/components/layout/AppSidebar.vue'
import AppTopbar from '@/components/layout/AppTopbar.vue'
import MobileTabbar from '@/components/layout/MobileTabbar.vue'
import LoginView from './LoginView.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useWorkspaceNav } from '@/composables/useWorkspaceNav'
import { useDashboardPolling } from '@/composables/useDashboardPolling'
import { timeOnly } from '@/services/format'

const ConfigSection = defineAsyncComponent(() => import('@/components/dashboard/ConfigSection.vue'))
const DebugCaptureSection = defineAsyncComponent(() => import('@/components/dashboard/DebugCaptureSection.vue'))

const dashboardStore = useDashboardStore()

const {
  activeView,
  monitorTab,
  mobileNavOpen,
  currentNav,
  navGroups,
  flatNav,
  monitorSubTabs,
  goTo,
  selectMonitorTab,
} = useWorkspaceNav()

const statusSectionRef = ref(null)
const restoringSession = ref(false)
const modeError = ref('')
const modeSaving = ref(false)
const debugSaving = ref(false)

const isUnlocked = computed(() => dashboardStore.isUnlocked)
const isDarkMode = computed(() => dashboardStore.isDarkMode)
const enableVertex = computed(() => dashboardStore.config.enableVertex)
const debugMode = computed(() =>
  Boolean(dashboardStore.config.debugMode || dashboardStore.debugCapture.enabled)
)
const lastError = computed(() => dashboardStore.lastError)
const isRefreshing = computed(() => dashboardStore.isRefreshing)
const activeRequestsCount = computed(() => Number(dashboardStore.monitor.active_count || 0))
const totalRequestsCount = computed(() => (dashboardStore.monitor.requests || []).length)

const successRateText = computed(() => {
  const counts = dashboardStore.monitor.counts || {}
  const ok = Number(counts['成功'] || 0)
  const fail = Number(counts['失败'] || 0)
  const abort = Number(counts['中断'] || 0)
  const finished = ok + fail + abort
  if (!finished) return null
  return `${((ok / finished) * 100).toFixed(1)}%`
})

const showingDebug = computed(() => activeView.value === 'monitor' && monitorTab.value === 'debug')
const { stopPolling } = useDashboardPolling(dashboardStore, isUnlocked, showingDebug)

onMounted(async () => {
  if (dashboardStore.hasSavedSession && !dashboardStore.isUnlocked) {
    restoringSession.value = true
    try {
      await dashboardStore.fetchDashboardData()
    } finally {
      restoringSession.value = false
    }
  }
})

function lock() {
  stopPolling()
  dashboardStore.logout()
  mobileNavOpen.value = false
}

function handleRefresh() {
  dashboardStore.fetchDashboardData()
  dashboardStore.fetchLiveData()
  if (showingDebug.value) dashboardStore.fetchDebugRecords()
}

async function toggleVertex() {
  if (modeSaving.value) return
  modeSaving.value = true
  modeError.value = ''
  try {
    const newValue = !enableVertex.value
    await dashboardStore.updateConfig('enableVertex', newValue)
    await dashboardStore.fetchDashboardData()
    dashboardStore.notify(newValue ? '已切换至 Vertex AI 模式' : '已切换至 AI Studio 模式')
  } catch (e) {
    modeError.value = e.message || '切换 Vertex 模式失败'
  } finally {
    modeSaving.value = false
  }
}

async function toggleDebugMode() {
  if (debugSaving.value) return
  debugSaving.value = true
  modeError.value = ''
  try {
    const next = !debugMode.value
    await dashboardStore.setDebugMode(next)
    dashboardStore.notify(next ? '调试抓包录制已开启' : '调试抓包录制已关闭')
  } catch (e) {
    modeError.value = e.message || '切换调试模式失败'
  } finally {
    debugSaving.value = false
  }
}
</script>

<template>
  <LoginView v-if="!isUnlocked" :restoring-session="restoringSession" />

  <div v-else class="workspace-shell">
    <AppSidebar
      :nav-groups="navGroups"
      :active-view="activeView"
      :mobile-open="mobileNavOpen"
      :active-requests-count="activeRequestsCount"
      :debug-mode="debugMode"
      :enable-vertex="enableVertex"
      :key-count="dashboardStore.status.keyCount"
      :last-error="lastError"
      :last-updated="dashboardStore.lastUpdated"
      @navigate="goTo"
      @close="mobileNavOpen = false"
    />

    <div class="workspace-main">
      <AppTopbar
        :current-label="currentNav.label"
        :debug-mode="debugMode"
        :debug-saving="debugSaving"
        :enable-vertex="enableVertex"
        :mode-saving="modeSaving"
        :is-dark-mode="isDarkMode"
        :is-refreshing="isRefreshing"
        @open-menu="mobileNavOpen = true"
        @toggle-debug="toggleDebugMode"
        @toggle-vertex="toggleVertex"
        @toggle-dark="dashboardStore.toggleDarkMode()"
        @refresh="handleRefresh"
        @lock="lock"
      />

      <main class="canvas">
        <div class="canvas__inner">
          <div v-if="modeError" role="alert" class="banner banner--warning mb-4">
            <span>{{ modeError }}</span>
          </div>
          <div v-if="lastError" role="alert" class="banner banner--warning mb-4">
            <span>数据暂时无法更新：{{ lastError }}。当前显示上次成功同步的结果。</span>
            <button type="button" class="btn btn--secondary btn--xs" @click="handleRefresh">
              重试
            </button>
          </div>

          <!-- ========== View 1: Overview ========== -->
          <div v-if="activeView === 'overview'" class="view-stack">
            <header class="masthead">
              <svg class="masthead__ornament" viewBox="0 0 260 180" fill="none" aria-hidden="true">
                <circle cx="205" cy="95" r="88" stroke="currentColor" stroke-opacity="0.14" stroke-width="1" />
                <circle cx="205" cy="95" r="64" stroke="currentColor" stroke-opacity="0.18" stroke-width="1" />
                <circle cx="205" cy="95" r="40" fill="currentColor" fill-opacity="0.09" />
                <path d="M120 180V108C120 62 157 25 203 25H260" stroke="currentColor" stroke-opacity="0.16" stroke-width="1.2" />
              </svg>

              <div class="masthead__body">
                <div class="masthead__meta">
                  <span class="masthead__eyebrow mono">HAJIMI / WORKSPACE</span>
                  <span class="pill pill--accent">{{ enableVertex ? 'Vertex AI' : 'AI Studio' }}</span>
                  <span v-if="successRateText" class="pill tabular">本周期成功率 {{ successRateText }}</span>
                  <span v-if="debugMode" class="pill pill--warning">
                    <span class="pill__dot pill__dot--pulse" />
                    调试录制中
                  </span>
                </div>
                <h1 class="masthead__title">服务总览</h1>
                <p class="masthead__desc">
                  从一次客户端请求到每一枚上游令牌，实时掌控网关吞吐、延迟与凭据池状态。
                </p>
              </div>

              <div class="masthead__actions">
                <button type="button" class="btn btn--secondary btn--sm" @click="goTo('monitor', 'logs')">
                  <AppIcon name="file-text" :size="13" />
                  <span>查看日志</span>
                </button>
                <button type="button" class="btn btn--secondary btn--sm" @click="goTo('connect')">
                  <AppIcon name="connect" :size="13" />
                  <span>接入指南</span>
                </button>
                <button type="button" class="btn btn--primary btn--sm" @click="goTo('settings')">
                  <AppIcon name="settings" :size="13" />
                  <span>配置中心</span>
                </button>
              </div>
            </header>

            <RuntimeOverview />
            <StatusStats />
            <TrafficTrends />
            <RequestActivity compact :limit="5" @view-all="goTo('monitor', 'requests')" />
          </div>

          <!-- ========== View 2: Monitor & Diagnostics ========== -->
          <div v-else-if="activeView === 'monitor'" class="view-stack">
            <header class="page-head">
              <div>
                <p class="page-head__eyebrow mono">OBSERVABILITY</p>
                <h1 class="page-head__title">监控与诊断</h1>
                <p class="page-head__desc">追踪单次请求的重试与耗时链路、实时日志流以及离线抓包导出。</p>
              </div>
              <div class="segmented" role="tablist" aria-label="监控诊断子视图">
                <button
                  v-for="tab in monitorSubTabs"
                  :key="tab.id"
                  type="button"
                  role="tab"
                  class="segmented__item"
                  :class="{ 'segmented__item--active': monitorTab === tab.id }"
                  :aria-selected="monitorTab === tab.id"
                  @click="selectMonitorTab(tab.id)"
                >
                  <span>{{ tab.label }}</span>
                  <span v-if="tab.id === 'requests'" class="segmented__badge">{{ totalRequestsCount }}</span>
                  <span v-else-if="tab.id === 'logs'" class="segmented__badge">{{ dashboardStore.logs.length }}</span>
                  <span v-else-if="tab.id === 'debug'" class="segmented__badge">
                    {{ dashboardStore.debugCapture.count }}
                  </span>
                </button>
              </div>
            </header>

            <RequestActivity v-if="monitorTab === 'requests'" />
            <LogSection v-else-if="monitorTab === 'logs'" />
            <DebugCaptureSection v-else />
          </div>

          <!-- ========== View 3: Keys & Models ========== -->
          <div v-else-if="activeView === 'keys'" class="view-stack">
            <header class="page-head">
              <div>
                <p class="page-head__eyebrow mono">CREDENTIALS &amp; CATALOG</p>
                <h1 class="page-head__title">密钥与模型</h1>
                <p class="page-head__desc">管理上游凭证池、检测密钥健康度，并按需复制可用模型名称。</p>
              </div>
              <button
                v-if="enableVertex"
                type="button"
                class="btn btn--primary btn--sm"
                @click="goTo('settings')"
              >
                <AppIcon name="settings" :size="13" />
                <span>管理 Vertex 凭据</span>
              </button>
              <button
                v-else
                type="button"
                class="btn btn--secondary btn--sm"
                @click="statusSectionRef?.openResetDialog()"
              >
                <AppIcon name="refresh" :size="13" />
                <span>重置计数</span>
              </button>
            </header>

            <StatusSection ref="statusSectionRef" :show-stats="enableVertex" :show-header="false" />
            <ModelCatalogCard />
          </div>

          <!-- ========== View 4: Protocol Connect ========== -->
          <div v-else-if="activeView === 'connect'" class="view-stack">
            <header class="page-head">
              <div>
                <p class="page-head__eyebrow mono">API ENDPOINTS</p>
                <h1 class="page-head__title">协议接入</h1>
                <p class="page-head__desc">一套网关同时兼容 OpenAI Chat、Responses、Claude Messages 与 Gemini 原生协议。</p>
              </div>
              <span class="pill pill--accent">
                当前后端：{{ enableVertex ? 'Vertex AI' : 'AI Studio' }}
              </span>
            </header>

            <ProtocolEndpoints hide-header />
          </div>

          <!-- ========== View 5: Service Settings ========== -->
          <div v-else-if="activeView === 'settings'" class="view-stack">
            <header class="page-head">
              <div>
                <p class="page-head__eyebrow mono">CONFIGURATION</p>
                <h1 class="page-head__title">服务配置</h1>
                <p class="page-head__desc">按分类管理限流策略、思考强度、重试并发与协议模型别名映射。</p>
              </div>
            </header>

            <ConfigSection :default-expanded="true" />
          </div>

          <footer class="canvas-footer">
            <span>Hajimi Gateway · Warm Editorial Console</span>
            <span>{{ dashboardStore.lastUpdated ? `最后同步 ${timeOnly(dashboardStore.lastUpdated)}` : '等待数据同步' }}</span>
          </footer>
        </div>
      </main>
    </div>

    <MobileTabbar
      :items="flatNav"
      :active-view="activeView"
      :active-requests-count="activeRequestsCount"
      :debug-mode="debugMode"
      @navigate="goTo"
    />
  </div>
</template>

<style scoped>
.workspace-shell {
  min-height: 100vh;
  min-height: 100dvh;
  display: flex;
  background: var(--bg);
}

.workspace-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  background-image: radial-gradient(
    ellipse 62% 380px at 88% 0%,
    color-mix(in srgb, var(--accent) 6%, transparent),
    transparent 70%
  );
  background-repeat: no-repeat;
}

.canvas {
  flex: 1;
  padding: 26px 28px 44px;
}

.canvas__inner {
  width: 100%;
  max-width: var(--max-w);
  margin: 0 auto;
}

.view-stack {
  display: flex;
  flex-direction: column;
  gap: 20px;
  animation: fade-in 180ms var(--ease-out);
}

.masthead {
  position: relative;
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 18px 24px;
  padding: 24px 26px;
  background: var(--grad-masthead);
  border: 1px solid var(--border);
  border-radius: var(--r-2xl);
  box-shadow: var(--surface-highlight), var(--shadow-card);
  overflow: hidden;
}

.masthead__ornament {
  position: absolute;
  right: -12px;
  top: -10px;
  width: 240px;
  height: 170px;
  color: var(--accent);
  pointer-events: none;
  z-index: 0;
}

.masthead__body {
  position: relative;
  z-index: 1;
  max-width: 620px;
}

.masthead__meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 10px;
}

.masthead__eyebrow {
  font-size: 10px;
  letter-spacing: 0.14em;
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
}

.masthead__title {
  font-family: var(--font-serif);
  font-size: 28px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.02em;
  line-height: 1.2;
}

.masthead__desc {
  margin-top: 6px;
  font-size: var(--fs-sm);
  color: var(--text-muted);
  line-height: 1.6;
}

.masthead__actions {
  position: relative;
  z-index: 1;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.page-head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 14px 20px;
  padding-bottom: 6px;
  border-bottom: 1px solid var(--border-subtle);
}

.page-head__eyebrow {
  font-size: 10px;
  letter-spacing: 0.14em;
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
  margin-bottom: 4px;
}

.page-head__title {
  font-family: var(--font-serif);
  font-size: 25px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.02em;
  line-height: 1.25;
}

.page-head__desc {
  margin-top: 5px;
  font-size: var(--fs-sm);
  color: var(--text-muted);
  line-height: 1.5;
}

.canvas-footer {
  margin-top: 36px;
  padding-top: 18px;
  border-top: 1px solid var(--border-subtle);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  font-size: var(--fs-xs);
  color: var(--text-subtle);
}

@media (max-width: 1024px) {
  .canvas {
    padding: 20px 16px calc(36px + env(safe-area-inset-bottom, 0px));
  }
}

@media (max-width: 768px) {
  .canvas {
    padding: 16px 14px calc(86px + env(safe-area-inset-bottom, 0px));
  }
}

@media (max-width: 640px) {
  .masthead {
    padding: 18px 16px;
    gap: 14px;
  }

  .masthead__title {
    font-size: 23px;
  }

  .masthead__ornament {
    opacity: 0.42;
  }

  .masthead__actions {
    width: 100%;
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 6px;
  }

  .masthead__actions .btn {
    justify-content: center;
    padding: 0 8px;
    font-size: var(--fs-xs);
  }

  .page-head__title {
    font-size: 21px;
  }

  .page-head .segmented {
    width: 100%;
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .page-head .segmented__item {
    justify-content: center;
    padding: 6px 4px;
    gap: 4px;
  }

  .canvas-footer {
    margin-top: 24px;
    flex-direction: column;
    align-items: flex-start;
    gap: 4px;
  }
}
</style>

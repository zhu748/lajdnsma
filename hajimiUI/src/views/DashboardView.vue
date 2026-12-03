<script setup>
import { ref, onMounted, onUnmounted, computed, watch } from 'vue'
import TrafficTrends from '../components/dashboard/TrafficTrends.vue'
import RuntimeOverview from '../components/dashboard/RuntimeOverview.vue'
import RequestActivity from '../components/dashboard/RequestActivity.vue'
import DebugCaptureSection from '../components/dashboard/DebugCaptureSection.vue'
import StatusSection from '../components/dashboard/StatusSection.vue'
import StatusStats from '../components/dashboard/status/StatusStats.vue'
import ModelCatalogCard from '../components/dashboard/ModelCatalogCard.vue'
import ConfigSection from '../components/dashboard/ConfigSection.vue'
import ProtocolEndpoints from '../components/dashboard/ProtocolEndpoints.vue'
import LogSection from '../components/dashboard/LogSection.vue'
import AppIcon from '../components/ui/AppIcon.vue'
import ToastHost from '../components/ui/ToastHost.vue'
import loginArtUrl from '../assets/login-art.webp'
import { useDashboardStore } from '../stores/dashboard'

const dashboardStore = useDashboardStore()
const refreshTimer = ref(null)
let liveTimer = null
let summaryTicks = 0

const activeView = ref('overview')
const monitorTab = ref('requests')
const mobileNavOpen = ref(false)
const statusSectionRef = ref(null)

const pw = ref('')
const showPw = ref(false)
const rememberBrowser = ref(true)
const restoringSession = ref(false)
const pwError = ref('')
const pwLoading = ref(false)
const modeError = ref('')
const modeSaving = ref(false)
const debugSaving = ref(false)

const navGroups = [
  {
    title: '运行监控',
    items: [
      { id: 'overview', label: '运行概览', shortLabel: '概览', icon: 'overview' },
      { id: 'monitor', label: '监控诊断', shortLabel: '监控', icon: 'monitor' },
    ],
  },
  {
    title: '网关管理',
    items: [
      { id: 'keys', label: '密钥与模型', shortLabel: '密钥', icon: 'keys' },
      { id: 'connect', label: '协议接入', shortLabel: '接入', icon: 'connect' },
      { id: 'settings', label: '服务配置', shortLabel: '配置', icon: 'settings' },
    ],
  },
]

const flatNav = navGroups.flatMap((g) => g.items)

const monitorSubTabs = [
  { id: 'requests', label: '请求追踪' },
  { id: 'logs', label: '系统日志' },
  { id: 'debug', label: '调试抓包' },
]

const isUnlocked = computed(() => dashboardStore.isUnlocked)
const isDarkMode = computed(() => dashboardStore.isDarkMode)
const enableVertex = computed(() => dashboardStore.config.enableVertex)
const debugMode = computed(() => Boolean(dashboardStore.config.debugMode || dashboardStore.debugCapture.enabled))
const lastError = computed(() => dashboardStore.lastError)
const isRefreshing = computed(() => dashboardStore.isRefreshing)
const activeRequestsCount = computed(() => Number(dashboardStore.monitor.active_count || 0))
const totalRequestsCount = computed(() => (dashboardStore.monitor.requests || []).length)
const currentNav = computed(() => flatNav.find((n) => n.id === activeView.value) || flatNav[0])

const successRateText = computed(() => {
  const counts = dashboardStore.monitor.counts || {}
  const ok = Number(counts['成功'] || 0)
  const fail = Number(counts['失败'] || 0)
  const abort = Number(counts['中断'] || 0)
  const finished = ok + fail + abort
  if (!finished) return null
  return `${((ok / finished) * 100).toFixed(1)}%`
})

// ---------- 部署信息（分支 / 提交 / 上游比对） ----------
const deploy = computed(() => dashboardStore.deploy)
const deployBranchLabel = computed(() => {
  const branch = deploy.value.branch
  if (!branch) return '检查分支'
  return deploy.value.commitShort ? `${branch} · ${deploy.value.commitShort}` : branch
})
const deployStatusText = computed(() => {
  if (deploy.value.loading) return '检查中…'
  if (deploy.value.error) return '无法检查'
  const upstream = deploy.value.upstream
  if (!upstream) return ''
  if (upstream.status === 'identical') return '已是最新'
  if (upstream.status === 'behind') return `落后 ${upstream.behind_by} 个提交`
  if (upstream.status === 'ahead') return `领先 ${upstream.ahead_by} 个提交`
  if (upstream.status === 'diverged') return '与上游不一致'
  return upstream.error ? '无法比对' : ''
})
const deployTone = computed(() => {
  const status = deploy.value.upstream?.status
  if (deploy.value.loading) return 'muted'
  if (deploy.value.error) return 'warn'
  if (status === 'identical') return 'ok'
  if (status === 'behind' || status === 'diverged') return 'warn'
  return 'muted'
})
const deployTitle = computed(() => {
  const upstream = deploy.value.upstream
  const lines = []
  if (deploy.value.repo) lines.push(`仓库：${deploy.value.repo}`)
  if (deploy.value.branch) lines.push(`分支：${deploy.value.branch}`)
  if (deploy.value.commitShort) lines.push(`本地提交：${deploy.value.commitShort}`)
  if (upstream?.commit_short) lines.push(`上游提交：${upstream.commit_short}`)
  if (upstream?.message) lines.push(`上游最新：${upstream.message}`)
  if (upstream?.error) lines.push(upstream.error)
  if (deploy.value.error) lines.push(deploy.value.error)
  lines.push('点击检查是否最新')
  return lines.join('\n')
})

function checkDeploy() {
  dashboardStore.loadDeployInfo(true)
}

function applyHash(rawHash = window.location.hash) {
  const cleaned = String(rawHash || '').replace(/^#\/?/, '').trim()
  if (!cleaned) return
  const [segment, sub] = cleaned.split('/')
  const legacyMap = {
    overview: 'overview',
    activity: 'monitor',
    monitor: 'monitor',
    keys: 'keys',
    connections: 'connect',
    connect: 'connect',
    configuration: 'settings',
    settings: 'settings',
  }
  const target = legacyMap[segment]
  if (target) activeView.value = target
  if (target === 'monitor' && ['requests', 'logs', 'debug'].includes(sub)) {
    monitorTab.value = sub
  }
}

function syncHash(view, sub = null) {
  const nextHash = view === 'monitor' && sub && sub !== 'requests' ? `#${view}/${sub}` : `#${view}`
  if (window.location.hash !== nextHash) {
    try {
      window.history.replaceState(null, '', nextHash)
    } catch {
      window.location.hash = nextHash
    }
  }
}

function goTo(view, sub = null) {
  activeView.value = view
  if (view === 'monitor' && sub) {
    monitorTab.value = sub
  }
  mobileNavOpen.value = false
  syncHash(view, view === 'monitor' ? monitorTab.value : null)
  window.scrollTo?.({ top: 0, behavior: 'auto' })
}

function selectMonitorTab(tabId) {
  monitorTab.value = tabId
  syncHash('monitor', tabId)
}

function onHashChange() {
  applyHash(window.location.hash)
}

onMounted(async () => {
  applyHash(window.location.hash)
  window.addEventListener('hashchange', onHashChange)
  if (dashboardStore.hasSavedSession) {
    restoringSession.value = true
    try {
      await dashboardStore.fetchDashboardData()
    } finally {
      restoringSession.value = false
    }
  }
  document.addEventListener('visibilitychange', handleVisibilityChange)
})

onUnmounted(() => {
  stopPolling()
  window.removeEventListener('hashchange', onHashChange)
  document.removeEventListener('visibilitychange', handleVisibilityChange)
})

function handleVisibilityChange() {
  if (document.hidden) {
    stopPolling()
  } else if (isUnlocked.value) {
    startPolling()
  }
}

watch(isUnlocked, (unlocked) => {
  if (!unlocked) stopPolling()
  else startPolling()
})

function startPolling() {
  if (refreshTimer.value || document.hidden || !isUnlocked.value) return
  refreshTimer.value = setInterval(() => {
    summaryTicks += 1
    dashboardStore.fetchDashboardData(summaryTicks % 6 !== 0)
  }, 5000)
  dashboardStore.fetchDashboardData()
  liveTimer = setInterval(() => dashboardStore.fetchLiveData(), 2000)
  dashboardStore.fetchLiveData()
  // 部署信息只在首次进入时拉一次（服务端有 60 秒缓存，不必跟随 5 秒轮询）。
  if (!dashboardStore.deploy.branch) dashboardStore.loadDeployInfo()
}

function stopPolling() {
  clearInterval(liveTimer)
  liveTimer = null
  dashboardStore.stopLiveData()
  if (refreshTimer.value) {
    clearInterval(refreshTimer.value)
    refreshTimer.value = null
  }
}

async function unlock() {
  if (!pw.value) {
    pwError.value = '请输入密码'
    return
  }
  pwLoading.value = true
  pwError.value = ''
  try {
    await dashboardStore.login(pw.value, { remember: rememberBrowser.value })
    pw.value = ''
    showPw.value = false
    startPolling()
  } catch (e) {
    pwError.value = e.message || '密码验证失败'
  } finally {
    pwLoading.value = false
  }
}

function lock() {
  stopPolling()
  dashboardStore.logout()
  mobileNavOpen.value = false
  pw.value = ''
  showPw.value = false
}

function handleRefresh() {
  dashboardStore.fetchDashboardData()
  dashboardStore.fetchLiveData()
}

function toggleDarkMode() {
  dashboardStore.toggleDarkMode()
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

function formatTime(t) {
  if (!t) return ''
  try {
    return new Date(t).toLocaleTimeString('zh-CN', { hour12: false })
  } catch {
    return t
  }
}
</script>

<template>
  <!-- ==================== Editorial Split Login View ==================== -->
  <div v-if="!isUnlocked" class="lock-shell">
    <div class="lock-atmosphere" aria-hidden="true" />

    <header class="lock-topbar">
      <div class="brand-lockup">
        <span class="brand-mark">
          <AppIcon name="terminal" :size="15" />
        </span>
        <span class="brand-name">Hajimi</span>
        <span class="brand-sep">/</span>
        <span class="brand-sub">网关控制台</span>
      </div>
      <button
        type="button"
        class="btn btn--secondary btn--sm"
        :aria-label="isDarkMode ? '切换浅色模式' : '切换深色模式'"
        :title="isDarkMode ? '切换浅色模式' : '切换深色模式'"
        @click="toggleDarkMode"
      >
        <AppIcon :name="isDarkMode ? 'sun' : 'moon'" :size="14" />
        <span class="hidden-sm">{{ isDarkMode ? '暖白纸感' : '暖炭夜色' }}</span>
      </button>
    </header>

    <main class="lock-stage">
      <div class="lock-folio">
        <!-- Left Gallery Art Showcase -->
        <section class="lock-showcase" aria-hidden="true">
          <img :src="loginArtUrl" alt="" class="lock-showcase__img">
          <div class="lock-showcase__veil" />

          <div class="lock-showcase__top">
            <span class="showcase-tag mono">HAJIMI GATEWAY · STUDIO</span>
          </div>

          <div class="lock-showcase__caption">
            <p class="showcase-eyebrow mono">UNIFIED AI ROUTER</p>
            <h2 class="showcase-heading">多协议统一路由工作台</h2>
            <p class="showcase-desc">
              一套清晰优雅的暖纸工作空间，实时掌控上游流式链路、密钥配额与多端模型映射。
            </p>
            <div class="showcase-protocols">
              <span>OpenAI Chat</span>
              <span>Responses</span>
              <span>Claude</span>
              <span>Gemini</span>
            </div>
          </div>
        </section>

        <!-- Right Tactile Unlock Folio -->
        <section class="lock-pane">
          <div class="lock-pane__accent-line" aria-hidden="true" />

          <div class="lock-pane__head">
            <div class="lock-crest">
              <AppIcon name="lock" :size="19" />
            </div>
            <p class="lock-eyebrow mono">CONTROL ROOM ACCESS</p>
            <h1 class="lock-title">欢迎回到控制台</h1>
            <p class="lock-subtitle">
              {{ restoringSession ? '正在恢复此浏览器的登录状态…' : '输入管理密码以解锁服务监控、日志追踪与全局配置。' }}
            </p>
          </div>

          <form class="lock-form" @submit.prevent="unlock">
            <div class="field">
              <label class="field__label" for="lock-pw">管理密码</label>
              <div class="pw-box">
                <AppIcon name="keys" :size="15" class="pw-box__prefix" />
                <input
                  id="lock-pw"
                  v-model="pw"
                  :type="showPw ? 'text' : 'password'"
                  class="input pw-box__input"
                  placeholder="请输入管理密码"
                  autofocus
                  autocomplete="current-password"
                  :disabled="restoringSession"
                >
                <button
                  type="button"
                  class="pw-box__toggle"
                  :aria-label="showPw ? '隐藏密码' : '显示密码'"
                  :title="showPw ? '隐藏密码' : '显示密码'"
                  tabindex="-1"
                  @click="showPw = !showPw"
                >
                  <AppIcon :name="showPw ? 'eye-off' : 'eye'" :size="15" />
                </button>
              </div>
              <div v-if="pwError" role="alert" class="field__hint text-danger">
                {{ pwError }}
              </div>
            </div>

            <label class="remember-card" for="remember-browser">
              <input
                id="remember-browser"
                v-model="rememberBrowser"
                type="checkbox"
                :disabled="pwLoading || restoringSession"
              >
              <div class="remember-card__text">
                <strong>在此浏览器保持登录</strong>
                <span>关闭浏览器后自动恢复会话，无需反复输入密码</span>
              </div>
            </label>

            <button type="submit" class="btn btn--primary btn--lg lock-submit" :disabled="pwLoading || restoringSession">
              <span>{{ restoringSession ? '恢复会话中…' : pwLoading ? '验证中…' : '解锁进入工作台' }}</span>
              <AppIcon v-if="!pwLoading && !restoringSession" name="arrow-right" :size="15" />
            </button>
          </form>

          <div class="lock-colophon">
            <AppIcon name="shield" :size="13" />
            <span>HttpOnly 签名会话保护 · 本地绝不存储明文密码</span>
          </div>
        </section>
      </div>
    </main>

    <ToastHost />
  </div>

  <!-- ==================== Unlocked Workspace Shell ==================== -->
  <div v-else class="workspace-shell">
    <div v-if="mobileNavOpen" class="sidebar-backdrop" @click="mobileNavOpen = false" />

    <!-- Left Warm-Linen Editorial Sidebar -->
    <aside class="sidebar" :class="{ 'sidebar--open': mobileNavOpen }">
      <div class="sidebar__brand">
        <div class="brand-lockup">
          <span class="brand-mark">
            <AppIcon name="terminal" :size="15" />
          </span>
          <div class="brand-stack">
            <span class="brand-name">Hajimi</span>
            <span class="brand-caption">网关控制台</span>
          </div>
        </div>
        <button
          type="button"
          class="btn btn--ghost btn--sm btn--icon sidebar__close"
          aria-label="关闭导航菜单"
          @click="mobileNavOpen = false"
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
              @click="goTo(item.id)"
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
              <span
                v-else-if="item.id === 'keys'"
                class="nav-badge tabular"
              >
                {{ enableVertex ? 'Vertex' : dashboardStore.status.keyCount }}
              </span>
            </button>
          </div>
        </div>
      </nav>

      <div class="sidebar__spacer" />

      <!-- Authoritative Gateway Pulse Card -->
      <div class="sidebar-status">
        <div class="sidebar-status__row">
          <span class="status-ring" :class="lastError ? 'status-ring--warn' : 'status-ring--ok'">
            <span class="status-dot" />
          </span>
          <span class="sidebar-status__state">{{ lastError ? '连接异常' : '服务在线' }}</span>
          <span class="sidebar-status__backend mono">{{ enableVertex ? 'Vertex AI' : 'AI Studio' }}</span>
        </div>
        <div class="sidebar-status__meta">
          <span>{{ dashboardStore.lastUpdated ? `同步于 ${formatTime(dashboardStore.lastUpdated)}` : '等待首次同步' }}</span>
        </div>
        <div class="sidebar-status__deploy">
          <button
            type="button"
            class="sidebar-status__branch"
            :title="deployTitle"
            :disabled="deploy.loading"
            @click="checkDeploy"
          >
            <AppIcon name="git-branch" :size="11" />
            <span class="mono">{{ deployBranchLabel }}</span>
          </button>
          <span
            v-if="deployStatusText"
            class="sidebar-status__deploy-state"
            :class="`sidebar-status__deploy-state--${deployTone}`"
          >{{ deployStatusText }}</span>
        </div>
      </div>
    </aside>

    <!-- Right Content Area -->
    <div class="workspace-main">
      <!-- Top Minimal Utility Bar -->
      <header class="topbar">
        <div class="topbar__left">
          <button
            type="button"
            class="btn btn--ghost btn--sm btn--icon topbar__menu"
            aria-label="打开导航菜单"
            @click="mobileNavOpen = true"
          >
            <AppIcon name="menu" :size="17" />
          </button>
          <div class="topbar-crumb">
            <span class="topbar-crumb__root">工作台</span>
            <span class="topbar-crumb__sep">/</span>
            <span class="topbar-crumb__current">{{ currentNav.label }}</span>
          </div>
        </div>

        <div class="topbar__actions">
          <button
            type="button"
            class="btn btn--secondary btn--sm topbar-toggle"
            :class="{ 'topbar-toggle--warn': debugMode }"
            :disabled="debugSaving"
            :title="debugMode ? '关闭调试抓包模式' : '开启调试抓包模式（完整抓取上游请求与模型回复，仅下载查看）'"
            @click="toggleDebugMode"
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
            @click="toggleVertex"
          >
            <span>Vertex</span>
            <span class="topbar-toggle__state">{{ enableVertex ? '开' : '关' }}</span>
          </button>

          <button
            type="button"
            class="btn btn--ghost btn--sm btn--icon"
            :aria-label="isDarkMode ? '切换浅色模式' : '切换深色模式'"
            :title="isDarkMode ? '切换浅色模式' : '切换深色模式'"
            @click="toggleDarkMode"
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
            @click="handleRefresh"
          >
            <AppIcon name="refresh" :size="15" class="refresh-icon" />
          </button>

          <button
            type="button"
            class="btn btn--ghost btn--sm"
            title="锁定并清除此浏览器登录状态"
            @click="lock"
          >
            锁定
          </button>
        </div>
      </header>

      <!-- Focused View Canvas -->
      <main class="canvas">
        <div class="canvas__inner">
          <div v-if="modeError" role="alert" class="banner banner--warning mb-4">
            <span>{{ modeError }}</span>
          </div>
          <div v-if="lastError" role="alert" class="banner banner--warning mb-4">
            <span>数据暂时无法更新：{{ lastError }}。当前显示上次成功同步的结果。</span>
            <button type="button" class="btn btn--secondary btn--xs" @click="handleRefresh">重试</button>
          </div>

          <!-- ========== View 1: Overview ========== -->
          <div v-if="activeView === 'overview'" class="view-stack">
            <header class="masthead">
              <!-- Subtle Architectural Sun-Arc Filigree echoing Login Art -->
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
            <span>{{ dashboardStore.lastUpdated ? `最后同步 ${formatTime(dashboardStore.lastUpdated)}` : '等待数据同步' }}</span>
          </footer>
        </div>
      </main>
    </div>

    <!-- Docked Mobile Bottom Tab Bar (<= 768px) -->
    <nav class="mobile-tabbar" aria-label="移动端底部导航">
      <button
        v-for="item in flatNav"
        :key="`mob-${item.id}`"
        type="button"
        class="mobile-tabbar__item"
        :class="{ 'mobile-tabbar__item--active': activeView === item.id }"
        :aria-current="activeView === item.id ? 'page' : undefined"
        @click="goTo(item.id)"
      >
        <span class="mobile-tabbar__icon-wrap">
          <AppIcon :name="item.icon" :size="17" />
          <span
            v-if="item.id === 'monitor' && activeRequestsCount > 0"
            class="mobile-tabbar__dot mobile-tabbar__dot--accent"
          />
          <span
            v-else-if="item.id === 'monitor' && debugMode"
            class="mobile-tabbar__dot mobile-tabbar__dot--warn"
          />
        </span>
        <span class="mobile-tabbar__label">{{ item.shortLabel }}</span>
      </button>
    </nav>

    <ToastHost />
  </div>
</template>

<style scoped>
/* ==================== Editorial Split Login Screen ==================== */
.lock-shell {
  position: relative;
  min-height: 100vh;
  min-height: 100dvh;
  display: flex;
  flex-direction: column;
  background: var(--bg);
  overflow-x: hidden;
}

.lock-atmosphere {
  position: fixed;
  inset: 0;
  pointer-events: none;
  z-index: 0;
  background:
    radial-gradient(ellipse 65% 55% at 12% 8%, color-mix(in srgb, var(--accent) 10%, transparent), transparent 65%),
    radial-gradient(ellipse 55% 50% at 88% 92%, color-mix(in srgb, var(--warning) 9%, transparent), transparent 62%);
}

.lock-topbar {
  position: relative;
  z-index: 2;
  height: 60px;
  padding: 0 28px;
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.lock-stage {
  position: relative;
  z-index: 2;
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px 24px 44px;
}

.lock-folio {
  width: 100%;
  max-width: 920px;
  min-height: 556px;
  display: grid;
  grid-template-columns: 1.08fr 1fr;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: 22px;
  box-shadow: var(--shadow-xl);
  overflow: hidden;
}

/* Left Artwork Showcase */
.lock-showcase {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  padding: 24px;
  background: #EBE3D6;
  overflow: hidden;
}

.lock-showcase__img {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  object-position: center 42%;
  filter: var(--showcase-img-filter);
  transition: filter var(--dur-base) var(--ease-out);
}

.lock-showcase__veil {
  position: absolute;
  inset: 0;
  background: linear-gradient(
    180deg,
    rgba(28, 22, 17, 0.08) 0%,
    rgba(28, 22, 17, 0.02) 40%,
    rgba(28, 22, 17, 0.34) 100%
  );
  pointer-events: none;
}

.lock-showcase__top {
  position: relative;
  z-index: 2;
  display: flex;
}

.showcase-tag {
  display: inline-flex;
  align-items: center;
  padding: 5px 11px;
  border-radius: var(--r-full);
  background: var(--showcase-tag-bg);
  backdrop-filter: blur(10px);
  border: 1px solid var(--showcase-tag-border);
  color: var(--showcase-tag-text);
  font-size: 10px;
  font-weight: var(--fw-semibold);
  letter-spacing: 0.12em;
}

.lock-showcase__caption {
  position: relative;
  z-index: 2;
  padding: 20px 22px;
  border-radius: 16px;
  background: var(--showcase-caption-bg);
  backdrop-filter: blur(16px);
  border: 1px solid var(--showcase-caption-border);
  box-shadow: 0 12px 28px -8px rgba(38, 28, 19, 0.22);
}

.showcase-eyebrow {
  font-size: 10px;
  letter-spacing: 0.16em;
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
}

.showcase-heading {
  margin-top: 6px;
  font-family: var(--font-serif);
  font-size: 22px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.015em;
  line-height: 1.3;
}

.showcase-desc {
  margin-top: 6px;
  font-size: var(--fs-xs);
  line-height: 1.6;
  color: var(--text-muted);
}

.showcase-protocols {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 14px;
}

.showcase-protocols span {
  padding: 3px 9px;
  border-radius: var(--r-full);
  background: color-mix(in srgb, var(--bg-elevated) 85%, transparent);
  border: 1px solid var(--border);
  font-family: var(--font-mono);
  font-size: 10px;
  color: var(--text);
}

/* Right Auth Form Folio */
.lock-pane {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: center;
  padding: 46px 44px 38px;
  background: linear-gradient(180deg, var(--bg-elevated) 0%, color-mix(in srgb, var(--bg-subtle) 35%, var(--bg-elevated)) 100%);
}

.lock-pane__accent-line {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  height: 3px;
  background: linear-gradient(90deg, var(--accent) 0%, color-mix(in srgb, var(--accent) 25%, transparent) 100%);
}

.lock-pane__head {
  margin-bottom: 26px;
}

.lock-crest {
  width: 44px;
  height: 44px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 12px;
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
  color: var(--accent-strong);
  box-shadow: var(--shadow-xs);
  margin-bottom: 18px;
}

.lock-eyebrow {
  font-size: 10px;
  letter-spacing: 0.16em;
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
}

.lock-title {
  margin-top: 6px;
  font-family: var(--font-serif);
  font-size: 27px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.02em;
  line-height: 1.25;
}

.lock-subtitle {
  margin-top: 8px;
  font-size: var(--fs-sm);
  color: var(--text-muted);
  line-height: 1.6;
}

.lock-form {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.pw-box {
  position: relative;
  display: flex;
  align-items: center;
}

.pw-box__prefix {
  position: absolute;
  left: 12px;
  color: var(--text-subtle);
  pointer-events: none;
}

.pw-box__input {
  height: 42px;
  padding-left: 36px;
  padding-right: 38px;
  background: var(--bg-elevated);
}

.pw-box__toggle {
  position: absolute;
  right: 6px;
  width: 30px;
  height: 30px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: var(--r-md);
  color: var(--text-muted);
  transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
}

.pw-box__toggle:hover {
  background: var(--bg-subtle);
  color: var(--text-strong);
}

.remember-card {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 11px 13px;
  border-radius: var(--r-lg);
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  cursor: pointer;
  user-select: none;
  transition: border-color var(--dur-fast) var(--ease-out), background var(--dur-fast) var(--ease-out);
}

.remember-card:hover {
  border-color: var(--border);
  background: var(--bg-subtle);
}

.remember-card input[type='checkbox'] {
  margin-top: 2px;
  width: 15px;
  height: 15px;
  accent-color: var(--accent);
  cursor: pointer;
  flex-shrink: 0;
}

.remember-card__text {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.remember-card__text strong {
  font-size: var(--fs-xs);
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.remember-card__text span {
  font-size: 11px;
  color: var(--text-muted);
  line-height: 1.4;
}

.lock-submit {
  width: 100%;
  margin-top: 4px;
  font-weight: var(--fw-semibold);
}

.lock-colophon {
  margin-top: 26px;
  padding-top: 16px;
  border-top: 1px solid var(--border-subtle);
  display: flex;
  align-items: center;
  gap: 7px;
  font-size: 11px;
  color: var(--text-subtle);
}

@media (max-width: 840px) {
  .lock-folio {
    max-width: 460px;
    min-height: auto;
    grid-template-columns: 1fr;
  }
  .lock-showcase {
    min-height: 185px;
    padding: 16px;
  }
  .showcase-desc,
  .showcase-protocols {
    display: none;
  }
  .lock-showcase__caption {
    padding: 13px 15px;
  }
  .showcase-heading {
    font-size: 17px;
  }
  .lock-pane {
    padding: 28px 24px 26px;
  }
  .lock-title {
    font-size: 23px;
  }
}

/* ==================== Brand Lockup ==================== */
.brand-lockup {
  display: flex;
  align-items: center;
  gap: 10px;
}

.brand-mark {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: 9px;
  background: var(--grad-accent);
  color: var(--accent-contrast);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.25), var(--shadow-xs);
  flex-shrink: 0;
}

.brand-stack {
  display: flex;
  flex-direction: column;
  line-height: 1.15;
}

.brand-name {
  font-family: var(--font-serif);
  font-size: 17px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.015em;
}

.brand-caption {
  font-size: 11px;
  color: var(--text-muted);
  margin-top: 1px;
}

.brand-sep {
  color: var(--border-strong);
}

.brand-sub {
  font-size: var(--fs-sm);
  color: var(--text-muted);
}

/* ==================== App Shell Layout ==================== */
.workspace-shell {
  min-height: 100vh;
  min-height: 100dvh;
  display: flex;
  background: var(--bg);
}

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

/* ==================== Topbar & Main Canvas ==================== */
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
  color: #FFFFFF;
}

.btn--spinning .refresh-icon {
  animation: spin 0.9s linear infinite;
}

@keyframes spin {
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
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
}

/* Editorial Hero Masthead on Overview */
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

/* Page Header on Sub-Views */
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

/* ==================== Docked Mobile Bottom Tab Bar ==================== */
.mobile-tabbar {
  display: none;
}

/* ==================== Responsive Tablet & Mobile ==================== */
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

  .sidebar__close,
  .topbar__menu {
    display: inline-flex;
  }

  .topbar {
    padding: 0 16px;
  }

  .canvas {
    padding: 20px 16px calc(36px + env(safe-area-inset-bottom, 0px));
  }
}

@media (max-width: 768px) {
  .mobile-tabbar {
    position: fixed;
    left: 0;
    right: 0;
    bottom: 0;
    z-index: 55;
    display: grid;
    grid-template-columns: repeat(5, minmax(0, 1fr));
    padding: 6px 8px calc(7px + env(safe-area-inset-bottom, 0px));
    background: color-mix(in srgb, var(--bg-elevated) 92%, transparent);
    backdrop-filter: saturate(150%) blur(16px);
    -webkit-backdrop-filter: saturate(150%) blur(16px);
    border-top: 1px solid var(--border);
    box-shadow: 0 -8px 24px -12px rgba(28, 22, 16, 0.14);
  }

  .mobile-tabbar__item {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 2px;
    padding: 3px 2px;
    border-radius: var(--r-md);
    color: var(--text-muted);
    transition: color var(--dur-fast) var(--ease-out);
    -webkit-tap-highlight-color: transparent;
  }

  .mobile-tabbar__icon-wrap {
    position: relative;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 44px;
    height: 28px;
    border-radius: var(--r-full);
    transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
  }

  .mobile-tabbar__item--active {
    color: var(--accent-strong);
  }

  .mobile-tabbar__item--active .mobile-tabbar__icon-wrap {
    background: var(--accent-subtle);
    color: var(--accent-strong);
  }

  .mobile-tabbar__label {
    font-size: 10px;
    font-weight: var(--fw-medium);
    line-height: 1.2;
  }

  .mobile-tabbar__item--active .mobile-tabbar__label {
    font-weight: var(--fw-semibold);
  }

  .mobile-tabbar__dot {
    position: absolute;
    top: 4px;
    right: 9px;
    width: 6px;
    height: 6px;
    border-radius: 50%;
    box-shadow: 0 0 0 2px var(--bg-elevated);
  }

  .mobile-tabbar__dot--accent {
    background: var(--accent);
  }

  .mobile-tabbar__dot--warn {
    background: var(--warning);
  }

  .canvas {
    padding: 16px 14px calc(86px + env(safe-area-inset-bottom, 0px));
  }
}

@media (max-width: 640px) {
  .lock-topbar {
    padding: 0 16px;
  }
  .lock-stage {
    padding: 10px 16px 32px;
  }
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

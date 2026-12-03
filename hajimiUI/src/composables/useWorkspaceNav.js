import { computed, onMounted, onUnmounted, ref } from 'vue'

export const NAV_GROUPS = [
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

export const FLAT_NAV = NAV_GROUPS.flatMap((g) => g.items)

export const MONITOR_SUB_TABS = [
  { id: 'requests', label: '请求追踪' },
  { id: 'logs', label: '系统日志' },
  { id: 'debug', label: '调试抓包' },
]

const LEGACY_HASH_MAP = {
  overview: 'overview',
  activity: 'monitor',
  monitor: 'monitor',
  keys: 'keys',
  connections: 'connect',
  connect: 'connect',
  configuration: 'settings',
  settings: 'settings',
}

const VALID_MONITOR_TABS = new Set(MONITOR_SUB_TABS.map((t) => t.id))

// Lightweight hash-based workspace navigation replacing vue-router.
export function useWorkspaceNav() {
  const activeView = ref('overview')
  const monitorTab = ref('requests')
  const mobileNavOpen = ref(false)

  const currentNav = computed(
    () => FLAT_NAV.find((n) => n.id === activeView.value) || FLAT_NAV[0]
  )

  function applyHash(rawHash = window.location.hash) {
    const cleaned = String(rawHash || '').replace(/^#\/?/, '').trim()
    if (!cleaned) return
    const [segment, sub] = cleaned.split('/')
    const target = LEGACY_HASH_MAP[segment]
    if (target) activeView.value = target
    if (target === 'monitor' && VALID_MONITOR_TABS.has(sub)) {
      monitorTab.value = sub
    }
  }

  function syncHash(view, sub = null) {
    const nextHash =
      view === 'monitor' && sub && sub !== 'requests' ? `#${view}/${sub}` : `#${view}`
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

  onMounted(() => {
    applyHash(window.location.hash)
    window.addEventListener('hashchange', onHashChange)
  })

  onUnmounted(() => {
    window.removeEventListener('hashchange', onHashChange)
  })

  return {
    activeView,
    monitorTab,
    mobileNavOpen,
    currentNav,
    navGroups: NAV_GROUPS,
    flatNav: FLAT_NAV,
    monitorSubTabs: MONITOR_SUB_TABS,
    goTo,
    selectMonitorTab,
  }
}

import { onMounted, onUnmounted, watch } from 'vue'

// Manages dashboard periodic polling (5s summary / 30s full + 2s live telemetry)
// and pauses automatically when the browser tab is hidden or locked.
export function useDashboardPolling(store, isUnlocked, showingDebug) {
  let refreshTimer = null
  let liveTimer = null
  let debugTimer = null
  let summaryTicks = 0

  function syncDebugPolling() {
    if (refreshTimer && showingDebug.value) {
      if (!debugTimer) {
        store.fetchDebugRecords()
        debugTimer = setInterval(() => store.fetchDebugRecords(), 5000)
      }
    } else if (debugTimer) {
      clearInterval(debugTimer)
      debugTimer = null
      store.stopDebugRecords()
    }
  }

  function stopPolling() {
    if (liveTimer) {
      clearInterval(liveTimer)
      liveTimer = null
    }
    store.stopLiveData()
    if (refreshTimer) {
      clearInterval(refreshTimer)
      refreshTimer = null
    }
    syncDebugPolling()
  }

  function startPolling({ immediateDashboard = true } = {}) {
    if (refreshTimer || document.hidden || !isUnlocked.value) return
    refreshTimer = setInterval(() => {
      summaryTicks += 1
      store.fetchDashboardData(summaryTicks % 6 !== 0)
    }, 5000)
    if (immediateDashboard) {
      store.fetchDashboardData()
    }
    liveTimer = setInterval(() => store.fetchLiveData(), 2000)
    store.fetchLiveData()
    syncDebugPolling()
    // 部署信息仅首次进入时拉一次（服务端自带 60s 缓存，不跟随 5s 轮询）。
    if (!store.deploy.branch) store.loadDeployInfo()
  }

  function handleVisibilityChange() {
    if (document.hidden) {
      stopPolling()
    } else if (isUnlocked.value) {
      startPolling({ immediateDashboard: true })
    }
  }

  watch(isUnlocked, (unlocked) => {
    if (!unlocked) stopPolling()
    // login() / restoreSession() 刚完成一次完整 fetchDashboardData()，避免立即重复打同一接口。
    else startPolling({ immediateDashboard: false })
  })
  watch(showingDebug, syncDebugPolling)

  onMounted(() => {
    document.addEventListener('visibilitychange', handleVisibilityChange)
    if (isUnlocked.value) startPolling({ immediateDashboard: false })
  })

  onUnmounted(() => {
    stopPolling()
    document.removeEventListener('visibilitychange', handleVisibilityChange)
  })

  return { startPolling, stopPolling }
}

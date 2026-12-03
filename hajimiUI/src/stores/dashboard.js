import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { errorMessage } from '@/services/http'
import { defaultConfig, defaultStatus } from './defaults'
import { createUiSlice } from './ui'
import { createDeploySlice } from './deploy'
import { createTelemetrySlice } from './telemetry'
import { createDebugCaptureSlice } from './debugCapture'

const PERSIST_HINT_KEY = 'gw_session_remember'
const TAB_HINT_KEY = 'gw_session_tab'
const FALLBACK_TOKEN_KEY = 'gw_session_token'

export const useDashboardStore = defineStore('dashboard', () => {
  // ---------- 持久登录会话 ----------
  // 优先使用服务端签发的 HttpOnly 签名 Cookie（跨关闭浏览器自动保留，不落明文密码）；
  // 若运行在拦截 Cookie 的第三方 iframe 中，自动回退为限时签名会话令牌。
  // 同时兼容旧版 sessionStorage('gw_pw') 路径与既有单测。
  const sessionPassword = ref(sessionStorage.getItem('gw_pw') || '')
  const fallbackToken = ref(
    localStorage.getItem(FALLBACK_TOKEN_KEY) || sessionStorage.getItem(FALLBACK_TOKEN_KEY) || ''
  )
  const hasCookieHint = ref(
    localStorage.getItem(PERSIST_HINT_KEY) === '1' || sessionStorage.getItem(TAB_HINT_KEY) === '1'
  )
  const isAuthenticated = ref(false)
  let sessionVersion = 0
  let activeFetch = null
  let dataVersion = 0

  const hasSavedSession = computed(() =>
    Boolean(sessionPassword.value || fallbackToken.value || hasCookieHint.value)
  )
  const isUnlocked = computed(() => hasSavedSession.value && isAuthenticated.value)

  // ---------- 核心状态 ----------
  const status = ref(defaultStatus())
  const config = ref(defaultConfig())
  const timeSeriesData = ref({ calls: [], tokens: [] })
  const apiKeyStats = ref([])
  const availableModels = ref([])
  const selectedModel = ref('all')

  const isRefreshing = ref(false)
  const isConfigLoaded = ref(false)
  const lastError = ref('')
  const lastUpdated = ref(null)

  function clearStoredSessionHints() {
    sessionStorage.removeItem('gw_pw')
    sessionStorage.removeItem(TAB_HINT_KEY)
    sessionStorage.removeItem(FALLBACK_TOKEN_KEY)
    localStorage.removeItem(PERSIST_HINT_KEY)
    localStorage.removeItem(FALLBACK_TOKEN_KEY)
  }

  // 凭证优先通过 HttpOnly Cookie 传递，回退路径使用 Authorization Bearer 头；
  // 绝不将凭据拼接到 ?password= 查询串中。
  function authHeaders(extra = {}) {
    const h = { ...extra }
    const credential = sessionPassword.value || fallbackToken.value
    if (credential) {
      h.Authorization = `Bearer ${credential}`
    }
    return h
  }

  function handleUnauthorized() {
    setSessionPassword('')
    lastError.value = 'AUTH_FAILED'
  }

  // ---------- 组合子切片 ----------
  const ui = createUiSlice()
  const deploySlice = createDeploySlice({
    isUnlocked,
    authHeaders,
    handleUnauthorized,
  })

  // debugCapture 与 telemetry 互相引用少量回调，通过闭包延迟绑定避免循环依赖。
  let telemetry
  const debugSlice = createDebugCaptureSlice({
    config,
    sessionPassword,
    hasSavedSession,
    authHeaders,
    handleUnauthorized,
    updateConfig,
    refreshLive: () => telemetry.fetchLiveData(),
  })

  telemetry = createTelemetrySlice({
    isUnlocked,
    sessionPassword,
    getSessionVersion: () => sessionVersion,
    authHeaders,
    handleUnauthorized,
    applyDebugMetadata: debugSlice.applyDebugMetadata,
  })

  function resetStateForSessionChange() {
    sessionVersion += 1
    telemetry.resetTelemetry()
    debugSlice.resetDebugCapture()
    deploySlice.resetDeploy()
    activeFetch?.controller.abort()
    activeFetch = null
    isRefreshing.value = false
    isAuthenticated.value = false
    isConfigLoaded.value = false
    status.value = defaultStatus()
    config.value = defaultConfig()
    selectedModel.value = 'all'
    lastUpdated.value = null
    apiKeyStats.value = []
    availableModels.value = []
    timeSeriesData.value = { calls: [], tokens: [] }
  }

  function setSessionPassword(pw) {
    resetStateForSessionChange()
    clearStoredSessionHints()
    fallbackToken.value = ''
    hasCookieHint.value = false
    sessionPassword.value = pw || ''
    if (pw) {
      sessionStorage.setItem('gw_pw', pw)
    }
  }

  async function login(password, { remember = true } = {}) {
    if (!password) {
      throw new Error('请输入密码')
    }
    resetStateForSessionChange()
    clearStoredSessionHints()
    sessionPassword.value = ''
    fallbackToken.value = ''
    hasCookieHint.value = false
    lastError.value = ''

    const version = sessionVersion
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), 15000)
    let loginData = {}
    try {
      const response = await fetch('/api/auth/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password, remember: Boolean(remember) }),
        signal: controller.signal,
      })
      if (version !== sessionVersion) throw new Error('会话已变更，请重试')
      if (typeof response.json === 'function') {
        loginData = await response.json().catch(() => ({}))
      }
      if (response.status === 401) {
        throw new Error(errorMessage(loginData, '密码验证失败'))
      }
      if (!response.ok) {
        throw new Error(errorMessage(loginData, `HTTP ${response.status}`))
      }
    } catch (err) {
      if (err.name === 'AbortError') throw new Error('请求超时，请重试')
      throw err
    } finally {
      clearTimeout(timer)
    }

    if (version !== sessionVersion) throw new Error('会话已变更，请重试')
    hasCookieHint.value = true
    if (remember) {
      localStorage.setItem(PERSIST_HINT_KEY, '1')
    } else {
      sessionStorage.setItem(TAB_HINT_KEY, '1')
    }

    await fetchDashboardData()

    // 若浏览器（如第三方 iframe）拦截了 Set-Cookie，但后端签发了限时签名令牌，
    // fetchDashboardData 收到 401 会把 sessionVersion 推进 1 并置 AUTH_FAILED；
    // 此时自动回退到 Bearer 签名令牌（仍不保存明文密码）再验证一次。
    let expectedVersion = version
    if (
      lastError.value === 'AUTH_FAILED' &&
      loginData?.session_token &&
      sessionVersion === version + 1
    ) {
      expectedVersion = sessionVersion
      fallbackToken.value = loginData.session_token
      hasCookieHint.value = false
      clearStoredSessionHints()
      if (remember) {
        localStorage.setItem(FALLBACK_TOKEN_KEY, loginData.session_token)
      } else {
        sessionStorage.setItem(FALLBACK_TOKEN_KEY, loginData.session_token)
      }
      await fetchDashboardData()
    }

    if (lastError.value === 'AUTH_FAILED' && sessionVersion === expectedVersion + 1) {
      throw new Error('密码验证失败')
    }
    if (sessionVersion !== expectedVersion) {
      throw new Error('会话已变更，请重试')
    }
    if (lastError.value) {
      const msg = lastError.value
      setSessionPassword('')
      throw new Error(msg)
    }
    return true
  }

  function logout() {
    setSessionPassword('')
    fetch('/api/auth/logout', {
      method: 'POST',
      credentials: 'same-origin',
    }).catch(() => {})
  }

  // ---------- 仪表盘快照拉取 ----------
  async function fetchDashboardData(summary = false) {
    if (!hasSavedSession.value) {
      lastError.value = 'PASSWORD_REQUIRED'
      return
    }
    if (activeFetch) return activeFetch.promise
    isRefreshing.value = true
    lastError.value = ''
    const version = sessionVersion
    const dataRevision = dataVersion
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), 15000)
    const operation = { controller, promise: null }
    activeFetch = operation
    operation.promise = (async () => {
      try {
        const url = summary ? '/api/dashboard-data?summary=true' : '/api/dashboard-data'
        const response = await fetch(url, {
          headers: authHeaders(),
          credentials: 'same-origin',
          signal: controller.signal,
        })
        if (version !== sessionVersion) return
        if (response.status === 401) {
          handleUnauthorized()
          return
        }
        if (!response.ok) {
          throw new Error(`HTTP ${response.status}`)
        }
        const data = await response.json()
        if (version !== sessionVersion || dataRevision !== dataVersion) return
        updateDashboardData(data)
        isAuthenticated.value = true
        lastUpdated.value = new Date()
      } catch (err) {
        if (version !== sessionVersion || dataRevision !== dataVersion) return
        console.error('fetch dashboard-data:', err)
        lastError.value = err.name === 'AbortError' ? '请求超时，请重试' : err.message || 'NETWORK'
      } finally {
        clearTimeout(timer)
        if (activeFetch === operation) {
          activeFetch = null
          isRefreshing.value = false
        }
      }
    })()
    return operation.promise
  }

  function updateDashboardData(data) {
    status.value = {
      keyCount: data.key_count || 0,
      modelCount: data.model_count || 0,
      retryCount: data.retry_count || 0,
      last24hCalls: data.last_24h_calls || 0,
      hourlyCalls: data.hourly_calls || 0,
      minuteCalls: data.minute_calls || 0,
      last24hTokens: data.last_24h_tokens || 0,
      hourlyTokens: data.hourly_tokens || 0,
      minuteTokens: data.minute_tokens || 0,
      enableVertex: data.enable_vertex || false,
      credentialsCount: data.credentials_count || 0,
      cacheEntries: data.cache_entries || 0,
    }

    if (data.enable_vertex != null) config.value.enableVertex = data.enable_vertex
    if (data.debug_mode != null) {
      config.value.debugMode = Boolean(data.debug_mode)
      debugSlice.debugCapture.value.enabled = Boolean(data.debug_mode)
    }
    if (data.debug_max_records != null) {
      const maxRecords = Number(data.debug_max_records || 100)
      config.value.debugMaxRecords = maxRecords
      debugSlice.debugCapture.value.max_records = maxRecords
    }
    if (data.debug_max_total_mb != null) {
      const maxTotalMb = Number(data.debug_max_total_mb || 200)
      config.value.debugMaxTotalMb = maxTotalMb
      debugSlice.debugCapture.value.max_total_mb = maxTotalMb
    }
    if (data.debug_capture_count != null) {
      debugSlice.debugCapture.value.count = Number(data.debug_capture_count || 0)
    }
    if (data.debug_capture_bytes != null) {
      debugSlice.debugCapture.value.total_bytes = Number(data.debug_capture_bytes || 0)
    }
    if (data.calls_time_series) timeSeriesData.value.calls = data.calls_time_series
    if (data.tokens_time_series) timeSeriesData.value.tokens = data.tokens_time_series

    if (data.max_requests_per_minute != null) {
      config.value = {
        ...config.value,
        maxRequestsPerMinute: data.max_requests_per_minute || 0,
        maxRequestsPerDayPerIp: data.max_requests_per_day_per_ip || 0,
        currentTime: data.current_time || '',
        fakeStreaming: data.fake_streaming || false,
        fakeStreamingInterval: data.fake_streaming_interval || 0,
        randomString: data.random_string || false,
        randomStringLength: data.random_string_length || 0,
        searchMode: data.search_mode || false,
        searchPrompt: data.search_prompt || '',
        enableThinking: data.enable_thinking || false,
        maxThinking: data.max_thinking || false,
        maxThinkingModelLevels: data.max_thinking_model_levels || {},
        concurrentRequests: data.concurrent_requests || 0,
        increaseConcurrentOnFailure: data.increase_concurrent_on_failure || 0,
        maxConcurrentRequests: data.max_concurrent_requests || 0,
        enableVertex: data.enable_vertex || false,
        enableVertexExpress: data.enable_vertex_express || false,
        vertexExpressApiKey: data.vertex_express_api_key || false,
        googleCredentialsJson: data.google_credentials_json || false,
        maxRetryNum: data.max_retry_num || 0,
        maxEmptyResponses: data.max_empty_responses || 0,
        pvpMode: data.pvp_mode || false,
        pvpKey: data.pvp_key || '',
        pvpMaxRetries: data.pvp_max_retries || 50,
        responsesDefaultModel: data.responses_default_model || '',
        responsesModelAliases: data.responses_model_aliases || {},
        claudeDefaultModel: data.claude_default_model || '',
        claudeModelAliases: data.claude_model_aliases || {},
        keyRotationStrategy: data.key_rotation_strategy || 'fill',
        debugMode: Boolean(data.debug_mode),
        debugMaxRecords: Number(data.debug_max_records ?? config.value.debugMaxRecords ?? 100),
        debugMaxTotalMb: Number(data.debug_max_total_mb ?? config.value.debugMaxTotalMb ?? 200),
      }
    }

    if (data.api_key_stats) {
      apiKeyStats.value = data.api_key_stats.map((stat) => ({
        ...stat,
        model_stats: Object.entries(stat.model_stats || {}).reduce((acc, [model, d]) => {
          acc[model] = {
            calls: typeof d === 'object' ? d.calls : d,
            tokens: typeof d === 'object' ? d.tokens : 0,
          }
          return acc
        }, {}),
      }))

      if (data.available_models && Array.isArray(data.available_models)) {
        availableModels.value = data.available_models
      } else {
        const models = new Set(['all'])
        data.api_key_stats.forEach((stat) => {
          if (stat.model_stats) {
            Object.keys(stat.model_stats).forEach((m) => models.add(m))
          }
        })
        availableModels.value = Array.from(models)
      }

      if (!availableModels.value.includes(selectedModel.value)) {
        selectedModel.value = 'all'
      }
    }

    if (data.logs && !telemetry.hasLogInstance()) telemetry.logs.value = data.logs
    if (data.monitor && !telemetry.hasActiveLiveOperation()) telemetry.applyMonitor(data.monitor)
    telemetry.statsPeriodStartedAt.value =
      data.stats_period_started_at || telemetry.statsPeriodStartedAt.value
    isConfigLoaded.value = true
  }

  function setSelectedModel(model) {
    selectedModel.value = model
  }

  // ---------- 配置更新 ----------
  function invalidateDashboardFetch() {
    dataVersion += 1
    activeFetch?.controller.abort()
    activeFetch = null
    isRefreshing.value = false
  }

  function captureSession() {
    const version = sessionVersion
    return () => {
      if (version !== sessionVersion) throw new Error('会话已变更，请重新登录')
    }
  }

  async function postConfig(endpoint, payload, password) {
    const version = sessionVersion
    invalidateDashboardFetch()
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), 15000)
    const body = { ...payload }
    const effectivePassword = password || sessionPassword.value
    if (effectivePassword) {
      body.password = effectivePassword
    }
    try {
      const response = await fetch(endpoint, {
        method: 'POST',
        credentials: 'same-origin',
        headers: authHeaders({ 'Content-Type': 'application/json' }),
        signal: controller.signal,
        body: JSON.stringify(body),
      })
      const data = await response.json().catch(() => ({}))
      if (version !== sessionVersion) throw new Error('会话已变更，请重新登录')
      if (!response.ok) throw new Error(errorMessage(data, `HTTP ${response.status}`))
      return data
    } catch (err) {
      if (err.name === 'AbortError') throw new Error('保存超时，请刷新确认服务器状态')
      throw err
    } finally {
      clearTimeout(timer)
      if (version === sessionVersion) invalidateDashboardFetch()
    }
  }

  function updateConfig(key, value, password) {
    const snakeCaseKey = key.replace(/[A-Z]/g, (l) => `_${l.toLowerCase()}`)
    return postConfig('/api/update-config', { key: snakeCaseKey, value }, password)
  }

  return {
    // state
    status,
    monitor: telemetry.monitor,
    liveError: telemetry.liveError,
    logRetention: telemetry.logRetention,
    statsPeriodStartedAt: telemetry.statsPeriodStartedAt,
    debugCapture: debugSlice.debugCapture,
    config,
    deploy: deploySlice.deploy,
    apiKeyStats,
    logs: telemetry.logs,
    timeSeriesData,
    availableModels,
    selectedModel,
    isRefreshing,
    isConfigLoaded,
    isDarkMode: ui.isDarkMode,
    toastMessage: ui.toastMessage,
    hasSavedSession,
    isUnlocked,
    sessionPassword,
    lastError,
    lastUpdated,
    // actions
    setSessionPassword,
    login,
    logout,
    fetchDashboardData,
    fetchLiveData: telemetry.fetchLiveData,
    stopLiveData: telemetry.stopLiveData,
    invalidateDashboardFetch,
    loadDeployInfo: deploySlice.loadDeployInfo,
    setSelectedModel,
    toggleDarkMode: ui.toggleDarkMode,
    notify: ui.notify,
    updateConfig,
    postConfig,
    captureSession,
    authHeaders,
    clearLogs: telemetry.clearLogs,
    fetchDebugRecords: debugSlice.fetchDebugRecords,
    setDebugMode: debugSlice.setDebugMode,
    updateDebugRetention: debugSlice.updateDebugRetention,
    downloadDebugRecord: debugSlice.downloadDebugRecord,
    downloadAllDebugRecords: debugSlice.downloadAllDebugRecords,
    deleteDebugRecord: debugSlice.deleteDebugRecord,
    clearDebugRecords: debugSlice.clearDebugRecords,
  }
})

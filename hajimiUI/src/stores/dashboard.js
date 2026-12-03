import { defineStore } from 'pinia'
import { ref, watch, computed } from 'vue'
import { downloadAuthorizedFile, errorMessage, managementRequest } from '../services/http'

const PERSIST_HINT_KEY = 'gw_session_remember'
const TAB_HINT_KEY = 'gw_session_tab'
const FALLBACK_TOKEN_KEY = 'gw_session_token'

function defaultDebugCaptureState() {
  return {
    enabled: false,
    count: 0,
    total_bytes: 0,
    max_records: 100,
    max_total_mb: 200,
    records: [],
  }
}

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
  let liveController = null
  let liveOperation = null
  let logCursor = 0
  let logInstance = ''
  let runtimeCursor = 0
  const monitor = ref({ requests: [], counts: {}, tokens: {}, time_series: [] })
  const liveError = ref('')
  const logRetention = ref({ capacity: 1000, gap: false, retention_hours: 24 })
  const statsPeriodStartedAt = ref('')
  const debugCapture = ref(defaultDebugCaptureState())

  function clearStoredSessionHints() {
    sessionStorage.removeItem('gw_pw')
    sessionStorage.removeItem(TAB_HINT_KEY)
    sessionStorage.removeItem(FALLBACK_TOKEN_KEY)
    localStorage.removeItem(PERSIST_HINT_KEY)
    localStorage.removeItem(FALLBACK_TOKEN_KEY)
  }

  function applyMonitor(data) {
    if (!data?.instance_id) return
    const changed = monitor.value.instance_id && monitor.value.instance_id !== data.instance_id
    const recent = changed ? [] : monitor.value.requests.filter(r => r.ended_at)
    const incoming = data.requests || []
    const ids = new Set(incoming.map(r => r.request_id))
    monitor.value = { ...data, requests: [...incoming, ...recent.filter(r => !ids.has(r.request_id))]
      .sort((a, b) => Number(Boolean(a.ended_at)) - Number(Boolean(b.ended_at)) || b.received_at.localeCompare(a.received_at))
      .filter((r, index, rows) => !r.ended_at || rows.slice(0, index).filter(v => v.ended_at).length < (data.history_capacity || 300)) }
    runtimeCursor = data.cursor || 0
  }

  function applyDebugMetadata(data) {
    if (!data || !Array.isArray(data.records)) return
    const maxRecords = Number(data.max_records || 100)
    const maxTotalMb = Number(data.max_total_mb || 200)
    debugCapture.value = {
      enabled: Boolean(data.enabled),
      count: Number(data.count || 0),
      total_bytes: Number(data.total_bytes || 0),
      max_records: maxRecords,
      max_total_mb: maxTotalMb,
      records: data.records,
    }
    config.value.debugMode = Boolean(data.enabled)
    config.value.debugMaxRecords = maxRecords
    config.value.debugMaxTotalMb = maxTotalMb
  }

  async function fetchLiveData() {
    if (!isUnlocked.value || liveOperation) return liveOperation
    const version = sessionVersion
    const controller = new AbortController()
    liveController = controller
    const timer = setTimeout(() => controller.abort(), 10000)
    const operation = (async () => {
      try {
        const responses = await Promise.all([
          fetch(`/api/runtime-data?after=${runtimeCursor}`, { headers: authHeaders(), credentials: 'same-origin', signal: controller.signal }),
          fetch(`/api/logs?after=${logCursor}`, { headers: authHeaders(), credentials: 'same-origin', signal: controller.signal }),
          fetch('/api/debug/records', { headers: authHeaders(), credentials: 'same-origin', signal: controller.signal }),
        ])
        if (version !== sessionVersion) return
        if (responses.some(r => r.status === 401)) { setSessionPassword(''); lastError.value = 'AUTH_FAILED'; return }
        if (responses[0].ok === false || responses[1].ok === false) throw new Error('实时数据更新失败')
        const [runtime, feed] = await Promise.all([responses[0].json(), responses[1].json()])
        const debugFeed = responses[2].ok ? await responses[2].json().catch(() => null) : null
        if (version !== sessionVersion) return
        applyMonitor(runtime)
        if (feed.instance_id) {
          const restart = logInstance && logInstance !== feed.instance_id
          // 服务端按保留时长淘汰旧日志后 oldest_timestamp 前移：本地
          // 同步丢弃比它更旧的条目，保持与服务端缓冲一致（不等服务重启）。
          const cutoff = feed.oldest_timestamp || ''
          const existing = restart
            ? []
            : logs.value.filter(l => !cutoff || !l.timestamp || l.timestamp >= cutoff)
          const merged = new Map(existing.map(l => [l.log_id || `${l.timestamp}-${l.message}`, l]))
          for (const entry of feed.logs || []) merged.set(entry.log_id, entry)
          logs.value = [...merged.values()].slice(-(feed.capacity || 1000))
          logRetention.value = {
            ...feed,
            logs: undefined,
            retention_hours: feed.retention_hours ?? logRetention.value.retention_hours,
            gap: logRetention.value.gap || feed.gap || Boolean(restart),
          }
          logCursor = feed.cursor || 0
          logInstance = feed.instance_id
        }
        applyDebugMetadata(debugFeed)
        liveError.value = ''
      } catch (error) {
        if (version === sessionVersion && liveController === controller && !controller.signal.aborted) liveError.value = error.message
        else if (version === sessionVersion && liveController === controller) liveError.value = '实时数据请求超时'
      } finally {
        clearTimeout(timer)
        if (liveController === controller) { liveController = null; liveOperation = null }
      }
    })()
    liveOperation = operation
    return operation
  }

  function stopLiveData() {
    liveController?.abort()
    liveController = null
    liveOperation = null
  }

  function resetStateForSessionChange() {
    sessionVersion += 1
    stopLiveData()
    monitor.value = { requests: [], counts: {}, tokens: {}, time_series: [] }
    liveError.value = ''
    logCursor = 0
    runtimeCursor = 0
    logInstance = ''
    logRetention.value = { capacity: 1000, gap: false, retention_hours: 24 }
    debugCapture.value = defaultDebugCaptureState()
    activeFetch?.controller.abort()
    activeFetch = null
    isRefreshing.value = false
    isAuthenticated.value = false
    isConfigLoaded.value = false
    status.value = structuredClone(defaultStatus)
    config.value = structuredClone(defaultConfig)
    selectedModel.value = 'all'
    lastUpdated.value = null
    logs.value = []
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

  const hasSavedSession = computed(() =>
    Boolean(sessionPassword.value || fallbackToken.value || hasCookieHint.value)
  )
  const isUnlocked = computed(() => hasSavedSession.value && isAuthenticated.value)

  // ---------- Stats ----------
  const status = ref({
    keyCount: 0,
    modelCount: 0,
    retryCount: 0,
    last24hCalls: 0,
    hourlyCalls: 0,
    minuteCalls: 0,
    last24hTokens: 0,
    hourlyTokens: 0,
    minuteTokens: 0,
    enableVertex: false,
  })

  const timeSeriesData = ref({
    calls: [],
    tokens: [],
  })

  // 部署信息：当前分支 / 提交，以及与 GitHub 上游的比对结果。
  // 面板不再显示 version.txt 的语义版本号，改看"跑的是哪个分支、是不是最新"。
  const deploy = ref({
    repo: '',
    branch: '',
    commit: '',
    commitShort: '',
    commitTime: '',
    source: '',
    githubTokenSet: false,
    githubTokenHint: '',
    githubTokenSource: '',
    upstream: null,
    loading: false,
    error: '',
  })

  const config = ref({
    maxRequestsPerMinute: 0,
    maxRequestsPerDayPerIp: 0,
    currentTime: '',
    fakeStreaming: false,
    fakeStreamingInterval: 0,
    randomString: false,
    randomStringLength: 0,
    searchMode: false,
    searchPrompt: '',
    enableThinking: true,
    maxThinking: true,
    maxThinkingModelLevels: {},
    concurrentRequests: 0,
    increaseConcurrentOnFailure: 0,
    maxConcurrentRequests: 0,
    maxRetryNum: 0,
    maxEmptyResponses: 0,
    pvpMode: false,
    pvpKey: '',
    pvpMaxRetries: 50,
    responsesDefaultModel: '',
    responsesModelAliases: {},
    claudeDefaultModel: '',
    claudeModelAliases: {},
    enableVertex: false,
    enableVertexExpress: false,
    vertexExpressApiKey: false,
    googleCredentialsJson: false,
    keyRotationStrategy: 'fill',
    debugMode: false,
    debugMaxRecords: 100,
    debugMaxTotalMb: 200,
  })

  const defaultStatus = JSON.parse(JSON.stringify(status.value))
  const defaultConfig = JSON.parse(JSON.stringify(config.value))

  const apiKeyStats = ref([])
  const logs = ref([])
  const availableModels = ref([])
  const selectedModel = ref('all')

  const isRefreshing = ref(false)
  const isConfigLoaded = ref(false)
  const lastError = ref('')
  // 最近一次成功拉取数据的时间（用于头部「最后更新」指示器）
  const lastUpdated = ref(null)

  // ---------- Dark mode ----------
  const isDarkMode = ref(localStorage.getItem('darkMode') === 'true')

  function applyDarkMode(isDark) {
    if (isDark) {
      document.documentElement.classList.add('dark-mode')
      document.documentElement.classList.remove('light-mode')
    } else {
      document.documentElement.classList.remove('dark-mode')
      document.documentElement.classList.add('light-mode')
    }
  }

  watch(isDarkMode, (v) => {
    localStorage.setItem('darkMode', v)
    applyDarkMode(v)
  })
  applyDarkMode(isDarkMode.value)

  // ---------- Auth helper ----------
  // 凭证优先通过 HttpOnly Cookie 传递，回退路径使用 Authorization Bearer 头；
  // 绝不将凭据拼接到 ?password= 查询串中。
  function authHeaders(extra = {}) {
    const h = { ...extra }
    const credential = sessionPassword.value || fallbackToken.value
    if (credential) {
      h['Authorization'] = `Bearer ${credential}`
    }
    return h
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
    if (lastError.value === 'AUTH_FAILED' && loginData?.session_token && sessionVersion === version + 1) {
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

  // ---------- Data fetching ----------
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
    operation.promise = (async () => { try {
      const response = await fetch(summary ? '/api/dashboard-data?summary=true' : '/api/dashboard-data', {
        headers: authHeaders(),
        credentials: 'same-origin',
        signal: controller.signal,
      })
      if (version !== sessionVersion) return
      if (response.status === 401) {
        // Session credential is wrong/expired — drop it so the lock
        // screen reappears.
        setSessionPassword('')
        lastError.value = 'AUTH_FAILED'
        return
      }
      if (!response.ok) {
        throw new Error(`HTTP ${response.status}`)
      }
      const data = await response.json()
      if (version !== sessionVersion) return
      if (dataRevision !== dataVersion) return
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
    } })()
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
      debugCapture.value.enabled = Boolean(data.debug_mode)
    }
    if (data.debug_max_records != null) {
      const maxRecords = Number(data.debug_max_records || 100)
      config.value.debugMaxRecords = maxRecords
      debugCapture.value.max_records = maxRecords
    }
    if (data.debug_max_total_mb != null) {
      const maxTotalMb = Number(data.debug_max_total_mb || 200)
      config.value.debugMaxTotalMb = maxTotalMb
      debugCapture.value.max_total_mb = maxTotalMb
    }
    if (data.debug_capture_count != null) {
      debugCapture.value.count = Number(data.debug_capture_count || 0)
    }
    if (data.debug_capture_bytes != null) {
      debugCapture.value.total_bytes = Number(data.debug_capture_bytes || 0)
    }
    if (data.calls_time_series) timeSeriesData.value.calls = data.calls_time_series
    if (data.tokens_time_series) timeSeriesData.value.tokens = data.tokens_time_series

    if (data.max_requests_per_minute != null) config.value = {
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

    if (data.api_key_stats) {
      apiKeyStats.value = data.api_key_stats.map((stat) => ({
        ...stat,
        model_stats: Object.entries(stat.model_stats || {}).reduce(
          (acc, [model, d]) => {
            acc[model] = {
              calls: typeof d === 'object' ? d.calls : d,
              tokens: typeof d === 'object' ? d.tokens : 0,
            }
            return acc
          },
          {}
        ),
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

    if (data.logs && !logInstance) logs.value = data.logs
    if (data.monitor && !liveOperation) applyMonitor(data.monitor)
    statsPeriodStartedAt.value = data.stats_period_started_at || statsPeriodStartedAt.value
    isConfigLoaded.value = true
  }

  function setSelectedModel(model) {
    selectedModel.value = model
  }

  // ---------- Deploy info (branch / commit / upstream check) ----------
  // force=true 走 ?check=1 绕过服务端 60 秒缓存；服务端另有 10 秒最小间隔，
  // 连点也只会真正访问 GitHub 一次，不会撞未登录 60 次/小时的限流。
  async function loadDeployInfo(force = false) {
    if (!isUnlocked.value) return null
    deploy.value = { ...deploy.value, loading: true, error: '' }
    try {
      const response = await fetch(`/api/deploy-info${force ? '?check=1' : ''}`, {
        headers: authHeaders(),
        credentials: 'same-origin',
      })
      if (response.status === 401) {
        setSessionPassword('')
        lastError.value = 'AUTH_FAILED'
        return null
      }
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const data = await response.json()
      deploy.value = {
        repo: data.repo || '',
        branch: data.branch || '',
        commit: data.commit || '',
        commitShort: data.commit_short || '',
        commitTime: data.commit_time || '',
        source: data.source || '',
        githubTokenSet: Boolean(data.github_token_set),
        githubTokenHint: data.github_token_hint || '',
        githubTokenSource: data.github_token_source || '',
        upstream: data.upstream || null,
        loading: false,
        error: '',
      }
      return deploy.value
    } catch (error) {
      deploy.value = {
        ...deploy.value,
        loading: false,
        error: error.message || '获取部署信息失败',
      }
      return null
    }
  }

  // 手动清空运行日志：后端清空缓冲并轮换 feed 实例 ID，随后拉一次
  // 实时数据让本地列表随 instance_id 变化同步清空（含清空后的审计日志）。
  async function clearLogs() {
    const payload = sessionPassword.value ? { password: sessionPassword.value } : {}
    await managementRequest('/api/clear-logs', payload, { headers: authHeaders() })
    await fetchLiveData()
    return true
  }

  // ---------- Debug capture actions (metadata-only UI; download-only payloads) ----------
  async function fetchDebugRecords() {
    if (!hasSavedSession.value) return null
    const response = await fetch('/api/debug/records', {
      headers: authHeaders(),
      credentials: 'same-origin',
    })
    if (response.status === 401) {
      setSessionPassword('')
      lastError.value = 'AUTH_FAILED'
      return null
    }
    if (!response.ok) {
      const data = await response.json().catch(() => ({}))
      throw new Error(errorMessage(data, `HTTP ${response.status}`))
    }
    const data = await response.json()
    applyDebugMetadata(data)
    return data
  }

  async function setDebugMode(enabled) {
    const next = Boolean(enabled)
    await updateConfig('debugMode', next)
    config.value.debugMode = next
    debugCapture.value.enabled = next
    await fetchDebugRecords().catch(() => {})
    return next
  }

  async function updateDebugRetention({ maxRecords, maxTotalMb } = {}) {
    const updated = {}
    if (maxRecords != null) {
      const nextCount = Number(maxRecords)
      await updateConfig('debugMaxRecords', nextCount)
      config.value.debugMaxRecords = nextCount
      debugCapture.value.max_records = nextCount
      updated.maxRecords = nextCount
    }
    if (maxTotalMb != null) {
      const nextMb = Number(maxTotalMb)
      await updateConfig('debugMaxTotalMb', nextMb)
      config.value.debugMaxTotalMb = nextMb
      debugCapture.value.max_total_mb = nextMb
      updated.maxTotalMb = nextMb
    }
    await fetchDebugRecords().catch(() => {})
    return updated
  }

  async function downloadDebugRecord(requestId, format = 'json') {
    const safeFormat = format === 'txt' ? 'txt' : 'json'
    const url = `/api/debug/records/${encodeURIComponent(requestId)}/download?format=${safeFormat}`
    return downloadAuthorizedFile(url, `debug-${requestId}.${safeFormat}`, { headers: authHeaders() })
  }

  async function downloadAllDebugRecords(format = 'json') {
    const safeFormat = ['json', 'txt', 'both'].includes(format) ? format : 'json'
    const url = `/api/debug/download-all?format=${safeFormat}`
    return downloadAuthorizedFile(url, 'hajimi-debug-captures.zip', { headers: authHeaders() })
  }

  async function deleteDebugRecord(requestId) {
    const payload = {
      request_id: requestId,
      ...(sessionPassword.value ? { password: sessionPassword.value } : {}),
    }
    const res = await managementRequest('/api/debug/delete', payload, { headers: authHeaders() })
    await fetchDebugRecords().catch(() => {})
    return res
  }

  async function clearDebugRecords() {
    const payload = sessionPassword.value ? { password: sessionPassword.value } : {}
    const res = await managementRequest('/api/debug/clear', payload, { headers: authHeaders() })
    debugCapture.value = {
      ...debugCapture.value,
      count: 0,
      total_bytes: 0,
      records: [],
    }
    await fetchLiveData().catch(() => {})
    return res
  }

  function toggleDarkMode() {
    isDarkMode.value = !isDarkMode.value
  }

  // ---------- Global toast ----------
  const toastMessage = ref('')
  let toastTimer = null
  function notify(message, ms = 2200) {
    toastMessage.value = message
    clearTimeout(toastTimer)
    toastTimer = setTimeout(() => {
      toastMessage.value = ''
    }, ms)
  }

  // ---------- Config update ----------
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
    monitor, liveError, logRetention, statsPeriodStartedAt, debugCapture, fetchLiveData, stopLiveData, invalidateDashboardFetch,
    config,
    deploy,
    apiKeyStats,
    logs,
    timeSeriesData,
    availableModels,
    selectedModel,
    isRefreshing,
    isConfigLoaded,
    isDarkMode,
    toastMessage,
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
    loadDeployInfo,
    setSelectedModel,
    toggleDarkMode,
    notify,
    updateConfig,
    postConfig,
    captureSession,
    authHeaders,
    clearLogs,
    fetchDebugRecords,
    setDebugMode,
    updateDebugRetention,
    downloadDebugRecord,
    downloadAllDebugRecords,
    deleteDebugRecord,
    clearDebugRecords,
  }
})

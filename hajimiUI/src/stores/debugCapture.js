import { ref } from 'vue'
import { downloadAuthorizedFile, errorMessage, managementRequest, readOptionalJSON, withTimeoutSignal } from '@/services/http'
import { defaultDebugCaptureState } from './defaults'

// Download-only debug capture metadata & retention settings slice.
export function createDebugCaptureSlice({
  config,
  sessionPassword,
  hasSavedSession,
  authHeaders,
  handleUnauthorized,
  updateConfig,
  getSessionVersion,
}) {
  const debugCapture = ref(defaultDebugCaptureState())
  const debugError = ref('')
  let pending = null

  function resetDebugCapture() {
    stopDebugRecords()
    debugCapture.value = defaultDebugCaptureState()
    debugError.value = ''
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

  function stopDebugRecords() {
    pending?.controller.abort()
    pending = null
  }

  function fetchDebugRecords({ force = false } = {}) {
    if (!hasSavedSession.value) return null
    if (force) stopDebugRecords()
    if (pending) return pending.promise
    const version = getSessionVersion()
    const operation = { controller: new AbortController(), promise: null }
    pending = operation
    const current = () => pending === operation && version === getSessionVersion()
    operation.promise = withTimeoutSignal(
      {
        signal: operation.controller.signal,
        timeout: 10000,
        cancelMsg: '调试记录更新已取消',
        timeoutMsg: '调试记录更新超时',
      },
      async (signal) => {
        const response = await fetch('/api/debug/records', {
          headers: authHeaders(),
          credentials: 'same-origin',
          signal,
        })
        if (!current()) return null
        if (response.status === 401) {
          handleUnauthorized()
          return null
        }
        if (!response.ok) {
          const data = await readOptionalJSON(response)
          throw new Error(errorMessage(data, `HTTP ${response.status}`))
        }
        const data = await response.json()
        if (!current()) return null
        applyDebugMetadata(data)
        debugError.value = ''
        return data
      }
    ).catch((error) => {
      if (current()) debugError.value = error.message || '调试记录更新失败'
      return null
    }).finally(() => {
      if (pending === operation) pending = null
    })
    return operation.promise
  }

  async function setDebugMode(enabled) {
    const next = Boolean(enabled)
    await updateConfig('debugMode', next)
    config.value.debugMode = next
    debugCapture.value.enabled = next
    await fetchDebugRecords({ force: true })
    return next
  }

  async function updateDebugRetention({ maxRecords, maxTotalMb } = {}) {
    const version = getSessionVersion()
    const updated = {}
    if (maxRecords != null) {
      const nextCount = Number(maxRecords)
      await updateConfig('debugMaxRecords', nextCount)
      config.value.debugMaxRecords = nextCount
      debugCapture.value.max_records = nextCount
      updated.maxRecords = nextCount
    }
    if (maxTotalMb != null) {
      if (version !== getSessionVersion()) throw new Error('会话已变更，请重新登录')
      const nextMb = Number(maxTotalMb)
      await updateConfig('debugMaxTotalMb', nextMb)
      config.value.debugMaxTotalMb = nextMb
      debugCapture.value.max_total_mb = nextMb
      updated.maxTotalMb = nextMb
    }
    await fetchDebugRecords({ force: true })
    return updated
  }

  function downloadDebugRecord(requestId, format = 'json') {
    const safeFormat = format === 'txt' ? 'txt' : 'json'
    const url = `/api/debug/records/${encodeURIComponent(requestId)}/download?format=${safeFormat}`
    return downloadAuthorizedFile(url, `debug-${requestId}.${safeFormat}`, {
      headers: authHeaders(),
    })
  }

  function downloadAllDebugRecords(format = 'json') {
    const safeFormat = ['json', 'txt', 'both'].includes(format) ? format : 'json'
    const url = `/api/debug/download-all?format=${safeFormat}`
    return downloadAuthorizedFile(url, 'hajimi-debug-captures.zip', {
      headers: authHeaders(),
    })
  }

  async function deleteDebugRecord(requestId) {
    const version = getSessionVersion()
    const payload = {
      request_id: requestId,
      ...(sessionPassword.value ? { password: sessionPassword.value } : {}),
    }
    const res = await managementRequest('/api/debug/delete', payload, {
      headers: authHeaders(),
    })
    if (version === getSessionVersion()) await fetchDebugRecords({ force: true })
    return res
  }

  async function clearDebugRecords() {
    const version = getSessionVersion()
    const payload = sessionPassword.value ? { password: sessionPassword.value } : {}
    const res = await managementRequest('/api/debug/clear', payload, {
      headers: authHeaders(),
    })
    if (version !== getSessionVersion()) return res
    debugCapture.value = {
      ...debugCapture.value,
      count: 0,
      total_bytes: 0,
      records: [],
    }
    await fetchDebugRecords({ force: true })
    return res
  }

  return {
    debugCapture,
    debugError,
    resetDebugCapture,
    fetchDebugRecords,
    stopDebugRecords,
    setDebugMode,
    updateDebugRetention,
    downloadDebugRecord,
    downloadAllDebugRecords,
    deleteDebugRecord,
    clearDebugRecords,
  }
}

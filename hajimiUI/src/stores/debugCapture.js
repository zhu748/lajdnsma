import { ref } from 'vue'
import { downloadAuthorizedFile, errorMessage, managementRequest } from '@/services/http'
import { defaultDebugCaptureState } from './defaults'

// Download-only debug capture metadata & retention settings slice.
export function createDebugCaptureSlice({
  config,
  sessionPassword,
  hasSavedSession,
  authHeaders,
  handleUnauthorized,
  updateConfig,
  refreshLive,
}) {
  const debugCapture = ref(defaultDebugCaptureState())

  function resetDebugCapture() {
    debugCapture.value = defaultDebugCaptureState()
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

  async function fetchDebugRecords() {
    if (!hasSavedSession.value) return null
    const response = await fetch('/api/debug/records', {
      headers: authHeaders(),
      credentials: 'same-origin',
    })
    if (response.status === 401) {
      handleUnauthorized()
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
    const payload = {
      request_id: requestId,
      ...(sessionPassword.value ? { password: sessionPassword.value } : {}),
    }
    const res = await managementRequest('/api/debug/delete', payload, {
      headers: authHeaders(),
    })
    await fetchDebugRecords().catch(() => {})
    return res
  }

  async function clearDebugRecords() {
    const payload = sessionPassword.value ? { password: sessionPassword.value } : {}
    const res = await managementRequest('/api/debug/clear', payload, {
      headers: authHeaders(),
    })
    debugCapture.value = {
      ...debugCapture.value,
      count: 0,
      total_bytes: 0,
      records: [],
    }
    await refreshLive().catch(() => {})
    return res
  }

  return {
    debugCapture,
    resetDebugCapture,
    applyDebugMetadata,
    fetchDebugRecords,
    setDebugMode,
    updateDebugRetention,
    downloadDebugRecord,
    downloadAllDebugRecords,
    deleteDebugRecord,
    clearDebugRecords,
  }
}

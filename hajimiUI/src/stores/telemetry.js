import { ref } from 'vue'
import { managementRequest } from '@/services/http'
import { defaultLogRetention, defaultMonitor } from './defaults'

// Real-time request monitor + incremental log feed slice.
export function createTelemetrySlice({
  isUnlocked,
  sessionPassword,
  getSessionVersion,
  authHeaders,
  handleUnauthorized,
}) {
  const monitor = ref(defaultMonitor())
  const liveError = ref('')
  const logRetention = ref(defaultLogRetention())
  const statsPeriodStartedAt = ref('')
  const logs = ref([])

  let liveController = null
  let liveOperation = null
  let logCursor = 0
  let logInstance = ''
  let runtimeCursor = 0

  function applyMonitor(data, full = false) {
    if (!data?.instance_id) return
    const changed = monitor.value.instance_id && monitor.value.instance_id !== data.instance_id
    if (!changed && (data.cursor || 0) < runtimeCursor) return
    const replaceHistory = changed || full || data.gap || data.history_reset
    const incoming = data.requests || []
    const previous = monitor.value.requests
    if (!replaceHistory && incoming.length === 0 && previous.every((row) => row.ended_at)) {
      monitor.value = { ...data, requests: previous }
      runtimeCursor = data.cursor || 0
      return
    }
    const recent = replaceHistory ? [] : previous.filter((r) => r.ended_at)
    const ids = new Set(incoming.map((r) => r.request_id))
    const merged = [...incoming, ...recent.filter((r) => !ids.has(r.request_id))].sort(
      (a, b) =>
        Number(Boolean(a.ended_at)) - Number(Boolean(b.ended_at)) ||
        b.received_at.localeCompare(a.received_at)
    )

    // O(N) single-pass history cap (replaces previous O(N^2) slice+filter loop).
    const capacity = data.history_capacity || 300
    let finishedKept = 0
    const bounded = []
    for (const row of merged) {
      if (!row.ended_at) {
        bounded.push(row)
      } else if (finishedKept < capacity) {
        bounded.push(row)
        finishedKept += 1
      }
    }

    monitor.value = { ...data, requests: bounded }
    runtimeCursor = data.cursor || 0
  }

  function applyLogFeed(feed) {
    if (!feed?.instance_id) return
    const restart = logInstance && logInstance !== feed.instance_id
    const incoming = feed.logs || []
    const cursor = feed.cursor || 0
    const previous = logRetention.value
    const sameWindow =
      logInstance === feed.instance_id && !feed.gap && cursor === logCursor &&
      feed.capacity === previous.capacity && feed.oldest_sequence === previous.oldest_sequence &&
      feed.oldest_timestamp === previous.oldest_timestamp
    if (sameWindow && incoming.length === 0) {
      if (feed.retention_hours != null && feed.retention_hours !== previous.retention_hours) {
        logRetention.value = { ...previous, retention_hours: feed.retention_hours }
      }
      return
    }
    const cutoff = feed.oldest_timestamp || ''
    const existing = restart || feed.gap || feed.oldest_timestamp === null
      ? []
      : logs.value.filter((entry) => {
          if (feed.oldest_sequence && Number.isSafeInteger(entry.seq)) {
            return entry.seq >= feed.oldest_sequence
          }
          return !cutoff || !entry.timestamp || entry.timestamp >= cutoff
        })
    const merged = new Map(
      existing.map((entry) => [logEntryKey(entry), entry])
    )
    for (const entry of incoming) {
      merged.set(logEntryKey(entry), entry)
    }
    logs.value = [...merged.values()].slice(-(feed.capacity || 1000))
    logRetention.value = {
      ...feed,
      logs: undefined,
      retention_hours: feed.retention_hours ?? logRetention.value.retention_hours,
      gap: logRetention.value.gap || feed.gap || Boolean(restart),
    }
    logCursor = cursor
    logInstance = feed.instance_id
  }

  function fetchLiveData() {
    if (!isUnlocked.value || liveOperation) return liveOperation
    const version = getSessionVersion()
    const controller = new AbortController()
    liveController = controller
    const timer = setTimeout(() => controller.abort(), 10000)

    const operation = (async () => {
      try {
        const opts = {
          headers: authHeaders(),
          credentials: 'same-origin',
          signal: controller.signal,
        }
        const responses = await Promise.all([
          fetch(feedURL('/api/runtime-data', runtimeCursor, monitor.value.instance_id), opts),
          fetch(feedURL('/api/logs', logCursor, logInstance), opts),
        ])
        if (version !== getSessionVersion() || liveController !== controller) return
        if (responses.some((r) => r.status === 401)) {
          handleUnauthorized()
          return
        }
        if (responses[0].ok === false || responses[1].ok === false) {
          throw new Error('实时数据更新失败')
        }
        const [runtime, feed] = await Promise.all([responses[0].json(), responses[1].json()])
        if (version !== getSessionVersion() || liveController !== controller) return

        applyMonitor(runtime)
        applyLogFeed(feed)
        liveError.value = ''
      } catch (error) {
        if (version === getSessionVersion() && liveController === controller) {
          liveError.value = controller.signal.aborted ? '实时数据请求超时' : error.message
        }
      } finally {
        clearTimeout(timer)
        if (liveController === controller) {
          liveController = null
          liveOperation = null
        }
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

  async function clearLogs() {
    const version = getSessionVersion()
    const payload = sessionPassword.value ? { password: sessionPassword.value } : {}
    await managementRequest('/api/clear-logs', payload, { headers: authHeaders() })
    if (version === getSessionVersion()) {
      stopLiveData()
      await fetchLiveData()
    }
    return true
  }

  function resetTelemetry() {
    stopLiveData()
    monitor.value = defaultMonitor()
    liveError.value = ''
    logCursor = 0
    runtimeCursor = 0
    logInstance = ''
    logRetention.value = defaultLogRetention()
    statsPeriodStartedAt.value = ''
    logs.value = []
  }

  return {
    monitor,
    liveError,
    logRetention,
    statsPeriodStartedAt,
    logs,
    hasLogInstance: () => Boolean(logInstance),
    hasActiveLiveOperation: () => Boolean(liveOperation),
    applyMonitor,
    fetchLiveData,
    stopLiveData,
    clearLogs,
    resetTelemetry,
  }
}

function logEntryKey(entry) {
  return entry.log_id || entry.seq || entry.created_ns || `${entry.timestamp}-${entry.message}`
}

function feedURL(path, cursor, instance) {
  const params = new URLSearchParams({ after: cursor })
  if (instance) params.set('instance_id', instance)
  return `${path}?${params}`
}

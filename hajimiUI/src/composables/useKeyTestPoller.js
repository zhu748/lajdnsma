import { onUnmounted, ref } from 'vue'
import { managementRequest } from '@/services/http'

const MAX_POLL_FAILURES = 10

// Encapsulates background API key probing and non-overlapping progress polling.
export function useKeyTestPoller(store, actionSignal) {
  const testPassword = ref('')
  const testError = ref('')
  const testProgress = ref({ completed: 0, total: 0, valid: 0, invalid: 0, is_completed: false })
  const isTesting = ref(false)

  let pollTimer = null
  let pollController = null
  let pollVersion = 0
  let pollFailures = 0
  let disposed = false

  function stopPolling() {
    pollVersion += 1
    pollController?.abort()
    pollController = null
    if (pollTimer) {
      clearTimeout(pollTimer)
      pollTimer = null
    }
  }

  async function pollProgress() {
    const version = pollVersion
    const controller = new AbortController()
    pollController = controller
    const timeout = setTimeout(() => controller.abort(), 10000)
    try {
      const response = await fetch('/api/test-api-keys/progress', {
        headers: store.authHeaders(),
        credentials: 'same-origin',
        signal: controller.signal,
      })
      if (disposed || version !== pollVersion) return
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const data = await response.json()
      if (disposed || version !== pollVersion) return
      if (data.is_running === false && !data.is_completed) {
        stopPolling()
        isTesting.value = false
        testError.value = '测试任务已丢失，请重新启动测试'
        return
      }
      pollFailures = 0
      testProgress.value = data
      if (data.is_completed) {
        stopPolling()
        isTesting.value = false
        await store.fetchDashboardData()
      }
    } catch {
      if (disposed || version !== pollVersion) return
      if (++pollFailures >= MAX_POLL_FAILURES) {
        stopPolling()
        isTesting.value = false
        testError.value = '进度轮询多次失败，测试可能已被中断'
      }
    } finally {
      clearTimeout(timeout)
      if (pollController === controller) pollController = null
      if (!disposed && version === pollVersion && isTesting.value) {
        pollTimer = setTimeout(pollProgress, 1500)
      }
    }
  }

  async function startTest() {
    testError.value = ''
    if (!testPassword.value && !store.isUnlocked) {
      testError.value = '请输入密码'
      return
    }
    if (isTesting.value) return
    stopPolling()
    pollFailures = 0
    const version = pollVersion
    isTesting.value = true
    testProgress.value = { completed: 0, total: 0, valid: 0, invalid: 0, is_completed: false }
    try {
      const payload = testPassword.value ? { password: testPassword.value } : {}
      await managementRequest('/api/test-api-keys', payload, {
        signal: actionSignal,
        headers: store.authHeaders(),
      })
      if (disposed || version !== pollVersion) return
      pollTimer = setTimeout(pollProgress, 1500)
    } catch (error) {
      testError.value = error.message || '启动测试失败'
      isTesting.value = false
    }
  }

  onUnmounted(() => {
    disposed = true
    stopPolling()
  })

  return {
    testPassword,
    testError,
    testProgress,
    isTesting,
    startTest,
    stopPolling,
  }
}

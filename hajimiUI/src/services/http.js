import { triggerBlobDownload } from './download'

// Normalize FastAPI validation errors and protocol error envelopes for the UI.
export function errorMessage(data, fallback = '请求失败') {
  const detail = data?.detail ?? data?.error?.message
  if (typeof detail === 'string') return detail
  if (Array.isArray(detail)) {
    return detail
      .map((item) => `${(item.loc || []).join('.')}: ${item.msg || '参数无效'}`)
      .join('；')
  }
  return detail?.message || fallback
}

export async function readOptionalJSON(response) {
  try {
    return await response.json()
  } catch (error) {
    if (error.name === 'AbortError') throw error
    return {}
  }
}

// Run a fetch operation under a unified timeout + caller-abort signal lifecycle.
export async function withTimeoutSignal({ signal, timeout = 15000, cancelMsg, timeoutMsg }, task) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal?.addEventListener('abort', abort, { once: true })
  if (signal?.aborted) controller.abort()
  const timer = setTimeout(abort, timeout)
  try {
    return await task(controller.signal)
  } catch (error) {
    if (error.name === 'AbortError') {
      throw new Error(signal?.aborted ? cancelMsg : timeoutMsg)
    }
    throw error
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', abort)
  }
}

// The same timeout and cancellation behavior for every management action.
export function managementRequest(url, payload, { signal, timeout = 15000, headers = {} } = {}) {
  return withTimeoutSignal(
    {
      signal,
      timeout,
      cancelMsg: '操作已取消',
      timeoutMsg: '操作超时，请刷新确认服务器状态',
    },
    async (requestSignal) => {
      const response = await fetch(url, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', ...headers },
        body: JSON.stringify(payload),
        signal: requestSignal,
      })
      const data = await readOptionalJSON(response)
      if (!response.ok) throw new Error(errorMessage(data, `HTTP ${response.status}`))
      return data
    }
  )
}

function parseFilename(disposition, fallback) {
  if (!disposition) return fallback
  const match = /filename="([^"]+)"|filename=([^;\s]+)/i.exec(disposition)
  const raw = (match?.[1] || match?.[2] || '').trim()
  return raw || fallback
}

// Download an authenticated attachment without rendering payload content in the page.
export function downloadAuthorizedFile(
  url,
  fallbackFilename,
  { headers = {}, signal, timeout = 60000 } = {}
) {
  return withTimeoutSignal(
    {
      signal,
      timeout,
      cancelMsg: '下载已取消',
      timeoutMsg: '下载超时，请重试',
    },
    async (requestSignal) => {
      const response = await fetch(url, {
        method: 'GET',
        credentials: 'same-origin',
        headers,
        signal: requestSignal,
      })
      if (!response.ok) {
        const data = await readOptionalJSON(response)
        throw new Error(errorMessage(data, `HTTP ${response.status}`))
      }
      const filename = parseFilename(
        response.headers?.get?.('content-disposition'),
        fallbackFilename
      )
      const blob = await response.blob()
      triggerBlobDownload(blob, filename)
      return filename
    }
  )
}

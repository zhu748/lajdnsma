// Normalize FastAPI validation errors and protocol error envelopes for the UI.
export function errorMessage(data, fallback = '请求失败') {
  const detail = data?.detail ?? data?.error?.message
  if (typeof detail === 'string') return detail
  if (Array.isArray(detail)) {
    return detail.map((item) => `${(item.loc || []).join('.')}: ${item.msg || '参数无效'}`).join('；')
  }
  return detail?.message || fallback
}

// The same timeout and cancellation behavior for every management action.
export async function managementRequest(url, payload, { signal, timeout = 15000, headers = {} } = {}) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal?.addEventListener('abort', abort, { once: true })
  if (signal?.aborted) controller.abort()
  const timer = setTimeout(abort, timeout)
  try {
    const response = await fetch(url, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', ...headers },
      body: JSON.stringify(payload),
      signal: controller.signal,
    })
    const data = await response.json().catch(() => ({}))
    if (!response.ok) throw new Error(errorMessage(data, `HTTP ${response.status}`))
    return data
  } catch (error) {
    if (error.name === 'AbortError') throw new Error(signal?.aborted ? '操作已取消' : '操作超时，请刷新确认服务器状态')
    throw error
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', abort)
  }
}

function parseFilename(disposition, fallback) {
  if (!disposition) return fallback
  const match = /filename="([^"]+)"|filename=([^;\s]+)/i.exec(disposition)
  const raw = (match?.[1] || match?.[2] || '').trim()
  return raw || fallback
}

// Download an authenticated attachment without rendering payload content in the page.
export async function downloadAuthorizedFile(url, fallbackFilename, { headers = {}, signal, timeout = 60000 } = {}) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal?.addEventListener('abort', abort, { once: true })
  if (signal?.aborted) controller.abort()
  const timer = setTimeout(abort, timeout)
  try {
    const response = await fetch(url, {
      method: 'GET',
      credentials: 'same-origin',
      headers,
      signal: controller.signal,
    })
    if (!response.ok) {
      const data = await response.json().catch(() => ({}))
      throw new Error(errorMessage(data, `HTTP ${response.status}`))
    }
    const filename = parseFilename(response.headers?.get?.('content-disposition'), fallbackFilename)
    const blob = await response.blob()
    const blobUrl = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = blobUrl
    a.download = filename
    document.body.appendChild(a)
    a.click()
    document.body.removeChild(a)
    URL.revokeObjectURL(blobUrl)
    return filename
  } catch (error) {
    if (error.name === 'AbortError') throw new Error(signal?.aborted ? '下载已取消' : '下载超时，请重试')
    throw error
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', abort)
  }
}

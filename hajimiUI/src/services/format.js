export const exact = (value) =>
  value == null ? '未提供' : Number(value).toLocaleString('zh-CN')

export const duration = (value) =>
  value == null ? '—' : value < 1000 ? `${Math.round(value)} ms` : `${(value / 1000).toFixed(2)} s`

export const dateTime = (value) =>
  value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '—'

export const timeOnly = (value) => {
  if (!value) return ''
  try {
    return new Date(value).toLocaleTimeString('zh-CN', { hour12: false })
  } catch {
    return String(value)
  }
}

export const compactNumber = (value) => {
  if (value == null) return '0'
  if (value >= 1e9) return `${(value / 1e9).toFixed(2)}B`
  if (value >= 1e6) return `${(value / 1e6).toFixed(2)}M`
  if (value >= 1e3) return `${(value / 1e3).toFixed(1)}k`
  return String(value)
}

export const formatBytes = (bytes) => {
  const n = Number(bytes || 0)
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(2)} MB`
}

// Strip ISO 'T' and timezone suffix for compact human-readable timestamps.
export const formatMoment = (value) => {
  if (!value) return ''
  const text = String(value).replace('T', ' ')
  const cut = text.search(/(?:[+-]\d{2}:?\d{2}|Z)$/)
  return (cut > 0 ? text.slice(0, cut) : text).trim()
}

export const requestTypeLabel = (type) => {
  if (type === 'fake-stream') return '伪流式'
  if (type === 'stream') return '流式'
  return '非流式'
}

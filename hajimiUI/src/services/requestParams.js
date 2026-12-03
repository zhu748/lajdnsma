// Shared formatting and extraction helpers for request generation parameters
// across RequestActivity, RequestInspectorDrawer, LogSection, and DebugCaptureSection.

export function protocolName(record) {
  if (record?.protocol) return record.protocol
  if (record?.params?.protocol) return record.params.protocol
  const path = record?.path || ''
  if (path.includes('/responses')) return 'Responses'
  if (path.includes('/messages')) return 'Claude'
  if (path.includes('/models/')) return 'Gemini'
  if (path.includes('embedding') || path.includes('/vector/')) return 'Embedding'
  return 'Chat'
}

export function formatParamNum(value) {
  if (value === null || value === undefined || value === '') return ''
  const num = Number(value)
  if (!Number.isFinite(num)) return String(value)
  return Number.isInteger(num) ? num.toLocaleString('en-US') : String(num)
}

export function thinkingLabelText(record) {
  return record?.thinking_label || record?.params?.thinking_label || ''
}

export function thinkingSourceText(record) {
  return record?.params?.effective_thinking?.source || ''
}

export function maxOutputTokensVal(record) {
  const val = record?.max_output_tokens ?? record?.params?.max_output_tokens
  if (val === null || val === undefined || val === '') return null
  const num = Number(val)
  return Number.isFinite(num) ? num : null
}

export function requestedMaxOutputTokensVal(record) {
  const val = record?.params?.requested_max_output_tokens
  if (val === null || val === undefined || val === '') return null
  const num = Number(val)
  return Number.isFinite(num) ? num : null
}

export function isTruncatedFinish(record) {
  const reason = String(record?.finish_reason || '').toLowerCase()
  return ['length', 'max_tokens', 'max_output_tokens'].includes(reason)
}

export function requestedThinkingText(rt) {
  if (!rt || typeof rt !== 'object') return '未指定'
  const parts = []
  if (rt.level) parts.push(`等级 ${rt.level}`)
  if (rt.budget !== null && rt.budget !== undefined && rt.budget !== '') {
    parts.push(`预算 ${formatParamNum(rt.budget)}`)
  }
  if (!parts.length) {
    if (rt.enabled === false) parts.push('显式关闭')
    else if (rt.enabled === true) parts.push('显式开启')
    else return '未指定'
  }
  if (rt.raw_field) parts.push(`(${rt.raw_field})`)
  return parts.join(' ')
}

export function effectiveThinkingText(record) {
  const label = thinkingLabelText(record)
  if (label) return label
  const et = record?.params?.effective_thinking
  if (!et) return '未记录'
  if (et.level) return `等级 ${et.level}`
  if (et.budget !== null && et.budget !== undefined && et.budget !== '') {
    return `预算 ${formatParamNum(et.budget)}`
  }
  return et.enabled === false ? '关闭' : '模型默认'
}

export function samplingSummary(params) {
  if (!params) return '默认采样'
  const parts = []
  if (params.temperature !== null && params.temperature !== undefined) parts.push(`T=${params.temperature}`)
  if (params.top_p !== null && params.top_p !== undefined) parts.push(`top_p=${params.top_p}`)
  if (params.top_k !== null && params.top_k !== undefined) parts.push(`top_k=${params.top_k}`)
  if (params.seed !== null && params.seed !== undefined) parts.push(`seed=${params.seed}`)
  if (params.candidate_count !== null && params.candidate_count !== undefined && params.candidate_count > 1) {
    parts.push(`n=${params.candidate_count}`)
  }
  if (params.presence_penalty !== null && params.presence_penalty !== undefined) {
    parts.push(`pres=${params.presence_penalty}`)
  }
  if (params.frequency_penalty !== null && params.frequency_penalty !== undefined) {
    parts.push(`freq=${params.frequency_penalty}`)
  }
  if (params.stop_count) parts.push(`stop×${params.stop_count}`)
  if (params.response_format) parts.push(params.response_format)
  return parts.length ? parts.join(' · ') : '默认采样'
}

export function outputToolCallCount(record) {
  const raw = record?.output_tool_calls
  if (Array.isArray(raw)) return raw.length
  const num = Number(raw || 0)
  return Number.isFinite(num) ? num : 0
}

export function contextSummary(record) {
  const params = record?.params
  if (!params) return '未记录'
  const parts = []
  if (params.message_count !== null && params.message_count !== undefined) {
    parts.push(`${params.message_count} 条消息`)
  }
  if (params.has_system_prompt) parts.push('含 System')
  if (params.image_count > 0) parts.push(`${params.image_count} 图`)
  if (params.tools_count > 0) {
    let toolText = `${params.tools_count} 工具`
    if (params.tool_choice) toolText += ` (${params.tool_choice})`
    if (params.parallel_tool_calls === false) toolText += ' [串行]'
    parts.push(toolText)
  }
  const calledTools = outputToolCallCount(record)
  if (calledTools > 0) parts.push(`触发 ${calledTools} 次调用`)
  if (params.search_enabled) parts.push('联网搜索')
  if (params.prefill_fixed) parts.push('Prefill 修复')
  if (params.api_version) parts.push(`API ${params.api_version}`)
  if (params.cache_key_prefix) parts.push(`Cache #${params.cache_key_prefix}`)
  return parts.length ? parts.join(' · ') : '标准文本对话'
}

export function paramSummaryLine(record) {
  const parts = []
  const thinking = thinkingLabelText(record)
  if (thinking) parts.push(`思考 ${thinking}`)
  const maxOut = maxOutputTokensVal(record)
  if (maxOut !== null) parts.push(`上限 ${formatParamNum(maxOut)}`)
  if (record?.params?.tools_count > 0) parts.push(`工具 ${record.params.tools_count}`)
  if (record?.params?.search_enabled) parts.push('联网')
  if (record?.params?.prefill_fixed) parts.push('Prefill')
  return parts.join(' · ')
}

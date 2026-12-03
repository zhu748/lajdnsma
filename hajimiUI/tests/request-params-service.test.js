import { describe, expect, it } from 'vitest'
import {
  contextSummary,
  effectiveThinkingText,
  formatParamNum,
  isTruncatedFinish,
  maxOutputTokensVal,
  paramSummaryLine,
  protocolName,
  requestedThinkingText,
  samplingSummary,
} from '../src/services/requestParams'

describe('requestParams formatting helpers', () => {
  it('infers protocol name from explicit field or request path', () => {
    expect(protocolName({ protocol: 'Claude' })).toBe('Claude')
    expect(protocolName({ path: '/v1/responses' })).toBe('Responses')
    expect(protocolName({ path: '/v1/messages' })).toBe('Claude')
    expect(protocolName({ path: '/v1beta/models/gemini-2.5-pro:generateContent' })).toBe('Gemini')
    expect(protocolName({ path: '/v1/embeddings' })).toBe('Embedding')
    expect(protocolName({ path: '/v1/chat/completions' })).toBe('Chat')
  })

  it('formats numeric parameters, truncation finish reasons, and thinking labels', () => {
    expect(formatParamNum(24576)).toBe('24,576')
    expect(formatParamNum(0.4)).toBe('0.4')
    expect(formatParamNum(null)).toBe('')

    expect(maxOutputTokensVal({ max_output_tokens: 4096 })).toBe(4096)
    expect(maxOutputTokensVal({ params: { max_output_tokens: 8192 } })).toBe(8192)
    expect(maxOutputTokensVal({})).toBe(null)

    expect(isTruncatedFinish({ finish_reason: 'length' })).toBe(true)
    expect(isTruncatedFinish({ finish_reason: 'MAX_TOKENS' })).toBe(true)
    expect(isTruncatedFinish({ finish_reason: 'stop' })).toBe(false)

    expect(requestedThinkingText({ budget: 8192, raw_field: 'thinking.budget_tokens' })).toBe(
      '预算 8,192 (thinking.budget_tokens)'
    )
    expect(requestedThinkingText({ enabled: false })).toBe('显式关闭')
    expect(effectiveThinkingText({ params: { effective_thinking: { level: 'high' } } })).toBe(
      '等级 high'
    )
  })

  it('builds sampling, context, and compact param summary lines', () => {
    expect(samplingSummary(null)).toBe('默认采样')
    expect(samplingSummary({ temperature: 0.4, top_p: 0.9, stop_count: 2 })).toBe(
      'T=0.4 · top_p=0.9 · stop×2'
    )

    const record = {
      thinking_label: '预算 24,576',
      max_output_tokens: 4096,
      output_tool_calls: 2,
      params: {
        message_count: 5,
        has_system_prompt: true,
        image_count: 1,
        tools_count: 3,
        tool_choice: 'auto',
        parallel_tool_calls: false,
        search_enabled: true,
        prefill_fixed: true,
        api_version: 'v1beta',
        cache_key_prefix: 'a1b2c3d4',
      },
    }
    expect(contextSummary(record)).toBe(
      '5 条消息 · 含 System · 1 图 · 3 工具 (auto) [串行] · 触发 2 次调用 · 联网搜索 · Prefill 修复 · API v1beta · Cache #a1b2c3d4'
    )
    expect(paramSummaryLine(record)).toBe('思考 预算 24,576 · 上限 4,096 · 工具 3 · 联网 · Prefill')
  })
})

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { useDashboardStore } from '../src/stores/dashboard'
import RequestActivity from '../src/components/dashboard/RequestActivity.vue'
import LogSection from '../src/components/dashboard/LogSection.vue'
import DebugCaptureSection from '../src/components/dashboard/DebugCaptureSection.vue'

let pinia

beforeEach(() => {
  pinia = createPinia()
  setActivePinia(pinia)
  vi.stubGlobal('fetch', vi.fn())
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('request parameters observability across dashboard components', () => {
  it('renders thinking level, max output tokens, override source, truncation alert, and attempt params in RequestActivity', async () => {
    const store = useDashboardStore()
    store.monitor.requests = [
      {
        request_id: 'req-params-1',
        received_at: '2026-12-03T01:28:10Z',
        ended_at: '2026-12-03T01:28:12Z',
        stage: '成功',
        outcome: '成功',
        protocol: 'Claude',
        model: 'gemini-2.5-pro',
        requested_model: 'claude-3-7-sonnet',
        backend: 'AI Studio',
        path: '/v1/messages',
        source: '上游',
        duration_ms: 1850,
        upstream_first_output_ms: 320,
        upstream_first_text_ms: 610,
        first_output_ms: 340,
        first_text_ms: 630,
        finish_reason: 'length',
        status_code: 200,
        request_type: 'stream',
        output_tool_calls: 2,
        usage: { input_tokens: 900, output_tokens: 4096, reasoning_tokens: 600, total_tokens: 4996 },
        usage_source: '上游报告',
        thinking_label: '预算 24,576',
        max_output_tokens: 4096,
        params: {
          protocol: 'Claude',
          api_version: 'v1beta',
          stream_requested: true,
          message_count: 5,
          has_system_prompt: true,
          image_count: 1,
          cache_key_prefix: 'a1b2c3d4',
          requested_max_output_tokens: 8192,
          max_output_tokens: 4096,
          requested_thinking: { enabled: true, budget: 8192, raw_field: 'thinking.budget_tokens' },
          effective_thinking: {
            enabled: true,
            budget: 24576,
            include_thoughts: true,
            mode: 'budget',
            source: '全局最高档',
          },
          thinking_label: '预算 24,576',
          temperature: 0.4,
          top_p: 0.9,
          tools_count: 3,
          tool_choice: 'auto',
          parallel_tool_calls: false,
          search_enabled: true,
          prefill_fixed: true,
        },
        attempt_count: 1,
        attempts: [
          {
            attempt_id: 'att-1',
            backend: 'AI Studio',
            key: 'key#demo-1',
            model: 'gemini-2.5-pro',
            outcome: '成功',
            status_code: 200,
            started_ms: 0,
            ended_ms: 1850,
            usage: { total_tokens: 4996 },
            params: {
              thinking_label: '预算 24,576',
              thinking_source: '全局最高档',
              max_output_tokens: 4096,
              search_enabled: true,
              prefill_fixed: true,
            },
          },
        ],
        timeline: [{ label: '收到请求', elapsed_ms: 0 }, { label: '请求结束：成功', elapsed_ms: 1850 }],
      },
    ]

    const wrapper = mount(RequestActivity, {
      props: { compact: false, limit: 20 },
      global: { plugins: [pinia], stubs: { teleport: true } },
    })

    const rowText = wrapper.text()
    expect(rowText).toContain('思考 预算 24,576')
    expect(rowText).toContain('上限 4,096')
    expect(rowText).toContain('已截断')
    expect(rowText).toContain('工具 3')
    expect(rowText).toContain('联网')
    expect(rowText).toContain('Prefill')

    // 点击展开抽屉检查详细生成参数与输入上下文
    await wrapper.get('.request-id').trigger('click')
    const drawerText = wrapper.text()
    expect(drawerText).toContain('生成参数与输入上下文')
    expect(drawerText).toContain('全局最高档')
    expect(drawerText).toContain('预算 8,192')
    expect(drawerText).toContain('请求 8,192')
    expect(drawerText).toContain('已达上限截断')
    expect(drawerText).toContain('T=0.4 · top_p=0.9')
    expect(drawerText).toContain('5 条消息 · 含 System · 1 图 · 3 工具 (auto) [串行] · 触发 2 次调用 · 联网搜索 · Prefill 修复 · API v1beta · Cache #a1b2c3d4')
    expect(drawerText).toContain('att-1')
    expect(drawerText).toContain('思考 预算 24,576 (全局最高档) · 上限 4,096 · 联网 · Prefill')

    wrapper.unmount()
  })

  it('displays thinking_label and max_output_tokens badges and details summary in LogSection', async () => {
    const store = useDashboardStore()
    store.logs = [
      {
        log_id: 'log-p-1',
        event: 'request_completed',
        timestamp: '10:00:01',
        level: 'INFO',
        request_id: 'req-log-1',
        attempt_id: 'att-1',
        key: 'key#1',
        request_type: 'stream',
        request_type_label: '流式',
        protocol: 'Chat',
        model: 'gemini-3-pro-preview',
        status_code: 200,
        path: '/v1/chat/completions',
        source: '上游',
        outcome: '成功',
        finish_reason: 'stop',
        thinking_label: '等级 high',
        max_output_tokens: 8192,
        params: {
          protocol: 'Chat',
          thinking_label: '等级 high',
          max_output_tokens: 8192,
          temperature: 0.6,
          tools_count: 1,
          search_enabled: true,
          cache_key_prefix: 'deadbeef',
          effective_thinking: { source: '模型指定覆盖' },
        },
        message: '请求成功｜思考强度 等级 high｜最大输出 8,192',
      },
    ]

    const wrapper = mount(LogSection, {
      global: { plugins: [pinia] },
    })

    const text = wrapper.text()
    expect(text).toContain('思考 等级 high')
    expect(text).toContain('上限 8,192')
    expect(text).toContain('模型指定覆盖')
    expect(text).toContain('T=0.6')
    expect(text).toContain('Cache #deadbeef')

    // 支持按思考强度搜索过滤日志
    await wrapper.get('.search-wrap__input').setValue('等级 high')
    expect(wrapper.findAll('.log-entry').length).toBe(1)
    await wrapper.get('.search-wrap__input').setValue('不存在的参数')
    expect(wrapper.findAll('.log-entry').length).toBe(0)

    wrapper.unmount()
  })

  it('displays metadata parameter summary in DebugCaptureSection without rendering any <pre> elements', () => {
    const store = useDashboardStore()
    store.debugCapture = {
      enabled: true,
      count: 1,
      total_bytes: 2048,
      max_records: 100,
      max_total_mb: 200,
      records: [
        {
          request_id: 'req-dbg-1',
          captured_at: '2026-12-03T01:28:12Z',
          duration_ms: 1420,
          protocol: 'Gemini',
          model: 'gemini-2.5-pro',
          requested_model: 'gemini-2.5-pro',
          backend: 'AI Studio',
          request_type: 'stream',
          outcome: '成功',
          status_code: 200,
          thinking_label: '预算 24,576',
          max_output_tokens: 16384,
          search_enabled: true,
          size_bytes: 2048,
        },
      ],
    }

    const wrapper = mount(DebugCaptureSection, {
      global: { plugins: [pinia] },
    })

    const text = wrapper.text()
    expect(text).toContain('思考 预算 24,576')
    expect(text).toContain('上限 16,384')
    expect(text).toContain('联网搜索')
    expect(wrapper.find('pre').exists()).toBe(false)

    wrapper.unmount()
  })
})

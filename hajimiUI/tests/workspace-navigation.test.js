import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { nextTick } from 'vue'
import DashboardView from '../src/views/DashboardView.vue'
import ConfigSection from '../src/components/dashboard/ConfigSection.vue'
import BasicConfig from '../src/components/dashboard/config/BasicConfig.vue'
import { useDashboardStore } from '../src/stores/dashboard'

let wrapper

beforeEach(() => {
  sessionStorage.clear()
  localStorage.clear()
  window.location.hash = ''
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({
    ok: true,
    status: 200,
    json: async () => ({
      key_count: 2,
      model_count: 2,
      available_models: ['gemini-2.5-flash', 'gemini-2.5-pro'],
      max_requests_per_minute: 60,
      max_requests_per_day_per_ip: 1000,
      debug_mode: false,
      records: [],
      logs: [],
      requests: [],
    }),
  }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  window.location.hash = ''
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

async function mountUnlocked() {
  sessionStorage.setItem('gw_pw', 'test-secret')
  const pinia = createPinia()
  wrapper = mount(DashboardView, {
    global: {
      plugins: [pinia],
      stubs: { TrafficTrends: true },
    },
  })
  await flushPromises()
  return pinia
}

describe('multi-view editorial workspace navigation', () => {
  it('loads debug records only on the capture tab without blocking telemetry', async () => {
    let finishDebug
    let debugSignal
    const reply = (data) => ({ ok: true, status: 200, json: async () => data })
    fetch.mockImplementation((url, { signal } = {}) => {
      if (url === '/api/debug/records') {
        debugSignal = signal
        return new Promise((resolve) => { finishDebug = resolve })
      }
      if (url.startsWith('/api/runtime-data')) {
        return Promise.resolve(reply({ instance_id: 'live', active_count: 3, requests: [] }))
      }
      return Promise.resolve(reply({}))
    })

    const store = useDashboardStore(await mountUnlocked())
    expect(debugSignal).toBeUndefined()
    await wrapper.findAll('.sidebar-nav__item').find((b) => b.text().includes('监控诊断')).trigger('click')
    await wrapper.findAll('[role="tab"]').find((b) => b.text().includes('调试抓包')).trigger('click')
    expect(debugSignal.aborted).toBe(false)

    await store.fetchLiveData()
    expect(store.monitor.active_count).toBe(3)
    await wrapper.findAll('[role="tab"]').find((b) => b.text().includes('系统日志')).trigger('click')
    expect(debugSignal.aborted).toBe(true)
    finishDebug(reply({ enabled: true, count: 1, records: [{ request_id: 'old' }] }))
    await flushPromises()
    expect(store.debugCapture.records).toEqual([])
  })

  it('switches cleanly between all 5 sidebar views and syncs URL hash', async () => {
    await mountUnlocked()
    expect(wrapper.get('h1').text()).toBe('服务总览')

    await wrapper.findAll('.sidebar-nav__item').find((b) => b.text().includes('监控诊断')).trigger('click')
    expect(wrapper.get('h1').text()).toBe('监控与诊断')
    expect(window.location.hash).toBe('#monitor')

    await wrapper.findAll('[role="tab"]').find((b) => b.text().includes('系统日志')).trigger('click')
    expect(window.location.hash).toBe('#monitor/logs')
    expect(wrapper.text()).toContain('系统日志')

    await wrapper.findAll('[role="tab"]').find((b) => b.text().includes('调试抓包')).trigger('click')
    expect(window.location.hash).toBe('#monitor/debug')
    await vi.waitFor(() => expect(wrapper.text()).toContain('仅限下载查看'))
    expect(wrapper.find('pre').exists()).toBe(false)

    await wrapper.findAll('.sidebar-nav__item').find((b) => b.text().includes('密钥与模型')).trigger('click')
    expect(wrapper.get('h1').text()).toBe('密钥与模型')
    expect(wrapper.text()).toContain('可用模型目录')

    await wrapper.findAll('.sidebar-nav__item').find((b) => b.text().includes('协议接入')).trigger('click')
    expect(wrapper.get('h1').text()).toBe('协议接入')
    expect(wrapper.text()).toContain('/v1/chat/completions')

    await wrapper.findAll('.sidebar-nav__item').find((b) => b.text().includes('服务配置')).trigger('click')
    expect(wrapper.get('h1').text()).toBe('服务配置')
    await vi.waitFor(() => expect(wrapper.text()).toContain('基础与限流'))
  })

  it('maps legacy anchor hashes to the corresponding workspace views', async () => {
    window.location.hash = '#connections'
    await mountUnlocked()
    expect(wrapper.get('h1').text()).toBe('协议接入')
  })

  it('preserves unsaved drafts when switching categorized settings tabs', async () => {
    const pinia = createPinia()
    const store = useDashboardStore(pinia)
    store.isConfigLoaded = true
    store.config.maxRequestsPerMinute = 60

    wrapper = mount(ConfigSection, {
      props: { defaultExpanded: true },
      global: { plugins: [pinia] },
    })
    await nextTick()

    wrapper.findComponent(BasicConfig).vm.localConfig.maxRequestsPerMinute = 120
    await nextTick()
    expect(wrapper.text()).toContain('有未保存修改')

    await wrapper.findAll('[role="tab"]').find((b) => b.text() === '思考与生成').trigger('click')
    await wrapper.findAll('[role="tab"]').find((b) => b.text() === '基础与限流').trigger('click')
    expect(wrapper.findComponent(BasicConfig).vm.localConfig.maxRequestsPerMinute).toBe(120)
  })

  it('switches views via the docked mobile bottom navigation bar', async () => {
    await mountUnlocked()
    const tabbar = wrapper.get('nav[aria-label="移动端底部导航"]')
    await tabbar.findAll('.mobile-tabbar__item').find((b) => b.text() === '监控').trigger('click')
    expect(wrapper.get('h1').text()).toBe('监控与诊断')
    expect(window.location.hash).toBe('#monitor')

    await tabbar.findAll('.mobile-tabbar__item').find((b) => b.text() === '密钥').trigger('click')
    expect(wrapper.get('h1').text()).toBe('密钥与模型')
    expect(window.location.hash).toBe('#keys')

    await tabbar.findAll('.mobile-tabbar__item').find((b) => b.text() === '接入').trigger('click')
    expect(wrapper.get('h1').text()).toBe('协议接入')

    await tabbar.findAll('.mobile-tabbar__item').find((b) => b.text() === '配置').trigger('click')
    expect(wrapper.get('h1').text()).toBe('服务配置')
  })
})

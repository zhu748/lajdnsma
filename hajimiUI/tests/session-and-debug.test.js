import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import DashboardView from '../src/views/DashboardView.vue'
import DebugCaptureSection from '../src/components/dashboard/DebugCaptureSection.vue'
import { useDashboardStore } from '../src/stores/dashboard'

let wrapper

beforeEach(() => {
  sessionStorage.clear()
  localStorage.clear()
  setActivePinia(createPinia())
  vi.stubGlobal('fetch', vi.fn())
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('persistent browser login session', () => {
  it('defaults remember-browser to checked, calls /api/auth/login without storing plaintext password, and restores on reopen', async () => {
    fetch.mockImplementation(async (url) => {
      if (url === '/api/auth/login') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', remember: true, session_token: 'hjs1.signed' }) }
      }
      return { ok: true, status: 200, json: async () => ({ key_count: 3, debug_mode: false }) }
    })

    const pinia = createPinia()
    wrapper = mount(DashboardView, {
      global: { plugins: [pinia], stubs: { StatusSection: true, ConfigSection: true, LogSection: true, DebugCaptureSection: true } },
    })

    const rememberBox = wrapper.get('#remember-browser')
    expect(rememberBox.element.checked).toBe(true)

    await wrapper.get('#lock-pw').setValue('my-admin-pw')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(wrapper.find('#lock-pw').exists()).toBe(false)
    // 明文密码绝不落入 localStorage / sessionStorage
    expect(localStorage.getItem('gw_pw')).toBe(null)
    expect(sessionStorage.getItem('gw_pw')).toBe(null)
    expect(JSON.stringify(localStorage)).not.toContain('my-admin-pw')
    expect(localStorage.getItem('gw_session_remember')).toBe('1')

    // 模拟关闭浏览器后重新打开（sessionStorage 清空、新的 Pinia 与组件实例，仅保留 localStorage 标记 + HttpOnly Cookie）
    wrapper.unmount()
    wrapper = null
    sessionStorage.clear()

    const reopenedPinia = createPinia()
    wrapper = mount(DashboardView, {
      global: { plugins: [reopenedPinia], stubs: { StatusSection: true, ConfigSection: true, LogSection: true, DebugCaptureSection: true } },
    })
    await flushPromises()

    expect(wrapper.find('#lock-pw').exists()).toBe(false)

    // 点击锁定后调用 /api/auth/logout 并清除持久登录标记
    await wrapper.findAll('button').find((b) => b.text() === '锁定').trigger('click')
    await flushPromises()
    expect(wrapper.find('#lock-pw').exists()).toBe(true)
    expect(localStorage.getItem('gw_session_remember')).toBe(null)
    expect(fetch.mock.calls.some(([url]) => url === '/api/auth/logout')).toBe(true)
  })

  it('falls back to signed session token when browser blocks cookies without persisting plaintext password', async () => {
    let dashboardCalls = 0
    fetch.mockImplementation(async (url, opts) => {
      if (url === '/api/auth/login') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', remember: true, session_token: 'hjs1.exp.nonce.sig' }) }
      }
      if (url === '/api/dashboard-data') {
        dashboardCalls += 1
        if (dashboardCalls === 1 && !opts?.headers?.Authorization) {
          return { ok: false, status: 401, json: async () => ({ detail: 'Authentication required' }) }
        }
        return { ok: true, status: 200, json: async () => ({ key_count: 1 }) }
      }
      return { ok: true, status: 200, json: async () => ({}) }
    })

    const store = useDashboardStore()
    await store.login('plain-secret', { remember: true })
    expect(store.isUnlocked).toBe(true)
    expect(localStorage.getItem('gw_session_token')).toBe('hjs1.exp.nonce.sig')
    expect(localStorage.getItem('gw_session_token')).not.toContain('plain-secret')
    expect(store.authHeaders().Authorization).toBe('Bearer hjs1.exp.nonce.sig')
  })
})

describe('debug mode capture section (download-only, no web preview)', () => {
  it('renders only metadata with download and clear actions and never renders payload content inline', async () => {
    const store = useDashboardStore()
    store.config.debugMode = true
    store.debugCapture = {
      enabled: true,
      count: 1,
      total_bytes: 51200,
      max_records: 100,
      max_total_mb: 200,
      records: [
        {
          request_id: 'dbg123456789',
          captured_at: '2026-12-02T16:40:00.000Z',
          duration_ms: 1250,
          protocol: 'Chat',
          backend: 'AI Studio',
          model: 'gemini-2.5-pro',
          request_type: 'stream',
          status_code: 200,
          outcome: '成功',
          attempt_count: 1,
          response_chars: 18500,
          reasoning_chars: 4200,
          size_bytes: 51200,
        },
      ],
    }

    const downloadSpy = vi.spyOn(store, 'downloadDebugRecord').mockResolvedValue('debug-gemini-2.5-pro-dbg123456789.json')
    const downloadAllSpy = vi.spyOn(store, 'downloadAllDebugRecords').mockResolvedValue('hajimi-debug-captures.zip')
    const toggleSpy = vi.spyOn(store, 'setDebugMode').mockResolvedValue(false)
    const clearSpy = vi.spyOn(store, 'clearDebugRecords').mockResolvedValue({ message: '已清空 1 条调试记录' })

    wrapper = mount(DebugCaptureSection)
    expect(wrapper.text()).toContain('仅限下载查看')
    expect(wrapper.text()).toContain('dbg123456789')
    expect(wrapper.text()).toContain('50.0 KB')
    // 网页端禁止任何 <pre> 在线预览节点
    expect(wrapper.find('pre').exists()).toBe(false)

    await wrapper.findAll('button').find((b) => b.text() === '下载 JSON').trigger('click')
    expect(downloadSpy).toHaveBeenCalledWith('dbg123456789', 'json')

    await wrapper.findAll('button').find((b) => b.text() === '下载 TXT').trigger('click')
    expect(downloadSpy).toHaveBeenCalledWith('dbg123456789', 'txt')

    await wrapper.findAll('button').find((b) => b.text().includes('全部导出')).trigger('click')
    expect(downloadAllSpy).toHaveBeenCalledWith('json')

    await wrapper.findAll('button').find((b) => b.text() === '关闭调试模式').trigger('click')
    expect(toggleSpy).toHaveBeenCalledWith(false)

    // 两步确认清空
    const clearBtn = wrapper.findAll('button').find((b) => b.text() === '清空记录')
    await clearBtn.trigger('click')
    expect(clearSpy).not.toHaveBeenCalled()
    await nextTick()
    await wrapper.findAll('button').find((b) => b.text() === '确认清空？').trigger('click')
    expect(clearSpy).toHaveBeenCalledOnce()
  })

  it('allows editing and saving debug retention count and MB limit directly in the panel', async () => {
    const store = useDashboardStore()
    store.debugCapture = {
      enabled: true,
      count: 3,
      total_bytes: 1024,
      max_records: 100,
      max_total_mb: 200,
      records: [],
    }
    const updateSpy = vi.spyOn(store, 'updateDebugRetention').mockResolvedValue({ maxRecords: 50 })

    wrapper = mount(DebugCaptureSection)
    const countInput = wrapper.get('#debug-max-records')
    const saveBtn = wrapper.findAll('button').find((b) => b.text() === '保存上限')
    expect(saveBtn.attributes('disabled')).toBeDefined()

    await countInput.setValue('50')
    await nextTick()
    // 轮询更新其它字段时不应覆盖用户正在编辑的输入
    store.debugCapture.count = 4
    await nextTick()
    expect(Number(countInput.element.value)).toBe(50)
    expect(saveBtn.attributes('disabled')).toBeUndefined()

    await saveBtn.trigger('click')
    expect(updateSpy).toHaveBeenCalledWith({ maxRecords: 50 })
  })
})

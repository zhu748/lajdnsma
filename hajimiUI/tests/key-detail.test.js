import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import ApiKeyStats from '../src/components/dashboard/status/ApiKeyStats.vue'
import { useDashboardStore } from '../src/stores/dashboard'

let wrapper

beforeEach(() => {
  sessionStorage.clear()
  localStorage.clear()
  setActivePinia(createPinia())
  vi.stubGlobal('fetch', vi.fn())
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function seedKey(store) {
  store.apiKeyStats = [{
    api_key: 'key#123456',
    calls_24h: 3,
    total_tokens: 4567,
    limit: 100,
    usage_percent: 3,
    model_stats: { 'gemini-2.5-pro': { calls: 3, tokens: 4567 } },
  }]
}

describe('per-key detail dialog', () => {
  it('opens from the 查看 button without touching the network and keeps the plaintext masked', async () => {
    const store = useDashboardStore()
    seedKey(store)
    wrapper = mount(ApiKeyStats)
    await nextTick()

    expect(wrapper.text()).not.toContain('密钥详情')
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    expect(wrapper.text()).toContain('密钥详情')
    expect(wrapper.text()).toContain('key#123456')
    expect(wrapper.text()).toContain('••••')
    expect(wrapper.text()).toContain('gemini-2.5-pro')
    expect(fetch).not.toHaveBeenCalled()
  })

  it('requires a password before requesting the plaintext key', async () => {
    const store = useDashboardStore()
    seedKey(store)
    wrapper = mount(ApiKeyStats)
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    const revealButton = wrapper.findAll('button').find((b) => b.text() === '显示')
    await revealButton.trigger('click')
    await flushPromises()

    expect(fetch).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('请输入密码')
  })

  it('reveals, copies and hides the plaintext key returned by the detail endpoint', async () => {
    const store = useDashboardStore()
    seedKey(store)
    fetch.mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ status: 'success', key_id: 'key#123456', key: 'AIzaSyPlaintextKey' }),
    })
    const writeText = vi.fn().mockResolvedValue()
    vi.stubGlobal('navigator', { clipboard: { writeText } })

    wrapper = mount(ApiKeyStats)
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    await wrapper.get('#key-detail-password').setValue('admin-pw')
    await wrapper.findAll('button').find((b) => b.text() === '显示').trigger('click')
    await flushPromises()

    expect(fetch).toHaveBeenCalledTimes(1)
    const [url, init] = fetch.mock.calls[0]
    expect(url).toBe('/api/api-key-detail')
    expect(JSON.parse(init.body)).toEqual({ key_id: 'key#123456', password: 'admin-pw' })
    expect(wrapper.text()).toContain('AIzaSyPlaintextKey')
    expect(wrapper.text()).not.toContain('••••')

    await wrapper.findAll('button').find((b) => b.text() === '复制').trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith('AIzaSyPlaintextKey')

    await wrapper.findAll('button').find((b) => b.text() === '隐藏').trigger('click')
    await nextTick()
    expect(wrapper.text()).not.toContain('AIzaSyPlaintextKey')
    expect(wrapper.text()).toContain('••••')
  })

  it('surfaces the backend error when the key is no longer in the pool', async () => {
    const store = useDashboardStore()
    seedKey(store)
    fetch.mockResolvedValue({
      ok: false,
      status: 404,
      json: async () => ({ detail: '未找到该密钥，可能已被移除或服务已重启，请刷新面板后重试' }),
    })

    wrapper = mount(ApiKeyStats)
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    await wrapper.get('#key-detail-password').setValue('admin-pw')
    await wrapper.findAll('button').find((b) => b.text() === '显示').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('未找到该密钥')
    expect(wrapper.text()).toContain('••••')
  })

  it('clears the revealed plaintext key when the detail dialog is closed and reopened', async () => {
    const store = useDashboardStore()
    seedKey(store)
    fetch.mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ status: 'success', key_id: 'key#123456', key: 'AIzaSySecretOnceOnly' }),
    })

    wrapper = mount(ApiKeyStats)
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    await wrapper.get('#key-detail-password').setValue('admin-pw')
    await wrapper.findAll('button').find((b) => b.text() === '显示').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('AIzaSySecretOnceOnly')

    await wrapper.get('[aria-label="关闭密钥详情窗口"]').trigger('click')
    await nextTick()

    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()
    expect(wrapper.text()).not.toContain('AIzaSySecretOnceOnly')
    expect(wrapper.text()).toContain('••••')
    expect(wrapper.get('#key-detail-password').element.value).toBe('')
  })
})

function seedDisabledKey(store) {
  store.apiKeyStats = [{
    api_key: 'key#654321',
    calls_24h: 1,
    total_tokens: 99,
    limit: 100,
    usage_percent: 1,
    model_stats: {},
    disabled: true,
    disabled_status: 403,
    disabled_at: '2026-12-03T04:20:00',
    disabled_reason: 'PERMISSION_DENIED: caller lacks permission',
  }]
}

describe('403-disabled keys', () => {
  it('marks the row and the dialog, and disables use until re-enabled', async () => {
    const store = useDashboardStore()
    seedDisabledKey(store)
    wrapper = mount(ApiKeyStats)
    await nextTick()

    // 列表行上标注 403 已禁用（桌面徽标 + 移动端徽标各一份，靠 CSS 切换）
    const badges = wrapper.findAll('.key-name__badge')
    expect(badges.length).toBe(2)
    expect(badges[0].text()).toContain('403')
    expect(badges[0].text()).toContain('已禁用')
    // 顶部汇总行同时给出被禁用的总数
    expect(wrapper.get('.key-count__disabled').text()).toContain('1 枚已禁用')

    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    expect(wrapper.text()).toContain('该密钥已被禁用')
    expect(wrapper.text()).toContain('PERMISSION_DENIED')
    const enableButton = wrapper.findAll('button').find((b) => b.text() === '启用该密钥')
    expect(enableButton).toBeTruthy()
  })

  it('posts to the enable endpoint, clears the badge and refreshes the dashboard', async () => {
    const store = useDashboardStore()
    seedDisabledKey(store)
    const refresh = vi.fn().mockResolvedValue()
    store.fetchDashboardData = refresh
    fetch.mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ status: 'success', key_id: 'key#654321', was_disabled: true }),
    })

    wrapper = mount(ApiKeyStats)
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    await wrapper.findAll('button').find((b) => b.text() === '启用该密钥').trigger('click')
    await flushPromises()

    expect(fetch).toHaveBeenCalledTimes(1)
    const [url, init] = fetch.mock.calls[0]
    expect(url).toBe('/api/api-key-enable')
    expect(JSON.parse(init.body)).toEqual({ key_id: 'key#654321' })
    expect(refresh).toHaveBeenCalled()
    expect(wrapper.text()).not.toContain('该密钥已被禁用')
    expect(wrapper.findAll('.key-name__badge').length).toBe(0)
  })

  it('keeps the badge and shows the error when enabling fails', async () => {
    const store = useDashboardStore()
    seedDisabledKey(store)
    fetch.mockResolvedValue({
      ok: false,
      status: 401,
      json: async () => ({ detail: '密码错误' }),
    })

    wrapper = mount(ApiKeyStats)
    await wrapper.get('.key-name__view').trigger('click')
    await nextTick()

    await wrapper.findAll('button').find((b) => b.text() === '启用该密钥').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('密码错误')
    expect(wrapper.findAll('.key-name__badge').length).toBe(2)
  })
})

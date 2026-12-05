import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import DeploymentInfo from '../src/components/dashboard/config/DeploymentInfo.vue'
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

// loadDeployInfo 在未解锁时直接返回 null：先走一遍 fetchDashboardData 让
// store 认为会话已认证（isAuthenticated 由它内部置位）。
async function unlock(store) {
  store.setSessionPassword('test-pw')
  fetch.mockImplementation(async () => ({ ok: true, status: 200, json: async () => ({}) }))
  await store.fetchDashboardData()
}

function seedDeploy(store, overrides = {}) {
  store.deploy = {
    repo: 'zhu748/lajdnsma',
    branch: 'main',
    commit: 'abcdef1234567890',
    commitShort: 'abcdef1',
    commitTime: '',
    source: 'git',
    githubTokenSet: false,
    githubTokenHint: '',
    githubTokenSource: 'none',
    loading: false,
    error: '',
    upstream: {
      status: 'unknown',
      commit: '',
      commit_short: '',
      message: '',
      ahead_by: 0,
      behind_by: 0,
      error: 'GitHub API 返回 HTTP 403（匿名调用被限流），在「部署信息」卡片里填入 GitHub Token 即可恢复',
      checked_at: '2026-12-03T13:00:00+08:00',
    },
    ...overrides,
  }
}

describe('deploy card github token', () => {
  it('ignores a deployment request that finishes after the session changes', async () => {
    const store = useDashboardStore()
    await unlock(store)
    let finishOldRequest
    fetch.mockImplementationOnce(() => new Promise((resolve) => { finishOldRequest = resolve }))
    const oldRequest = store.loadDeployInfo()
    const { signal } = fetch.mock.lastCall[1]

    await unlock(store)
    expect(signal.aborted).toBe(true)
    finishOldRequest({ status: 401, ok: false })
    await oldRequest
    expect(store.isUnlocked).toBe(true)
    expect(store.deploy.loading).toBe(false)
  })

  it('shows the 403 hint and saves a pasted token through /api/update-config', async () => {
    const store = useDashboardStore()
    await unlock(store)
    seedDeploy(store)

    const calls = []
    fetch.mockImplementation(async (url, init = {}) => {
      calls.push({ url: String(url), body: init.body ? JSON.parse(init.body) : null })
      if (String(url) === '/api/update-config') {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            status: 'success',
            github_token_set: true,
            github_token_hint: 'ghp_…6789',
            github_token_source: 'file',
          }),
        }
      }
      return {
        ok: true,
        status: 200,
        json: async () => ({
          repo: 'zhu748/lajdnsma',
          branch: 'main',
          commit: 'abcdef1234567890',
          commit_short: 'abcdef1',
          source: 'git',
          github_token_set: true,
          github_token_hint: 'ghp_…6789',
          github_token_source: 'file',
          upstream: { status: 'identical', commit: 'abcdef1234567890', commit_short: 'abcdef1', message: '', ahead_by: 0, behind_by: 0, error: '', checked_at: '' },
        }),
      }
    })

    wrapper = mount(DeploymentInfo)
    await nextTick()

    expect(wrapper.text()).toContain('未配置')
    expect(wrapper.text()).toContain('403')
    expect(wrapper.find('.deploy-token__error').exists()).toBe(false)
    // 未配置时没有「清除」按钮
    expect(wrapper.findAll('button').some((b) => b.text() === '清除')).toBe(false)

    await wrapper.get('.deploy-token__input').setValue('ghp_abcdefghijklmnopqrstuvwxyz0123456789')
    const saveButton = wrapper.findAll('button').find((b) => b.text() === '保存')
    await saveButton.trigger('click')
    await flushPromises()

    const posted = calls.find((c) => c.url === '/api/update-config')
    expect(posted).toBeTruthy()
    expect(posted.body).toMatchObject({ key: 'github_token', value: 'ghp_abcdefghijklmnopqrstuvwxyz0123456789' })

    // 保存后立即重新比对，状态变成已配置
    expect(calls.some((c) => c.url.includes('/api/deploy-info?check=1'))).toBe(true)
    expect(wrapper.text()).toContain('已配置')
    expect(wrapper.text()).toContain('ghp_…6789')
    expect(wrapper.find('.deploy-token__error').exists()).toBe(false)
  })

  it('marks an environment-provided token and clears a saved one', async () => {
    const store = useDashboardStore()
    await unlock(store)
    seedDeploy(store, {
      githubTokenSet: true,
      githubTokenHint: 'ghp_…wxyz',
      githubTokenSource: 'env',
    })

    const calls = []
    fetch.mockImplementation(async (url, init = {}) => {
      calls.push({ url: String(url), body: init.body ? JSON.parse(init.body) : null })
      if (String(url) === '/api/update-config') {
        return { ok: true, status: 200, json: async () => ({ status: 'success' }) }
      }
      return {
        ok: true,
        status: 200,
        json: async () => ({
          repo: 'zhu748/lajdnsma',
          branch: 'main',
          commit_short: 'abcdef1',
          github_token_set: false,
          github_token_hint: '',
          github_token_source: 'none',
          upstream: null,
        }),
      }
    })

    wrapper = mount(DeploymentInfo)
    await nextTick()

    expect(wrapper.text()).toContain('环境变量')
    expect(wrapper.text()).toContain('当前生效的是环境变量')

    const clearButton = wrapper.findAll('button').find((b) => b.text() === '清除')
    expect(clearButton).toBeTruthy()
    await clearButton.trigger('click')
    await flushPromises()

    const posted = calls.find((c) => c.url === '/api/update-config')
    expect(posted.body).toMatchObject({ key: 'github_token', value: '' })
    expect(wrapper.text()).toContain('未配置')
  })

  it('surfaces a validation error from the server without clearing the input', async () => {
    const store = useDashboardStore()
    await unlock(store)
    seedDeploy(store)

    fetch.mockImplementation(async (url) => {
      if (String(url) === '/api/update-config') {
        return { ok: false, status: 422, json: async () => ({ detail: '参数格式错误：GitHub Token 长度应在 20 到 255 之间' }) }
      }
      return { ok: true, status: 200, json: async () => ({}) }
    })

    wrapper = mount(DeploymentInfo)
    await nextTick()

    await wrapper.get('.deploy-token__input').setValue('ghp_short')
    await wrapper.findAll('button').find((b) => b.text() === '保存').trigger('click')
    await flushPromises()

    expect(wrapper.get('.deploy-token__error').text()).toContain('长度应在 20 到 255 之间')
    expect(wrapper.get('.deploy-token__input').element.value).toBe('ghp_short')
  })
})

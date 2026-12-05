import { ref } from 'vue'
import { withTimeoutSignal } from '@/services/http'
import { defaultDeploy } from './defaults'

// Deployment metadata & GitHub upstream commit comparison slice.
export function createDeploySlice({ isUnlocked, authHeaders, handleUnauthorized }) {
  const deploy = ref(defaultDeploy())
  let active = null

  function resetDeploy() {
    active?.controller.abort()
    active = null
    deploy.value = defaultDeploy()
  }

  function loadDeployInfo(force = false) {
    if (!isUnlocked.value) return null
    if (active && !force) return active.promise
    active?.controller.abort()
    const operation = { controller: new AbortController(), promise: null }
    active = operation
    deploy.value = { ...deploy.value, loading: true, error: '' }
    operation.promise = withTimeoutSignal(
      { signal: operation.controller.signal, timeoutMsg: '部署信息请求超时' },
      async (signal) => {
        const response = await fetch(`/api/deploy-info${force ? '?check=1' : ''}`, {
          headers: authHeaders(),
          credentials: 'same-origin',
          signal,
        })
        if (active !== operation) return null
        if (response.status === 401) {
          handleUnauthorized()
          return null
        }
        if (!response.ok) throw new Error(`HTTP ${response.status}`)
        const data = await response.json()
        if (active !== operation) return null
        deploy.value = {
          repo: data.repo || '',
          branch: data.branch || '',
          commit: data.commit || '',
          commitShort: data.commit_short || '',
          commitTime: data.commit_time || '',
          source: data.source || '',
          githubTokenSet: Boolean(data.github_token_set),
          githubTokenHint: data.github_token_hint || '',
          githubTokenSource: data.github_token_source || '',
          upstream: data.upstream || null,
          loading: false,
          error: '',
        }
        return deploy.value
      }
    ).catch((error) => {
      if (active !== operation) {
        return null
      }
      deploy.value = {
        ...deploy.value,
        loading: false,
        error: error.message || '获取部署信息失败',
      }
      return null
    }).finally(() => {
      if (active === operation) active = null
    })
    return operation.promise
  }

  return { deploy, resetDeploy, loadDeployInfo }
}

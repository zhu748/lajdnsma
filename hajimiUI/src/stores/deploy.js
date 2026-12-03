import { ref } from 'vue'
import { defaultDeploy } from './defaults'

// Deployment metadata & GitHub upstream commit comparison slice.
export function createDeploySlice({ isUnlocked, authHeaders, handleUnauthorized }) {
  const deploy = ref(defaultDeploy())

  function resetDeploy() {
    deploy.value = defaultDeploy()
  }

  async function loadDeployInfo(force = false) {
    if (!isUnlocked.value) return null
    deploy.value = { ...deploy.value, loading: true, error: '' }
    try {
      const response = await fetch(`/api/deploy-info${force ? '?check=1' : ''}`, {
        headers: authHeaders(),
        credentials: 'same-origin',
      })
      if (response.status === 401) {
        handleUnauthorized()
        return null
      }
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const data = await response.json()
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
    } catch (error) {
      deploy.value = {
        ...deploy.value,
        loading: false,
        error: error.message || '获取部署信息失败',
      }
      return null
    }
  }

  return { deploy, resetDeploy, loadDeployInfo }
}

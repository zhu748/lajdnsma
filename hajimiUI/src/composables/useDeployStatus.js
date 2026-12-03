import { computed } from 'vue'

// Shared deployment status presentation for AppSidebar and DeploymentInfo.
export function useDeployStatus(store, { emptyStatus = '' } = {}) {
  const deploy = computed(() => store.deploy)
  const upstream = computed(() => deploy.value.upstream)

  const branchLabel = computed(() => deploy.value.branch || '—')
  const compactBranchLabel = computed(() => {
    const branch = deploy.value.branch
    if (!branch) return '检查分支'
    return deploy.value.commitShort ? `${branch} · ${deploy.value.commitShort}` : branch
  })

  const statusText = computed(() => {
    if (deploy.value.loading) return '检查中…'
    if (deploy.value.error) return '无法检查'
    if (!upstream.value) return emptyStatus
    const status = upstream.value.status
    if (status === 'identical') return '已是最新'
    if (status === 'behind') return `落后 ${upstream.value.behind_by} 个提交`
    if (status === 'ahead') return `领先 ${upstream.value.ahead_by} 个提交`
    if (status === 'diverged') return emptyStatus ? '与上游提交不一致' : '与上游不一致'
    return upstream.value.error ? '无法比对' : emptyStatus ? '未比对' : ''
  })

  const statusTone = computed(() => {
    if (deploy.value.loading) return 'muted'
    if (deploy.value.error) return 'warn'
    const status = upstream.value?.status
    if (status === 'identical') return 'ok'
    if (status === 'behind' || status === 'diverged') return 'warn'
    return 'muted'
  })

  const tooltipTitle = computed(() => {
    const lines = []
    if (deploy.value.repo) lines.push(`仓库：${deploy.value.repo}`)
    if (deploy.value.branch) lines.push(`分支：${deploy.value.branch}`)
    if (deploy.value.commitShort) lines.push(`本地提交：${deploy.value.commitShort}`)
    if (upstream.value?.commit_short) lines.push(`上游提交：${upstream.value.commit_short}`)
    if (upstream.value?.message) lines.push(`上游最新：${upstream.value.message}`)
    if (upstream.value?.error) lines.push(upstream.value.error)
    if (deploy.value.error) lines.push(deploy.value.error)
    lines.push('点击检查是否最新')
    return lines.join('\n')
  })

  const detailLine = computed(() => {
    const parts = []
    if (upstream.value?.message) parts.push(`上游最新：${upstream.value.message}`)
    if (upstream.value?.error) parts.push(upstream.value.error)
    if (deploy.value.error) parts.push(deploy.value.error)
    if (!parts.length && upstream.value?.checked_at) {
      parts.push(`检查于 ${upstream.value.checked_at}`)
    }
    return parts.join(' · ')
  })

  function checkDeploy() {
    store.loadDeployInfo(true)
  }

  return {
    deploy,
    upstream,
    branchLabel,
    compactBranchLabel,
    statusText,
    statusTone,
    tooltipTitle,
    detailLine,
    checkDeploy,
  }
}

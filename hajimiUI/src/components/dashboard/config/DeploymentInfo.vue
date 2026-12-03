<script setup>
import { useDashboardStore } from '../../../stores/dashboard'
import { computed } from 'vue'
import AppIcon from '../../ui/AppIcon.vue'

const dashboardStore = useDashboardStore()

const deploy = computed(() => dashboardStore.deploy)
const branchLabel = computed(() => deploy.value.branch || '—')
const commitLabel = computed(() => deploy.value.commitShort || '未知')
const upstream = computed(() => deploy.value.upstream)
// 上游比对结果由后端原样透传，字段保持 snake_case
const upstreamCommit = computed(() => upstream.value?.commit_short || '—')

const statusTone = computed(() => {
  if (deploy.value.loading) return 'muted'
  if (deploy.value.error) return 'warn'
  const status = upstream.value?.status
  if (status === 'identical') return 'ok'
  if (status === 'behind' || status === 'diverged') return 'warn'
  return 'muted'
})

const statusText = computed(() => {
  if (deploy.value.loading) return '检查中…'
  if (deploy.value.error) return '无法检查'
  if (!upstream.value) return '尚未检查'
  const status = upstream.value.status
  if (status === 'identical') return '已是最新'
  if (status === 'behind') return `落后 ${upstream.value.behind_by} 个提交`
  if (status === 'ahead') return `领先 ${upstream.value.ahead_by} 个提交`
  if (status === 'diverged') return '与上游提交不一致'
  return upstream.value.error ? '无法比对' : '未比对'
})

const detail = computed(() => {
  const parts = []
  if (upstream.value?.message) parts.push(`上游最新：${upstream.value.message}`)
  if (upstream.value?.error) parts.push(upstream.value.error)
  if (deploy.value.error) parts.push(deploy.value.error)
  if (!parts.length && upstream.value?.checked_at) parts.push(`检查于 ${upstream.value.checked_at}`)
  return parts.join(' · ')
})

function refresh() {
  dashboardStore.loadDeployInfo(true)
}
</script>

<template>
  <div class="card">
    <div class="card__header">
      <div>
        <div class="card__title">部署信息</div>
        <div class="card__subtitle">当前运行的分支与提交，可随时与 GitHub 上游比对是否最新。</div>
      </div>
      <div class="deploy-head">
        <span class="pill" :class="`pill--${statusTone === 'ok' ? 'success' : statusTone === 'warn' ? 'warning' : 'accent'}`">
          <span class="pill__dot" />
          {{ statusText }}
        </span>
        <button
          type="button"
          class="btn btn--secondary btn--sm"
          :disabled="deploy.loading"
          @click="refresh"
        >
          <AppIcon name="refresh" :size="13" />
          <span>{{ deploy.loading ? '检查中…' : '检查更新' }}</span>
        </button>
      </div>
    </div>
    <div class="deploy-grid">
      <div class="deploy-cell">
        <div class="deploy-cell__label">分支</div>
        <div class="deploy-cell__value mono">{{ branchLabel }}</div>
      </div>
      <div class="deploy-cell">
        <div class="deploy-cell__label">本地提交</div>
        <div class="deploy-cell__value mono tabular">{{ commitLabel }}</div>
      </div>
      <div class="deploy-cell">
        <div class="deploy-cell__label">上游最新提交</div>
        <div class="deploy-cell__value mono tabular">{{ upstreamCommit }}</div>
      </div>
      <div class="deploy-cell">
        <div class="deploy-cell__label">上游仓库</div>
        <div class="deploy-cell__value mono">{{ deploy.repo || '—' }}</div>
      </div>
    </div>
    <div v-if="detail" class="deploy-detail">{{ detail }}</div>
  </div>
</template>

<style scoped>
.deploy-head {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.deploy-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.deploy-cell {
  padding: 16px 20px;
  border-right: 1px solid var(--border-subtle);
  border-bottom: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.deploy-cell:nth-child(2n) {
  border-right: none;
}

.deploy-cell__label {
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.deploy-cell__value {
  font-size: var(--fs-lg);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.deploy-detail {
  padding: 10px 20px 14px;
  font-size: var(--fs-xs);
  color: var(--text-subtle);
  border-bottom: none;
  word-break: break-word;
}

@media (max-width: 540px) {
  .deploy-grid {
    grid-template-columns: 1fr;
  }
  .deploy-cell {
    border-right: none;
  }
}
</style>

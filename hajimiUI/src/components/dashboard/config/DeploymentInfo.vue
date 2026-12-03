<script setup>
import { useDashboardStore } from '../../../stores/dashboard'
import { computed, ref } from 'vue'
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

// ---------- GitHub Token（匿名调用被限流时的出口） ----------
const tokenInput = ref('')
const tokenBusy = ref(false)
const tokenError = ref('')

const tokenStateText = computed(() => {
  if (!deploy.value.githubTokenSet) return '未配置'
  const source = deploy.value.githubTokenSource
  const where =
    source === 'env' ? '环境变量' : source === 'file' ? '已保存到本机' : '仅本次运行有效'
  return `已配置 ${deploy.value.githubTokenHint || '****'} · ${where}`
})

const tokenStateClass = computed(() =>
  deploy.value.githubTokenSet ? 'deploy-token__state--ok' : 'deploy-token__state--muted',
)

const tokenPlaceholder = computed(() =>
  deploy.value.githubTokenSet
    ? '粘贴新的 token 可覆盖'
    : '粘贴 GitHub Token（ghp_… 或 github_pat_…）',
)

const tokenHint = computed(() => {
  if (deploy.value.githubTokenSource === 'env') {
    return '当前生效的是环境变量 GITHUB_TOKEN；面板保存的值会被环境变量覆盖。'
  }
  return '只用于比对上游提交，匿名调用每小时仅 60 次；完整 token 不会回显。开启 ENABLE_STORAGE 时保存在本机（权限 0600），否则仅本次运行有效。'
})

async function saveToken() {
  const value = tokenInput.value.trim()
  if (!value || tokenBusy.value) return
  tokenBusy.value = true
  tokenError.value = ''
  try {
    await dashboardStore.updateConfig('githubToken', value)
    tokenInput.value = ''
    dashboardStore.notify('GitHub Token 已保存，正在重新比对上游', 2600)
    await dashboardStore.loadDeployInfo(true)
  } catch (error) {
    tokenError.value = error.message || '保存失败'
  } finally {
    tokenBusy.value = false
  }
}

async function clearToken() {
  if (tokenBusy.value) return
  tokenBusy.value = true
  tokenError.value = ''
  try {
    await dashboardStore.updateConfig('githubToken', '')
    dashboardStore.notify('GitHub Token 已清除', 2600)
    await dashboardStore.loadDeployInfo(true)
  } catch (error) {
    tokenError.value = error.message || '清除失败'
  } finally {
    tokenBusy.value = false
  }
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
    <div class="deploy-token">
      <div class="deploy-token__head">
        <div class="deploy-token__title">
          <AppIcon name="keys" :size="12" />
          <span>GitHub Token</span>
          <span class="deploy-token__state" :class="tokenStateClass">{{ tokenStateText }}</span>
        </div>
        <button
          v-if="deploy.githubTokenSet"
          type="button"
          class="btn btn--ghost btn--sm"
          :disabled="tokenBusy"
          @click="clearToken"
        >清除</button>
      </div>
      <div class="deploy-token__row">
        <input
          v-model="tokenInput"
          type="password"
          class="deploy-token__input"
          :placeholder="tokenPlaceholder"
          autocomplete="off"
          spellcheck="false"
          @keyup.enter="saveToken"
        />
        <button
          type="button"
          class="btn btn--primary btn--sm"
          :disabled="tokenBusy || !tokenInput.trim()"
          @click="saveToken"
        >
          <AppIcon name="check" :size="13" />
          <span>{{ tokenBusy ? '保存中…' : '保存' }}</span>
        </button>
      </div>
      <div v-if="tokenError" class="deploy-token__error">{{ tokenError }}</div>
      <div class="deploy-token__hint">{{ tokenHint }}</div>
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

.deploy-token {
  padding: 14px 20px 16px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.deploy-token__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.deploy-token__title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: var(--fs-sm);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  flex-wrap: wrap;
}

.deploy-token__state {
  font-size: var(--fs-xs);
  font-weight: var(--fw-regular);
  padding: 1px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-subtle);
}

.deploy-token__state--ok {
  color: var(--success-strong);
  border-color: var(--success-strong);
}

.deploy-token__state--muted {
  color: var(--text-muted);
}

.deploy-token__row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.deploy-token__input {
  flex: 1;
  min-width: 0;
  height: 34px;
  padding: 0 10px;
  border-radius: var(--r-sm);
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text-strong);
  font-size: var(--fs-sm);
}

.deploy-token__input:focus {
  outline: none;
  border-color: var(--accent);
}

.deploy-token__error {
  font-size: var(--fs-xs);
  color: var(--danger-strong);
}

.deploy-token__hint {
  font-size: var(--fs-xs);
  color: var(--text-subtle);
  line-height: 1.5;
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

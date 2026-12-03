<script setup>
import { exact } from '../../../services/format'
import AppDialog from '../../ui/AppDialog.vue'
import AppIcon from '../../ui/AppIcon.vue'
import { computed, ref, onMounted, onUnmounted } from 'vue'
import { useDashboardStore } from '../../../stores/dashboard'

const dashboardStore = useDashboardStore()
const showModelsModal = ref(false)
const modelQuery = ref('')

const modelsList = computed(() => {
  try {
    const q = modelQuery.value.trim().toLowerCase()
    const models = dashboardStore.availableModels || []
    const standardModels = []
    const searchModels = []
    models.forEach((m) => {
      if (m === 'all') return
      const formatted = m.replace('models/', '')
      if (q && !formatted.toLowerCase().includes(q)) return
      if (m.endsWith('-search')) searchModels.push(formatted)
      else standardModels.push(formatted)
    })
    return {
      standard: standardModels,
      search: searchModels,
      total: standardModels.length + searchModels.length,
    }
  } catch {
    return { standard: [], search: [], total: 0 }
  }
})

const nowTick = ref(Date.now())
let tickTimer = null
onMounted(() => {
  tickTimer = setInterval(() => (nowTick.value = Date.now()), 1000)
})
onUnmounted(() => clearInterval(tickTimer))

const lastUpdatedText = computed(() => {
  const t = dashboardStore.lastUpdated
  if (!t) return ''
  if (dashboardStore.lastError) return `更新失败 · 上次同步 ${t.toLocaleTimeString('zh-CN', { hour12: false })}`
  const diff = Math.max(0, Math.floor((nowTick.value - t.getTime()) / 1000))
  if (diff < 5) return '刚刚更新'
  if (diff < 60) return `${diff} 秒前更新`
  return `更新于 ${t.toLocaleTimeString('zh-CN', { hour12: false })}`
})

function fmt(n) {
  if (n == null) return '0'
  if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B'
  if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M'
  if (n >= 1e3) return (n / 1e3).toFixed(1) + 'k'
  return String(n)
}

async function copyModel(name) {
  try {
    await navigator.clipboard.writeText(name)
    dashboardStore.notify(`已复制模型名 ${name}`)
  } catch {
    dashboardStore.notify('复制失败，请手动选中复制')
  }
}
</script>

<template>
  <div class="card">
    <div v-if="!dashboardStore.status.enableVertex" class="stats-grid">
      <div class="kpi">
        <div class="kpi__head">
          <span class="kpi__icon kpi__icon--stone">
            <AppIcon name="keys" :size="14" />
          </span>
          <div class="kpi__label">密钥池规模</div>
        </div>
        <div class="kpi__value tabular" :title="exact(dashboardStore.status.keyCount)">
          {{ dashboardStore.status.keyCount }}
        </div>
        <div class="kpi__hint">当前有效配置密钥</div>
      </div>

      <button
        type="button"
        class="kpi kpi--clickable"
        @click="showModelsModal = true"
        aria-label="查看可用模型"
      >
        <div class="kpi__head">
          <span class="kpi__icon kpi__icon--accent">
            <AppIcon name="sparkles" :size="14" />
          </span>
          <div class="kpi__label">可用模型</div>
        </div>
        <div class="kpi__value tabular" :title="exact(dashboardStore.status.modelCount)">
          {{ dashboardStore.status.modelCount }}
        </div>
        <div class="kpi__hint kpi__hint--action">
          <span>浏览完整模型目录</span>
          <AppIcon name="arrow-right" :size="12" />
        </div>
      </button>

      <div class="kpi">
        <div class="kpi__head">
          <span class="kpi__icon kpi__icon--info">
            <AppIcon name="monitor" :size="14" />
          </span>
          <div class="kpi__label">上游完成 · 本统计周期</div>
        </div>
        <div class="kpi__value tabular" :title="exact(dashboardStore.status.last24hCalls)">
          {{ fmt(dashboardStore.status.last24hCalls) }}
        </div>
        <div class="kpi__hint kpi__hint--split tabular">
          <span class="kpi-sub">近 1 小时 <span :title="exact(dashboardStore.status.hourlyCalls)">{{ fmt(dashboardStore.status.hourlyCalls) }}</span></span>
          <span class="kpi-sub-sep" aria-hidden="true">·</span>
          <span class="kpi-sub">近 1 分钟 <span :title="exact(dashboardStore.status.minuteCalls)">{{ fmt(dashboardStore.status.minuteCalls) }}</span></span>
        </div>
      </div>

      <div class="kpi">
        <div class="kpi__head">
          <span class="kpi__icon kpi__icon--amber">
            <AppIcon name="cpu" :size="14" />
          </span>
          <div class="kpi__label">令牌消耗 · 本统计周期</div>
        </div>
        <div class="kpi__value tabular" :title="exact(dashboardStore.status.last24hTokens)">
          {{ fmt(dashboardStore.status.last24hTokens) }}
        </div>
        <div class="kpi__hint kpi__hint--split tabular">
          <span class="kpi-sub">近 1 小时 <span :title="exact(dashboardStore.status.hourlyTokens)">{{ fmt(dashboardStore.status.hourlyTokens) }}</span></span>
          <span class="kpi-sub-sep" aria-hidden="true">·</span>
          <span class="kpi-sub">近 1 分钟 <span :title="exact(dashboardStore.status.minuteTokens)">{{ fmt(dashboardStore.status.minuteTokens) }}</span></span>
        </div>
      </div>
    </div>

    <!-- Vertex mode summary -->
    <div v-else class="vertex-info">
      <div class="vertex-info__icon">
        <AppIcon name="cloud" :size="18" />
      </div>
      <div class="vertex-info__body">
        <div class="vertex-info__title">Vertex AI 后端已启用</div>
        <div class="vertex-info__text">
          当前服务正通过 Vertex AI 后端路由。当前面板暂不汇总 Vertex 用量，请在 Google Cloud 控制台查看调用与账单。
        </div>
      </div>
    </div>

    <div class="stats-footer">
      <span class="stats-footer__period">
        本地密钥统计周期开始：{{ dashboardStore.statsPeriodStartedAt ? new Date(dashboardStore.statsPeriodStartedAt).toLocaleString('zh-CN', { hour12: false }) : '等待同步' }}
      </span>
      <div v-if="!dashboardStore.status.enableVertex && lastUpdatedText" class="freshness-bar">
        <span
          class="freshness-bar__dot"
          :class="{ 'freshness-bar__dot--stale': dashboardStore.isRefreshing || dashboardStore.lastError }"
        />
        <span>{{ lastUpdatedText }}</span>
      </div>
    </div>

    <!-- Models modal -->
    <AppDialog v-model="showModelsModal" title="可用模型" width="580px" v-slot="{ close }">
      <div class="modal__header">
        <div>
          <div class="modal__title">可用模型</div>
          <div class="card__subtitle">共 {{ modelsList.total }} 个模型，点击名称即可复制</div>
        </div>
        <button class="btn btn--ghost btn--icon btn--sm" @click="close" aria-label="关闭可用模型窗口">
          <AppIcon name="close" :size="16" />
        </button>
      </div>
      <div class="modal__body" style="max-height:60vh;overflow-y:auto;">
        <div class="mb-4">
          <input
            v-model="modelQuery"
            class="input"
            placeholder="筛选模型名称…"
            aria-label="筛选可用模型"
          >
        </div>
        <div v-if="modelsList.standard.length" class="mb-4">
          <div class="model-group-title">标准模型（{{ modelsList.standard.length }}）</div>
          <div class="chip-grid">
            <button
              v-for="m in modelsList.standard"
              :key="m"
              type="button"
              class="chip mono"
              title="点击复制模型名"
              @click="copyModel(m)"
            >
              {{ m }}
            </button>
          </div>
        </div>
        <div v-if="modelsList.search.length">
          <div class="model-group-title">联网搜索模型（{{ modelsList.search.length }}）</div>
          <div class="chip-grid">
            <button
              v-for="m in modelsList.search"
              :key="m"
              type="button"
              class="chip chip--accent mono"
              title="点击复制模型名"
              @click="copyModel(m)"
            >
              {{ m }}
            </button>
          </div>
        </div>
        <div v-if="!modelsList.total" class="empty-state">
          <div class="empty-state__icon"><AppIcon name="inbox" :size="18" /></div>
          <div class="empty-state__title">{{ modelQuery ? '未找到匹配模型' : '未加载模型' }}</div>
          <div class="empty-state__desc">{{ modelQuery ? '尝试清除筛选词。' : '请检查 API 密钥配置。' }}</div>
        </div>
      </div>
      <div class="modal__footer">
        <button class="btn btn--secondary btn--sm" @click="close">关闭</button>
      </div>
    </AppDialog>
  </div>
</template>

<style scoped>
.stats-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
}

.kpi {
  padding: 22px 22px 20px;
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  text-align: left;
  gap: 8px;
  border-right: 1px solid var(--border-subtle);
  background: transparent;
  color: inherit;
  min-width: 0;
  transition: background var(--dur-fast) var(--ease-out);
}

.kpi:last-child {
  border-right: none;
}

.kpi--clickable {
  cursor: pointer;
}

.kpi--clickable:hover {
  background: color-mix(in srgb, var(--accent-subtle) 50%, transparent);
}

.kpi__head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.kpi__icon {
  width: 28px;
  height: 28px;
  border-radius: 8px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.kpi__icon--stone {
  background: var(--bg-subtle);
  color: var(--text-muted);
}

.kpi__icon--accent {
  background: var(--accent-subtle);
  color: var(--accent-strong);
}

.kpi__icon--info {
  background: var(--info-subtle);
  color: var(--info-strong);
}

.kpi__icon--amber {
  background: var(--warning-subtle);
  color: var(--warning-strong);
}

.kpi__label {
  font-size: var(--fs-xs);
  font-weight: var(--fw-medium);
  color: var(--text-muted);
}

.kpi__value {
  font-family: var(--font-serif);
  font-size: 32px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.025em;
  line-height: 1.1;
}

.kpi__hint {
  font-size: var(--fs-xs);
  color: var(--text-subtle);
  line-height: 1.45;
}

.kpi__hint--split {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 2px 6px;
}

.kpi-sub {
  white-space: nowrap;
}

.kpi-sub-sep {
  color: var(--border-strong);
}

.kpi__hint--action {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--accent-strong);
  font-weight: var(--fw-medium);
}

.stats-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 16px;
  padding: 10px 22px;
  border-top: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.stats-footer__period {
  color: var(--text-subtle);
}

.freshness-bar {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.freshness-bar__dot {
  width: 6px;
  height: 6px;
  border-radius: var(--r-full);
  background: var(--success);
}

.freshness-bar__dot--stale {
  background: var(--warning);
}

.vertex-info {
  display: flex;
  align-items: flex-start;
  gap: 14px;
  padding: 22px;
}

.vertex-info__icon {
  width: 38px;
  height: 38px;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 10px;
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
  color: var(--accent-strong);
  flex-shrink: 0;
}

.vertex-info__title {
  font-size: var(--fs-md);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  margin-bottom: 3px;
}

.vertex-info__text {
  font-size: var(--fs-sm);
  color: var(--text-muted);
  line-height: 1.55;
}

.model-group-title {
  font-size: var(--fs-xs);
  font-weight: var(--fw-semibold);
  color: var(--text-muted);
  margin-bottom: 8px;
}

.chip-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.chip {
  display: inline-flex;
  align-items: center;
  padding: 5px 10px;
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--r-md);
  font-size: var(--fs-xs);
  color: var(--text);
  transition: border-color var(--dur-fast) var(--ease-out), background var(--dur-fast) var(--ease-out);
}

.chip:hover {
  border-color: var(--border-strong);
  background: var(--bg-muted);
}

.chip--accent {
  background: var(--accent-subtle);
  border-color: var(--accent-border);
  color: var(--accent-strong);
}

@media (max-width: 780px) {
  .stats-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .kpi {
    padding: 16px;
  }
  .kpi__value {
    font-size: 27px;
  }
  .kpi:nth-child(2n) {
    border-right: none;
  }
  .kpi:nth-child(-n+2) {
    border-bottom: 1px solid var(--border-subtle);
  }
  .stats-footer {
    padding: 10px 16px;
  }
}

@media (max-width: 640px) {
  .kpi__hint--split {
    flex-direction: column;
    gap: 2px;
  }
  .kpi-sub-sep {
    display: none;
  }
}
</style>

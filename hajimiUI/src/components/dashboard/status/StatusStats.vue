<script setup>
import { computed, ref } from 'vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import ModelChipList from '@/components/ui/ModelChipList.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useClipboard } from '@/composables/useClipboard'
import { useNowTick } from '@/composables/useNowTick'
import { compactNumber, dateTime, exact, timeOnly } from '@/services/format'

const dashboardStore = useDashboardStore()
const { copy } = useClipboard({ notify: dashboardStore.notify })

const showModelsModal = ref(false)
const modelQuery = ref('')

const modelsList = computed(() => {
  try {
    const q = modelQuery.value.trim().toLowerCase()
    const standard = []
    const search = []
    for (const m of dashboardStore.availableModels || []) {
      if (m === 'all') continue
      const formatted = m.replace('models/', '')
      if (q && !formatted.toLowerCase().includes(q)) continue
      if (m.endsWith('-search')) search.push(formatted)
      else standard.push(formatted)
    }
    return { standard, search, total: standard.length + search.length }
  } catch {
    return { standard: [], search: [], total: 0 }
  }
})

const shouldTick = computed(
  () => Boolean(dashboardStore.lastUpdated && !dashboardStore.lastError && !dashboardStore.status.enableVertex)
)
const nowTick = useNowTick(shouldTick, 1000)

const lastUpdatedText = computed(() => {
  const t = dashboardStore.lastUpdated
  if (!t) return ''
  if (dashboardStore.lastError) return `更新失败 · 上次同步 ${timeOnly(t)}`
  const diff = Math.max(0, Math.floor((nowTick.value - t.getTime()) / 1000))
  if (diff < 5) return '刚刚更新'
  if (diff < 60) return `${diff} 秒前更新`
  return `更新于 ${timeOnly(t)}`
})

function copyModel(name) {
  copy(name, {
    successMessage: `已复制模型名 ${name}`,
    errorMessage: '复制失败，请手动选中复制',
  })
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
        aria-label="查看可用模型"
        @click="showModelsModal = true"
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
          {{ compactNumber(dashboardStore.status.last24hCalls) }}
        </div>
        <div class="kpi__hint kpi__hint--split tabular">
          <span class="kpi-sub">
            近 1 小时 <span :title="exact(dashboardStore.status.hourlyCalls)">{{ compactNumber(dashboardStore.status.hourlyCalls) }}</span>
          </span>
          <span class="kpi-sub-sep" aria-hidden="true">·</span>
          <span class="kpi-sub">
            近 1 分钟 <span :title="exact(dashboardStore.status.minuteCalls)">{{ compactNumber(dashboardStore.status.minuteCalls) }}</span>
          </span>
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
          {{ compactNumber(dashboardStore.status.last24hTokens) }}
        </div>
        <div class="kpi__hint kpi__hint--split tabular">
          <span class="kpi-sub">
            近 1 小时 <span :title="exact(dashboardStore.status.hourlyTokens)">{{ compactNumber(dashboardStore.status.hourlyTokens) }}</span>
          </span>
          <span class="kpi-sub-sep" aria-hidden="true">·</span>
          <span class="kpi-sub">
            近 1 分钟 <span :title="exact(dashboardStore.status.minuteTokens)">{{ compactNumber(dashboardStore.status.minuteTokens) }}</span>
          </span>
        </div>
      </div>
    </div>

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
        本地密钥统计周期开始：{{ dashboardStore.statsPeriodStartedAt ? dateTime(dashboardStore.statsPeriodStartedAt) : '等待同步' }}
      </span>
      <div v-if="!dashboardStore.status.enableVertex && lastUpdatedText" class="freshness-bar">
        <span
          class="freshness-bar__dot"
          :class="{ 'freshness-bar__dot--stale': dashboardStore.isRefreshing || dashboardStore.lastError }"
        />
        <span>{{ lastUpdatedText }}</span>
      </div>
    </div>

    <AppDialog v-model="showModelsModal" title="可用模型" width="580px" v-slot="{ close }">
      <div class="modal__header">
        <div>
          <div class="modal__title">可用模型</div>
          <div class="card__subtitle">共 {{ modelsList.total }} 个模型，点击名称即可复制</div>
        </div>
        <button class="btn btn--ghost btn--icon btn--sm" aria-label="关闭可用模型窗口" @click="close">
          <AppIcon name="close" :size="16" />
        </button>
      </div>
      <div class="modal__body" style="max-height: 60vh; overflow-y: auto;">
        <div class="mb-4">
          <input
            v-model="modelQuery"
            class="input"
            placeholder="筛选模型名称…"
            aria-label="筛选可用模型"
          >
        </div>
        <ModelChipList
          :standard="modelsList.standard"
          :search="modelsList.search"
          :empty-title="modelQuery ? '未找到匹配模型' : '未加载模型'"
          :empty-desc="modelQuery ? '尝试清除筛选词。' : '请检查 API 密钥配置。'"
          @select="copyModel"
        />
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

.kpi__hint--action :deep(.app-icon) {
  transition: transform var(--dur-fast) var(--ease-out);
}

.kpi--clickable:hover .kpi__hint--action :deep(.app-icon) {
  transform: translateX(3px);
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

@media (max-width: 780px) {
  .stats-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .kpi {
    padding: 15px 14px;
    gap: 6px;
  }

  .kpi__head {
    gap: 6px;
  }

  .kpi__icon {
    width: 24px;
    height: 24px;
    border-radius: 7px;
  }

  .kpi__label {
    font-size: 11px;
    line-height: 1.3;
    word-break: keep-all;
  }

  .kpi__value {
    font-size: 26px;
  }

  .kpi:nth-child(2n) {
    border-right: none;
  }

  .kpi:nth-child(-n + 2) {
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

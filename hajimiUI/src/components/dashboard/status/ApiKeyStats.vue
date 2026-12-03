<script setup>
import { computed, defineAsyncComponent, ref, watch } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import PaginationBar from '@/components/ui/PaginationBar.vue'
import KeyDetailDialog from './KeyDetailDialog.vue'
import KeyTestDialog from './KeyTestDialog.vue'
import KeyBatchDialogs from './KeyBatchDialogs.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { compactNumber, exact, formatMoment } from '@/services/format'

const ApiCallsChart = defineAsyncComponent(() => import('./ApiCallsChart.vue'))

const dashboardStore = useDashboardStore()

// ---------- UI & dialog state ----------
const showTable = ref(true)
const collapsedKeys = ref({})
const isTesting = ref(false)
const detailStat = ref(null)

const dialogState = ref({
  add: false,
  test: false,
  clear: false,
  export: false,
  detail: false,
})

function openDialog(name) {
  Object.keys(dialogState.value).forEach((k) => {
    dialogState.value[k] = false
  })
  dialogState.value[name] = true
}

function openDetail(stat) {
  detailStat.value = stat
  openDialog('detail')
}

function handleKeyEnabled(keyId) {
  const target =
    dashboardStore.apiKeyStats.find((s) => s.api_key === keyId) || detailStat.value
  if (!target) return
  target.disabled = false
  target.disabled_status = null
  target.disabled_at = null
  target.disabled_reason = null
}

// ---------- Table & derived metrics ----------
const currentPage = ref(1)
const pageSize = 10

const filteredKeys = computed(() =>
  dashboardStore.apiKeyStats.filter(
    (stat) => dashboardStore.selectedModel === 'all' || stat.model_stats?.[dashboardStore.selectedModel]
  )
)
const totalPages = computed(() => Math.max(1, Math.ceil(filteredKeys.value.length / pageSize)))

watch(totalPages, (tp) => {
  if (currentPage.value > tp) currentPage.value = tp
})

function sortModelStats(stat) {
  return Object.entries(stat.model_stats || {})
    .map(([m, d]) => ({ m, calls: d.calls || 0, tokens: d.tokens || 0 }))
    .sort((a, b) => b.calls - a.calls)
}

// 预计算当前页每行的模型列表，避免模板中重复 Object.entries + sort。
const pageRows = computed(() => {
  const start = (currentPage.value - 1) * pageSize
  return filteredKeys.value.slice(start, start + pageSize).map((stat) => ({
    stat,
    models: sortModelStats(stat),
  }))
})

const totalCalls = computed(() =>
  dashboardStore.apiKeyStats.reduce((s, k) => s + (k.calls_24h || 0), 0)
)
const totalTokens = computed(() =>
  dashboardStore.apiKeyStats.reduce((s, k) => s + (k.total_tokens || 0), 0)
)
const disabledCount = computed(
  () => dashboardStore.apiKeyStats.filter((stat) => stat.disabled).length
)

function disabledTitle(stat) {
  if (!stat?.disabled) return ''
  const status = stat.disabled_status || 403
  const reason = stat.disabled_reason || '上游认证失败或权限不足'
  const at = stat.disabled_at ? `（${formatMoment(stat.disabled_at)}）` : ''
  return `上游返回 HTTP ${status}：${reason}${at}。该密钥已禁用，不再参与轮换。`
}

function usageClass(stat) {
  const p = stat.usage_percent || 0
  if (p >= 85) return 'usage-bar--danger'
  if (p >= 60) return 'usage-bar--warning'
  return 'usage-bar--ok'
}

function usageLabel(stat) {
  const p = Math.round(stat.usage_percent || 0)
  return p > 0 ? `${p}%` : '—'
}

function toggleModels(keyId) {
  collapsedKeys.value[keyId] = !collapsedKeys.value[keyId]
}
</script>

<template>
  <div v-if="!dashboardStore.status.enableVertex" class="card">
    <div class="card__header">
      <div>
        <div class="card__title">API 密钥池</div>
        <div class="card__subtitle tabular">
          {{ dashboardStore.apiKeyStats.length }} 个密钥 · 本周期调用
          <span :title="exact(totalCalls)">{{ compactNumber(totalCalls) }}</span> 次 · 令牌
          <span :title="exact(totalTokens)">{{ compactNumber(totalTokens) }}</span>
          <span v-if="disabledCount" class="key-count__disabled">
            · {{ disabledCount }} 枚已禁用
          </span>
        </div>
      </div>

      <div class="row card__actions">
        <button type="button" class="btn btn--primary btn--sm" @click="openDialog('add')">+ 添加</button>
        <button type="button" class="btn btn--secondary btn--sm" :disabled="isTesting" @click="openDialog('test')">
          {{ isTesting ? '测试中…' : '测试' }}
        </button>
        <button type="button" class="btn btn--secondary btn--sm" @click="openDialog('clear')">清除无效</button>
        <button type="button" class="btn btn--secondary btn--sm" @click="openDialog('export')">导出</button>
        <button
          type="button"
          class="btn btn--ghost btn--sm btn--icon"
          :title="showTable ? '收起' : '展开'"
          :aria-label="showTable ? '收起密钥列表' : '展开密钥列表'"
          @click="showTable = !showTable"
        >
          <AppIcon :name="showTable ? 'chevron-down' : 'chevron-right'" :size="15" />
        </button>
      </div>
    </div>

    <div class="key-toolbar">
      <div class="key-toolbar__filter">
        <label for="key-model-filter" class="field__label">按模型筛选</label>
        <select
          id="key-model-filter"
          v-model="dashboardStore.selectedModel"
          class="select key-toolbar__select"
          @change="currentPage = 1"
        >
          <option value="all">全部模型</option>
          <option v-for="m in dashboardStore.availableModels.filter((m) => m !== 'all')" :key="m">
            {{ m }}
          </option>
        </select>
      </div>
      <span class="key-toolbar__note">
        额度根据本地周期内成功调用与配置上限估算，上游实际剩余额度请以提供方为准。
      </span>
    </div>

    <div v-if="showTable">
      <div
        v-if="dashboardStore.timeSeriesData.calls.length || dashboardStore.timeSeriesData.tokens.length"
        class="key-chart-band"
      >
        <ApiCallsChart height="190px" />
      </div>

      <div
        v-if="pageRows.length"
        class="key-table-scroll"
        role="region"
        aria-label="密钥用量，可左右滚动查看更多"
        tabindex="0"
      >
        <table class="table key-table">
          <thead>
            <tr>
              <th>密钥</th>
              <th class="col-num">本周期调用</th>
              <th class="col-num">令牌</th>
              <th style="width: 150px;">本地额度估算</th>
              <th>模型分布</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="{ stat, models } in pageRows" :key="stat.api_key">
              <tr class="key-row" :class="{ 'key-row--disabled': stat.disabled }">
                <td class="key-col-name" style="font-weight: 500; color: var(--text-strong);">
                  <div class="key-name">
                    <span class="key-name__text mono" :title="stat.api_key">{{ stat.api_key }}</span>
                    <span
                      v-if="stat.disabled"
                      class="key-name__badge key-name__badge--name"
                      :title="disabledTitle(stat)"
                    >
                      {{ stat.disabled_status || 403 }}<span class="key-name__badge-text"> 已禁用</span>
                    </span>
                    <button
                      type="button"
                      class="btn btn--ghost btn--xs key-name__view"
                      :aria-label="`查看密钥 ${stat.api_key} 的详情`"
                      @click="openDetail(stat)"
                    >
                      <AppIcon name="eye" :size="12" />
                      <span>查看</span>
                    </button>
                  </div>
                </td>
                <td class="col-num mono tabular key-col-calls" :title="exact(stat.calls_24h)">
                  {{ compactNumber(stat.calls_24h) }}
                </td>
                <td class="col-num mono tabular key-col-tokens" :title="exact(stat.total_tokens)">
                  {{ compactNumber(stat.total_tokens) }}
                </td>
                <td class="key-col-quota">
                  <div class="usage-cell">
                    <div class="usage-bar" :title="`${stat.calls_24h}/${stat.limit || 0} 次本地额度估算`">
                      <div
                        class="usage-bar__fill"
                        :class="usageClass(stat)"
                        :style="{ width: Math.min(100, stat.usage_percent || 0) + '%' }"
                      />
                    </div>
                    <span class="usage-cell__label mono tabular">{{ usageLabel(stat) }}</span>
                  </div>
                </td>
                <td :class="['key-col-models', { 'key-col-models--blocked': stat.disabled }]">
                  <span
                    v-if="stat.disabled"
                    class="key-name__badge key-name__badge--cell"
                    :title="disabledTitle(stat)"
                  >
                    {{ stat.disabled_status || 403 }} 已禁用
                  </span>
                  <button
                    v-if="models.length && !stat.disabled"
                    type="button"
                    class="btn btn--ghost btn--xs"
                    @click="toggleModels(stat.api_key)"
                  >
                    <span>{{ models.length }} 个模型</span>
                    <AppIcon :name="collapsedKeys[stat.api_key] ? 'chevron-down' : 'chevron-right'" :size="12" />
                  </button>
                  <span v-else-if="!stat.disabled" class="text-subtle">—</span>
                </td>
              </tr>

              <tr v-if="collapsedKeys[stat.api_key]" class="key-subtable-row">
                <td colspan="5" style="padding: 0; border: none;">
                  <div class="model-subtable">
                    <table class="table">
                      <thead>
                        <tr>
                          <th>模型</th>
                          <th class="col-num">调用</th>
                          <th class="col-num">令牌</th>
                        </tr>
                      </thead>
                      <tbody>
                        <tr v-for="m in models" :key="m.m">
                          <td class="mono">{{ m.m }}</td>
                          <td class="col-num mono tabular" :title="exact(m.calls)">{{ compactNumber(m.calls) }}</td>
                          <td class="col-num mono tabular" :title="exact(m.tokens)">{{ compactNumber(m.tokens) }}</td>
                        </tr>
                      </tbody>
                    </table>
                  </div>
                </td>
              </tr>
            </template>
          </tbody>
        </table>
      </div>

      <div v-else class="empty-state">
        <div class="empty-state__icon">
          <AppIcon name="keys" :size="18" />
        </div>
        <div class="empty-state__title">密钥池为空</div>
        <div class="empty-state__desc">点击「+ 添加」导入密钥。</div>
      </div>

      <PaginationBar
        v-model:page="currentPage"
        :total-pages="totalPages"
        prev-label="上一页密钥"
        next-label="下一页密钥"
        icon-only
      />
    </div>
  </div>

  <KeyBatchDialogs
    v-model:add-open="dialogState.add"
    v-model:clear-open="dialogState.clear"
    v-model:export-open="dialogState.export"
  />
  <KeyTestDialog v-model="dialogState.test" @update:testing="isTesting = $event" />
  <KeyDetailDialog
    v-model="dialogState.detail"
    :stat="detailStat"
    @enabled="handleKeyEnabled"
  />
</template>

<style scoped>
.card__actions {
  flex-wrap: wrap;
  justify-content: flex-end;
}

.key-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 16px;
  padding: 12px 20px;
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--border-subtle);
}

.key-toolbar__filter {
  display: flex;
  align-items: center;
  gap: 10px;
}

.key-toolbar__select {
  width: auto;
  min-width: 200px;
  background-color: var(--bg-elevated);
}

.key-toolbar__note {
  font-size: var(--fs-xs);
  color: var(--text-subtle);
}

.key-chart-band {
  border-bottom: 1px solid var(--border-subtle);
}

.key-table-scroll {
  overflow-x: auto;
}

.key-table {
  min-width: 620px;
}

.key-table .col-num,
.key-table thead th.col-num {
  text-align: right;
  white-space: nowrap;
}

.model-subtable {
  padding: 6px 20px 14px 36px;
  background: var(--bg);
  border-bottom: 1px solid var(--border-subtle);
}

.model-subtable .table thead th {
  background: transparent;
  padding: 6px 10px;
}

.model-subtable .table tbody td {
  padding: 7px 10px;
}

.usage-cell {
  display: flex;
  align-items: center;
  gap: 8px;
}

.usage-bar {
  flex: 1;
  height: 6px;
  min-width: 60px;
  background: var(--bg-muted);
  border-radius: var(--r-full);
  overflow: hidden;
  box-shadow: inset 0 1px 1px rgba(28, 24, 19, 0.06);
}

.usage-bar__fill {
  height: 100%;
  border-radius: var(--r-full);
  transition: width var(--dur-base) var(--ease-out);
}

.usage-bar__fill.usage-bar--ok {
  background: var(--accent);
}

.usage-bar__fill.usage-bar--warning {
  background: var(--warning);
}

.usage-bar__fill.usage-bar--danger {
  background: var(--danger);
}

.usage-cell__label {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  min-width: 34px;
  text-align: right;
}

.key-row--disabled {
  background: color-mix(in srgb, var(--danger-subtle) 50%, transparent);
}

.key-row--disabled .key-name__text {
  color: var(--text-muted);
}

.key-name {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.key-name__text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.key-name__view {
  flex: none;
  border: 1px solid transparent;
}

.key-row:hover .key-name__view {
  background: var(--bg-elevated);
  border-color: var(--border);
  color: var(--text-strong);
}

.key-count__disabled {
  color: var(--danger-strong);
  font-weight: 600;
}

.key-name__badge {
  flex: none;
  padding: 1px 6px;
  border-radius: var(--r-sm);
  border: 1px solid var(--danger);
  background: var(--danger-subtle);
  color: var(--danger-strong);
  font-size: var(--fs-xs);
  font-weight: 600;
  line-height: 1.5;
  white-space: nowrap;
}

/* 徽标在桌面端紧跟密钥标识，移动端挪到右侧「模型分布」列（见 680px 断点），
   否则 key 标识 + 查看按钮 + 徽标会把半宽的首列撑破。 */
.key-name__badge--cell {
  display: none;
}

@media (max-width: 768px) {
  .key-toolbar {
    padding: 12px 16px;
  }

  .key-toolbar__filter {
    width: 100%;
  }

  .key-toolbar__select {
    flex: 1;
    min-width: 0;
  }
}

@media (max-width: 680px) {
  .card__actions {
    width: 100%;
    justify-content: flex-start;
  }

  .key-table-scroll {
    overflow-x: visible;
  }

  .key-table {
    min-width: 0;
    display: block;
  }

  .key-table > thead {
    display: none;
  }

  .key-table > tbody {
    display: block;
  }

  .key-row {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px 10px;
    padding: 14px 16px;
    border-bottom: 1px solid var(--border-subtle);
    align-items: center;
  }

  .key-table > tbody > tr:last-child {
    border-bottom: none;
  }

  .key-row > td {
    display: block;
    padding: 0;
    border: none;
    text-align: left !important;
    min-width: 0;
  }

  .key-col-name {
    grid-column: 1 / 2;
    grid-row: 1;
    min-width: 0;
  }

  .key-name__view {
    background: var(--bg-subtle);
    border: 1px solid var(--border-subtle);
  }

  .key-name__badge--name {
    display: none;
  }

  .key-name__badge--cell {
    display: inline-block;
    margin-bottom: 4px;
  }

  .key-col-models {
    grid-column: 2 / 3;
    grid-row: 1;
    justify-self: end;
    text-align: right;
  }

  .key-col-models .btn--ghost {
    background: var(--bg-subtle);
    border: 1px solid var(--border-subtle);
  }

  .key-col-calls,
  .key-col-tokens {
    grid-row: 2;
    padding: 6px 10px !important;
    background: var(--bg);
    border: 1px solid var(--border-subtle) !important;
    border-radius: var(--r-md);
    color: var(--text-strong);
  }

  .key-col-calls::before,
  .key-col-tokens::before {
    display: block;
    font-family: var(--font-sans);
    font-size: 10px;
    color: var(--text-subtle);
    margin-bottom: 2px;
  }

  .key-col-calls::before {
    content: '本周期调用';
  }

  .key-col-tokens::before {
    content: '累计令牌';
  }

  .key-col-quota {
    grid-column: 1 / -1;
    grid-row: 3;
  }

  .key-col-quota::before {
    content: '本地额度估算';
    display: block;
    font-size: 10px;
    color: var(--text-subtle);
    margin-bottom: 4px;
  }

  .key-subtable-row {
    display: block;
    border-bottom: 1px solid var(--border-subtle);
  }

  .key-subtable-row > td {
    display: block;
    width: 100%;
  }

  .model-subtable {
    padding: 8px 14px 12px;
    border-bottom: none;
  }
}
</style>

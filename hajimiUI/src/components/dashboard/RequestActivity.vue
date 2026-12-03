<script setup>
import { computed, ref, watch } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import PaginationBar from '@/components/ui/PaginationBar.vue'
import SearchInput from '@/components/ui/SearchInput.vue'
import RequestInspectorDrawer from './RequestInspectorDrawer.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useNowTick } from '@/composables/useNowTick'
import { dateTime, duration, exact, requestTypeLabel } from '@/services/format'
import { downloadTextFile } from '@/services/download'
import {
  formatParamNum,
  isTruncatedFinish,
  maxOutputTokensVal,
  paramSummaryLine,
  protocolName,
  thinkingLabelText,
  thinkingSourceText,
} from '@/services/requestParams'

const props = defineProps({
  compact: { type: Boolean, default: false },
  limit: { type: Number, default: 20 },
})
const emit = defineEmits(['view-all'])

const store = useDashboardStore()
const query = ref('')
const outcome = ref('all')
const protocol = ref('all')
const backend = ref('all')
const timeRange = ref('all')
const slow = ref(false)
const selectedId = ref(null)
const page = ref(1)

// 仅当存在运行中请求或启用了相对时间窗口筛选时启动 1 秒时钟，闲置时零开销。
const needsLiveTick = computed(
  () =>
    timeRange.value !== 'all' ||
    (store.monitor.requests || []).some((r) => !r.ended_at)
)
const tick = useNowTick(needsLiveTick, 1000)

const elapsed = (r) =>
  r.ended_at ? r.duration_ms : Math.max(r.duration_ms || 0, tick.value - Date.parse(r.received_at))

const filtered = computed(() =>
  (store.monitor.requests || []).filter(
    (r) =>
      (!query.value ||
        [
          r.request_id,
          r.model,
          r.requested_model,
          r.path,
          r.protocol,
          r.finish_reason,
          r.thinking_label,
          r.params?.thinking_label,
          r.params?.protocol,
          r.params?.effective_thinking?.source,
          r.params?.max_output_tokens,
        ]
          .filter((v) => v !== null && v !== undefined && v !== '')
          .join(' ')
          .toLowerCase()
          .includes(query.value.toLowerCase())) &&
      (outcome.value === 'all' || (outcome.value === 'active' ? !r.ended_at : r.outcome === outcome.value)) &&
      (protocol.value === 'all' || protocolName(r) === protocol.value) &&
      (backend.value === 'all' || r.backend === backend.value) &&
      (timeRange.value === 'all' || tick.value - Date.parse(r.received_at) < Number(timeRange.value) * 60000) &&
      (!slow.value || elapsed(r) >= 30000)
  )
)

const pageSize = computed(() => (props.compact ? props.limit : 20))
const pages = computed(() => Math.max(1, Math.ceil(filtered.value.length / pageSize.value)))
const rows = computed(() =>
  props.compact
    ? filtered.value.slice(0, props.limit)
    : filtered.value.slice((page.value - 1) * pageSize.value, page.value * pageSize.value)
)

const selectedRequest = computed(() =>
  selectedId.value ? (store.monitor.requests || []).find((r) => r.request_id === selectedId.value) || null : null
)

const drawerOpen = computed({
  get: () => Boolean(selectedRequest.value),
  set: (v) => {
    if (!v) selectedId.value = null
  },
})

watch([query, outcome, protocol, backend, timeRange, slow], () => {
  page.value = 1
})
watch(pages, (n) => {
  page.value = Math.min(page.value, n)
})

const hasActiveFilters = computed(
  () =>
    Boolean(query.value.trim()) ||
    outcome.value !== 'all' ||
    protocol.value !== 'all' ||
    backend.value !== 'all' ||
    timeRange.value !== 'all' ||
    slow.value
)

function resetFilters() {
  query.value = ''
  outcome.value = 'all'
  protocol.value = 'all'
  backend.value = 'all'
  timeRange.value = 'all'
  slow.value = false
}

function toggleRequest(requestId) {
  selectedId.value = selectedId.value === requestId ? null : requestId
}

function stageTone(r) {
  if (r.outcome === '失败') return 'pill--danger'
  if (r.outcome === '中断') return 'pill--warning'
  if (!r.ended_at) return 'pill--accent'
  return 'pill--success'
}

function download() {
  downloadTextFile(
    JSON.stringify(filtered.value, null, 2),
    'gateway-requests.json',
    'application/json'
  )
  store.notify(`已导出 ${filtered.value.length} 条请求记录`)
}
</script>

<template>
  <section class="section" aria-label="请求记录">
    <div v-if="store.monitor.gap && !compact" role="status" class="banner banner--warning">
      <span>同步期间部分历史已被淘汰，完整上下文请结合服务端日志排查。</span>
    </div>

    <div class="card">
      <div class="card__header">
        <div>
          <h2 class="card__title">
            {{ compact ? '最近请求活动' : '请求追踪' }}
            <span class="pill tabular" style="margin-left: 6px;">{{ filtered.length }}</span>
          </h2>
          <p class="card__subtitle">
            {{
              compact
                ? '点击任意请求编号可查看耗时拆解、上游重试链路与 Token 明细。'
                : `保留当前进程最近 ${store.monitor.history_capacity || 300} 条结束记录与全部运行中请求，每日 15:00 随统计重置清空。`
            }}
          </p>
        </div>

        <div class="row">
          <button
            v-if="compact"
            type="button"
            class="btn btn--secondary btn--sm"
            @click="emit('view-all')"
          >
            <span>查看全部</span>
            <AppIcon name="arrow-right" :size="13" />
          </button>
          <button
            v-else
            type="button"
            class="btn btn--secondary btn--sm"
            :disabled="!filtered.length"
            @click="download"
          >
            <AppIcon name="download" :size="13" />
            <span>导出筛选结果</span>
          </button>
        </div>
      </div>

      <div v-if="!compact" class="request-toolbar">
        <SearchInput
          v-model="query"
          placeholder="搜索请求编号、模型或路径"
          aria-label="搜索请求"
        />
        <div class="toolbar-filters">
          <select
            v-model="outcome"
            class="select toolbar-select"
            :class="{ 'select--active': outcome !== 'all' }"
            aria-label="请求状态"
          >
            <option value="all">全部状态</option>
            <option value="active">运行中</option>
            <option>成功</option>
            <option>失败</option>
            <option>中断</option>
          </select>
          <select
            v-model="protocol"
            class="select toolbar-select"
            :class="{ 'select--active': protocol !== 'all' }"
            aria-label="请求协议"
          >
            <option value="all">全部协议</option>
            <option v-for="p in ['Chat', 'Responses', 'Claude', 'Gemini', 'Embedding']" :key="p">{{ p }}</option>
          </select>
          <select
            v-model="backend"
            class="select toolbar-select"
            :class="{ 'select--active': backend !== 'all' }"
            aria-label="请求后端"
          >
            <option value="all">全部后端</option>
            <option>AI Studio</option>
            <option>Vertex AI</option>
          </select>
          <select
            v-model="timeRange"
            class="select toolbar-select"
            :class="{ 'select--active': timeRange !== 'all' }"
            aria-label="请求时间范围"
          >
            <option value="all">全部保留时间</option>
            <option value="5">最近 5 分钟</option>
            <option value="30">最近 30 分钟</option>
            <option value="60">最近 1 小时</option>
          </select>
          <button
            type="button"
            class="filter-chip"
            :class="{ 'filter-chip--active': slow }"
            :aria-pressed="slow"
            title="只看耗时不少于 30 秒的请求"
            @click="slow = !slow"
          >
            耗时 ≥ 30 秒
          </button>
          <button
            v-if="hasActiveFilters"
            type="button"
            class="btn btn--ghost btn--xs"
            @click="resetFilters"
          >
            重置筛选
          </button>
        </div>
      </div>

      <div class="request-table-wrap" role="region" aria-label="请求列表，可左右滚动" tabindex="0">
        <table v-if="rows.length" class="table request-table">
          <thead>
            <tr>
              <th>请求 / 时间</th>
              <th>模型 / 后端</th>
              <th>阶段</th>
              <th class="col-num">耗时</th>
              <th class="col-num">首输出 / 首正文</th>
              <th class="col-num">结果 Token</th>
              <th class="col-num">尝试</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="r in rows"
              :key="r.request_id"
              :class="{
                'row-failed': r.outcome === '失败',
                'row-selected': selectedId === r.request_id,
              }"
            >
              <td class="req-col-id">
                <button
                  type="button"
                  class="request-id mono"
                  :aria-expanded="selectedId === r.request_id"
                  @click="toggleRequest(r.request_id)"
                >
                  <span>{{ r.request_id }}</span>
                  <AppIcon name="chevron-right" :size="13" />
                </button>
                <div class="cell-sub">{{ dateTime(r.received_at) }} · {{ protocolName(r) }}</div>
              </td>
              <td class="req-col-model">
                <div class="cell-main">{{ r.model || r.requested_model || '待识别' }}</div>
                <div class="cell-sub">
                  {{ r.backend }} · {{ r.source }} · {{ requestTypeLabel(r.request_type) }}<template v-if="props.compact && paramSummaryLine(r)"> · {{ paramSummaryLine(r) }}</template>
                </div>
                <div
                  v-if="!props.compact && (thinkingLabelText(r) || maxOutputTokensVal(r) !== null || r.params?.tools_count > 0 || r.params?.search_enabled || r.params?.prefill_fixed || isTruncatedFinish(r))"
                  class="param-chips"
                >
                  <span
                    v-if="thinkingLabelText(r)"
                    class="param-chip param-chip--accent"
                    :title="thinkingSourceText(r) ? `来源: ${thinkingSourceText(r)}` : '思考强度'"
                  >
                    思考 {{ thinkingLabelText(r) }}
                  </span>
                  <span
                    v-if="maxOutputTokensVal(r) !== null"
                    class="param-chip mono"
                    :class="{ 'param-chip--warn': isTruncatedFinish(r) }"
                  >
                    上限 {{ formatParamNum(maxOutputTokensVal(r)) }}<template v-if="isTruncatedFinish(r)"> · 已截断</template>
                  </span>
                  <span v-if="r.params?.tools_count > 0" class="param-chip">工具 {{ r.params.tools_count }}</span>
                  <span v-if="r.params?.search_enabled" class="param-chip">联网</span>
                  <span v-if="r.params?.prefill_fixed" class="param-chip">Prefill</span>
                </div>
              </td>
              <td class="req-col-stage">
                <span class="pill" :class="stageTone(r)">
                  <span v-if="!r.ended_at" class="pill__dot pill__dot--pulse" />
                  {{ r.stage }}
                </span>
              </td>
              <td class="col-num mono tabular req-col-duration">{{ duration(elapsed(r)) }}</td>
              <td class="col-num mono tabular req-col-ttfb">
                {{ duration(r.upstream_first_output_ms) }} / {{ duration(r.upstream_first_text_ms) }}
              </td>
              <td class="col-num mono tabular req-col-tokens" :title="exact(r.usage?.total_tokens)">
                <div>{{ exact(r.usage?.total_tokens) }}</div>
                <div class="cell-sub">{{ r.usage_source }}</div>
              </td>
              <td class="col-num mono tabular req-col-attempts">{{ r.attempt_count }}</td>
            </tr>
          </tbody>
        </table>

        <div v-else class="empty-state">
          <div class="empty-state__icon">
            <AppIcon name="inbox" :size="18" />
          </div>
          <div class="empty-state__title">暂无匹配请求</div>
          <div class="empty-state__desc">请求到达网关后，将在此实时呈现阶段、首字延迟与 Token 用量。</div>
        </div>
      </div>

      <PaginationBar
        v-if="!compact"
        v-model:page="page"
        :total-pages="pages"
        :total-items="filtered.length"
      />
    </div>

    <RequestInspectorDrawer
      v-model="drawerOpen"
      :request="selectedRequest"
      :elapsed-ms="selectedRequest ? elapsed(selectedRequest) : null"
    />
  </section>
</template>

<style scoped>
.request-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 12px 20px;
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--border-subtle);
}

.toolbar-filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.toolbar-select {
  width: auto;
  min-width: 112px;
  background-color: var(--bg-elevated);
}

.filter-chip {
  display: inline-flex;
  align-items: center;
  height: 34px;
  padding: 0 12px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--r-md);
  color: var(--text-muted);
  font-size: var(--fs-xs);
  font-weight: var(--fw-medium);
  transition: all var(--dur-fast) var(--ease-out);
  white-space: nowrap;
}

.filter-chip:hover {
  border-color: var(--border-strong);
  color: var(--text-strong);
}

.filter-chip--active {
  background: var(--accent-subtle);
  border-color: var(--accent-border);
  color: var(--accent-strong);
}

.request-table-wrap {
  overflow-x: auto;
}

.request-table {
  min-width: 780px;
}

.request-table .col-num,
.request-table thead th.col-num {
  text-align: right;
  white-space: nowrap;
}

.request-id {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--accent-strong);
  font-weight: var(--fw-medium);
  white-space: nowrap;
}

.request-id:hover {
  color: var(--accent-hover);
  text-decoration: underline;
}

.cell-main {
  color: var(--text-strong);
  font-weight: var(--fw-medium);
}

.cell-sub {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  margin-top: 2px;
}

.row-failed {
  background: color-mix(in srgb, var(--danger-subtle) 65%, transparent);
}

.row-selected {
  background: var(--accent-subtle) !important;
}

.param-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-top: 5px;
}

.param-chip {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: var(--r-sm, 4px);
  background: var(--bg-subtle);
  border: 1px solid var(--border-subtle);
  font-size: 11px;
  line-height: 1.45;
  color: var(--text-muted);
  white-space: nowrap;
}

.param-chip--accent {
  background: color-mix(in srgb, var(--accent) 12%, transparent);
  border-color: color-mix(in srgb, var(--accent) 30%, transparent);
  color: var(--accent-strong);
  font-weight: var(--fw-medium);
}

.param-chip--warn {
  background: color-mix(in srgb, var(--warning-strong) 12%, transparent);
  border-color: color-mix(in srgb, var(--warning-strong) 32%, transparent);
  color: var(--warning-strong);
  font-weight: var(--fw-medium);
}

@media (max-width: 768px) {
  .request-toolbar {
    padding: 12px 16px;
  }

  .toolbar-filters {
    width: 100%;
  }

  .toolbar-select {
    flex: 1 1 calc(50% - 4px);
  }

  .filter-chip {
    flex: 1 1 100%;
    justify-content: center;
  }
}

@media (max-width: 680px) {
  .request-table-wrap {
    overflow-x: visible;
  }

  .request-table {
    min-width: 0;
    display: block;
  }

  .request-table thead {
    display: none;
  }

  .request-table tbody {
    display: block;
  }

  .request-table tbody tr {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 8px 8px;
    padding: 14px 16px;
    border-bottom: 1px solid var(--border-subtle);
    align-items: start;
  }

  .request-table tbody tr:last-child {
    border-bottom: none;
  }

  .request-table tbody td {
    display: block;
    padding: 0;
    border: none;
    text-align: left !important;
    min-width: 0;
  }

  .req-col-id {
    grid-column: 1 / 3;
    grid-row: 1;
  }

  .req-col-stage {
    grid-column: 3 / 4;
    grid-row: 1;
    justify-self: end;
  }

  .req-col-model {
    grid-column: 1 / -1;
    grid-row: 2;
  }

  .req-col-ttfb {
    display: none !important;
  }

  .req-col-duration,
  .req-col-tokens,
  .req-col-attempts {
    grid-row: 3;
    padding: 6px 9px !important;
    background: var(--bg);
    border: 1px solid var(--border-subtle) !important;
    border-radius: var(--r-md);
    font-size: var(--fs-xs);
    color: var(--text-strong);
  }

  .req-col-duration::before,
  .req-col-tokens::before,
  .req-col-attempts::before {
    display: block;
    font-family: var(--font-sans);
    font-size: 10px;
    color: var(--text-subtle);
    margin-bottom: 2px;
  }

  .req-col-duration::before {
    content: '耗时';
  }

  .req-col-tokens::before {
    content: 'Token';
  }

  .req-col-attempts::before {
    content: '尝试';
  }

  .req-col-tokens .cell-sub {
    display: none;
  }
}
</style>

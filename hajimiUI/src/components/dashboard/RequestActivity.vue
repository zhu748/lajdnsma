<script setup>
import { computed, ref, watch, onMounted, onUnmounted } from 'vue'
import { useDashboardStore } from '../../stores/dashboard'
import { exact, duration, dateTime } from '../../services/format'
import AppIcon from '../ui/AppIcon.vue'
import AppDrawer from '../ui/AppDrawer.vue'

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
const tick = ref(Date.now())
let timer

onMounted(() => {
  timer = setInterval(() => {
    tick.value = Date.now()
  }, 1000)
})
onUnmounted(() => clearInterval(timer))

const elapsed = (r) =>
  r.ended_at ? r.duration_ms : Math.max(r.duration_ms || 0, tick.value - Date.parse(r.received_at))

const protocolName = (r) => {
  if (r?.protocol) return r.protocol
  if (r?.params?.protocol) return r.params.protocol
  const path = r?.path || ''
  if (path.includes('/responses')) return 'Responses'
  if (path.includes('/messages')) return 'Claude'
  if (path.includes('/models/')) return 'Gemini'
  if (path.includes('embedding') || path.includes('/vector/')) return 'Embedding'
  return 'Chat'
}

const formatParamNum = (value) => {
  if (value === null || value === undefined || value === '') return ''
  const num = Number(value)
  if (!Number.isFinite(num)) return String(value)
  return Number.isInteger(num) ? num.toLocaleString('en-US') : String(num)
}

const thinkingLabelText = (r) => r?.thinking_label || r?.params?.thinking_label || ''

const thinkingSourceText = (r) => r?.params?.effective_thinking?.source || ''

const maxOutputTokensVal = (r) => {
  const val = r?.max_output_tokens ?? r?.params?.max_output_tokens
  if (val === null || val === undefined || val === '') return null
  const num = Number(val)
  return Number.isFinite(num) ? num : null
}

const requestedMaxOutputTokensVal = (r) => {
  const val = r?.params?.requested_max_output_tokens
  if (val === null || val === undefined || val === '') return null
  const num = Number(val)
  return Number.isFinite(num) ? num : null
}

const isTruncatedFinish = (r) => {
  const reason = String(r?.finish_reason || '').toLowerCase()
  return ['length', 'max_tokens', 'max_output_tokens'].includes(reason)
}

const requestedThinkingText = (rt) => {
  if (!rt || typeof rt !== 'object') return '未指定'
  const parts = []
  if (rt.level) parts.push(`等级 ${rt.level}`)
  if (rt.budget !== null && rt.budget !== undefined && rt.budget !== '') {
    parts.push(`预算 ${formatParamNum(rt.budget)}`)
  }
  if (!parts.length) {
    if (rt.enabled === false) parts.push('显式关闭')
    else if (rt.enabled === true) parts.push('显式开启')
    else return '未指定'
  }
  if (rt.raw_field) parts.push(`(${rt.raw_field})`)
  return parts.join(' ')
}

const effectiveThinkingText = (r) => {
  const label = thinkingLabelText(r)
  if (label) return label
  const et = r?.params?.effective_thinking
  if (!et) return '未记录'
  if (et.level) return `等级 ${et.level}`
  if (et.budget !== null && et.budget !== undefined && et.budget !== '') return `预算 ${formatParamNum(et.budget)}`
  return et.enabled === false ? '关闭' : '模型默认'
}

const samplingSummary = (p) => {
  if (!p) return '默认采样'
  const parts = []
  if (p.temperature !== null && p.temperature !== undefined) parts.push(`T=${p.temperature}`)
  if (p.top_p !== null && p.top_p !== undefined) parts.push(`top_p=${p.top_p}`)
  if (p.top_k !== null && p.top_k !== undefined) parts.push(`top_k=${p.top_k}`)
  if (p.seed !== null && p.seed !== undefined) parts.push(`seed=${p.seed}`)
  if (p.candidate_count !== null && p.candidate_count !== undefined && p.candidate_count > 1) {
    parts.push(`n=${p.candidate_count}`)
  }
  if (p.presence_penalty !== null && p.presence_penalty !== undefined) parts.push(`pres=${p.presence_penalty}`)
  if (p.frequency_penalty !== null && p.frequency_penalty !== undefined) parts.push(`freq=${p.frequency_penalty}`)
  if (p.stop_count) parts.push(`stop×${p.stop_count}`)
  if (p.response_format) parts.push(p.response_format)
  return parts.length ? parts.join(' · ') : '默认采样'
}

const outputToolCallCount = (r) => {
  const raw = r?.output_tool_calls
  if (Array.isArray(raw)) return raw.length
  const num = Number(raw || 0)
  return Number.isFinite(num) ? num : 0
}

const contextSummary = (r) => {
  const p = r?.params
  if (!p) return '未记录'
  const parts = []
  if (p.message_count !== null && p.message_count !== undefined) parts.push(`${p.message_count} 条消息`)
  if (p.has_system_prompt) parts.push('含 System')
  if (p.image_count > 0) parts.push(`${p.image_count} 图`)
  if (p.tools_count > 0) {
    let toolText = `${p.tools_count} 工具`
    if (p.tool_choice) toolText += ` (${p.tool_choice})`
    if (p.parallel_tool_calls === false) toolText += ' [串行]'
    parts.push(toolText)
  }
  const calledTools = outputToolCallCount(r)
  if (calledTools > 0) parts.push(`触发 ${calledTools} 次调用`)
  if (p.search_enabled) parts.push('联网搜索')
  if (p.prefill_fixed) parts.push('Prefill 修复')
  if (p.api_version) parts.push(`API ${p.api_version}`)
  if (p.cache_key_prefix) parts.push(`Cache #${p.cache_key_prefix}`)
  return parts.length ? parts.join(' · ') : '标准文本对话'
}

const paramSummaryLine = (r) => {
  const parts = []
  const thinking = thinkingLabelText(r)
  if (thinking) parts.push(`思考 ${thinking}`)
  const maxOut = maxOutputTokensVal(r)
  if (maxOut !== null) parts.push(`上限 ${formatParamNum(maxOut)}`)
  if (r?.params?.tools_count > 0) parts.push(`工具 ${r.params.tools_count}`)
  if (r?.params?.search_enabled) parts.push('联网')
  if (r?.params?.prefill_fixed) parts.push('Prefill')
  return parts.join(' · ')
}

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

function toggleRequest(requestId) {
  selectedId.value = selectedId.value === requestId ? null : requestId
}

function stageTone(r) {
  if (r.outcome === '失败') return 'pill--danger'
  if (r.outcome === '中断') return 'pill--warning'
  if (!r.ended_at) return 'pill--accent'
  return 'pill--success'
}

function requestTypeLabel(t) {
  if (t === 'fake-stream') return '伪流式'
  if (t === 'stream') return '流式'
  return '非流式'
}

function download() {
  const blob = new Blob([JSON.stringify(filtered.value, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = 'gateway-requests.json'
  a.click()
  URL.revokeObjectURL(url)
  store.notify(`已导出 ${filtered.value.length} 条请求记录`)
}

async function downloadDebug(requestId, format = 'json') {
  try {
    const filename = await store.downloadDebugRecord(requestId, format)
    store.notify(`已开始下载 ${filename}`)
  } catch (e) {
    store.notify(e.message || '下载调试抓包失败')
  }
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
            <span class="pill tabular" style="margin-left:6px;">{{ filtered.length }}</span>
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

      <!-- Integrated Filter Strip -->
      <div v-if="!compact" class="request-toolbar">
        <div class="search-wrap">
          <AppIcon name="search" :size="14" class="search-wrap__icon" />
          <input
            v-model="query"
            class="input search-wrap__input"
            placeholder="搜索请求编号、模型或路径"
            aria-label="搜索请求"
          >
        </div>
        <div class="toolbar-filters">
          <select v-model="outcome" class="select toolbar-select" aria-label="请求状态">
            <option value="all">全部状态</option>
            <option value="active">运行中</option>
            <option>成功</option>
            <option>失败</option>
            <option>中断</option>
          </select>
          <select v-model="protocol" class="select toolbar-select" aria-label="请求协议">
            <option value="all">全部协议</option>
            <option v-for="p in ['Chat', 'Responses', 'Claude', 'Gemini', 'Embedding']" :key="p">{{ p }}</option>
          </select>
          <select v-model="backend" class="select toolbar-select" aria-label="请求后端">
            <option value="all">全部后端</option>
            <option>AI Studio</option>
            <option>Vertex AI</option>
          </select>
          <select v-model="timeRange" class="select toolbar-select" aria-label="请求时间范围">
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
        </div>
      </div>

      <!-- Request Table -->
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
                  <span v-if="thinkingLabelText(r)" class="param-chip param-chip--accent" :title="thinkingSourceText(r) ? `来源: ${thinkingSourceText(r)}` : '思考强度'">
                    思考 {{ thinkingLabelText(r) }}
                  </span>
                  <span v-if="maxOutputTokensVal(r) !== null" class="param-chip mono" :class="{ 'param-chip--warn': isTruncatedFinish(r) }">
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

      <div v-if="!compact && pages > 1" class="card__footer row row--between">
        <span class="text-muted" style="font-size:var(--fs-xs);">
          第 {{ page }} / {{ pages }} 页 · 共 {{ filtered.length }} 条
        </span>
        <div class="row">
          <button class="btn btn--secondary btn--xs" :disabled="page === 1" @click="page--">
            <AppIcon name="chevron-left" :size="13" />
            <span>上一页</span>
          </button>
          <button class="btn btn--secondary btn--xs" :disabled="page === pages" @click="page++">
            <span>下一页</span>
            <AppIcon name="chevron-right" :size="13" />
          </button>
        </div>
      </div>
    </div>

    <!-- Slide-over Request Inspector Drawer -->
    <AppDrawer
      v-model="drawerOpen"
      :title="selectedRequest ? `请求详情 · ${selectedRequest.request_id}` : '请求详情'"
      :subtitle="selectedRequest ? `${selectedRequest.path} · HTTP ${selectedRequest.status_code || '等待响应'}` : ''"
      width="560px"
    >
      <div v-if="selectedRequest" class="inspector">
        <div class="inspector-meta">
          <div class="meta-tile">
            <span>模型路由</span>
            <strong class="mono">{{ selectedRequest.requested_model || '原生路径' }} → {{ selectedRequest.model || '待识别' }}</strong>
          </div>
          <div class="meta-tile">
            <span>状态 / 结束原因</span>
            <strong>{{ selectedRequest.stage }} · {{ selectedRequest.finish_reason || '等待中' }}</strong>
          </div>
          <div class="meta-tile">
            <span>总耗时</span>
            <strong class="mono tabular">{{ duration(elapsed(selectedRequest)) }}</strong>
          </div>
          <div class="meta-tile">
            <span>网关首输出 / 首正文</span>
            <strong class="mono tabular">{{ duration(selectedRequest.first_output_ms) }} / {{ duration(selectedRequest.first_text_ms) }}</strong>
          </div>
        </div>

        <div v-if="selectedRequest.has_debug_capture" class="inspector-debug">
          <div class="inspector-debug__info">
            <AppIcon name="bug" :size="14" />
            <span>已记录完整调试抓包（仅支持下载查看）</span>
          </div>
          <div class="row inspector-debug__actions">
            <button class="btn btn--secondary btn--xs" @click="downloadDebug(selectedRequest.request_id, 'json')">
              下载 JSON
            </button>
            <button class="btn btn--secondary btn--xs" @click="downloadDebug(selectedRequest.request_id, 'txt')">
              下载 TXT
            </button>
          </div>
        </div>

        <div class="inspector-block">
          <h4 class="inspector-block__title">Token 用量拆解</h4>
          <div class="usage-ledger">
            <div><span>输入</span><b class="mono tabular">{{ exact(selectedRequest.usage?.input_tokens) }}</b></div>
            <div><span>输出（含思考）</span><b class="mono tabular">{{ exact(selectedRequest.usage?.output_tokens) }}</b></div>
            <div><span>思考</span><b class="mono tabular">{{ exact(selectedRequest.usage?.reasoning_tokens) }}</b></div>
            <div><span>合计</span><b class="mono tabular">{{ exact(selectedRequest.usage?.total_tokens) }}</b></div>
          </div>
          <p class="inspector-note">
            所有已记录尝试的已知上游 Token：{{ exact(selectedRequest.upstream_usage?.total_tokens) }}；{{ selectedRequest.unknown_usage_attempts || 0 }} 次用量未知。
            缓存与复用不产生新的上游用量。{{ selectedRequest.attempts_truncated ? '尝试明细仅保留最近记录。' : '' }}
          </p>
        </div>

        <div v-if="selectedRequest.timeline?.length" class="inspector-block">
          <h4 class="inspector-block__title">执行时间线</h4>
          <ol class="timeline">
            <li v-for="(event, i) in selectedRequest.timeline" :key="i" class="timeline__item">
              <div class="timeline__head">
                <span class="timeline__time mono tabular">{{ duration(event.elapsed_ms) }}</span>
                <strong class="timeline__label">{{ event.label }}</strong>
              </div>
              <div class="timeline__meta">
                <span v-if="event.attempt_id" class="mono">{{ event.attempt_id }}</span>
                <span v-if="event.outcome">{{ event.outcome }}</span>
                <span v-if="event.status_code">HTTP {{ event.status_code }}</span>
                <span v-if="event.retry_delay != null">计划等待 {{ duration(event.retry_delay * 1000) }}</span>
                <span v-if="event.next_attempt_number">下一次尝试 #{{ event.next_attempt_number }}</span>
                <span v-if="event.previous_key || event.next_key" class="mono">
                  {{ event.previous_key || '未提供' }} → {{ event.next_key || '未提供' }}
                </span>
                <span v-if="event.previous_model || event.next_model" class="mono">
                  {{ event.previous_model || '未提供' }} → {{ event.next_model || '未提供' }}
                </span>
              </div>
              <div v-if="event.reason" class="timeline__reason">{{ event.reason }}</div>
            </li>
          </ol>
        </div>

        <div class="inspector-block">
          <h4 class="inspector-block__title">生成参数与输入上下文</h4>
          <div class="inspector-meta">
            <div class="meta-tile">
              <span>思考强度 · {{ thinkingSourceText(selectedRequest) || '未标注来源' }}</span>
              <strong>
                {{ effectiveThinkingText(selectedRequest) }}
                <template v-if="selectedRequest.params?.requested_thinking">
                  <small class="tile-sub">（请求: {{ requestedThinkingText(selectedRequest.params.requested_thinking) }}）</small>
                </template>
              </strong>
            </div>
            <div class="meta-tile" :class="{ 'meta-tile--warn': isTruncatedFinish(selectedRequest) }">
              <span>最大输出 Token</span>
              <strong class="mono tabular">
                <template v-if="maxOutputTokensVal(selectedRequest) !== null">
                  {{ formatParamNum(maxOutputTokensVal(selectedRequest)) }}
                  <small
                    v-if="requestedMaxOutputTokensVal(selectedRequest) !== null && requestedMaxOutputTokensVal(selectedRequest) !== maxOutputTokensVal(selectedRequest)"
                    class="tile-sub"
                  >
                    （请求 {{ formatParamNum(requestedMaxOutputTokensVal(selectedRequest)) }}）
                  </small>
                </template>
                <template v-else>模型默认</template>
                <small v-if="isTruncatedFinish(selectedRequest)" class="tile-warn"> · 已达上限截断</small>
              </strong>
            </div>
            <div class="meta-tile">
              <span>采样与输出格式</span>
              <strong class="mono">{{ samplingSummary(selectedRequest.params) }}</strong>
            </div>
            <div class="meta-tile">
              <span>输入形态与能力</span>
              <strong>{{ contextSummary(selectedRequest) }}</strong>
            </div>
          </div>
        </div>

        <div v-if="selectedRequest.attempts?.length" class="inspector-block">
          <h4 class="inspector-block__title">上游尝试记录（{{ selectedRequest.attempts.length }}）</h4>
          <div class="attempt-list">
            <div v-for="a in selectedRequest.attempts" :key="a.attempt_id" class="attempt-card">
              <div class="row row--between">
                <span class="mono" style="font-weight:600;">{{ a.attempt_id }}</span>
                <span class="pill" :class="a.outcome === '成功' ? 'pill--success' : 'pill--warning'">
                  {{ a.outcome || '进行中' }}<template v-if="a.status_code"> · {{ a.status_code }}</template>
                </span>
              </div>
              <div class="attempt-card__meta mono">
                {{ a.backend }} · {{ a.key }} · {{ a.model }} · {{ duration(a.ended_ms == null ? null : a.ended_ms - a.started_ms) }} · Token {{ exact(a.usage?.total_tokens) }}<template v-if="a.params?.thinking_label"> · 思考 {{ a.params.thinking_label }}<template v-if="a.params.thinking_source"> ({{ a.params.thinking_source }})</template></template><template v-if="a.params?.max_output_tokens != null"> · 上限 {{ formatParamNum(a.params.max_output_tokens) }}</template><template v-if="a.params?.search_enabled"> · 联网</template><template v-if="a.params?.prefill_fixed"> · Prefill</template>
              </div>
              <div v-if="a.error || a.reason || a.observation_incomplete" class="attempt-card__reason">
                {{ [a.error, a.reason, a.observation_incomplete ? '观测信息不完整' : ''].filter(Boolean).join(' · ') }}
              </div>
            </div>
          </div>
        </div>

        <details v-if="selectedRequest.response_preview || selectedRequest.reasoning_preview" class="inspector-preview">
          <summary>返回与思考摘要</summary>
          <pre v-if="selectedRequest.response_preview" class="preview-code">{{ selectedRequest.response_preview }}</pre>
          <pre v-if="selectedRequest.reasoning_preview" class="preview-code">{{ selectedRequest.reasoning_preview }}</pre>
        </details>
      </div>
    </AppDrawer>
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

.search-wrap {
  position: relative;
  flex: 1 1 240px;
  min-width: 180px;
}

.search-wrap__icon {
  position: absolute;
  left: 10px;
  top: 50%;
  transform: translateY(-50%);
  color: var(--text-subtle);
  pointer-events: none;
}

.search-wrap__input {
  padding-left: 32px;
  background: var(--bg-elevated);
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

.request-table .col-num {
  text-align: right;
  white-space: nowrap;
}

.request-table thead th.col-num {
  text-align: right;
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

/* Inspector Drawer Content */
.inspector {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.inspector-meta {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.meta-tile {
  padding: 12px 14px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.meta-tile span {
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.meta-tile strong {
  font-size: var(--fs-sm);
  color: var(--text-strong);
  font-weight: var(--fw-semibold);
  overflow-wrap: anywhere;
}

.inspector-debug {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 10px 14px;
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
  border-radius: var(--r-lg);
  font-size: var(--fs-xs);
  color: var(--accent-strong);
}

.inspector-debug__info {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-weight: var(--fw-medium);
}

.inspector-block {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.inspector-block__title {
  font-size: var(--fs-sm);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.usage-ledger {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 8px;
  padding: 12px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
}

.usage-ledger > div {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.usage-ledger span {
  font-size: 11px;
  color: var(--text-muted);
}

.usage-ledger b {
  font-size: var(--fs-md);
  color: var(--text-strong);
}

.inspector-note {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  line-height: 1.55;
}

.timeline {
  list-style: none;
  position: relative;
  padding-left: 18px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.timeline::before {
  content: '';
  position: absolute;
  left: 5px;
  top: 6px;
  bottom: 6px;
  width: 1px;
  background: var(--border);
}

.timeline__item {
  position: relative;
}

.timeline__item::before {
  content: '';
  position: absolute;
  left: -16px;
  top: 6px;
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--accent);
  border: 2px solid var(--bg-elevated);
}

.timeline__head {
  display: flex;
  align-items: baseline;
  gap: 8px;
}

.timeline__time {
  font-size: 11px;
  color: var(--accent-strong);
  min-width: 56px;
}

.timeline__label {
  font-size: var(--fs-sm);
  color: var(--text-strong);
  font-weight: var(--fw-medium);
}

.timeline__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 10px;
  margin-top: 3px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.timeline__reason {
  margin-top: 5px;
  padding: 6px 10px;
  background: var(--bg-subtle);
  border-radius: var(--r-md);
  font-size: var(--fs-xs);
  color: var(--text);
  line-height: 1.5;
}

.attempt-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.attempt-card {
  padding: 10px 12px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.attempt-card__meta {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  overflow-wrap: anywhere;
}

.attempt-card__reason {
  font-size: var(--fs-xs);
  color: var(--warning-strong);
}

.inspector-preview {
  padding: 12px 14px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
  font-size: var(--fs-sm);
}

.preview-code {
  margin-top: 10px;
  padding: 10px;
  background: var(--bg-elevated);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-md);
  font-family: var(--font-mono);
  font-size: var(--fs-xs);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-height: 220px;
  overflow-y: auto;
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

.meta-tile--warn {
  border-color: color-mix(in srgb, var(--warning-strong) 38%, transparent);
  background: color-mix(in srgb, var(--warning-strong) 6%, var(--bg));
}

.tile-sub {
  font-size: var(--fs-xs);
  font-weight: var(--fw-normal, 400);
  color: var(--text-muted);
}

.tile-warn {
  font-size: var(--fs-xs);
  color: var(--warning-strong);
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
  .inspector-meta,
  .usage-ledger {
    grid-template-columns: repeat(2, minmax(0, 1fr));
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

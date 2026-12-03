<script setup>
import { useDashboardStore } from '../../stores/dashboard'
import { ref, watch, nextTick, onMounted, onUnmounted, computed } from 'vue'
import AppIcon from '../ui/AppIcon.vue'

const dashboardStore = useDashboardStore()
const currentFilter = ref('ALL')
const query = ref('')
const paused = ref(false)
const frozenLogs = ref([])
const unseen = ref(0)
const logContainer = ref(null)
const isFirstLoad = ref(true)
const autoScroll = ref(true)
const clearArmed = ref(false)
const clearing = ref(false)
let clearDisarmTimer = null

const filterLabels = {
  ALL: '全部',
  INFO: '信息',
  WARNING: '警告',
  ERROR: '错误',
}

const filters = ['ALL', 'INFO', 'WARNING', 'ERROR']

const retentionHours = computed(() => {
  const hours = Number(dashboardStore.logRetention.retention_hours)
  return Number.isFinite(hours) && hours > 0 ? hours : 0
})

const retentionHint = computed(() =>
  retentionHours.value
    ? `环形缓冲 ${dashboardStore.logRetention.capacity} 条（满时淘汰最旧），超过 ${retentionHours.value} 小时自动清理，每日 15:00 清空`
    : `环形缓冲 ${dashboardStore.logRetention.capacity} 条（满时淘汰最旧），每日 15:00 清空`
)

function setFilter(level) {
  currentFilter.value = level
}

function isAtBottom() {
  if (!logContainer.value) return false
  const c = logContainer.value
  return c.scrollHeight - c.scrollTop - c.clientHeight < 50
}

function scrollToBottom() {
  if (logContainer.value) {
    logContainer.value.scrollTop = logContainer.value.scrollHeight
  }
}

const visibleLogs = computed(() => (paused.value ? frozenLogs.value : dashboardStore.logs))

const filteredLogs = computed(() =>
  visibleLogs.value.filter(
    (l) =>
      (currentFilter.value === 'ALL' || l.level === currentFilter.value) &&
      (!query.value ||
        [
          l.request_id,
          l.attempt_id,
          l.model,
          l.message,
          l.path,
          l.error_message,
          l.protocol,
          l.thinking_label,
          l.params?.thinking_label,
          l.max_output_tokens,
          l.params?.max_output_tokens,
        ]
          .filter((v) => v !== null && v !== undefined && v !== '')
          .join(' ')
          .toLowerCase()
          .includes(query.value.toLowerCase()))
  )
)

function togglePause() {
  if (!paused.value) frozenLogs.value = [...dashboardStore.logs]
  paused.value = !paused.value
  if (!paused.value) {
    unseen.value = 0
    autoScroll.value = true
    nextTick(scrollToBottom)
  }
}

const levelCounts = computed(() => {
  const counts = { INFO: 0, WARNING: 0, ERROR: 0 }
  dashboardStore.logs.forEach((l) => {
    if (counts[l.level] != null) counts[l.level]++
  })
  return counts
})

function logsToText() {
  return filteredLogs.value
    .map((l) => {
      if (l.formatted) return l.formatted
      const ctx = [l.key, l.request_type_label || l.request_type, l.model, l.status_code]
        .filter((x) => x && x !== 'N/A')
        .map((x) => `[${x}]`)
        .join('')
      const err = l.error_message ? ` - ${l.error_message}` : ''
      return `${l.timestamp} [${l.level_label || filterLabels[l.level] || l.level}]${ctx} ${l.message}${err}`
    })
    .join('\n')
}

async function copyLogs() {
  const text = logsToText()
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    dashboardStore.notify(`已复制 ${filteredLogs.value.length} 条日志`)
  } catch (e) {
    console.error('copy logs:', e)
    dashboardStore.notify('复制失败，请改用下载')
  }
}

function downloadLogs() {
  const text = logsToText()
  if (!text) return
  const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  const ts = new Date().toISOString().slice(0, 19).replace(/[T:]/g, '-')
  a.href = url
  a.download = `gateway-logs-${ts}.txt`
  document.body.appendChild(a)
  a.click()
  document.body.removeChild(a)
  URL.revokeObjectURL(url)
  dashboardStore.notify('日志已下载')
}

async function clearAllLogs() {
  if (clearing.value) return
  clearing.value = true
  disarmClear()
  try {
    await dashboardStore.clearLogs()
    dashboardStore.notify('日志已清空')
  } catch (e) {
    dashboardStore.notify(e.message || '清空失败，请稍后重试')
  } finally {
    clearing.value = false
  }
}

function armClear() {
  clearArmed.value = true
  clearTimeout(clearDisarmTimer)
  clearDisarmTimer = setTimeout(disarmClear, 3000)
}

function disarmClear() {
  clearArmed.value = false
  clearTimeout(clearDisarmTimer)
}

onUnmounted(() => clearTimeout(clearDisarmTimer))

watch(
  () => dashboardStore.logs,
  async (next, previous = []) => {
    const ids = new Set(previous.map((l) => l.log_id || l.created_ns || l.message))
    const added = next.filter((l) => !ids.has(l.log_id || l.created_ns || l.message)).length
    const follow = autoScroll.value && !paused.value
    if (paused.value || !autoScroll.value) unseen.value += added
    await nextTick()
    if (isFirstLoad.value) {
      scrollToBottom()
      isFirstLoad.value = false
    } else if (follow) {
      scrollToBottom()
    }
  },
  { flush: 'pre' }
)

watch(currentFilter, async () => {
  await nextTick()
  scrollToBottom()
})

function handleScroll() {
  if (isFirstLoad.value) return
  autoScroll.value = isAtBottom()
}

onMounted(() => {
  if (dashboardStore.logs.length > 0) {
    nextTick(scrollToBottom)
  }
})
</script>

<template>
  <section class="section" aria-label="系统日志">
    <div v-if="dashboardStore.logRetention.gap" role="status" class="banner banner--warning">
      <span>服务重启或缓冲区淘汰造成历史缺口，完整记录请查看服务端输出。</span>
    </div>

    <div class="card">
      <div class="card__header">
        <div>
          <h2 class="card__title">
            系统日志
            <span class="pill tabular" style="margin-left:6px;">
              {{ dashboardStore.logs.length }} / {{ dashboardStore.logRetention.capacity }}
            </span>
          </h2>
          <p class="card__subtitle">{{ retentionHint }}{{ paused ? ' · 已暂停实时更新' : '' }}</p>
        </div>

        <div class="log-actions">
          <button
            type="button"
            class="btn btn--secondary btn--xs"
            :aria-pressed="paused"
            @click="togglePause"
          >
            <AppIcon :name="paused ? 'play' : 'pause'" :size="12" />
            <span>{{ paused ? '恢复实时' : '暂停更新' }}</span>
          </button>
          <button
            type="button"
            class="btn btn--ghost btn--xs"
            title="滚动到底部并恢复自动跟随"
            @click="autoScroll = true; unseen = 0; nextTick(scrollToBottom)"
          >
            <AppIcon name="arrow-down" :size="12" />
            <span>{{ unseen ? `${unseen} 条新记录 · ` : '' }}跟随</span>
          </button>
          <button
            type="button"
            class="btn btn--ghost btn--xs"
            title="复制当前筛选下的全部日志"
            :disabled="!filteredLogs.length"
            @click="copyLogs"
          >
            <AppIcon name="copy" :size="12" />
            <span>复制</span>
          </button>
          <button
            type="button"
            class="btn btn--ghost btn--xs"
            title="下载为 .txt 文件"
            :disabled="!filteredLogs.length"
            @click="downloadLogs"
          >
            <AppIcon name="download" :size="12" />
            <span>下载</span>
          </button>
          <button
            type="button"
            class="btn btn--xs"
            :class="clearArmed ? 'btn--danger' : 'btn--ghost'"
            :disabled="clearing || !dashboardStore.logs.length"
            :title="clearArmed ? '再次点击确认清空全部运行日志' : '清空全部运行日志'"
            @click="clearArmed ? clearAllLogs() : armClear()"
            @blur="disarmClear"
          >
            <AppIcon name="trash" :size="12" />
            <span>{{ clearing ? '清空中…' : clearArmed ? '确认清空？' : '清空' }}</span>
          </button>
        </div>
      </div>

      <div class="log-toolbar">
        <div class="search-wrap">
          <AppIcon name="search" :size="14" class="search-wrap__icon" />
          <input
            v-model="query"
            class="input search-wrap__input"
            placeholder="搜索请求编号、模型或日志内容"
            aria-label="搜索系统日志"
          >
        </div>
        <div class="log-filters">
          <button
            v-for="level in filters"
            :key="level"
            type="button"
            class="filter-pill"
            :class="{ 'filter-pill--active': currentFilter === level }"
            :aria-pressed="currentFilter === level"
            @click="setFilter(level)"
          >
            <span>{{ filterLabels[level] || level }}</span>
            <span v-if="level !== 'ALL'" class="filter-pill__count tabular">{{ levelCounts[level] || 0 }}</span>
          </button>
        </div>
      </div>

      <div ref="logContainer" class="log-container" @scroll.passive="handleScroll">
        <div v-if="!filteredLogs.length" class="empty-state">
          <div class="empty-state__icon">
            <AppIcon name="file-text" :size="18" />
          </div>
          <div class="empty-state__title">暂无匹配日志</div>
          <div class="empty-state__desc">服务运行期间产生的请求与调度日志将在此实时滚动显示。</div>
        </div>

        <div
          v-for="(log, index) in filteredLogs"
          :key="log.log_id || log.created_ns || `${log.timestamp}-${log.message}-${index}`"
          class="log-entry"
          :class="'log-entry--' + (log.level || 'info').toLowerCase()"
        >
          <span class="log-entry__time mono tabular">{{ log.timestamp }}</span>
          <span class="log-entry__level" :class="'log-entry__level--' + (log.level || 'info').toLowerCase()">
            {{ log.level_label || filterLabels[log.level] || log.level || '信息' }}
          </span>
          <span class="log-entry__body">
            <span v-if="log.request_id" class="log-tag mono">#{{ log.request_id }} {{ log.attempt_id }}</span>
            <span v-if="log.key && log.key !== 'N/A'" class="log-tag mono">{{ log.key }}</span>
            <span v-if="log.request_type && log.request_type !== 'N/A'" class="log-tag">{{ log.request_type_label || log.request_type }}</span>
            <span v-if="log.model && log.model !== 'N/A'" class="log-tag mono">{{ log.model }}</span>
            <span v-if="log.thinking_label || log.params?.thinking_label" class="log-tag">思考 {{ log.thinking_label || log.params?.thinking_label }}</span>
            <span v-if="log.max_output_tokens != null || log.params?.max_output_tokens != null" class="log-tag mono">上限 {{ (log.max_output_tokens ?? log.params?.max_output_tokens).toLocaleString('en-US') }}</span>
            <span v-if="log.status_code && log.status_code !== 'N/A'" class="log-tag mono">{{ log.status_code }}</span>
            <span class="log-entry__msg">{{ log.message }}</span>
            <span v-if="log.error_message" class="log-entry__err"> — {{ log.error_message }}</span>

            <details v-if="log.event === 'request_completed'" class="log-result">
              <summary>查看返回与思考摘要 · 请求 {{ log.request_id }}</summary>
              <div class="text-subtle">
                {{ log.path }} · {{ log.source }} · {{ log.outcome }}
                <template v-if="log.protocol || log.params?.protocol"> · {{ log.protocol || log.params?.protocol }}</template>
                <template v-if="log.params?.finish_reason || log.finish_reason"> · 结束 {{ log.params?.finish_reason || log.finish_reason }}</template>
              </div>
              <div v-if="log.params || log.thinking_label || log.max_output_tokens != null" class="text-subtle mt-1">
                参数：
                <template v-if="log.thinking_label || log.params?.thinking_label">
                  思考 {{ log.thinking_label || log.params?.thinking_label }}<template v-if="log.params?.effective_thinking?.source">（{{ log.params.effective_thinking.source }}）</template>
                </template>
                <template v-else>思考 默认</template>
                <template v-if="(log.max_output_tokens ?? log.params?.max_output_tokens) != null">
                  · 上限 {{ (log.max_output_tokens ?? log.params?.max_output_tokens).toLocaleString('en-US') }}
                </template>
                <template v-if="log.params?.temperature != null"> · T={{ log.params.temperature }}</template>
                <template v-if="log.params?.top_p != null"> · top_p={{ log.params.top_p }}</template>
                <template v-if="log.params?.tools_count > 0"> · 工具 {{ log.params.tools_count }}</template>
                <template v-if="log.params?.search_enabled"> · 联网搜索</template>
                <template v-if="log.params?.prefill_fixed"> · Prefill 修复</template>
                <template v-if="log.params?.cache_key_prefix"> · Cache #{{ log.params.cache_key_prefix }}</template>
              </div>
              <template v-if="log.response_preview">
                <div class="mt-2">返回预览（共 {{ log.response_chars }} 字）</div>
                <pre>{{ log.response_preview }}</pre>
              </template>
              <template v-if="log.reasoning_preview">
                <div class="mt-2">思考预览（共 {{ log.reasoning_chars }} 字）</div>
                <pre>{{ log.reasoning_preview }}</pre>
              </template>
              <div v-if="!log.response_preview && !log.reasoning_preview" class="text-subtle">
                未返回可展示的文本，或已关闭内容预览。
              </div>
              <div v-if="log.capture_truncated" class="text-subtle">响应较大，仅记录有限长度的摘要。</div>
            </details>
          </span>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.log-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.log-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 12px 20px;
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--border-subtle);
}

.search-wrap {
  position: relative;
  flex: 1 1 240px;
  max-width: 340px;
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

.log-filters {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.filter-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 11px;
  border-radius: var(--r-full);
  border: 1px solid var(--border);
  background: var(--bg-elevated);
  color: var(--text-muted);
  font-size: var(--fs-xs);
  font-weight: var(--fw-medium);
  transition: all var(--dur-fast) var(--ease-out);
}

.filter-pill:hover {
  border-color: var(--border-strong);
  color: var(--text-strong);
}

.filter-pill--active {
  background: var(--accent);
  border-color: var(--accent);
  color: var(--accent-contrast);
}

.filter-pill__count {
  padding: 0 5px;
  border-radius: var(--r-full);
  background: color-mix(in srgb, currentColor 12%, transparent);
  font-size: 10px;
}

.log-container {
  max-height: 560px;
  overflow-y: auto;
  font-family: var(--font-mono);
  font-size: var(--fs-xs);
  line-height: 1.6;
  background: var(--bg-elevated);
  overscroll-behavior: contain;
}

.log-entry {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 7px 20px;
  border-bottom: 1px solid var(--border-subtle);
  transition: background var(--dur-fast) var(--ease-out);
}

.log-entry:nth-child(even) {
  background: color-mix(in srgb, var(--bg-subtle) 42%, transparent);
}

.log-entry:hover {
  background: var(--bg-subtle);
}

.log-entry:last-child {
  border-bottom: none;
}

.log-entry--error {
  background: color-mix(in srgb, var(--danger-subtle) 75%, transparent) !important;
}

.log-entry--warning {
  background: color-mix(in srgb, var(--warning-subtle) 55%, transparent);
}

.log-entry__time {
  color: var(--text-subtle);
  flex-shrink: 0;
  width: 146px;
}

.log-entry__level {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 44px;
  height: 19px;
  padding: 0 6px;
  border-radius: var(--r-sm);
  font-size: 10px;
  font-weight: var(--fw-semibold);
  flex-shrink: 0;
}

.log-entry__level--info {
  background: var(--info-subtle);
  color: var(--info-strong);
}

.log-entry__level--warning {
  background: var(--warning-subtle);
  color: var(--warning-strong);
}

.log-entry__level--error {
  background: var(--danger-subtle);
  color: var(--danger-strong);
}

.log-entry__body {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 5px;
  word-break: break-word;
}

.log-tag {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--bg-subtle);
  color: var(--text-muted);
  font-size: 11px;
}

.log-entry__msg {
  color: var(--text-strong);
}

.log-entry__err {
  color: var(--danger-strong);
}

.log-result {
  flex-basis: 100%;
  min-width: 0;
  margin-top: 6px;
  padding: 8px 10px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-md);
}

.log-result pre {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-height: 180px;
  overflow-y: auto;
  margin: 4px 0 6px;
  padding: 8px;
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-sm);
  background: var(--bg-elevated);
  font: inherit;
}

@media (max-width: 768px) {
  .log-toolbar {
    padding: 12px 16px;
  }
  .search-wrap {
    max-width: none;
    flex-basis: 100%;
  }
  .log-entry {
    flex-wrap: wrap;
    padding: 10px 16px;
    gap: 6px 8px;
  }
  .log-entry__time {
    width: auto;
  }
}

@media (max-width: 640px) {
  .log-actions {
    width: 100%;
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 6px;
  }
  .log-actions > :first-child {
    grid-column: span 2;
  }
  .log-actions .btn {
    justify-content: center;
    height: 30px;
  }
  .log-actions .btn--ghost {
    background: var(--bg-elevated);
    border: 1px solid var(--border);
  }
  .log-filters {
    width: 100%;
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 6px;
  }
  .filter-pill {
    justify-content: center;
    padding: 0 6px;
    gap: 4px;
  }
  .log-entry__body {
    flex-basis: 100%;
    gap: 4px 5px;
  }
  .log-entry__msg {
    flex-basis: 100%;
    margin-top: 2px;
    line-height: 1.55;
  }
}
</style>

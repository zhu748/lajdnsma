<script setup>
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import SearchInput from '@/components/ui/SearchInput.vue'
import LogEntryRow from './LogEntryRow.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useArmedConfirm } from '@/composables/useArmedConfirm'
import { useClipboard } from '@/composables/useClipboard'
import { downloadTextFile } from '@/services/download'

const dashboardStore = useDashboardStore()
const { armed: clearArmed, arm: armClear, disarm: disarmClear } = useArmedConfirm(3000)
const { copy } = useClipboard({ notify: dashboardStore.notify })

const currentFilter = ref('ALL')
const query = ref('')
const paused = ref(false)
const frozenLogs = ref([])
const unseen = ref(0)
const logContainer = ref(null)
const isFirstLoad = ref(true)
const autoScroll = ref(true)
const clearing = ref(false)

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

function copyLogs() {
  const text = logsToText()
  if (!text) return
  copy(text, {
    successMessage: `已复制 ${filteredLogs.value.length} 条日志`,
    errorMessage: '复制失败，请改用下载',
  })
}

function downloadLogs() {
  const text = logsToText()
  if (!text) return
  const ts = new Date().toISOString().slice(0, 19).replace(/[T:]/g, '-')
  downloadTextFile(text, `gateway-logs-${ts}.txt`)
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

watch(
  () => dashboardStore.logs,
  async (next, previous = []) => {
    const ids = new Set(previous.map((l) => l.log_id || l.seq || l.created_ns || l.message))
    const added = next.filter((l) => !ids.has(l.log_id || l.seq || l.created_ns || l.message)).length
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
            <span class="pill tabular" style="margin-left: 6px;">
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
        <SearchInput
          v-model="query"
          class="log-search"
          placeholder="搜索请求编号、模型或日志内容"
          aria-label="搜索系统日志"
        />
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
            <span v-if="level !== 'ALL'" class="filter-pill__count tabular">
              {{ levelCounts[level] || 0 }}
            </span>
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

        <LogEntryRow
          v-for="(log, index) in filteredLogs"
          :key="log.log_id || log.seq || log.created_ns || `${log.timestamp}-${log.message}-${index}`"
          :log="log"
          :level-label="log.level_label || filterLabels[log.level] || log.level || '信息'"
        />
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

.log-search {
  max-width: 340px;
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

@media (max-width: 768px) {
  .log-toolbar {
    padding: 12px 16px;
  }

  .log-search {
    max-width: none;
    flex-basis: 100%;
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
}
</style>

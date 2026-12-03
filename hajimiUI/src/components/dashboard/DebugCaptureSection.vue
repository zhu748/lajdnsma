<script setup>
import { computed, onUnmounted, ref, watch } from 'vue'
import { useDashboardStore } from '../../stores/dashboard'
import { dateTime, duration, exact } from '../../services/format'
import AppIcon from '../ui/AppIcon.vue'

const store = useDashboardStore()

const query = ref('')
const page = ref(1)
const pageSize = 10
const toggling = ref(false)
const exportingAll = ref(false)
const downloadingId = ref('')
const deletingId = ref('')
const clearing = ref(false)
const clearArmed = ref(false)
const savingLimits = ref(false)
let clearDisarmTimer = null

const capture = computed(() => store.debugCapture)
const enabled = computed(() => Boolean(store.config.debugMode || capture.value.enabled))
const records = computed(() => capture.value.records || [])

let lastSyncedMaxRecords = Number(capture.value.max_records || 100)
let lastSyncedMaxTotalMb = Number(capture.value.max_total_mb || 200)
const maxRecordsInput = ref(lastSyncedMaxRecords)
const maxTotalMbInput = ref(lastSyncedMaxTotalMb)

watch(
  () => [Number(capture.value.max_records || 100), Number(capture.value.max_total_mb || 200)],
  ([nextRecords, nextMb]) => {
    if (Number(maxRecordsInput.value) === lastSyncedMaxRecords) {
      maxRecordsInput.value = nextRecords
    }
    lastSyncedMaxRecords = nextRecords
    if (Number(maxTotalMbInput.value) === lastSyncedMaxTotalMb) {
      maxTotalMbInput.value = nextMb
    }
    lastSyncedMaxTotalMb = nextMb
  }
)

const limitsDirty = computed(
  () =>
    Number(maxRecordsInput.value) !== Number(capture.value.max_records || 100) ||
    Number(maxTotalMbInput.value) !== Number(capture.value.max_total_mb || 200)
)

const storagePercent = computed(() => {
  const maxBytes = Math.max(1, Number(capture.value.max_total_mb || 200) * 1024 * 1024)
  return Math.min(100, Math.round((Number(capture.value.total_bytes || 0) / maxBytes) * 100))
})

const filtered = computed(() => {
  const q = query.value.trim().toLowerCase()
  if (!q) return records.value
  return records.value.filter((item) =>
    [
      item.request_id,
      item.model,
      item.requested_model,
      item.path,
      item.backend,
      item.protocol,
      item.outcome,
      item.thinking_label,
      item.max_output_tokens,
    ]
      .filter((v) => v !== null && v !== undefined && v !== '')
      .join(' ')
      .toLowerCase()
      .includes(q)
  )
})

const totalPages = computed(() => Math.max(1, Math.ceil(filtered.value.length / pageSize)))
const pageRows = computed(() => filtered.value.slice((page.value - 1) * pageSize, page.value * pageSize))

watch(query, () => {
  page.value = 1
})
watch(totalPages, (n) => {
  page.value = Math.min(page.value, n)
})

function formatBytes(bytes) {
  const n = Number(bytes || 0)
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(2)} MB`
}

function requestTypeLabel(t) {
  if (t === 'fake-stream') return '伪流式'
  if (t === 'stream') return '流式'
  return '非流式'
}

async function toggleDebugMode() {
  if (toggling.value) return
  toggling.value = true
  try {
    const next = !enabled.value
    await store.setDebugMode(next)
    store.notify(next ? '调试模式已开启，将完整捕获上游请求与模型回复' : '调试模式已关闭（已有抓包仍可下载）')
  } catch (e) {
    store.notify(e.message || '切换调试模式失败')
  } finally {
    toggling.value = false
  }
}

async function saveRetentionLimits() {
  if (savingLimits.value) return
  const nextCount = Number(maxRecordsInput.value)
  const nextMb = Number(maxTotalMbInput.value)
  if (!Number.isInteger(nextCount) || nextCount < 1 || nextCount > 10000) {
    store.notify('保存数量需为 1 ~ 10000 的整数')
    return
  }
  if (!Number.isInteger(nextMb) || nextMb < 10 || nextMb > 10240) {
    store.notify('容量上限需为 10 ~ 10240 的整数（MB）')
    return
  }
  const payload = {}
  if (nextCount !== Number(capture.value.max_records || 100)) payload.maxRecords = nextCount
  if (nextMb !== Number(capture.value.max_total_mb || 200)) payload.maxTotalMb = nextMb
  if (!Object.keys(payload).length) return

  savingLimits.value = true
  try {
    await store.updateDebugRetention(payload)
    lastSyncedMaxRecords = nextCount
    lastSyncedMaxTotalMb = nextMb
    maxRecordsInput.value = nextCount
    maxTotalMbInput.value = nextMb
    store.notify(`已保存：最多保留 ${nextCount} 条 / ${nextMb} MB`)
  } catch (e) {
    store.notify(e.message || '保存上限失败')
  } finally {
    savingLimits.value = false
  }
}

async function downloadRecord(requestId, format) {
  const key = `${requestId}:${format}`
  if (downloadingId.value) return
  downloadingId.value = key
  try {
    const filename = await store.downloadDebugRecord(requestId, format)
    store.notify(`已开始下载 ${filename}`)
  } catch (e) {
    store.notify(e.message || '下载失败')
  } finally {
    downloadingId.value = ''
  }
}

async function downloadAll() {
  if (exportingAll.value || !records.value.length) return
  exportingAll.value = true
  try {
    const filename = await store.downloadAllDebugRecords('json')
    store.notify(`已导出 ${filename}`)
  } catch (e) {
    store.notify(e.message || '打包导出失败')
  } finally {
    exportingAll.value = false
  }
}

async function removeRecord(requestId) {
  if (deletingId.value) return
  deletingId.value = requestId
  try {
    await store.deleteDebugRecord(requestId)
    store.notify('已删除该条调试记录')
  } catch (e) {
    store.notify(e.message || '删除失败')
  } finally {
    deletingId.value = ''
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

async function confirmClear() {
  if (clearing.value) return
  clearing.value = true
  disarmClear()
  try {
    const res = await store.clearDebugRecords()
    store.notify(res?.message || '调试记录已清空')
  } catch (e) {
    store.notify(e.message || '清空失败')
  } finally {
    clearing.value = false
  }
}

onUnmounted(() => {
  clearTimeout(clearDisarmTimer)
})
</script>

<template>
  <section class="section debug-section" aria-label="调试模式抓包导出">
    <div class="card">
      <!-- Unified Card Header -->
      <div class="card__header">
        <div>
          <div class="row" style="gap:8px;flex-wrap:wrap;">
            <h2 class="card__title">调试抓包</h2>
            <span class="pill" :class="enabled ? 'pill--warning' : ''">
              <span v-if="enabled" class="pill__dot pill__dot--pulse" />
              {{ enabled ? '已开启 · 录制中' : '已关闭' }}
            </span>
          </div>
          <p class="card__subtitle">
            完整捕获上游请求与模型回复（不截断），满额自动淘汰最旧记录。
          </p>
        </div>

        <div class="debug-head-actions">
          <div class="debug-quota" :title="`当前已捕获 ${capture.count} 条记录，占用 ${formatBytes(capture.total_bytes)}`">
            <span class="mono tabular">{{ capture.count }} / {{ capture.max_records }} 条 · {{ formatBytes(capture.total_bytes) }}</span>
            <div class="debug-quota__track">
              <div class="debug-quota__fill" :style="{ width: storagePercent + '%' }" />
            </div>
          </div>
          <button
            type="button"
            class="btn btn--sm"
            :class="enabled ? 'btn--primary' : 'btn--secondary'"
            :disabled="toggling"
            @click="toggleDebugMode"
          >
            {{ toggling ? '切换中…' : enabled ? '关闭调试模式' : '开启调试模式' }}
          </button>
        </div>
      </div>

      <!-- Download-only Security Note -->
      <div class="debug-policy" role="note">
        <span class="pill pill--accent">仅限下载查看</span>
        <span>网页端不展示请求体与模型回复正文，请通过下方「下载 JSON」或「下载 TXT」导出到本地查看完整未截断内容。</span>
      </div>

      <!-- Integrated Controls: Search + Retention Limits + Batch Actions -->
      <div class="debug-controls">
        <div class="search-wrap">
          <AppIcon name="search" :size="14" class="search-wrap__icon" />
          <input
            v-model="query"
            class="input search-wrap__input"
            placeholder="搜索请求编号、模型、路径或状态"
            aria-label="搜索调试抓包记录"
          >
        </div>

        <div class="debug-limits">
          <label class="limit-inline" for="debug-max-records">
            <span>保留</span>
            <input
              id="debug-max-records"
              v-model.number="maxRecordsInput"
              type="number"
              min="1"
              max="10000"
              step="1"
              class="input limit-input mono"
              aria-label="调试会话保存数量上限"
              @keyup.enter="saveRetentionLimits"
            >
            <span>条</span>
          </label>
          <label class="limit-inline" for="debug-max-total-mb">
            <span>上限</span>
            <input
              id="debug-max-total-mb"
              v-model.number="maxTotalMbInput"
              type="number"
              min="10"
              max="10240"
              step="10"
              class="input limit-input mono"
              aria-label="调试抓包容量上限（MB）"
              @keyup.enter="saveRetentionLimits"
            >
            <span>MB</span>
          </label>
          <button
            type="button"
            class="btn btn--secondary btn--xs"
            :disabled="savingLimits || !limitsDirty"
            @click="saveRetentionLimits"
          >
            {{ savingLimits ? '保存中…' : '保存上限' }}
          </button>
        </div>

        <div class="debug-batch">
          <button
            type="button"
            class="btn btn--secondary btn--xs"
            :disabled="exportingAll || !records.length"
            @click="downloadAll"
          >
            <AppIcon name="archive" :size="12" />
            <span>{{ exportingAll ? '打包中…' : '全部导出 (.zip)' }}</span>
          </button>
          <button
            type="button"
            class="btn btn--xs"
            :class="clearArmed ? 'btn--danger' : 'btn--ghost'"
            :disabled="clearing || !records.length"
            :title="clearArmed ? '再次点击确认清空全部调试抓包' : '清空全部调试抓包'"
            @click="clearArmed ? confirmClear() : armClear()"
            @blur="disarmClear"
          >
            <AppIcon name="trash" :size="12" />
            <span>{{ clearing ? '清空中…' : clearArmed ? '确认清空？' : '清空记录' }}</span>
          </button>
        </div>
      </div>

      <!-- Metadata Table (Download-only, zero <pre> nodes) -->
      <div class="debug-table-wrap" role="region" aria-label="调试抓包列表，仅提供下载与清理" tabindex="0">
        <table v-if="pageRows.length" class="table debug-table">
          <thead>
            <tr>
              <th>请求编号 / 时间</th>
              <th>模型 / 后端</th>
              <th>结果 / 尝试</th>
              <th class="col-num">抓包大小 / 字数</th>
              <th class="col-actions">下载导出 / 清理</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in pageRows" :key="item.request_id" :class="{ 'row-failed': item.outcome === '失败' }">
              <td class="dbg-col-id">
                <div class="mono debug-id">{{ item.request_id }}</div>
                <div class="cell-sub">{{ dateTime(item.captured_at) }} · {{ item.protocol || 'Chat' }}</div>
              </td>
              <td class="dbg-col-model">
                <div class="cell-main">{{ item.model || item.requested_model || '未知模型' }}</div>
                <div class="cell-sub">
                  {{ item.backend || '未知后端' }} · {{ requestTypeLabel(item.request_type) }} · {{ duration(item.duration_ms) }}<template v-if="item.thinking_label"> · 思考 {{ item.thinking_label }}</template><template v-if="item.max_output_tokens != null"> · 上限 {{ Number(item.max_output_tokens).toLocaleString('en-US') }}</template><template v-if="item.search_enabled"> · 联网搜索</template>
                </div>
              </td>
              <td class="dbg-col-outcome">
                <span class="pill" :class="item.outcome === '失败' ? 'pill--danger' : 'pill--success'">
                  {{ item.outcome || '完成' }}<template v-if="item.status_code"> · {{ item.status_code }}</template>
                </span>
                <div class="cell-sub">上游尝试 {{ item.attempt_count || 0 }} 次</div>
              </td>
              <td class="col-num mono tabular dbg-col-size">
                <div>{{ formatBytes(item.size_bytes) }}</div>
                <div class="cell-sub">正文 {{ exact(item.response_chars || 0) }} 字 · 思考 {{ exact(item.reasoning_chars || 0) }} 字</div>
              </td>
              <td class="col-actions dbg-col-actions">
                <div class="row row--end" style="gap:6px;">
                  <button
                    type="button"
                    class="btn btn--secondary btn--xs"
                    :disabled="Boolean(downloadingId)"
                    @click="downloadRecord(item.request_id, 'json')"
                  >
                    {{ downloadingId === `${item.request_id}:json` ? '下载中…' : '下载 JSON' }}
                  </button>
                  <button
                    type="button"
                    class="btn btn--ghost btn--xs dbg-txt-btn"
                    :disabled="Boolean(downloadingId)"
                    @click="downloadRecord(item.request_id, 'txt')"
                  >
                    {{ downloadingId === `${item.request_id}:txt` ? '下载中…' : '下载 TXT' }}
                  </button>
                  <button
                    type="button"
                    class="btn btn--ghost btn--xs btn--icon dbg-del-btn"
                    :disabled="deletingId === item.request_id"
                    :aria-label="`删除调试记录 ${item.request_id}`"
                    title="删除此条记录"
                    @click="removeRecord(item.request_id)"
                  >
                    <AppIcon name="close" :size="13" />
                  </button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>

        <div v-else class="empty-state">
          <div class="empty-state__icon">
            <AppIcon name="bug" :size="18" />
          </div>
          <div class="empty-state__title">{{ enabled ? '等待捕获新请求' : '暂无调试抓包记录' }}</div>
          <div class="empty-state__desc">
            {{
              enabled
                ? '调试模式已开启，新请求完成后将在此列出下载入口（网页端不直接展示正文）。'
                : '开启调试模式后，新请求的上游请求体与模型完整回复将自动归档供本地下载排查。'
            }}
          </div>
        </div>
      </div>

      <div v-if="totalPages > 1" class="card__footer row row--between">
        <span class="text-muted" style="font-size:var(--fs-xs);">第 {{ page }} / {{ totalPages }} 页</span>
        <div class="row">
          <button class="btn btn--secondary btn--xs" :disabled="page === 1" @click="page--">上一页</button>
          <button class="btn btn--secondary btn--xs" :disabled="page === totalPages" @click="page++">下一页</button>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.debug-head-actions {
  display: flex;
  align-items: center;
  gap: 14px;
  flex-wrap: wrap;
}

.debug-quota {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 4px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.debug-quota__track {
  width: 112px;
  height: 4px;
  border-radius: var(--r-full);
  background: var(--bg-muted);
  overflow: hidden;
}

.debug-quota__fill {
  height: 100%;
  border-radius: var(--r-full);
  background: var(--accent);
  transition: width var(--dur-base) var(--ease-out);
}

.debug-policy {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 10px 20px;
  background: color-mix(in srgb, var(--accent-subtle) 55%, var(--bg));
  border-bottom: 1px solid var(--border-subtle);
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.debug-controls {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 12px 20px;
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--border-subtle);
}

.search-wrap {
  position: relative;
  flex: 1 1 220px;
  max-width: 300px;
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
  height: 30px;
  background: var(--bg-elevated);
}

.debug-limits {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.limit-inline {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.limit-input {
  width: 72px;
  height: 28px;
  padding: 0 7px;
  text-align: right;
  font-size: var(--fs-xs);
  background: var(--bg-elevated);
}

.debug-batch {
  display: flex;
  align-items: center;
  gap: 6px;
}

.debug-table-wrap {
  overflow-x: auto;
}

.debug-table {
  min-width: 780px;
}

.debug-table .col-num {
  text-align: right;
  white-space: nowrap;
}

.debug-table .col-actions {
  text-align: right;
  white-space: nowrap;
}

.debug-id {
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.cell-main {
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.cell-sub {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  margin-top: 2px;
}

.row-failed {
  background: color-mix(in srgb, var(--danger-subtle) 65%, transparent);
}

@media (max-width: 768px) {
  .debug-policy,
  .debug-controls {
    padding: 12px 16px;
  }
  .search-wrap {
    max-width: none;
    flex-basis: 100%;
  }
  .debug-quota {
    align-items: flex-start;
  }
}

@media (max-width: 680px) {
  .debug-head-actions {
    width: 100%;
    justify-content: space-between;
  }
  .debug-limits {
    width: 100%;
    justify-content: space-between;
    gap: 6px;
  }
  .limit-input {
    width: 58px;
  }
  .debug-batch {
    width: 100%;
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }
  .debug-batch .btn {
    justify-content: center;
    height: 32px;
  }
  .debug-batch .btn--ghost {
    background: var(--bg-elevated);
    border: 1px solid var(--border);
  }
  .debug-table-wrap {
    overflow-x: visible;
  }
  .debug-table {
    min-width: 0;
    display: block;
  }
  .debug-table thead {
    display: none;
  }
  .debug-table tbody {
    display: block;
  }
  .debug-table tbody tr {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 8px 10px;
    padding: 14px 16px;
    border-bottom: 1px solid var(--border-subtle);
    align-items: start;
  }
  .debug-table tbody tr:last-child {
    border-bottom: none;
  }
  .debug-table tbody td {
    display: block;
    padding: 0;
    border: none;
    text-align: left !important;
    min-width: 0;
    white-space: normal;
  }
  .dbg-col-id {
    grid-column: 1 / 2;
    grid-row: 1;
  }
  .dbg-col-outcome {
    grid-column: 2 / 3;
    grid-row: 1;
    justify-self: end;
    text-align: right !important;
  }
  .dbg-col-model {
    grid-column: 1 / -1;
    grid-row: 2;
  }
  .dbg-col-size {
    grid-column: 1 / -1;
    grid-row: 3;
    display: flex !important;
    align-items: baseline;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 4px 10px;
    padding: 7px 10px !important;
    background: var(--bg);
    border: 1px solid var(--border-subtle) !important;
    border-radius: var(--r-md);
    font-size: var(--fs-xs);
  }
  .dbg-col-size .cell-sub {
    margin-top: 0;
  }
  .dbg-col-actions {
    grid-column: 1 / -1;
    grid-row: 4;
    padding-top: 2px !important;
  }
  .dbg-col-actions .row {
    width: 100%;
    display: grid;
    grid-template-columns: 1fr 1fr auto;
    gap: 8px !important;
  }
  .dbg-col-actions .btn {
    justify-content: center;
    height: 32px;
  }
  .dbg-txt-btn,
  .dbg-del-btn {
    background: var(--bg-elevated);
    border: 1px solid var(--border);
  }
}
</style>

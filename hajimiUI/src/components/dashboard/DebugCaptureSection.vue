<script setup>
import { computed, onUnmounted, ref, watch } from 'vue'
import { useDashboardStore } from '../../stores/dashboard'
import { dateTime, duration, exact } from '../../services/format'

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
const toast = ref('')
let clearDisarmTimer = null
let toastTimer = null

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

const limitsDirty = computed(() =>
  Number(maxRecordsInput.value) !== Number(capture.value.max_records || 100) ||
  Number(maxTotalMbInput.value) !== Number(capture.value.max_total_mb || 200)
)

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
    ]
      .join(' ')
      .toLowerCase()
      .includes(q)
  )
})

const totalPages = computed(() => Math.max(1, Math.ceil(filtered.value.length / pageSize)))
const pageRows = computed(() => filtered.value.slice((page.value - 1) * pageSize, page.value * pageSize))

watch(query, () => { page.value = 1 })
watch(totalPages, (n) => { page.value = Math.min(page.value, n) })

function showToast(msg) {
  toast.value = msg
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => { toast.value = '' }, 2200)
}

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
    showToast(next ? '调试模式已开启，将完整捕获上游请求与模型回复' : '调试模式已关闭（已有抓包仍可下载或清理）')
  } catch (e) {
    showToast(e.message || '切换调试模式失败')
  } finally {
    toggling.value = false
  }
}

async function saveRetentionLimits() {
  if (savingLimits.value) return
  const nextCount = Number(maxRecordsInput.value)
  const nextMb = Number(maxTotalMbInput.value)
  if (!Number.isInteger(nextCount) || nextCount < 1 || nextCount > 10000) {
    showToast('保存数量需为 1 ~ 10000 的整数')
    return
  }
  if (!Number.isInteger(nextMb) || nextMb < 10 || nextMb > 10240) {
    showToast('容量上限需为 10 ~ 10240 的整数（MB）')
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
    showToast(`已保存：最多保留 ${nextCount} 条 / ${nextMb} MB`)
  } catch (e) {
    showToast(e.message || '保存上限失败')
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
    showToast(`已开始下载 ${filename}`)
  } catch (e) {
    showToast(e.message || '下载失败')
  } finally {
    downloadingId.value = ''
  }
}

async function downloadAll() {
  if (exportingAll.value || !records.value.length) return
  exportingAll.value = true
  try {
    const filename = await store.downloadAllDebugRecords('json')
    showToast(`已导出 ${filename}`)
  } catch (e) {
    showToast(e.message || '打包导出失败')
  } finally {
    exportingAll.value = false
  }
}

async function removeRecord(requestId) {
  if (deletingId.value) return
  deletingId.value = requestId
  try {
    await store.deleteDebugRecord(requestId)
    showToast('已删除该条调试记录')
  } catch (e) {
    showToast(e.message || '删除失败')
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
    showToast(res?.message || '调试记录已清空')
  } catch (e) {
    showToast(e.message || '清空失败')
  } finally {
    clearing.value = false
  }
}

onUnmounted(() => {
  clearTimeout(clearDisarmTimer)
  clearTimeout(toastTimer)
})
</script>

<template>
  <section class="section debug-section" aria-label="调试模式抓包导出">
    <div class="section__header">
      <div>
        <h2 class="section__title">
          调试模式
          <span class="pill" :class="enabled ? 'pill--warning' : ''">
            <span v-if="enabled" class="pill__dot pill__dot--pulse" />
            {{ enabled ? '已开启 · 录制中' : '已关闭' }}
          </span>
        </h2>
        <p class="section-description">
          开启后将完整捕获上游收到的具体请求与模型的具体回复（不截断），最多保留 {{ capture.max_records }} 条 / {{ capture.max_total_mb }} MB（满时自动淘汰最旧）。
        </p>
      </div>
      <div class="debug-header-actions">
        <span class="pill pill--accent" :title="`当前已捕获 ${capture.count} 条记录，占用 ${formatBytes(capture.total_bytes)}`">
          {{ capture.count }} / {{ capture.max_records }} 条 · {{ formatBytes(capture.total_bytes) }}
        </span>
        <button
          class="btn btn--sm"
          :class="enabled ? 'btn--primary' : 'btn--secondary'"
          :disabled="toggling"
          @click="toggleDebugMode"
        >
          {{ toggling ? '切换中…' : enabled ? '关闭调试模式' : '开启调试模式' }}
        </button>
      </div>
    </div>

    <div class="debug-notice" role="note">
      <span class="debug-notice__badge">仅限下载查看</span>
      <span>网页端不展示请求体与模型回复正文，请点击「下载 JSON」或「下载 TXT」导出到本地查看完整未截断内容。</span>
    </div>

    <div class="debug-retention-bar">
      <div class="debug-retention-bar__fields">
        <label class="debug-limit-field" for="debug-max-records">
          <span>保存数量</span>
          <input
            id="debug-max-records"
            v-model.number="maxRecordsInput"
            type="number"
            min="1"
            max="10000"
            step="1"
            class="input debug-limit-input mono"
            aria-label="调试会话保存数量上限"
            @keyup.enter="saveRetentionLimits"
          >
          <span>条</span>
        </label>
        <label class="debug-limit-field" for="debug-max-total-mb">
          <span>空间上限</span>
          <input
            id="debug-max-total-mb"
            v-model.number="maxTotalMbInput"
            type="number"
            min="10"
            max="10240"
            step="10"
            class="input debug-limit-input mono"
            aria-label="调试抓包容量上限（MB）"
            @keyup.enter="saveRetentionLimits"
          >
          <span>MB</span>
        </label>
      </div>
      <div class="debug-retention-bar__actions">
        <span class="text-muted" style="font-size:var(--fs-xs);">调低后立即按最新条数裁剪旧记录</span>
        <button
          class="btn btn--secondary btn--sm"
          :disabled="savingLimits || !limitsDirty"
          @click="saveRetentionLimits"
        >
          {{ savingLimits ? '保存中…' : '保存上限' }}
        </button>
      </div>
    </div>

    <div class="debug-toolbar">
      <input
        v-model="query"
        class="input debug-search"
        placeholder="搜索请求编号、模型、路径或状态"
        aria-label="搜索调试抓包记录"
      >
      <div class="debug-toolbar__actions">
        <button
          class="btn btn--secondary btn--sm"
          :disabled="exportingAll || !records.length"
          @click="downloadAll"
        >
          {{ exportingAll ? '打包中…' : '全部导出 (.zip)' }}
        </button>
        <button
          class="btn btn--sm debug-clear-btn"
          :class="clearArmed ? 'debug-clear-btn--armed' : 'btn--ghost'"
          :disabled="clearing || !records.length"
          :title="clearArmed ? '再次点击确认清空全部调试抓包' : '清空全部调试抓包'"
          @click="clearArmed ? confirmClear() : armClear()"
          @blur="disarmClear"
        >
          {{ clearing ? '清空中…' : clearArmed ? '确认清空？' : '清空记录' }}
        </button>
      </div>
    </div>

    <div class="card debug-table" role="region" aria-label="调试抓包列表，仅提供下载与清理" tabindex="0">
      <table v-if="pageRows.length" class="table">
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
          <tr v-for="item in pageRows" :key="item.request_id" :class="{ 'debug-row--failed': item.outcome === '失败' }">
            <td>
              <span class="mono debug-id">{{ item.request_id }}</span>
              <small>{{ dateTime(item.captured_at) }} · {{ item.protocol || 'Chat' }}</small>
            </td>
            <td>
              <span>{{ item.model || item.requested_model || '未知模型' }}</span>
              <small>{{ item.backend || '未知后端' }} · {{ requestTypeLabel(item.request_type) }} · {{ duration(item.duration_ms) }}</small>
            </td>
            <td>
              <span class="pill" :class="item.outcome === '失败' ? 'pill--warning' : 'pill--success'">
                {{ item.outcome || '完成' }}<template v-if="item.status_code"> · {{ item.status_code }}</template>
              </span>
              <small>上游尝试 {{ item.attempt_count || 0 }} 次</small>
            </td>
            <td class="col-num mono">
              <span>{{ formatBytes(item.size_bytes) }}</span>
              <small>正文 {{ exact(item.response_chars || 0) }} 字 · 思考 {{ exact(item.reasoning_chars || 0) }} 字</small>
            </td>
            <td class="col-actions">
              <div class="debug-row-actions">
                <button
                  class="btn btn--secondary btn--sm"
                  :disabled="Boolean(downloadingId)"
                  @click="downloadRecord(item.request_id, 'json')"
                >
                  {{ downloadingId === `${item.request_id}:json` ? '下载中…' : '下载 JSON' }}
                </button>
                <button
                  class="btn btn--ghost btn--sm"
                  :disabled="Boolean(downloadingId)"
                  @click="downloadRecord(item.request_id, 'txt')"
                >
                  {{ downloadingId === `${item.request_id}:txt` ? '下载中…' : '下载 TXT' }}
                </button>
                <button
                  class="btn btn--ghost btn--sm btn--icon"
                  :disabled="deletingId === item.request_id"
                  :aria-label="`删除调试记录 ${item.request_id}`"
                  title="删除此条记录"
                  @click="removeRecord(item.request_id)"
                >
                  ✕
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
      <div v-else class="empty-state" style="padding:var(--sp-8);">
        <div class="empty-state__icon">{{ enabled ? '◎' : '∅' }}</div>
        <div class="empty-state__title">{{ enabled ? '等待捕获新请求' : '暂无调试抓包记录' }}</div>
        <div class="empty-state__desc">
          {{ enabled ? '调试模式已开启，新请求完成后将在此列出下载入口（网页端不直接展示内容）。' : '点击右上角「开启调试模式」后，新请求的上游请求体与模型完整回复将自动保存并支持下载导出。' }}
        </div>
      </div>
    </div>

    <div v-if="totalPages > 1" class="row debug-pagination">
      <button class="btn btn--secondary btn--sm" :disabled="page === 1" @click="page--">上一页</button>
      <span class="text-muted" style="font-size:var(--fs-xs);">{{ page }} / {{ totalPages }}</span>
      <button class="btn btn--secondary btn--sm" :disabled="page === totalPages" @click="page++">下一页</button>
    </div>

    <Transition name="toast-fade">
      <div v-if="toast" class="debug-toast">{{ toast }}</div>
    </Transition>
  </section>
</template>

<style scoped>
.debug-header-actions {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-shrink: 0;
}

.debug-notice {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-2);
  padding: var(--sp-2) var(--sp-3);
  margin-bottom: 10px;
  border: 1px solid var(--border);
  border-radius: var(--r-md);
  background: var(--bg-subtle);
  font-size: var(--fs-xs);
  color: var(--text-muted);
}
.debug-notice__badge {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: var(--r-full);
  background: var(--accent-subtle);
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
}

.debug-retention-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--sp-2) var(--sp-3);
  padding: var(--sp-2) var(--sp-3);
  margin-bottom: 10px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
}
.debug-retention-bar__fields {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
}
.debug-limit-field {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}
.debug-limit-input {
  width: 84px;
  height: 28px;
  padding: 0 8px;
  text-align: right;
  font-size: var(--fs-xs);
}
.debug-retention-bar__actions {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-shrink: 0;
}

.debug-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--sp-2) var(--sp-3);
  padding: var(--sp-2) var(--sp-3);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
  margin-bottom: 12px;
}
.debug-search {
  flex: 1 1 240px;
  max-width: 340px;
  height: 30px;
}
.debug-toolbar__actions {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-shrink: 0;
}

.debug-clear-btn--armed {
  background: var(--danger);
  color: white;
  font-weight: var(--fw-semibold);
}
.debug-clear-btn--armed:hover:not(:disabled) {
  background: var(--danger-strong);
}

.debug-table {
  overflow-x: auto;
}
.debug-table table {
  min-width: 820px;
}
.debug-table td {
  vertical-align: middle;
}
.debug-table small {
  display: block;
  color: var(--text-muted);
  font-size: 11px;
  margin-top: 3px;
}
.debug-id {
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}
.debug-table .col-num {
  text-align: right;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.debug-table .col-actions {
  text-align: right;
  white-space: nowrap;
}
.debug-row-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.debug-row--failed {
  background: var(--danger-subtle);
}
.debug-pagination {
  justify-content: flex-end;
  align-items: center;
  gap: var(--sp-2);
  margin-top: 10px;
}

.debug-toast {
  position: fixed;
  left: 50%;
  bottom: calc(var(--sp-8) + env(safe-area-inset-bottom, 0px));
  transform: translateX(-50%);
  z-index: 200;
  padding: var(--sp-2) var(--sp-4);
  background: var(--bg-inverse);
  color: var(--text-inverse);
  border-radius: var(--r-full);
  font-size: var(--fs-sm);
  box-shadow: var(--shadow-lg);
  pointer-events: none;
  white-space: nowrap;
}
.toast-fade-enter-active,
.toast-fade-leave-active {
  transition: opacity var(--dur-base) var(--ease-out), transform var(--dur-base) var(--ease-out);
}
.toast-fade-enter-from,
.toast-fade-leave-to {
  opacity: 0;
  transform: translateX(-50%) translateY(8px);
}

@media (max-width: 768px) {
  .debug-header-actions {
    width: 100%;
    justify-content: space-between;
  }
  .debug-retention-bar__actions {
    width: 100%;
    justify-content: space-between;
  }
  .debug-search {
    max-width: none;
    flex-basis: 100%;
  }
  .debug-toolbar__actions {
    width: 100%;
    justify-content: flex-end;
  }
}
</style>

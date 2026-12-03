<script setup>
import { exact } from '../../../services/format'
import AppDialog from '../../ui/AppDialog.vue'
import AppIcon from '../../ui/AppIcon.vue'
import { managementRequest } from '../../../services/http'
import { useDashboardStore } from '../../../stores/dashboard'
import { computed, ref, onUnmounted, watch, defineAsyncComponent } from 'vue'

const ApiCallsChart = defineAsyncComponent(() => import('./ApiCallsChart.vue'))

const dashboardStore = useDashboardStore()
const actionController = new AbortController()
onUnmounted(() => actionController.abort())

// ---------- UI state ----------
const showTable = ref(true)
const collapsedKeys = ref({})

const dialogState = ref({
  add: false,
  test: false,
  clear: false,
  export: false,
  detail: false,
})

function openDialog(name) {
  Object.keys(dialogState.value).forEach((k) => (dialogState.value[k] = false))
  dialogState.value[name] = true
}

// ---------- Add keys ----------
const newApiKeys = ref('')
const addError = ref('')
const addSuccess = ref('')
const isAdding = ref(false)

async function submitAdd() {
  if (isAdding.value) return
  addError.value = ''
  addSuccess.value = ''
  if (!newApiKeys.value.trim()) {
    addError.value = '请至少输入一个密钥'
    return
  }
  const keys = newApiKeys.value
    .split(/[,\n\r]+/)
    .map((s) => s.trim())
    .filter(Boolean)
  if (keys.some((k) => k.length < 10)) {
    addError.value = '部分密钥长度过短，请检查后重试'
    return
  }
  isAdding.value = true
  try {
    await dashboardStore.updateConfig('geminiApiKeys', newApiKeys.value, dashboardStore.sessionPassword)
    addSuccess.value = `已添加 ${keys.length} 个密钥`
    newApiKeys.value = ''
    await dashboardStore.fetchDashboardData()
  } catch (e) {
    addError.value = e.message || '添加密钥失败'
  } finally {
    isAdding.value = false
  }
}

// ---------- Test keys ----------
const testPassword = ref('')
const testError = ref('')
const testProgress = ref({ completed: 0, total: 0, valid: 0, invalid: 0, is_completed: false })
const isTesting = ref(false)
let testPollTimer = null
let pollController = null
let pollVersion = 0
let disposed = false
const MAX_POLL_FAILURES = 10
let pollFailures = 0

function stopPolling() {
  pollVersion += 1
  pollController?.abort()
  pollController = null
  if (testPollTimer) {
    clearTimeout(testPollTimer)
    testPollTimer = null
  }
}

onUnmounted(() => {
  disposed = true
  stopPolling()
})

async function startTest() {
  testError.value = ''
  if (!testPassword.value && !dashboardStore.isUnlocked) {
    testError.value = '请输入密码'
    return
  }
  if (isTesting.value) return
  stopPolling()
  pollFailures = 0
  const version = pollVersion
  isTesting.value = true
  testProgress.value = { completed: 0, total: 0, valid: 0, invalid: 0, is_completed: false }
  try {
    const payload = testPassword.value ? { password: testPassword.value } : {}
    await managementRequest('/api/test-api-keys', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed || version !== pollVersion) return
    testPollTimer = setTimeout(pollTestProgress, 1500)
  } catch (e) {
    testError.value = e.message || '启动测试失败'
    isTesting.value = false
  }
}

async function pollTestProgress() {
  const version = pollVersion
  const controller = new AbortController()
  pollController = controller
  const timeout = setTimeout(() => controller.abort(), 10000)
  try {
    const r = await fetch('/api/test-api-keys/progress', {
      headers: dashboardStore.authHeaders(),
      credentials: 'same-origin',
      signal: controller.signal,
    })
    if (disposed || version !== pollVersion) return
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    const data = await r.json()
    if (disposed || version !== pollVersion) return
    if (data.is_running === false && !data.is_completed) {
      stopPolling()
      isTesting.value = false
      testError.value = '测试任务已丢失，请重新启动测试'
      return
    }
    pollFailures = 0
    testProgress.value = data
    if (data.is_completed) {
      stopPolling()
      isTesting.value = false
      await dashboardStore.fetchDashboardData()
    }
  } catch {
    if (disposed || version !== pollVersion) return
    if (++pollFailures >= MAX_POLL_FAILURES) {
      stopPolling()
      isTesting.value = false
      testError.value = '进度轮询多次失败，测试可能已被中断'
    }
  } finally {
    clearTimeout(timeout)
    if (pollController === controller) pollController = null
    if (!disposed && version === pollVersion && isTesting.value) {
      testPollTimer = setTimeout(pollTestProgress, 1500)
    }
  }
}

// ---------- Clear invalid ----------
const clearPassword = ref('')
const clearError = ref('')
const clearSuccess = ref('')
const isClearing = ref(false)

async function submitClear() {
  if (isClearing.value) return
  clearError.value = ''
  clearSuccess.value = ''
  if (!clearPassword.value && !dashboardStore.isUnlocked) {
    clearError.value = '请输入密码'
    return
  }
  const assertCurrent = dashboardStore.captureSession()
  isClearing.value = true
  try {
    const payload = clearPassword.value ? { password: clearPassword.value } : {}
    const data = await managementRequest('/api/clear-invalid-api-keys', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed) return
    assertCurrent()
    clearSuccess.value = data.message || '已清除'
    clearPassword.value = ''
    await dashboardStore.fetchDashboardData()
  } catch (e) {
    clearError.value = e.message || '操作失败'
  } finally {
    isClearing.value = false
  }
}

// ---------- Export valid ----------
const exportPassword = ref('')
const exportError = ref('')
const exportedKeys = ref([])
const isExporting = ref(false)

async function submitExport() {
  if (isExporting.value) return
  exportError.value = ''
  exportedKeys.value = []
  if (!exportPassword.value && !dashboardStore.isUnlocked) {
    exportError.value = '请输入密码'
    return
  }
  const assertCurrent = dashboardStore.captureSession()
  isExporting.value = true
  try {
    const payload = exportPassword.value ? { password: exportPassword.value } : {}
    const data = await managementRequest('/api/export-valid-api-keys', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed) return
    assertCurrent()
    exportedKeys.value = data.keys || []
    exportPassword.value = ''
  } catch (e) {
    exportError.value = e.message || '操作失败'
  } finally {
    isExporting.value = false
  }
}

// ---------- Key detail ----------
const detailStat = ref(null)
const detailPassword = ref('')
const detailError = ref('')
const revealedKey = ref('')
const isRevealing = ref(false)
const isEnabling = ref(false)

function openDetail(stat) {
  detailStat.value = stat
  detailPassword.value = ''
  detailError.value = ''
  revealedKey.value = ''
  isRevealing.value = false
  isEnabling.value = false
  openDialog('detail')
}

// 禁用时间由后端以 ISO 字符串（可能带时区偏移）落盘，直接显示会带上
// "T" 与 "+00:00"，这里只保留到秒的人类可读形式。
function formatMoment(value) {
  if (!value) return ''
  const text = String(value).replace('T', ' ')
  const cut = text.search(/(?:[+-]\d{2}:?\d{2}|Z)$/)
  return (cut > 0 ? text.slice(0, cut) : text).trim()
}

function disabledTitle(stat) {
  if (!stat?.disabled) return ''
  const status = stat.disabled_status || 403
  const reason = stat.disabled_reason || '上游认证失败或权限不足'
  const at = stat.disabled_at ? `（${formatMoment(stat.disabled_at)}）` : ''
  return `上游返回 HTTP ${status}：${reason}${at}。该密钥已禁用，不再参与轮换。`
}

async function enableKey() {
  if (!detailStat.value || isEnabling.value) return
  detailError.value = ''
  const assertCurrent = dashboardStore.captureSession()
  isEnabling.value = true
  try {
    const payload = { key_id: detailStat.value.api_key }
    if (detailPassword.value) payload.password = detailPassword.value
    await managementRequest('/api/api-key-enable', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed) return
    assertCurrent()
    detailStat.value.disabled = false
    detailStat.value.disabled_status = null
    detailStat.value.disabled_at = null
    detailStat.value.disabled_reason = null
    dashboardStore.notify('已启用该密钥，将重新参与轮换')
    await dashboardStore.fetchDashboardData()
  } catch (e) {
    detailError.value = e.message || '启用密钥失败'
  } finally {
    isEnabling.value = false
  }
}

async function revealDetailKey() {
  if (!detailStat.value || isRevealing.value) return
  detailError.value = ''
  if (!detailPassword.value && !dashboardStore.isUnlocked) {
    detailError.value = '请输入密码'
    return
  }
  const assertCurrent = dashboardStore.captureSession()
  isRevealing.value = true
  try {
    const payload = { key_id: detailStat.value.api_key }
    if (detailPassword.value) payload.password = detailPassword.value
    const data = await managementRequest('/api/api-key-detail', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed) return
    assertCurrent()
    revealedKey.value = data.key || ''
    detailPassword.value = ''
    if (!revealedKey.value) detailError.value = '服务端未返回密钥明文'
  } catch (e) {
    detailError.value = e.message || '获取密钥失败'
  } finally {
    isRevealing.value = false
  }
}

function hideDetailKey() {
  revealedKey.value = ''
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text)
    dashboardStore.notify('已复制到剪贴板')
  } catch (e) {
    console.error('copy:', e)
    dashboardStore.notify('复制失败，请手动复制')
  }
}

// ---------- Table ----------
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

const pageRows = computed(() => {
  const start = (currentPage.value - 1) * pageSize
  return filteredKeys.value.slice(start, start + pageSize)
})

const totalCalls = computed(() => dashboardStore.apiKeyStats.reduce((s, k) => s + (k.calls_24h || 0), 0))
const totalTokens = computed(() => dashboardStore.apiKeyStats.reduce((s, k) => s + (k.total_tokens || 0), 0))
// 被上游 401/403 自动禁用的密钥数量：面板顶部直接给出总数，
// 不必逐行去找红色徽标。
const disabledCount = computed(
  () => dashboardStore.apiKeyStats.filter((stat) => stat.disabled).length,
)

function fmt(n) {
  if (n == null) return '0'
  if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B'
  if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M'
  if (n >= 1e3) return (n / 1e3).toFixed(1) + 'k'
  return String(n)
}

function modelList(stat) {
  return Object.entries(stat.model_stats || {})
    .map(([m, d]) => ({ m, calls: d.calls || 0, tokens: d.tokens || 0 }))
    .sort((a, b) => b.calls - a.calls)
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
          <span :title="exact(totalCalls)">{{ fmt(totalCalls) }}</span> 次 · 令牌
          <span :title="exact(totalTokens)">{{ fmt(totalTokens) }}</span>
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

      <div v-if="pageRows.length" class="key-table-scroll" role="region" aria-label="密钥用量，可左右滚动查看更多" tabindex="0">
        <table class="table key-table">
          <thead>
            <tr>
              <th>密钥</th>
              <th class="col-num">本周期调用</th>
              <th class="col-num">令牌</th>
              <th style="width:150px;">本地额度估算</th>
              <th>模型分布</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="stat in pageRows" :key="stat.api_key">
              <tr class="key-row">
                <td class="key-col-name" style="font-weight:500;color:var(--text-strong);">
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
                <td class="col-num mono tabular key-col-calls" :title="exact(stat.calls_24h)">{{ fmt(stat.calls_24h) }}</td>
                <td class="col-num mono tabular key-col-tokens" :title="exact(stat.total_tokens)">{{ fmt(stat.total_tokens) }}</td>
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
                    v-if="modelList(stat).length && !stat.disabled"
                    type="button"
                    class="btn btn--ghost btn--xs"
                    @click="toggleModels(stat.api_key)"
                  >
                    <span>{{ modelList(stat).length }} 个模型</span>
                    <AppIcon :name="collapsedKeys[stat.api_key] ? 'chevron-down' : 'chevron-right'" :size="12" />
                  </button>
                  <span v-else-if="!stat.disabled" class="text-subtle">—</span>
                </td>
              </tr>
              <tr v-if="collapsedKeys[stat.api_key]" class="key-subtable-row">
                <td colspan="5" style="padding:0;border:none;">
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
                        <tr v-for="m in modelList(stat)" :key="m.m">
                          <td class="mono">{{ m.m }}</td>
                          <td class="col-num mono tabular" :title="exact(m.calls)">{{ fmt(m.calls) }}</td>
                          <td class="col-num mono tabular" :title="exact(m.tokens)">{{ fmt(m.tokens) }}</td>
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

      <div v-if="totalPages > 1" class="card__footer row row--between">
        <span class="text-muted" style="font-size:var(--fs-xs);">
          第 {{ currentPage }} / {{ totalPages }} 页
        </span>
        <div class="row">
          <button
            class="btn btn--secondary btn--xs"
            aria-label="上一页密钥"
            :disabled="currentPage === 1"
            @click="currentPage--"
          >
            <AppIcon name="chevron-left" :size="13" />
          </button>
          <button
            class="btn btn--secondary btn--xs"
            aria-label="下一页密钥"
            :disabled="currentPage === totalPages"
            @click="currentPage++"
          >
            <AppIcon name="chevron-right" :size="13" />
          </button>
        </div>
      </div>
    </div>
  </div>

  <!-- Add dialog -->
  <AppDialog v-model="dialogState.add" title="添加 API 密钥" :busy="isAdding" v-slot="{ close }">
    <div class="modal__header">
      <div class="modal__title">添加 API 密钥</div>
      <button class="btn btn--ghost btn--icon btn--sm" :disabled="isAdding" aria-label="关闭添加密钥窗口" @click="close">
        <AppIcon name="close" :size="16" />
      </button>
    </div>
    <div class="modal__body">
      <div class="field mb-4">
        <label class="field__label">密钥（每行一个或逗号分隔，支持 AIzaSy… 经典格式与 AQ.… 新格式）</label>
        <textarea v-model="newApiKeys" class="textarea" rows="6" placeholder="AIzaSy…&#10;AQ.…" />
      </div>
      <div v-if="addError" class="banner banner--danger">{{ addError }}</div>
      <div v-if="addSuccess" class="banner banner--success">{{ addSuccess }}</div>
    </div>
    <div class="modal__footer">
      <button class="btn btn--secondary btn--sm" :disabled="isAdding" @click="close">取消</button>
      <button class="btn btn--primary btn--sm" :disabled="isAdding" @click="submitAdd">
        {{ isAdding ? '添加中…' : '添加密钥' }}
      </button>
    </div>
  </AppDialog>

  <!-- Test dialog -->
  <AppDialog v-model="dialogState.test" title="测试密钥" :busy="isTesting" v-slot="{ close }">
    <div class="modal__header">
      <div class="modal__title">测试密钥</div>
      <button class="btn btn--ghost btn--icon btn--sm" :disabled="isTesting" aria-label="关闭测试密钥窗口" @click="close">
        <AppIcon name="close" :size="16" />
      </button>
    </div>
    <div class="modal__body">
      <p class="text-muted mb-4" style="font-size:var(--fs-sm);">
        逐个探测密钥池中的密钥以验证可用性。此操作会消耗上游速率配额。
      </p>
      <div class="field mb-4">
        <label class="field__label">管理密码</label>
        <input
          v-model="testPassword"
          type="password"
          class="input"
          autocomplete="current-password"
          :placeholder="dashboardStore.isUnlocked ? '已登录当前会话，可留空直接操作' : '请输入密码'"
        >
      </div>
      <div v-if="testError" class="banner banner--danger">{{ testError }}</div>
      <div v-if="testProgress.total > 0" class="mt-4">
        <div class="row row--between mb-2" style="font-size:var(--fs-sm);">
          <span class="text-muted">探测进度</span>
          <span class="mono tabular">{{ testProgress.completed }} / {{ testProgress.total }}</span>
        </div>
        <div class="progress">
          <div
            class="progress__bar"
            :style="{ width: (testProgress.completed / Math.max(1, testProgress.total)) * 100 + '%' }"
          />
        </div>
        <div class="row row--between mt-2" style="font-size:var(--fs-sm);">
          <span class="text-success">{{ testProgress.valid }} 个有效</span>
          <span class="text-danger">{{ testProgress.invalid }} 个无效</span>
        </div>
      </div>
    </div>
    <div class="modal__footer">
      <button class="btn btn--secondary btn--sm" :disabled="isTesting" @click="close">取消</button>
      <button class="btn btn--primary btn--sm" :disabled="isTesting" @click="startTest">
        {{ isTesting ? '测试中…' : '开始测试' }}
      </button>
    </div>
  </AppDialog>

  <!-- Clear invalid dialog -->
  <AppDialog v-model="dialogState.clear" title="清除无效密钥" :busy="isClearing" v-slot="{ close }">
    <div class="modal__header">
      <div class="modal__title">清除无效密钥</div>
      <button class="btn btn--ghost btn--icon btn--sm" :disabled="isClearing" aria-label="关闭清除密钥窗口" @click="close">
        <AppIcon name="close" :size="16" />
      </button>
    </div>
    <div class="modal__body">
      <p class="text-muted mb-4" style="font-size:var(--fs-sm);">
        将删除所有被标记为无效的密钥，此操作不可撤销。
      </p>
      <div class="field">
        <label class="field__label">管理密码</label>
        <input
          v-model="clearPassword"
          type="password"
          class="input"
          autocomplete="current-password"
          :placeholder="dashboardStore.isUnlocked ? '已登录当前会话，可留空直接操作' : '请输入密码'"
        >
      </div>
      <div v-if="clearError" class="banner banner--danger mt-4">{{ clearError }}</div>
      <div v-if="clearSuccess" class="banner banner--success mt-4">{{ clearSuccess }}</div>
    </div>
    <div class="modal__footer">
      <button class="btn btn--secondary btn--sm" :disabled="isClearing" @click="close">取消</button>
      <button class="btn btn--primary btn--sm" :disabled="isClearing" @click="submitClear">
        {{ isClearing ? '清除中…' : '确认清除' }}
      </button>
    </div>
  </AppDialog>

  <!-- Export dialog -->
  <AppDialog v-model="dialogState.export" title="导出有效密钥" :busy="isExporting" v-slot="{ close }">
    <div class="modal__header">
      <div class="modal__title">导出有效密钥</div>
      <button class="btn btn--ghost btn--icon btn--sm" :disabled="isExporting" aria-label="关闭导出密钥窗口" @click="close">
        <AppIcon name="close" :size="16" />
      </button>
    </div>
    <div class="modal__body">
      <div class="field mb-4">
        <label class="field__label">管理密码</label>
        <input
          v-model="exportPassword"
          type="password"
          class="input"
          autocomplete="current-password"
          :placeholder="dashboardStore.isUnlocked ? '已登录当前会话，可留空直接操作' : '请输入密码'"
        >
      </div>
      <div v-if="exportError" class="banner banner--danger">{{ exportError }}</div>
      <div v-if="exportedKeys.length">
        <div class="row row--between mb-2">
          <span class="field__label">{{ exportedKeys.length }} 个有效密钥</span>
          <button class="btn btn--secondary btn--xs" @click="copyText(exportedKeys.join('\n'))">
            <AppIcon name="copy" :size="12" />
            <span>复制全部</span>
          </button>
        </div>
        <div class="keys-list">
          <div
            v-for="k in exportedKeys"
            :key="k"
            class="keys-list__row mono"
            title="点击复制"
            @click="copyText(k)"
          >
            {{ k }}
          </div>
        </div>
      </div>
    </div>
    <div class="modal__footer">
      <button class="btn btn--secondary btn--sm" :disabled="isExporting" @click="close">关闭</button>
      <button class="btn btn--primary btn--sm" :disabled="isExporting" @click="submitExport">
        {{ isExporting ? '导出中…' : '导出' }}
      </button>
    </div>
  </AppDialog>

  <!-- Key detail dialog -->
  <AppDialog v-model="dialogState.detail" title="密钥详情" v-slot="{ close }">
    <div class="modal__header">
      <div class="modal__title">密钥详情</div>
      <button class="btn btn--ghost btn--icon btn--sm" aria-label="关闭密钥详情窗口" @click="close">
        <AppIcon name="close" :size="16" />
      </button>
    </div>
    <div v-if="detailStat" class="modal__body">
      <div class="key-detail__head">
        <div class="key-detail__head-main">
          <div class="field__label">密钥标识</div>
          <div class="mono key-detail__id" :title="detailStat.api_key">{{ detailStat.api_key }}</div>
        </div>
        <div class="key-detail__head-metric">
          <div class="field__label">本周期调用</div>
          <div class="mono tabular" :title="exact(detailStat.calls_24h)">{{ fmt(detailStat.calls_24h) }}</div>
        </div>
        <div class="key-detail__head-metric">
          <div class="field__label">累计令牌</div>
          <div class="mono tabular" :title="exact(detailStat.total_tokens)">{{ fmt(detailStat.total_tokens) }}</div>
        </div>
      </div>

      <div v-if="detailStat.disabled" class="key-detail__blocked">
        <AppIcon name="shield" :size="14" />
        <div class="key-detail__blocked-body">
          <div class="key-detail__blocked-title">
            该密钥已被禁用（上游 HTTP {{ detailStat.disabled_status || 403 }}），不参与轮换
          </div>
          <div class="key-detail__blocked-desc">
            {{ detailStat.disabled_reason || '上游认证失败或权限不足' }}
            <span v-if="detailStat.disabled_at"> · {{ formatMoment(detailStat.disabled_at) }}</span>
          </div>
        </div>
      </div>

      <div class="key-detail__secret">
        <div class="row row--between">
          <span class="field__label">完整密钥</span>
          <div class="row">
            <button
              v-if="!revealedKey"
              type="button"
              class="btn btn--secondary btn--xs"
              :disabled="isRevealing"
              @click="revealDetailKey"
            >
              <AppIcon name="eye" :size="12" />
              <span>{{ isRevealing ? '读取中…' : '显示' }}</span>
            </button>
            <template v-else>
              <button type="button" class="btn btn--ghost btn--xs" @click="copyText(revealedKey)">
                <AppIcon name="copy" :size="12" />
                <span>复制</span>
              </button>
              <button type="button" class="btn btn--ghost btn--xs" @click="hideDetailKey">
                <AppIcon name="eye-off" :size="12" />
                <span>隐藏</span>
              </button>
            </template>
          </div>
        </div>
        <div class="key-detail__value mono" :class="{ 'key-detail__value--masked': !revealedKey }">
          {{ revealedKey || '••••••••••••••••••••••' }}
        </div>
        <div v-if="!revealedKey" class="field mt-3">
          <label class="field__label" for="key-detail-password">管理密码</label>
          <input
            id="key-detail-password"
            v-model="detailPassword"
            type="password"
            class="input"
            autocomplete="current-password"
            :placeholder="dashboardStore.isUnlocked ? '已登录当前会话，可留空直接查看' : '请输入密码'"
            @keyup.enter="revealDetailKey"
          >
        </div>
        <div v-if="detailError" class="banner banner--danger mt-3">{{ detailError }}</div>
        <p class="text-subtle key-detail__hint">
          密钥明文只在本窗口按需返回，不写入日志与浏览器存储；关闭窗口即清除。
        </p>
      </div>

      <div class="key-detail__quota">
        <div class="row row--between mb-2" style="font-size:var(--fs-sm);">
          <span class="text-muted">本地额度估算</span>
          <span class="mono tabular">{{ detailStat.calls_24h || 0 }} / {{ detailStat.limit || 0 }} 次</span>
        </div>
        <div class="usage-bar" :title="`${detailStat.calls_24h || 0}/${detailStat.limit || 0} 次本地额度估算`">
          <div
            class="usage-bar__fill"
            :class="usageClass(detailStat)"
            :style="{ width: Math.min(100, detailStat.usage_percent || 0) + '%' }"
          />
        </div>
      </div>

      <div class="mt-4">
        <div class="row row--between mb-2">
          <span class="field__label">模型分布</span>
          <span class="text-muted" style="font-size:var(--fs-xs);">{{ modelList(detailStat).length }} 个模型</span>
        </div>
        <div v-if="modelList(detailStat).length" class="model-subtable key-detail__models">
          <table class="table">
            <thead>
              <tr>
                <th>模型</th>
                <th class="col-num">调用</th>
                <th class="col-num">令牌</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in modelList(detailStat)" :key="m.m">
                <td class="mono">{{ m.m }}</td>
                <td class="col-num mono tabular" :title="exact(m.calls)">{{ fmt(m.calls) }}</td>
                <td class="col-num mono tabular" :title="exact(m.tokens)">{{ fmt(m.tokens) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-else class="text-subtle" style="font-size:var(--fs-sm);">本周期尚未产生调用。</div>
      </div>
    </div>
    <div class="modal__footer">
      <button
        v-if="detailStat && detailStat.disabled"
        class="btn btn--secondary btn--sm"
        :disabled="isEnabling"
        @click="enableKey"
      >
        {{ isEnabling ? '启用中…' : '启用该密钥' }}
      </button>
      <button class="btn btn--secondary btn--sm" @click="close">关闭</button>
    </div>
  </AppDialog>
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

.key-table .col-num {
  text-align: right;
  white-space: nowrap;
}

.key-table thead th.col-num {
  text-align: right;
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
  height: 5px;
  min-width: 60px;
  background: var(--bg-muted);
  border-radius: var(--r-full);
  overflow: hidden;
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

.progress {
  height: 6px;
  background: var(--bg-muted);
  border-radius: var(--r-full);
  overflow: hidden;
}

.progress__bar {
  height: 100%;
  background: var(--accent);
  transition: width var(--dur-base) var(--ease-out);
}

.keys-list {
  max-height: 260px;
  overflow-y: auto;
  border: 1px solid var(--border);
  border-radius: var(--r-md);
  background: var(--bg);
}

.keys-list__row {
  padding: 8px 12px;
  font-size: var(--fs-xs);
  cursor: pointer;
  border-bottom: 1px solid var(--border-subtle);
  word-break: break-all;
  transition: background var(--dur-fast) var(--ease-out);
}

.keys-list__row:last-child {
  border-bottom: none;
}

.keys-list__row:hover {
  background: var(--bg-subtle);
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

.key-detail__blocked {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-3);
  margin-top: var(--sp-4);
  padding: var(--sp-3);
  border: 1px solid var(--danger);
  border-radius: var(--r-md);
  background: var(--danger-subtle);
  color: var(--danger-strong);
}

.key-detail__blocked-body {
  min-width: 0;
}

.key-detail__blocked-title {
  font-size: var(--fs-sm);
  font-weight: 600;
}

.key-detail__blocked-desc {
  margin-top: 2px;
  font-size: var(--fs-xs);
  color: var(--text-subtle);
  word-break: break-word;
}

.key-detail__head {
  display: flex;
  align-items: flex-end;
  gap: var(--sp-4);
  flex-wrap: wrap;
  padding-bottom: var(--sp-3);
  border-bottom: 1px solid var(--border-subtle);
}

.key-detail__head-main {
  flex: 1;
  min-width: 0;
}

.key-detail__id {
  margin-top: 4px;
  font-size: var(--fs-sm);
  color: var(--text-strong);
  word-break: break-all;
}

.key-detail__head-metric {
  text-align: right;
}

.key-detail__secret {
  margin-top: var(--sp-4);
  padding: 12px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--r-md);
}

.key-detail__value {
  margin-top: 8px;
  padding: 8px 10px;
  min-height: 34px;
  font-size: var(--fs-xs);
  color: var(--text-strong);
  word-break: break-all;
  background: var(--bg-subtle);
  border-radius: var(--r-sm);
}

.key-detail__value--masked {
  color: var(--text-subtle);
  letter-spacing: 0.08em;
}

.key-detail__hint {
  margin: 10px 0 0;
  font-size: var(--fs-xs);
  line-height: 1.5;
}

.key-detail__quota {
  margin-top: var(--sp-4);
}

.key-detail__models {
  padding: 0;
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

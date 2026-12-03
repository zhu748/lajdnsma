<script setup>
import { computed, onUnmounted, ref, watch } from 'vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useClipboard } from '@/composables/useClipboard'
import { compactNumber, exact, formatMoment } from '@/services/format'
import { managementRequest } from '@/services/http'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  stat: { type: Object, default: null },
})

const emit = defineEmits(['update:modelValue', 'enabled'])

const dashboardStore = useDashboardStore()
const { copy } = useClipboard({ notify: dashboardStore.notify })

const actionController = new AbortController()
let disposed = false
onUnmounted(() => {
  disposed = true
  actionController.abort()
})

const detailPassword = ref('')
const detailError = ref('')
const revealedKey = ref('')
const isRevealing = ref(false)
const isEnabling = ref(false)

function clearSensitiveState() {
  detailPassword.value = ''
  detailError.value = ''
  revealedKey.value = ''
  isRevealing.value = false
  isEnabling.value = false
}

// 无论通过关闭按钮、ESC 还是点击遮罩关闭弹窗，都立即清空明文与密码状态。
watch(
  () => props.modelValue,
  (open) => {
    if (!open) clearSensitiveState()
  }
)

watch(
  () => props.stat?.api_key,
  () => {
    clearSensitiveState()
  }
)

const models = computed(() =>
  Object.entries(props.stat?.model_stats || {})
    .map(([m, d]) => ({ m, calls: d.calls || 0, tokens: d.tokens || 0 }))
    .sort((a, b) => b.calls - a.calls)
)

const usageClass = computed(() => {
  const p = props.stat?.usage_percent || 0
  if (p >= 85) return 'usage-bar--danger'
  if (p >= 60) return 'usage-bar--warning'
  return 'usage-bar--ok'
})

async function revealDetailKey() {
  if (!props.stat || isRevealing.value) return
  detailError.value = ''
  if (!detailPassword.value && !dashboardStore.isUnlocked) {
    detailError.value = '请输入密码'
    return
  }
  const assertCurrent = dashboardStore.captureSession()
  isRevealing.value = true
  try {
    const payload = { key_id: props.stat.api_key }
    if (detailPassword.value) payload.password = detailPassword.value
    const data = await managementRequest('/api/api-key-detail', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed || !props.modelValue) return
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

async function enableKey() {
  if (!props.stat || isEnabling.value) return
  detailError.value = ''
  const assertCurrent = dashboardStore.captureSession()
  isEnabling.value = true
  try {
    const payload = { key_id: props.stat.api_key }
    if (detailPassword.value) payload.password = detailPassword.value
    await managementRequest('/api/api-key-enable', payload, {
      signal: actionController.signal,
      headers: dashboardStore.authHeaders(),
    })
    if (disposed) return
    assertCurrent()
    emit('enabled', props.stat.api_key)
    dashboardStore.notify('已启用该密钥，将重新参与轮换')
    await dashboardStore.fetchDashboardData()
  } catch (e) {
    detailError.value = e.message || '启用密钥失败'
  } finally {
    isEnabling.value = false
  }
}
</script>

<template>
  <AppDialog
    :model-value="modelValue"
    title="密钥详情"
    v-slot="{ close }"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="modal__header">
      <div class="modal__title">密钥详情</div>
      <button class="btn btn--ghost btn--icon btn--sm" aria-label="关闭密钥详情窗口" @click="close">
        <AppIcon name="close" :size="16" />
      </button>
    </div>

    <div v-if="stat" class="modal__body">
      <div class="key-detail__head">
        <div class="key-detail__head-main">
          <div class="field__label">密钥标识</div>
          <div class="mono key-detail__id" :title="stat.api_key">{{ stat.api_key }}</div>
        </div>
        <div class="key-detail__head-metric">
          <div class="field__label">本周期调用</div>
          <div class="mono tabular" :title="exact(stat.calls_24h)">{{ compactNumber(stat.calls_24h) }}</div>
        </div>
        <div class="key-detail__head-metric">
          <div class="field__label">累计令牌</div>
          <div class="mono tabular" :title="exact(stat.total_tokens)">{{ compactNumber(stat.total_tokens) }}</div>
        </div>
      </div>

      <div v-if="stat.disabled" class="key-detail__blocked">
        <AppIcon name="shield" :size="14" />
        <div class="key-detail__blocked-body">
          <div class="key-detail__blocked-title">
            该密钥已被禁用（上游 HTTP {{ stat.disabled_status || 403 }}），不参与轮换
          </div>
          <div class="key-detail__blocked-desc">
            {{ stat.disabled_reason || '上游认证失败或权限不足' }}
            <span v-if="stat.disabled_at"> · {{ formatMoment(stat.disabled_at) }}</span>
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
              <button type="button" class="btn btn--ghost btn--xs" @click="copy(revealedKey)">
                <AppIcon name="copy" :size="12" />
                <span>复制</span>
              </button>
              <button type="button" class="btn btn--ghost btn--xs" @click="revealedKey = ''">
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
        <div class="row row--between mb-2" style="font-size: var(--fs-sm);">
          <span class="text-muted">本地额度估算</span>
          <span class="mono tabular">{{ stat.calls_24h || 0 }} / {{ stat.limit || 0 }} 次</span>
        </div>
        <div class="usage-bar" :title="`${stat.calls_24h || 0}/${stat.limit || 0} 次本地额度估算`">
          <div
            class="usage-bar__fill"
            :class="usageClass"
            :style="{ width: Math.min(100, stat.usage_percent || 0) + '%' }"
          />
        </div>
      </div>

      <div class="mt-4">
        <div class="row row--between mb-2">
          <span class="field__label">模型分布</span>
          <span class="text-muted" style="font-size: var(--fs-xs);">{{ models.length }} 个模型</span>
        </div>
        <div v-if="models.length" class="model-subtable key-detail__models">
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
        <div v-else class="text-subtle" style="font-size: var(--fs-sm);">本周期尚未产生调用。</div>
      </div>
    </div>

    <div class="modal__footer">
      <button
        v-if="stat && stat.disabled"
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

.model-subtable {
  background: var(--bg);
  border-bottom: 1px solid var(--border-subtle);
}

.key-detail__models {
  padding: 0;
}

.model-subtable .table thead th {
  background: transparent;
  padding: 6px 10px;
}

.model-subtable .table tbody td {
  padding: 7px 10px;
}

.col-num {
  text-align: right;
  white-space: nowrap;
}
</style>

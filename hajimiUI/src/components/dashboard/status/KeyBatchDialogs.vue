<script setup>
import { onUnmounted, ref, watch } from 'vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useClipboard } from '@/composables/useClipboard'
import { managementRequest } from '@/services/http'

const props = defineProps({
  addOpen: { type: Boolean, default: false },
  clearOpen: { type: Boolean, default: false },
  exportOpen: { type: Boolean, default: false },
})

const emit = defineEmits(['update:addOpen', 'update:clearOpen', 'update:exportOpen'])

const dashboardStore = useDashboardStore()
const { copy } = useClipboard({ notify: dashboardStore.notify })

const actionController = new AbortController()
let disposed = false
onUnmounted(() => {
  disposed = true
  actionController.abort()
})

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

// 关闭导出弹窗时自动清空明文密钥与密码输入。
watch(
  () => props.exportOpen,
  (open) => {
    if (!open) {
      exportedKeys.value = []
      exportPassword.value = ''
      exportError.value = ''
    }
  }
)

watch(
  () => props.clearOpen,
  (open) => {
    if (!open) {
      clearPassword.value = ''
      clearError.value = ''
      clearSuccess.value = ''
    }
  }
)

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
    if (disposed || !props.exportOpen) return
    assertCurrent()
    exportedKeys.value = data.keys || []
    exportPassword.value = ''
  } catch (e) {
    exportError.value = e.message || '操作失败'
  } finally {
    isExporting.value = false
  }
}
</script>

<template>
  <AppDialog
    :model-value="addOpen"
    title="添加 API 密钥"
    :busy="isAdding"
    v-slot="{ close }"
    @update:model-value="emit('update:addOpen', $event)"
  >
    <div class="modal__header">
      <div class="modal__title">添加 API 密钥</div>
      <button
        class="btn btn--ghost btn--icon btn--sm"
        :disabled="isAdding"
        aria-label="关闭添加密钥窗口"
        @click="close"
      >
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

  <AppDialog
    :model-value="clearOpen"
    title="清除无效密钥"
    :busy="isClearing"
    v-slot="{ close }"
    @update:model-value="emit('update:clearOpen', $event)"
  >
    <div class="modal__header">
      <div class="modal__title">清除无效密钥</div>
      <button
        class="btn btn--ghost btn--icon btn--sm"
        :disabled="isClearing"
        aria-label="关闭清除密钥窗口"
        @click="close"
      >
        <AppIcon name="close" :size="16" />
      </button>
    </div>
    <div class="modal__body">
      <p class="text-muted mb-4" style="font-size: var(--fs-sm);">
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

  <AppDialog
    :model-value="exportOpen"
    title="导出有效密钥"
    :busy="isExporting"
    v-slot="{ close }"
    @update:model-value="emit('update:exportOpen', $event)"
  >
    <div class="modal__header">
      <div class="modal__title">导出有效密钥</div>
      <button
        class="btn btn--ghost btn--icon btn--sm"
        :disabled="isExporting"
        aria-label="关闭导出密钥窗口"
        @click="close"
      >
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
          <button class="btn btn--secondary btn--xs" @click="copy(exportedKeys.join('\n'))">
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
            @click="copy(k)"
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
</template>

<style scoped>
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
</style>

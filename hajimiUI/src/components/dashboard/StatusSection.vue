<script setup>
import { onBeforeUnmount, ref } from 'vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { managementRequest } from '@/services/http'
import { useDashboardStore } from '@/stores/dashboard'
import StatusStats from './status/StatusStats.vue'
import ApiKeyStats from './status/ApiKeyStats.vue'

defineProps({
  showStats: { type: Boolean, default: true },
  showHeader: { type: Boolean, default: true },
})

const dashboardStore = useDashboardStore()

const showResetDialog = ref(false)
const resetPassword = ref('')
const resetError = ref('')
const isResetting = ref(false)
let resetController
onBeforeUnmount(() => resetController?.abort())

function openResetDialog() {
  showResetDialog.value = true
  resetPassword.value = dashboardStore.sessionPassword || ''
  resetError.value = ''
}

function closeResetDialog() {
  showResetDialog.value = false
  resetError.value = ''
}

async function resetStats() {
  if (isResetting.value) return
  if (!resetPassword.value && !dashboardStore.isUnlocked) {
    resetError.value = '请输入密码'
    return
  }
  const assertCurrent = dashboardStore.captureSession()
  dashboardStore.invalidateDashboardFetch()
  dashboardStore.stopLiveData()
  isResetting.value = true
  resetController = new AbortController()
  resetError.value = ''
  try {
    const payload = resetPassword.value ? { password: resetPassword.value } : {}
    await managementRequest('/api/reset-stats', payload, {
      signal: resetController.signal,
      headers: dashboardStore.authHeaders(),
    })
    assertCurrent()
    dashboardStore.invalidateDashboardFetch()
    dashboardStore.stopLiveData()
    await dashboardStore.fetchDashboardData()
    await dashboardStore.fetchLiveData()
    closeResetDialog()
    dashboardStore.notify('统计计数已重置')
  } catch (e) {
    resetError.value = e.message || '重置失败'
  } finally {
    isResetting.value = false
  }
}

defineExpose({ openResetDialog })
</script>

<template>
  <section class="section">
    <div v-if="showHeader" class="section__header">
      <div>
        <h2 class="section__title">密钥与调用统计</h2>
        <p class="section-description">管理 AI Studio 密钥池、按模型检索用量，或手动重置本地统计周期。</p>
      </div>
      <div class="row">
        <span class="pill" :class="dashboardStore.lastError ? 'pill--warning' : 'pill--success'">
          <span class="pill__dot" :class="{ 'pill__dot--pulse': !dashboardStore.lastError }" />
          {{ dashboardStore.lastError ? '数据待更新' : '运行中' }}
        </span>
        <button
          v-if="!dashboardStore.status.enableVertex"
          type="button"
          class="btn btn--secondary btn--sm"
          @click="openResetDialog"
        >
          <AppIcon name="refresh" :size="13" />
          <span>重置计数</span>
        </button>
      </div>
    </div>

    <StatusStats v-if="showStats" />
    <ApiKeyStats />

    <!-- Reset dialog -->
    <AppDialog v-model="showResetDialog" title="重置计数" :busy="isResetting" v-slot="{ close }">
      <div class="modal__header">
        <div class="modal__title">重置计数</div>
        <button
          class="btn btn--ghost btn--icon btn--sm"
          :disabled="isResetting"
          aria-label="关闭重置计数窗口"
          @click="close"
        >
          <AppIcon name="close" :size="16" />
        </button>
      </div>
      <div class="modal__body">
        <p class="text-muted mb-4" style="font-size:var(--fs-sm);">
          此操作将清空所有本地 API 调用与令牌计数，且不可撤销。
        </p>
        <div class="field">
          <label class="field__label">管理密码</label>
          <input
            v-model="resetPassword"
            type="password"
            class="input"
            :placeholder="dashboardStore.isUnlocked ? '已登录当前会话，可留空直接确认' : '输入密码确认'"
            autocomplete="current-password"
            @keyup.enter="resetStats"
          >
          <div v-if="resetError" class="field__hint text-danger">
            {{ resetError }}
          </div>
        </div>
      </div>
      <div class="modal__footer">
        <button class="btn btn--secondary btn--sm" :disabled="isResetting" @click="close">取消</button>
        <button class="btn btn--primary btn--sm" :disabled="isResetting" @click="resetStats">
          {{ isResetting ? '重置中…' : '确认重置' }}
        </button>
      </div>
    </AppDialog>
  </section>
</template>

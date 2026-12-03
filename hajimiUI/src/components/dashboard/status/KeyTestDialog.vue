<script setup>
import { onUnmounted, watch } from 'vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useKeyTestPoller } from '@/composables/useKeyTestPoller'

defineProps({
  modelValue: { type: Boolean, default: false },
})

const emit = defineEmits(['update:modelValue', 'update:testing'])

const dashboardStore = useDashboardStore()
const actionController = new AbortController()
onUnmounted(() => actionController.abort())

const { testPassword, testError, testProgress, isTesting, startTest } = useKeyTestPoller(
  dashboardStore,
  actionController.signal
)

watch(isTesting, (value) => emit('update:testing', value))
</script>

<template>
  <AppDialog
    :model-value="modelValue"
    title="测试密钥"
    :busy="isTesting"
    v-slot="{ close }"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="modal__header">
      <div class="modal__title">测试密钥</div>
      <button
        class="btn btn--ghost btn--icon btn--sm"
        :disabled="isTesting"
        aria-label="关闭测试密钥窗口"
        @click="close"
      >
        <AppIcon name="close" :size="16" />
      </button>
    </div>

    <div class="modal__body">
      <p class="text-muted mb-4" style="font-size: var(--fs-sm);">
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
        <div class="row row--between mb-2" style="font-size: var(--fs-sm);">
          <span class="text-muted">探测进度</span>
          <span class="mono tabular">{{ testProgress.completed }} / {{ testProgress.total }}</span>
        </div>
        <div class="progress">
          <div
            class="progress__bar"
            :style="{ width: (testProgress.completed / Math.max(1, testProgress.total)) * 100 + '%' }"
          />
        </div>
        <div class="row row--between mt-2" style="font-size: var(--fs-sm);">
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
</template>

<style scoped>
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
</style>

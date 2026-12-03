<script setup>
import { useDashboardStore } from '../../../stores/dashboard'
import { reactive, watch, computed } from 'vue'
import { createConfigDraft } from '../../../composables/configDraft'
import { useConfigSaveGuard } from '../../../composables/configSaveGuard'
import { validateNumericChanges } from '../../../composables/configValidation'

const dashboardStore = useDashboardStore()
const beginSave = useConfigSaveGuard(dashboardStore)

const localConfig = reactive({
  maxRequestsPerMinute: 0,
  maxRequestsPerDayPerIp: 0,
  keyRotationStrategy: 'fill',
})

const syncDraft = createConfigDraft(localConfig)

watch(
  () => ({
    a: dashboardStore.config.maxRequestsPerMinute,
    b: dashboardStore.config.maxRequestsPerDayPerIp,
    c: dashboardStore.config.keyRotationStrategy,
    loaded: dashboardStore.isConfigLoaded,
  }),
  (n) => {
    if (n.loaded) {
      syncDraft({
        maxRequestsPerMinute: n.a,
        maxRequestsPerDayPerIp: n.b,
        keyRotationStrategy: n.c || 'fill',
      })
    }
  },
  { deep: true, immediate: true }
)

function validateDraft(draft = localConfig) {
  validateNumericChanges(draft, dashboardStore.config, [
    ['maxRequestsPerMinute', 'RPM 限制', 1],
    ['maxRequestsPerDayPerIp', '每日单 IP 限制', 1],
  ])
}

async function saveComponentConfigs(passwordFromParent) {
  if (!passwordFromParent && !dashboardStore.isUnlocked) return { success: false, message: '基础配置：缺少密码' }
  const submitted = JSON.parse(JSON.stringify(localConfig))
  try {
    validateDraft(submitted)
  } catch (e) {
    return { success: false, message: `基础配置：${e.message}` }
  }
  const assertCurrent = beginSave()
  let allSucceeded = true
  const messages = []
  const labelMap = {
    maxRequestsPerMinute: 'RPM 限制',
    maxRequestsPerDayPerIp: '每日单 IP 限制',
    keyRotationStrategy: '密钥轮换策略',
  }
  for (const key of Object.keys(submitted)) {
    if (submitted[key] !== dashboardStore.config[key]) {
      try {
        assertCurrent()
        await dashboardStore.updateConfig(key, submitted[key], passwordFromParent)
        assertCurrent()
        syncDraft.acknowledge(key, submitted[key])
        dashboardStore.config[key] = submitted[key]
        messages.push(`${labelMap[key] || key}成功`)
      } catch (e) {
        assertCurrent()
        allSucceeded = false
        messages.push(`${labelMap[key] || key}失败：${e.message}`)
      }
    }
  }
  if (allSucceeded && !messages.length) return { success: true, message: '基础配置：无变更' }
  return { success: allSucceeded, message: `基础配置：${messages.join('；')}` }
}

const isDirty = computed(() => syncDraft.isDirty())
defineExpose({ saveComponentConfigs, localConfig, validateDraft, isDirty })
</script>

<template>
  <div class="doc-group">
    <div class="doc-group__head">
      <h3 class="doc-group__title">速率限制</h3>
      <p class="doc-group__desc">控制单客户端 IP 的访问频次上限，保护上游配额不被突发流量打满。</p>
    </div>

    <div class="grid grid--2">
      <div class="field">
        <label class="field__label">RPM 限制（每分钟）</label>
        <input v-model.number="localConfig.maxRequestsPerMinute" type="number" min="1" class="input tabular">
        <div class="field__hint">每个 IP 每分钟允许的最大请求次数。</div>
      </div>
      <div class="field">
        <label class="field__label">每日单 IP 限制</label>
        <input v-model.number="localConfig.maxRequestsPerDayPerIp" type="number" min="1" class="input tabular">
        <div class="field__hint">每个 IP 每日允许的最大请求次数。</div>
      </div>
    </div>

    <hr class="doc-divider">

    <div class="doc-group__head">
      <h3 class="doc-group__title">密钥轮换策略</h3>
      <p class="doc-group__desc">切换后立即生效并重置密钥栈，下一次请求将按新策略选取密钥。</p>
    </div>

    <div class="radio-row">
      <label class="radio-card" :class="{ 'radio-card--active': localConfig.keyRotationStrategy === 'fill' }">
        <input v-model="localConfig.keyRotationStrategy" type="radio" value="fill" name="keyRotationStrategy">
        <span class="radio-card__title">填充模式（粘性 · 推荐）</span>
        <span class="radio-card__desc">
          持续使用同一密钥直至触发配额或冷却后再切换。对外呈现单一用户 RPM 特征，更不易被识别为密钥池。
        </span>
      </label>
      <label class="radio-card" :class="{ 'radio-card--active': localConfig.keyRotationStrategy === 'polling' }">
        <input v-model="localConfig.keyRotationStrategy" type="radio" value="polling" name="keyRotationStrategy">
        <span class="radio-card__title">轮询模式（均匀轮转）</span>
        <span class="radio-card__desc">
          每次请求依次轮换至下一密钥。适合需要明确均摊多密钥负载的场景，但会呈现多密钥轮转特征。
        </span>
      </label>
    </div>
  </div>
</template>

<style scoped>
.doc-group {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.doc-group__title {
  font-size: 14px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.doc-group__desc {
  margin-top: 3px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
  line-height: 1.5;
}

.doc-divider {
  border: 0;
  border-top: 1px solid var(--border-subtle);
  margin: 4px 0;
}

.radio-row {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.radio-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 15px 16px;
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
  background: var(--bg);
  cursor: pointer;
  transition: border-color var(--dur-fast) var(--ease-out), background var(--dur-fast) var(--ease-out);
  position: relative;
}

.radio-card:hover {
  border-color: var(--border-strong);
}

.radio-card input[type='radio'] {
  position: absolute;
  top: 14px;
  right: 14px;
  width: 15px;
  height: 15px;
  accent-color: var(--accent);
}

.radio-card--active {
  border-color: var(--accent-border);
  background: var(--accent-subtle);
}

.radio-card__title {
  font-size: var(--fs-base);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  padding-right: 26px;
}

.radio-card__desc {
  font-size: var(--fs-xs);
  line-height: 1.55;
  color: var(--text-muted);
}

@media (max-width: 720px) {
  .radio-row {
    grid-template-columns: 1fr;
  }
}
</style>

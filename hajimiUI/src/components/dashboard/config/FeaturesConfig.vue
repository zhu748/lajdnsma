<script setup>
import { computed, reactive, watch } from 'vue'
import { useDashboardStore } from '@/stores/dashboard'
import { createConfigDraft } from '@/composables/configDraft'
import { useConfigSaveGuard } from '@/composables/configSaveGuard'
import { validateNumericChanges } from '@/composables/configValidation'
import GenerationConfig from './GenerationConfig.vue'
import ResilienceConfig from './ResilienceConfig.vue'
import ModelMappingConfig from './ModelMappingConfig.vue'

defineProps({
  activeGroup: { type: String, default: 'all' },
})

const dashboardStore = useDashboardStore()
const beginSave = useConfigSaveGuard(dashboardStore)

const localConfig = reactive({
  searchMode: false,
  searchPrompt: '',
  enableThinking: true,
  maxThinking: true,
  maxThinkingLevels: [],
  maxRetryNum: 0,
  fakeStreaming: false,
  fakeStreamingInterval: 0,
  randomString: false,
  randomStringLength: 0,
  concurrentRequests: 1,
  increaseConcurrentOnFailure: 0,
  maxConcurrentRequests: 1,
  maxEmptyResponses: 0,
  pvpMode: false,
  pvpKey: '',
  pvpMaxRetries: 50,
  responsesDefaultModel: '',
  responsesModelAliases: [],
  claudeDefaultModel: '',
  claudeModelAliases: [],
})

const syncDraft = createConfigDraft(localConfig)

const THINKING_LEVEL_RE = /^(minimal|low|medium|high|off|none|disable|disabled|dynamic|auto|-?\d+)$/i

const SCALAR_LABELS = {
  searchMode: '搜索模式',
  searchPrompt: '搜索提示词',
  enableThinking: '思考功能',
  maxThinking: '最高思考强度',
  maxRetryNum: '最大重试次数',
  fakeStreaming: '伪流式',
  fakeStreamingInterval: '伪流式间隔',
  randomString: '随机字符串',
  randomStringLength: '随机字符串长度',
  concurrentRequests: '单请求初始上游并发',
  increaseConcurrentOnFailure: '失败调整值',
  maxConcurrentRequests: '最大并发',
  maxEmptyResponses: '最大空响应次数',
  pvpMode: 'PVP模式',
  pvpKey: 'PVP指定Key',
  pvpMaxRetries: 'PVP最大重试次数',
}

const MAPPING_KEYS = new Set([
  'responsesDefaultModel',
  'responsesModelAliases',
  'claudeDefaultModel',
  'claudeModelAliases',
  'maxThinkingLevels',
])

function aliasesToRows(aliases) {
  return Object.entries(aliases || {}).map(([alias, model]) => ({ alias, model }))
}

function thinkingLevelsToRows(levels) {
  return Object.entries(levels || {}).map(([model, level]) => ({
    model,
    level: String(level),
  }))
}

function buildThinkingLevelMap(draft = localConfig) {
  const result = Object.create(null)
  for (const row of draft.maxThinkingLevels) {
    const model = (row.model || '').trim()
    const level = String(row.level == null ? '' : row.level).trim()
    if (!model && !level) continue
    if (!model || !level) {
      throw new Error(`思考等级表第 ${draft.maxThinkingLevels.indexOf(row) + 1} 行未填写完整`)
    }
    if (!THINKING_LEVEL_RE.test(level)) {
      throw new Error(`模型 ${model} 的思考等级值无效：${level}（支持 minimal/low/medium/high、off、dynamic 或数字）`)
    }
    if (Object.hasOwn(result, model)) throw new Error(`思考等级表存在重复模型：${model}`)
    if (/^-?\d+$/.test(level) && (!Number.isSafeInteger(Number(level)) || Number(level) < -1)) {
      throw new Error(`模型 ${model} 的数字 budget 必须为不小于 -1 的整数`)
    }
    result[model] = level
  }
  return result
}

function buildAliasMap(rows) {
  const result = Object.create(null)
  for (const item of rows) {
    const alias = (item.alias || '').trim()
    const model = (item.model || '').trim()
    if (!alias && !model) continue
    if (!alias || !model) throw new Error('模型别名与目标模型必须同时填写')
    if (Object.hasOwn(result, alias)) throw new Error(`模型别名重复：${alias}`)
    result[alias] = model
  }
  return result
}

watch(
  () => ({ ...dashboardStore.config, isLoaded: dashboardStore.isConfigLoaded }),
  (v) => {
    if (!v.isLoaded) return
    syncDraft({
      searchMode: v.searchMode,
      searchPrompt: v.searchPrompt,
      enableThinking: v.enableThinking,
      maxThinking: v.maxThinking,
      maxThinkingLevels: thinkingLevelsToRows(v.maxThinkingModelLevels),
      maxRetryNum: v.maxRetryNum,
      fakeStreaming: v.fakeStreaming,
      fakeStreamingInterval: v.fakeStreamingInterval,
      randomString: v.randomString,
      randomStringLength: v.randomStringLength,
      concurrentRequests: v.concurrentRequests,
      increaseConcurrentOnFailure: v.increaseConcurrentOnFailure,
      maxConcurrentRequests: v.maxConcurrentRequests,
      maxEmptyResponses: v.maxEmptyResponses,
      pvpMode: v.pvpMode || false,
      pvpKey: v.pvpKey || '',
      pvpMaxRetries: v.pvpMaxRetries || 50,
      responsesDefaultModel: v.responsesDefaultModel || '',
      responsesModelAliases: aliasesToRows(v.responsesModelAliases),
      claudeDefaultModel: v.claudeDefaultModel || '',
      claudeModelAliases: aliasesToRows(v.claudeModelAliases),
    })
  },
  { deep: true, immediate: true }
)

function validateDraft(draft = localConfig) {
  validateNumericChanges(draft, dashboardStore.config, [
    ['maxRetryNum', '最大重试次数', 1],
    ['fakeStreamingInterval', '伪流式间隔', 0.1, false],
    ['randomStringLength', '随机字符串长度', 1],
    ['concurrentRequests', '单请求初始上游并发', 1],
    ['increaseConcurrentOnFailure', '失败调整值', 0],
    ['maxConcurrentRequests', '最大并发', 1],
    ['maxEmptyResponses', '最大空响应次数', 0],
    ['pvpMaxRetries', 'PVP 最大重试次数', 1],
  ])
  return {
    levels: buildThinkingLevelMap(draft),
    responses: buildAliasMap(draft.responsesModelAliases),
    claude: buildAliasMap(draft.claudeModelAliases),
  }
}

async function saveComponentConfigs(passwordFromParent) {
  if (!passwordFromParent && !dashboardStore.isUnlocked) {
    return { success: false, message: '功能配置：缺少密码' }
  }
  const submitted = JSON.parse(JSON.stringify(localConfig))
  let validated
  try {
    validated = validateDraft(submitted)
  } catch (e) {
    return { success: false, message: `功能配置：${e.message}` }
  }
  const assertCurrent = beginSave()
  let allSucceeded = true
  const messages = []

  for (const key of Object.keys(submitted).filter((k) => !MAPPING_KEYS.has(k))) {
    if (submitted[key] !== dashboardStore.config[key]) {
      try {
        assertCurrent()
        await dashboardStore.updateConfig(key, submitted[key], passwordFromParent)
        assertCurrent()
        syncDraft.acknowledge(key, submitted[key])
        dashboardStore.config[key] = submitted[key]
        messages.push(`${SCALAR_LABELS[key] || key}成功`)
      } catch (e) {
        assertCurrent()
        allSucceeded = false
        messages.push(`${SCALAR_LABELS[key] || key}失败：${e.message}`)
      }
    }
  }

  const levelMap = validated.levels
  if (
    allSucceeded &&
    JSON.stringify(levelMap) !== JSON.stringify(dashboardStore.config.maxThinkingModelLevels || {})
  ) {
    try {
      assertCurrent()
      await dashboardStore.updateConfig('maxThinkingModelLevels', levelMap, passwordFromParent)
      assertCurrent()
      syncDraft.acknowledge('maxThinkingLevels', submitted.maxThinkingLevels)
      dashboardStore.config.maxThinkingModelLevels = levelMap
      messages.push(`按模型思考等级成功（共 ${Object.keys(levelMap).length} 项）`)
    } catch (e) {
      assertCurrent()
      allSucceeded = false
      messages.push('按模型思考等级失败：' + (e.message || '未知错误'))
    }
  }

  for (const [protocol, label] of [
    ['responses', 'Responses'],
    ['claude', 'Claude'],
  ]) {
    const modelKey = `${protocol}DefaultModel`
    const aliasesKey = `${protocol}ModelAliases`
    const defaultModel = submitted[modelKey]
    const aliases = validated[protocol]
    if (
      defaultModel === dashboardStore.config[modelKey] &&
      JSON.stringify(aliases) === JSON.stringify(dashboardStore.config[aliasesKey])
    ) {
      continue
    }
    try {
      assertCurrent()
      await dashboardStore.postConfig(
        `/api/update-${protocol}-model-mapping`,
        { default_model: defaultModel, aliases },
        passwordFromParent
      )
      assertCurrent()
      syncDraft.acknowledge(modelKey, submitted[modelKey])
      syncDraft.acknowledge(aliasesKey, submitted[aliasesKey])
      dashboardStore.config[modelKey] = defaultModel
      dashboardStore.config[aliasesKey] = aliases
      messages.push(`${label} 模型映射成功`)
    } catch (e) {
      assertCurrent()
      allSucceeded = false
      messages.push(`${label} 模型映射失败：${e.message}`)
    }
  }

  if (allSucceeded && !messages.length) {
    return { success: true, message: '功能配置：无变更' }
  }
  return { success: allSucceeded, message: `功能配置：${messages.join('；')}` }
}

const isDirty = computed(() => syncDraft.isDirty())
defineExpose({ saveComponentConfigs, localConfig, validateDraft, isDirty })
</script>

<template>
  <div class="features-root">
    <GenerationConfig
      v-show="activeGroup === 'all' || activeGroup === 'generation'"
      :draft="localConfig"
      :available-models="dashboardStore.availableModels"
    />
    <ResilienceConfig
      v-show="activeGroup === 'all' || activeGroup === 'resilience'"
      :draft="localConfig"
      :api-key-stats="dashboardStore.apiKeyStats"
    />
    <ModelMappingConfig
      v-show="activeGroup === 'all' || activeGroup === 'mapping'"
      :draft="localConfig"
    />
  </div>
</template>

<style scoped>
.features-root {
  display: flex;
  flex-direction: column;
  gap: 24px;
}
</style>

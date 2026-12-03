<script setup>
import { useDashboardStore } from '../../../stores/dashboard'
import { reactive, watch, computed } from 'vue'
import { createConfigDraft } from '../../../composables/configDraft'
import { useConfigSaveGuard } from '../../../composables/configSaveGuard'
import { validateNumericChanges } from '../../../composables/configValidation'
import AppIcon from '../../ui/AppIcon.vue'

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

function aliasesToRows(aliases) {
  return Object.entries(aliases || {}).map(([alias, model]) => ({ alias, model }))
}

function thinkingLevelsToRows(levels) {
  return Object.entries(levels || {}).map(([model, level]) => ({
    model,
    level: String(level),
  }))
}

const THINKING_LEVEL_RE = /^(minimal|low|medium|high|off|none|disable|disabled|dynamic|auto|-?\d+)$/i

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

watch(
  () => ({
    ...dashboardStore.config,
    isLoaded: dashboardStore.isConfigLoaded,
  }),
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

function addResponseAlias() {
  localConfig.responsesModelAliases.push({
    alias: '',
    model: localConfig.responsesDefaultModel || '',
  })
}
function removeResponseAlias(i) {
  localConfig.responsesModelAliases.splice(i, 1)
}
function addClaudeAlias() {
  localConfig.claudeModelAliases.push({
    alias: '',
    model: localConfig.claudeDefaultModel || '',
  })
}
function removeClaudeAlias(i) {
  localConfig.claudeModelAliases.splice(i, 1)
}
function addThinkingLevel() {
  localConfig.maxThinkingLevels.push({ model: '', level: '' })
}
function removeThinkingLevel(i) {
  localConfig.maxThinkingLevels.splice(i, 1)
}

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
  const labelMap = {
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
  const mappingKeys = [
    'responsesDefaultModel',
    'responsesModelAliases',
    'claudeDefaultModel',
    'claudeModelAliases',
    'maxThinkingLevels',
  ]
  for (const key of Object.keys(submitted).filter((k) => !mappingKeys.includes(k))) {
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
    <!-- ========== Group 1: 思考与生成 ========== -->
    <div v-show="activeGroup === 'all' || activeGroup === 'generation'" class="doc-group">
      <div class="doc-group__head">
        <h3 class="doc-group__title">思考与推理</h3>
        <p class="doc-group__desc">控制思考参数注入逻辑与各模型的思考预算或等级映射。</p>
      </div>

      <div class="toggle-list">
        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">思考功能总开关</div>
            <div class="toggle-row__desc">关闭后网关不注入任何思考参数。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.enableThinking }"
            role="switch"
            :aria-checked="localConfig.enableThinking"
            aria-label="思考功能"
            @click="localConfig.enableThinking = !localConfig.enableThinking"
          >
            <span class="toggle__thumb" />
          </button>
        </div>

        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">最高思考强度</div>
            <div class="toggle-row__desc">忽略请求自带思考参数，强制各支持模型以最高档运行。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.maxThinking }"
            role="switch"
            :aria-checked="localConfig.maxThinking"
            aria-label="最高思考强度"
            @click="localConfig.maxThinking = !localConfig.maxThinking"
          >
            <span class="toggle__thumb" />
          </button>
        </div>
      </div>

      <div v-if="localConfig.enableThinking" class="field__hint">
        最高档取值：2.5 Pro → budget 32768，2.5 Flash 系 → budget 24576，3.x / 4.x → thinkingLevel=high。
        优先级：按模型指定等级 &gt; 最高思考强度开关 &gt; 请求自带参数；不支持思考的模型自动跳过。
      </div>

      <div v-if="localConfig.enableThinking" class="sub-panel">
        <div class="row row--between">
          <span class="sub-panel__title">按模型指定思考等级（优先于最高档开关）</span>
          <button type="button" class="btn btn--secondary btn--xs" @click="addThinkingLevel">
            <AppIcon name="plus" :size="12" />
            <span>添加规则</span>
          </button>
        </div>

        <div v-for="(row, i) in localConfig.maxThinkingLevels" :key="'t' + i" class="alias-row">
          <input
            v-model="row.model"
            list="thinking-model-options"
            placeholder="模型名 / 前缀（如 gemini-3.8-flash）"
            class="input"
          >
          <span class="text-subtle">→</span>
          <input
            v-model="row.level"
            placeholder="high / medium / low / minimal / off / 数字"
            class="input"
          >
          <button
            type="button"
            class="btn btn--ghost btn--icon btn--xs"
            aria-label="删除思考等级规则"
            @click="removeThinkingLevel(i)"
          >
            <AppIcon name="close" :size="13" />
          </button>
        </div>
        <datalist id="thinking-model-options">
          <option v-for="m in dashboardStore.availableModels" :key="m" :value="m" />
        </datalist>
        <div class="field__hint">
          支持精确匹配或最长前缀匹配；值可填 minimal / low / medium / high、off、dynamic 或整数 budget（3.x/4.x 自动就近换算等级）。
        </div>
      </div>

      <hr class="doc-divider">

      <div class="doc-group__head">
        <h3 class="doc-group__title">搜索、流式与防重放</h3>
      </div>

      <div class="toggle-list">
        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">联网搜索模式</div>
            <div class="toggle-row__desc">为请求自动附加 Google 网页搜索工具。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.searchMode }"
            role="switch"
            :aria-checked="localConfig.searchMode"
            aria-label="搜索模式"
            @click="localConfig.searchMode = !localConfig.searchMode"
          >
            <span class="toggle__thumb" />
          </button>
        </div>

        <div v-if="localConfig.searchMode" class="toggle-extra">
          <div class="field">
            <label class="field__label">搜索系统提示词</label>
            <textarea v-model="localConfig.searchPrompt" class="textarea" rows="3" />
          </div>
        </div>

        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">伪流式回放</div>
            <div class="toggle-row__desc">向上游发起非流式请求，再以 SSE 分块心跳回放给客户端。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.fakeStreaming }"
            role="switch"
            :aria-checked="localConfig.fakeStreaming"
            aria-label="伪流式"
            @click="localConfig.fakeStreaming = !localConfig.fakeStreaming"
          >
            <span class="toggle__thumb" />
          </button>
        </div>

        <div v-if="localConfig.fakeStreaming" class="toggle-extra">
          <div class="field" style="max-width:260px;">
            <label class="field__label">伪流式心跳间隔（秒）</label>
            <input
              v-model.number="localConfig.fakeStreamingInterval"
              type="number"
              min="0.1"
              step="0.1"
              class="input tabular"
            >
          </div>
        </div>

        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">随机字符串混淆</div>
            <div class="toggle-row__desc">为请求附加随机字符串以规避上游重复检测。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.randomString }"
            role="switch"
            :aria-checked="localConfig.randomString"
            aria-label="随机字符串"
            @click="localConfig.randomString = !localConfig.randomString"
          >
            <span class="toggle__thumb" />
          </button>
        </div>

        <div v-if="localConfig.randomString" class="toggle-extra">
          <div class="field" style="max-width:260px;">
            <label class="field__label">随机字符串长度</label>
            <input
              v-model.number="localConfig.randomStringLength"
              type="number"
              min="1"
              class="input tabular"
            >
          </div>
        </div>
      </div>
    </div>

    <!-- ========== Group 2: 重试与并发 ========== -->
    <div v-show="activeGroup === 'all' || activeGroup === 'resilience'" class="doc-group">
      <div class="doc-group__head">
        <h3 class="doc-group__title">并发与容错重试</h3>
        <p class="doc-group__desc">调节单请求并发探测数、失败退避策略与空响应兜底重试次数。</p>
      </div>

      <div class="grid grid--3">
        <div class="field">
          <label class="field__label">单请求初始上游并发</label>
          <input v-model.number="localConfig.concurrentRequests" type="number" min="1" class="input tabular">
        </div>
        <div class="field">
          <label class="field__label">最大并发</label>
          <input v-model.number="localConfig.maxConcurrentRequests" type="number" min="1" class="input tabular">
        </div>
        <div class="field">
          <label class="field__label">失败调整值</label>
          <input v-model.number="localConfig.increaseConcurrentOnFailure" type="number" min="0" class="input tabular">
          <div class="field__hint">0 = 失败时降低并发（推荐）。</div>
        </div>
      </div>

      <div class="grid grid--2">
        <div class="field">
          <label class="field__label">最大重试次数</label>
          <input v-model.number="localConfig.maxRetryNum" type="number" min="1" class="input tabular">
        </div>
        <div class="field">
          <label class="field__label">最大空响应重试次数</label>
          <input v-model.number="localConfig.maxEmptyResponses" type="number" min="0" class="input tabular">
        </div>
      </div>

      <hr class="doc-divider">

      <div class="doc-group__head">
        <h3 class="doc-group__title">PVP 模式（固定单 Key 重试）</h3>
        <p class="doc-group__desc">钉住指定密钥反复重试直至出结果，适用于调试或单密钥定向压测。</p>
      </div>

      <div class="toggle-list">
        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">启用 PVP 模式</div>
            <div class="toggle-row__desc">开启后所有请求优先钉住下方指定的单个 Key。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.pvpMode }"
            role="switch"
            :aria-checked="localConfig.pvpMode"
            aria-label="PVP 模式"
            @click="localConfig.pvpMode = !localConfig.pvpMode"
          >
            <span class="toggle__thumb" />
          </button>
        </div>
      </div>

      <div v-if="localConfig.pvpMode && !(localConfig.pvpKey || '').trim()" class="banner banner--warning">
        <span>未指定 Key，PVP 模式暂不生效；请在下方填写目标 Key。</span>
      </div>

      <div v-if="localConfig.pvpMode" class="grid grid--2">
        <div class="field">
          <label class="field__label">指定 Key</label>
          <input
            v-model="localConfig.pvpKey"
            list="pvp-key-options"
            type="text"
            class="input mono"
            placeholder="key#编号 / #序号 / 密钥尾片段"
          >
          <datalist id="pvp-key-options">
            <option v-for="stat in dashboardStore.apiKeyStats" :key="stat.api_key" :value="stat.api_key" />
          </datalist>
          <div class="field__hint">可填密钥页的 key# 编号、池内序号（如 #0）或 ≥4 位密钥尾片段。</div>
        </div>
        <div class="field">
          <label class="field__label">PVP 最大重试次数</label>
          <input v-model.number="localConfig.pvpMaxRetries" type="number" min="1" class="input tabular">
          <div class="field__hint">限制单次请求的最大重试轮数，防止无限循环。</div>
        </div>
      </div>
    </div>

    <!-- ========== Group 3: 模型映射 ========== -->
    <div v-show="activeGroup === 'all' || activeGroup === 'mapping'" class="doc-group">
      <div class="doc-group__head">
        <h3 class="doc-group__title">协议默认模型与别名映射</h3>
        <p class="doc-group__desc">为 Responses 与 Claude Messages 客户端指定兜底默认模型及自定义模型别名重定向。</p>
      </div>

      <div class="grid grid--2">
        <div class="field">
          <label class="field__label">Responses 默认模型</label>
          <input v-model="localConfig.responsesDefaultModel" type="text" class="input mono" placeholder="如 gemini-2.5-pro">
        </div>
        <div class="field">
          <label class="field__label">Claude 默认模型</label>
          <input v-model="localConfig.claudeDefaultModel" type="text" class="input mono" placeholder="如 gemini-2.5-pro">
        </div>
      </div>

      <div class="sub-panel">
        <div class="row row--between">
          <span class="sub-panel__title">Responses 模型别名</span>
          <button type="button" class="btn btn--secondary btn--xs" @click="addResponseAlias">
            <AppIcon name="plus" :size="12" />
            <span>添加别名</span>
          </button>
        </div>
        <div v-for="(row, i) in localConfig.responsesModelAliases" :key="'r' + i" class="alias-row">
          <input v-model="row.alias" placeholder="客户端请求别名（如 gpt-5）" class="input mono">
          <span class="text-subtle">→</span>
          <input v-model="row.model" placeholder="目标上游模型名" class="input mono">
          <button
            type="button"
            class="btn btn--ghost btn--icon btn--xs"
            aria-label="删除 Responses 别名"
            @click="removeResponseAlias(i)"
          >
            <AppIcon name="close" :size="13" />
          </button>
        </div>
        <div v-if="!localConfig.responsesModelAliases.length" class="field__hint">
          尚未配置 Responses 别名规则。
        </div>
      </div>

      <div class="sub-panel">
        <div class="row row--between">
          <span class="sub-panel__title">Claude 模型别名</span>
          <button type="button" class="btn btn--secondary btn--xs" @click="addClaudeAlias">
            <AppIcon name="plus" :size="12" />
            <span>添加别名</span>
          </button>
        </div>
        <div v-for="(row, i) in localConfig.claudeModelAliases" :key="'c' + i" class="alias-row">
          <input v-model="row.alias" placeholder="客户端请求别名（如 claude-sonnet-4）" class="input mono">
          <span class="text-subtle">→</span>
          <input v-model="row.model" placeholder="目标上游模型名" class="input mono">
          <button
            type="button"
            class="btn btn--ghost btn--icon btn--xs"
            aria-label="删除 Claude 别名"
            @click="removeClaudeAlias(i)"
          >
            <AppIcon name="close" :size="13" />
          </button>
        </div>
        <div v-if="!localConfig.claudeModelAliases.length" class="field__hint">
          尚未配置 Claude 别名规则。
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.features-root {
  display: flex;
  flex-direction: column;
  gap: 24px;
}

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

.toggle-list {
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
  background: var(--bg);
  overflow: hidden;
}

.toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 13px 16px;
  border-bottom: 1px solid var(--border-subtle);
}

.toggle-row:last-child {
  border-bottom: none;
}

.toggle-row__title {
  font-size: var(--fs-base);
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.toggle-row__desc {
  margin-top: 2px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.toggle-extra {
  padding: 12px 16px 14px;
  background: var(--bg-elevated);
  border-bottom: 1px solid var(--border-subtle);
}

.toggle-extra:last-child {
  border-bottom: none;
}

.sub-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 14px 16px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
}

.sub-panel__title {
  font-size: var(--fs-sm);
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.alias-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.alias-row .input {
  flex: 1;
  background: var(--bg-elevated);
}

@media (max-width: 640px) {
  .alias-row {
    flex-wrap: wrap;
  }
  .alias-row .input {
    min-width: 0;
    flex: 1 1 calc(50% - 8px);
  }
  .alias-row .text-subtle {
    display: none;
  }
}
</style>

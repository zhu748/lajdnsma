<script setup>
import { computed } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'

const props = defineProps({
  draft: { type: Object, required: true },
  availableModels: { type: Array, default: () => [] },
})

const modelSuggestions = computed(() =>
  props.availableModels.filter((m) => m && m !== 'all')
)

function addThinkingLevel() {
  props.draft.maxThinkingLevels.push({ model: '', level: '' })
}

function removeThinkingLevel(index) {
  props.draft.maxThinkingLevels.splice(index, 1)
}
</script>

<template>
  <div class="doc-group">
    <div class="doc-group__head">
      <h3 class="doc-group__title">思考与推理</h3>
      <p class="doc-group__desc">控制思考参数注入逻辑与各模型的思考预算或等级映射。</p>
    </div>

    <div class="toggle-list">
      <ToggleRow
        v-model="draft.enableThinking"
        title="思考功能总开关"
        description="关闭后网关不注入任何思考参数。"
        aria-label="思考功能"
      />
      <ToggleRow
        v-model="draft.maxThinking"
        title="最高思考强度"
        description="忽略请求自带思考参数，强制各支持模型以最高档运行。"
        aria-label="最高思考强度"
      />
    </div>

    <div v-if="draft.enableThinking" class="field__hint">
      最高档取值：2.5 Pro → budget 32768，2.5 Flash 系 → budget 24576，3.x / 4.x → thinkingLevel=high。
      优先级：按模型指定等级 &gt; 最高思考强度开关 &gt; 请求自带参数；不支持思考的模型自动跳过。
    </div>

    <div v-if="draft.enableThinking" class="sub-panel">
      <div class="row row--between">
        <span class="sub-panel__title">按模型指定思考等级（优先于最高档开关）</span>
        <button type="button" class="btn btn--secondary btn--xs" @click="addThinkingLevel">
          <AppIcon name="plus" :size="12" />
          <span>添加规则</span>
        </button>
      </div>

      <div v-for="(row, i) in draft.maxThinkingLevels" :key="'t' + i" class="alias-row">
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
        <option v-for="m in modelSuggestions" :key="m" :value="m" />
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
      <ToggleRow
        v-model="draft.searchMode"
        title="联网搜索模式"
        description="为请求自动附加 Google 网页搜索工具。"
        aria-label="搜索模式"
      />
      <div v-if="draft.searchMode" class="toggle-extra">
        <div class="field">
          <label class="field__label">搜索系统提示词</label>
          <textarea v-model="draft.searchPrompt" class="textarea" rows="3" />
        </div>
      </div>

      <ToggleRow
        v-model="draft.fakeStreaming"
        title="伪流式回放"
        description="向上游发起非流式请求，再以 SSE 分块心跳回放给客户端。"
        aria-label="伪流式"
      />
      <div v-if="draft.fakeStreaming" class="toggle-extra">
        <div class="field" style="max-width: 260px;">
          <label class="field__label">伪流式心跳间隔（秒）</label>
          <input
            v-model.number="draft.fakeStreamingInterval"
            type="number"
            min="0.1"
            step="0.1"
            class="input tabular"
          >
        </div>
      </div>

      <ToggleRow
        v-model="draft.randomString"
        title="随机字符串混淆"
        description="为请求附加随机字符串以规避上游重复检测。"
        aria-label="随机字符串"
      />
      <div v-if="draft.randomString" class="toggle-extra">
        <div class="field" style="max-width: 260px;">
          <label class="field__label">随机字符串长度</label>
          <input
            v-model.number="draft.randomStringLength"
            type="number"
            min="1"
            class="input tabular"
          >
        </div>
      </div>
    </div>
  </div>
</template>

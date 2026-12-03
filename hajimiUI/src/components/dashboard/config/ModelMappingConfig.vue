<script setup>
import AppIcon from '@/components/ui/AppIcon.vue'

const props = defineProps({
  draft: { type: Object, required: true },
})

const aliasSections = [
  {
    key: 'responses',
    title: 'Responses 模型别名',
    listKey: 'responsesModelAliases',
    defaultKey: 'responsesDefaultModel',
    placeholder: '客户端请求别名（如 gpt-5）',
    deleteLabel: '删除 Responses 别名',
    emptyText: '尚未配置 Responses 别名规则。',
  },
  {
    key: 'claude',
    title: 'Claude 模型别名',
    listKey: 'claudeModelAliases',
    defaultKey: 'claudeDefaultModel',
    placeholder: '客户端请求别名（如 claude-sonnet-4）',
    deleteLabel: '删除 Claude 别名',
    emptyText: '尚未配置 Claude 别名规则。',
  },
]

function addAlias(listKey, defaultKey) {
  props.draft[listKey].push({
    alias: '',
    model: props.draft[defaultKey] || '',
  })
}

function removeAlias(listKey, index) {
  props.draft[listKey].splice(index, 1)
}
</script>

<template>
  <div class="doc-group">
    <div class="doc-group__head">
      <h3 class="doc-group__title">协议默认模型与别名映射</h3>
      <p class="doc-group__desc">为 Responses 与 Claude Messages 客户端指定兜底默认模型及自定义模型别名重定向。</p>
    </div>

    <div class="grid grid--2">
      <div class="field">
        <label class="field__label">Responses 默认模型</label>
        <input
          v-model="draft.responsesDefaultModel"
          type="text"
          class="input mono"
          placeholder="如 gemini-2.5-pro"
        >
      </div>
      <div class="field">
        <label class="field__label">Claude 默认模型</label>
        <input
          v-model="draft.claudeDefaultModel"
          type="text"
          class="input mono"
          placeholder="如 gemini-2.5-pro"
        >
      </div>
    </div>

    <div v-for="section in aliasSections" :key="section.key" class="sub-panel">
      <div class="row row--between">
        <span class="sub-panel__title">{{ section.title }}</span>
        <button
          type="button"
          class="btn btn--secondary btn--xs"
          @click="addAlias(section.listKey, section.defaultKey)"
        >
          <AppIcon name="plus" :size="12" />
          <span>添加别名</span>
        </button>
      </div>

      <div
        v-for="(row, i) in draft[section.listKey]"
        :key="`${section.key}-${i}`"
        class="alias-row"
      >
        <input v-model="row.alias" :placeholder="section.placeholder" class="input mono">
        <span class="text-subtle">→</span>
        <input v-model="row.model" placeholder="目标上游模型名" class="input mono">
        <button
          type="button"
          class="btn btn--ghost btn--icon btn--xs"
          :aria-label="section.deleteLabel"
          @click="removeAlias(section.listKey, i)"
        >
          <AppIcon name="close" :size="13" />
        </button>
      </div>

      <div v-if="!draft[section.listKey].length" class="field__hint">
        {{ section.emptyText }}
      </div>
    </div>
  </div>
</template>

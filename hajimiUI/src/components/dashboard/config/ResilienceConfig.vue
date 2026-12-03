<script setup>
import ToggleRow from '@/components/ui/ToggleRow.vue'

defineProps({
  draft: { type: Object, required: true },
  apiKeyStats: { type: Array, default: () => [] },
})
</script>

<template>
  <div class="doc-group">
    <div class="doc-group__head">
      <h3 class="doc-group__title">并发与容错重试</h3>
      <p class="doc-group__desc">调节单请求并发探测数、失败退避策略与空响应兜底重试次数。</p>
    </div>

    <div class="grid grid--3">
      <div class="field">
        <label class="field__label">单请求初始上游并发</label>
        <input v-model.number="draft.concurrentRequests" type="number" min="1" class="input tabular">
      </div>
      <div class="field">
        <label class="field__label">最大并发</label>
        <input v-model.number="draft.maxConcurrentRequests" type="number" min="1" class="input tabular">
      </div>
      <div class="field">
        <label class="field__label">失败调整值</label>
        <input v-model.number="draft.increaseConcurrentOnFailure" type="number" min="0" class="input tabular">
        <div class="field__hint">0 = 失败时降低并发（推荐）。</div>
      </div>
    </div>

    <div class="grid grid--2">
      <div class="field">
        <label class="field__label">最大重试次数</label>
        <input v-model.number="draft.maxRetryNum" type="number" min="1" class="input tabular">
      </div>
      <div class="field">
        <label class="field__label">最大空响应重试次数</label>
        <input v-model.number="draft.maxEmptyResponses" type="number" min="0" class="input tabular">
      </div>
    </div>

    <hr class="doc-divider">

    <div class="doc-group__head">
      <h3 class="doc-group__title">PVP 模式（固定单 Key 重试）</h3>
      <p class="doc-group__desc">钉住指定密钥反复重试直至出结果，适用于调试或单密钥定向压测。</p>
    </div>

    <div class="toggle-list">
      <ToggleRow
        v-model="draft.pvpMode"
        title="启用 PVP 模式"
        description="开启后所有请求优先钉住下方指定的单个 Key。"
        aria-label="PVP 模式"
      />
    </div>

    <div v-if="draft.pvpMode && !(draft.pvpKey || '').trim()" class="banner banner--warning">
      <span>未指定 Key，PVP 模式暂不生效；请在下方填写目标 Key。</span>
    </div>

    <div v-if="draft.pvpMode" class="grid grid--2">
      <div class="field">
        <label class="field__label">指定 Key</label>
        <input
          v-model="draft.pvpKey"
          list="pvp-key-options"
          type="text"
          class="input mono"
          placeholder="key#编号 / #序号 / 密钥尾片段"
        >
        <datalist id="pvp-key-options">
          <option v-for="stat in apiKeyStats" :key="stat.api_key" :value="stat.api_key" />
        </datalist>
        <div class="field__hint">可填密钥页的 key# 编号、池内序号（如 #0）或 ≥4 位密钥尾片段。</div>
      </div>
      <div class="field">
        <label class="field__label">PVP 最大重试次数</label>
        <input v-model.number="draft.pvpMaxRetries" type="number" min="1" class="input tabular">
        <div class="field__hint">限制单次请求的最大重试轮数，防止无限循环。</div>
      </div>
    </div>
  </div>
</template>

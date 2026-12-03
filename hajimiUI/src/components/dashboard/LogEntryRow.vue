<script setup>
import { computed } from 'vue'
import {
  formatParamNum,
  maxOutputTokensVal,
  thinkingLabelText,
  thinkingSourceText,
} from '@/services/requestParams'

const props = defineProps({
  log: { type: Object, required: true },
  levelLabel: { type: String, required: true },
})

const levelKey = computed(() => (props.log.level || 'info').toLowerCase())
const thinking = computed(() => thinkingLabelText(props.log))
const thinkingSource = computed(() => thinkingSourceText(props.log))
const maxOut = computed(() => maxOutputTokensVal(props.log))
const protocol = computed(() => props.log.protocol || props.log.params?.protocol || '')
const finishReason = computed(() => props.log.params?.finish_reason || props.log.finish_reason || '')
</script>

<template>
  <div class="log-entry" :class="`log-entry--${levelKey}`">
    <span class="log-entry__time mono tabular">{{ log.timestamp }}</span>
    <span class="log-entry__level" :class="`log-entry__level--${levelKey}`">
      {{ levelLabel }}
    </span>
    <span class="log-entry__body">
      <span v-if="log.request_id" class="log-tag mono">#{{ log.request_id }} {{ log.attempt_id }}</span>
      <span v-if="log.key && log.key !== 'N/A'" class="log-tag mono">{{ log.key }}</span>
      <span v-if="log.request_type && log.request_type !== 'N/A'" class="log-tag">
        {{ log.request_type_label || log.request_type }}
      </span>
      <span v-if="log.model && log.model !== 'N/A'" class="log-tag mono">{{ log.model }}</span>
      <span v-if="thinking" class="log-tag">思考 {{ thinking }}</span>
      <span v-if="maxOut !== null" class="log-tag mono">上限 {{ formatParamNum(maxOut) }}</span>
      <span v-if="log.status_code && log.status_code !== 'N/A'" class="log-tag mono">{{ log.status_code }}</span>
      <span class="log-entry__msg">{{ log.message }}</span>
      <span v-if="log.error_message" class="log-entry__err"> — {{ log.error_message }}</span>

      <details v-if="log.event === 'request_completed'" class="log-result">
        <summary>查看返回与思考摘要 · 请求 {{ log.request_id }}</summary>
        <div class="text-subtle">
          {{ log.path }} · {{ log.source }} · {{ log.outcome }}
          <template v-if="protocol"> · {{ protocol }}</template>
          <template v-if="finishReason"> · 结束 {{ finishReason }}</template>
        </div>
        <div v-if="log.params || thinking || maxOut !== null" class="text-subtle mt-1">
          参数：
          <template v-if="thinking">
            思考 {{ thinking }}<template v-if="thinkingSource">（{{ thinkingSource }}）</template>
          </template>
          <template v-else>思考 默认</template>
          <template v-if="maxOut !== null"> · 上限 {{ formatParamNum(maxOut) }}</template>
          <template v-if="log.params?.temperature != null"> · T={{ log.params.temperature }}</template>
          <template v-if="log.params?.top_p != null"> · top_p={{ log.params.top_p }}</template>
          <template v-if="log.params?.tools_count > 0"> · 工具 {{ log.params.tools_count }}</template>
          <template v-if="log.params?.search_enabled"> · 联网搜索</template>
          <template v-if="log.params?.prefill_fixed"> · Prefill 修复</template>
          <template v-if="log.params?.cache_key_prefix"> · Cache #{{ log.params.cache_key_prefix }}</template>
        </div>
        <template v-if="log.response_preview">
          <div class="mt-2">返回预览（共 {{ log.response_chars }} 字）</div>
          <pre>{{ log.response_preview }}</pre>
        </template>
        <template v-if="log.reasoning_preview">
          <div class="mt-2">思考预览（共 {{ log.reasoning_chars }} 字）</div>
          <pre>{{ log.reasoning_preview }}</pre>
        </template>
        <div v-if="!log.response_preview && !log.reasoning_preview" class="text-subtle">
          未返回可展示的文本，或已关闭内容预览。
        </div>
        <div v-if="log.capture_truncated" class="text-subtle">响应较大，仅记录有限长度的摘要。</div>
      </details>
    </span>
  </div>
</template>

<style scoped>
.log-entry {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 7px 20px;
  border-bottom: 1px solid var(--border-subtle);
  transition: background var(--dur-fast) var(--ease-out);
}

.log-entry:nth-child(even) {
  background: color-mix(in srgb, var(--bg-subtle) 42%, transparent);
}

.log-entry:hover {
  background: var(--bg-subtle);
}

.log-entry:last-child {
  border-bottom: none;
}

.log-entry--error {
  background: color-mix(in srgb, var(--danger-subtle) 75%, transparent) !important;
}

.log-entry--warning {
  background: color-mix(in srgb, var(--warning-subtle) 55%, transparent);
}

.log-entry__time {
  color: var(--text-subtle);
  flex-shrink: 0;
  width: 146px;
}

.log-entry__level {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 44px;
  height: 19px;
  padding: 0 6px;
  border-radius: var(--r-sm);
  font-size: 10px;
  font-weight: var(--fw-semibold);
  flex-shrink: 0;
}

.log-entry__level--info {
  background: var(--info-subtle);
  color: var(--info-strong);
}

.log-entry__level--warning {
  background: var(--warning-subtle);
  color: var(--warning-strong);
}

.log-entry__level--error {
  background: var(--danger-subtle);
  color: var(--danger-strong);
}

.log-entry__body {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 5px;
  word-break: break-word;
}

.log-tag {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--bg-subtle);
  color: var(--text-muted);
  font-size: 11px;
}

.log-entry__msg {
  color: var(--text-strong);
}

.log-entry__err {
  color: var(--danger-strong);
}

.log-result {
  flex-basis: 100%;
  min-width: 0;
  margin-top: 6px;
  padding: 8px 10px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-md);
}

.log-result pre {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-height: 180px;
  overflow-y: auto;
  margin: 4px 0 6px;
  padding: 8px;
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-sm);
  background: var(--bg-elevated);
  font: inherit;
}

@media (max-width: 768px) {
  .log-entry {
    flex-wrap: wrap;
    padding: 10px 16px;
    gap: 6px 8px;
  }

  .log-entry__time {
    width: auto;
  }
}

@media (max-width: 640px) {
  .log-entry__body {
    flex-basis: 100%;
    gap: 4px 5px;
  }

  .log-entry__msg {
    flex-basis: 100%;
    margin-top: 2px;
    line-height: 1.55;
  }
}
</style>

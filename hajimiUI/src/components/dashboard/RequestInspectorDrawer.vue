<script setup>
import AppDrawer from '@/components/ui/AppDrawer.vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { duration, exact } from '@/services/format'
import {
  contextSummary,
  effectiveThinkingText,
  formatParamNum,
  isTruncatedFinish,
  maxOutputTokensVal,
  requestedMaxOutputTokensVal,
  requestedThinkingText,
  samplingSummary,
  thinkingSourceText,
} from '@/services/requestParams'

defineProps({
  modelValue: { type: Boolean, default: false },
  request: { type: Object, default: null },
  elapsedMs: { type: Number, default: null },
})

const emit = defineEmits(['update:modelValue'])
const store = useDashboardStore()

function timelineTone(event) {
  const label = String(event?.label || '')
  const code = Number(event?.status_code || 0)
  if (label.includes('失败') || (code >= 400 && code !== 429)) return 'timeline__item--danger'
  if (label.includes('重试') || label.includes('退避') || label.includes('切换') || code === 429) {
    return 'timeline__item--warning'
  }
  if (label.includes('成功')) return 'timeline__item--success'
  return ''
}

async function downloadDebug(requestId, format = 'json') {
  try {
    const filename = await store.downloadDebugRecord(requestId, format)
    store.notify(`已开始下载 ${filename}`)
  } catch (e) {
    store.notify(e.message || '下载调试抓包失败')
  }
}
</script>

<template>
  <AppDrawer
    :model-value="modelValue"
    :title="request ? `请求详情 · ${request.request_id}` : '请求详情'"
    :subtitle="request ? `${request.path} · HTTP ${request.status_code || '等待响应'}` : ''"
    width="560px"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div v-if="request" class="inspector">
      <div class="inspector-meta">
        <div class="meta-tile">
          <span>模型路由</span>
          <strong class="mono">{{ request.requested_model || '原生路径' }} → {{ request.model || '待识别' }}</strong>
        </div>
        <div class="meta-tile">
          <span>状态 / 结束原因</span>
          <strong>{{ request.stage }} · {{ request.finish_reason || '等待中' }}</strong>
        </div>
        <div class="meta-tile">
          <span>总耗时</span>
          <strong class="mono tabular">{{ duration(elapsedMs) }}</strong>
        </div>
        <div class="meta-tile">
          <span>网关首输出 / 首正文</span>
          <strong class="mono tabular">
            {{ duration(request.first_output_ms) }} / {{ duration(request.first_text_ms) }}
          </strong>
        </div>
      </div>

      <div v-if="request.has_debug_capture" class="inspector-debug">
        <div class="inspector-debug__info">
          <AppIcon name="bug" :size="14" />
          <span>已记录完整调试抓包（仅支持下载查看）</span>
        </div>
        <div class="row inspector-debug__actions">
          <button class="btn btn--secondary btn--xs" @click="downloadDebug(request.request_id, 'json')">
            下载 JSON
          </button>
          <button class="btn btn--secondary btn--xs" @click="downloadDebug(request.request_id, 'txt')">
            下载 TXT
          </button>
        </div>
      </div>

      <div class="inspector-block">
        <h4 class="inspector-block__title">Token 用量拆解</h4>
        <div class="usage-ledger">
          <div><span>输入</span><b class="mono tabular">{{ exact(request.usage?.input_tokens) }}</b></div>
          <div><span>输出（含思考）</span><b class="mono tabular">{{ exact(request.usage?.output_tokens) }}</b></div>
          <div><span>思考</span><b class="mono tabular">{{ exact(request.usage?.reasoning_tokens) }}</b></div>
          <div class="usage-ledger__total"><span>合计</span><b class="mono tabular">{{ exact(request.usage?.total_tokens) }}</b></div>
        </div>
        <p class="inspector-note">
          所有已记录尝试的已知上游 Token：{{ exact(request.upstream_usage?.total_tokens) }}；{{ request.unknown_usage_attempts || 0 }} 次用量未知。
          缓存与复用不产生新的上游用量。{{ request.attempts_truncated ? '尝试明细仅保留最近记录。' : '' }}
        </p>
      </div>

      <div v-if="request.timeline?.length" class="inspector-block">
        <h4 class="inspector-block__title">执行时间线</h4>
        <ol class="timeline">
          <li
            v-for="(event, i) in request.timeline"
            :key="i"
            class="timeline__item"
            :class="timelineTone(event)"
          >
            <div class="timeline__head">
              <span class="timeline__time mono tabular">{{ duration(event.elapsed_ms) }}</span>
              <strong class="timeline__label">{{ event.label }}</strong>
            </div>
            <div class="timeline__meta">
              <span v-if="event.attempt_id" class="mono">{{ event.attempt_id }}</span>
              <span v-if="event.outcome">{{ event.outcome }}</span>
              <span v-if="event.status_code">HTTP {{ event.status_code }}</span>
              <span v-if="event.retry_delay != null">计划等待 {{ duration(event.retry_delay * 1000) }}</span>
              <span v-if="event.next_attempt_number">下一次尝试 #{{ event.next_attempt_number }}</span>
              <span v-if="event.previous_key || event.next_key" class="mono">
                {{ event.previous_key || '未提供' }} → {{ event.next_key || '未提供' }}
              </span>
              <span v-if="event.previous_model || event.next_model" class="mono">
                {{ event.previous_model || '未提供' }} → {{ event.next_model || '未提供' }}
              </span>
            </div>
            <div v-if="event.reason" class="timeline__reason">{{ event.reason }}</div>
          </li>
        </ol>
      </div>

      <div class="inspector-block">
        <h4 class="inspector-block__title">生成参数与输入上下文</h4>
        <div class="inspector-meta">
          <div class="meta-tile">
            <span>思考强度 · {{ thinkingSourceText(request) || '未标注来源' }}</span>
            <strong>
              {{ effectiveThinkingText(request) }}
              <template v-if="request.params?.requested_thinking">
                <small class="tile-sub">（请求: {{ requestedThinkingText(request.params.requested_thinking) }}）</small>
              </template>
            </strong>
          </div>
          <div class="meta-tile" :class="{ 'meta-tile--warn': isTruncatedFinish(request) }">
            <span>最大输出 Token</span>
            <strong class="mono tabular">
              <template v-if="maxOutputTokensVal(request) !== null">
                {{ formatParamNum(maxOutputTokensVal(request)) }}
                <small
                  v-if="requestedMaxOutputTokensVal(request) !== null && requestedMaxOutputTokensVal(request) !== maxOutputTokensVal(request)"
                  class="tile-sub"
                >
                  （请求 {{ formatParamNum(requestedMaxOutputTokensVal(request)) }}）
                </small>
              </template>
              <template v-else>模型默认</template>
              <small v-if="isTruncatedFinish(request)" class="tile-warn"> · 已达上限截断</small>
            </strong>
          </div>
          <div class="meta-tile">
            <span>采样与输出格式</span>
            <strong class="mono">{{ samplingSummary(request.params) }}</strong>
          </div>
          <div class="meta-tile">
            <span>输入形态与能力</span>
            <strong>{{ contextSummary(request) }}</strong>
          </div>
        </div>
      </div>

      <div v-if="request.attempts?.length" class="inspector-block">
        <h4 class="inspector-block__title">上游尝试记录（{{ request.attempts.length }}）</h4>
        <div class="attempt-list">
          <div v-for="a in request.attempts" :key="a.attempt_id" class="attempt-card">
            <div class="row row--between">
              <span class="mono" style="font-weight: 600;">{{ a.attempt_id }}</span>
              <span class="pill" :class="a.outcome === '成功' ? 'pill--success' : 'pill--warning'">
                {{ a.outcome || '进行中' }}<template v-if="a.status_code"> · {{ a.status_code }}</template>
              </span>
            </div>
            <div class="attempt-card__meta mono">
              {{ a.backend }} · {{ a.key }} · {{ a.model }} · {{ duration(a.ended_ms == null ? null : a.ended_ms - a.started_ms) }} · Token {{ exact(a.usage?.total_tokens) }}<template v-if="a.params?.thinking_label"> · 思考 {{ a.params.thinking_label }}<template v-if="a.params.thinking_source"> ({{ a.params.thinking_source }})</template></template><template v-if="a.params?.max_output_tokens != null"> · 上限 {{ formatParamNum(a.params.max_output_tokens) }}</template><template v-if="a.params?.search_enabled"> · 联网</template><template v-if="a.params?.prefill_fixed"> · Prefill</template>
            </div>
            <div v-if="a.error || a.reason || a.observation_incomplete" class="attempt-card__reason">
              {{ [a.error, a.reason, a.observation_incomplete ? '观测信息不完整' : ''].filter(Boolean).join(' · ') }}
            </div>
          </div>
        </div>
      </div>

      <details v-if="request.response_preview || request.reasoning_preview" class="inspector-preview">
        <summary>返回与思考摘要</summary>
        <pre v-if="request.response_preview" class="preview-code">{{ request.response_preview }}</pre>
        <pre v-if="request.reasoning_preview" class="preview-code">{{ request.reasoning_preview }}</pre>
      </details>
    </div>
  </AppDrawer>
</template>

<style scoped>
.inspector {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.inspector-meta {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.meta-tile {
  padding: 12px 14px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.meta-tile span {
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.meta-tile strong {
  font-size: var(--fs-sm);
  color: var(--text-strong);
  font-weight: var(--fw-semibold);
  overflow-wrap: anywhere;
}

.meta-tile--warn {
  border-color: color-mix(in srgb, var(--warning-strong) 38%, transparent);
  background: color-mix(in srgb, var(--warning-strong) 6%, var(--bg));
}

.tile-sub {
  font-size: var(--fs-xs);
  font-weight: var(--fw-normal, 400);
  color: var(--text-muted);
}

.tile-warn {
  font-size: var(--fs-xs);
  color: var(--warning-strong);
}

.inspector-debug {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 10px 14px;
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
  border-radius: var(--r-lg);
  font-size: var(--fs-xs);
  color: var(--accent-strong);
}

.inspector-debug__info {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-weight: var(--fw-medium);
}

.inspector-block {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.inspector-block__title {
  font-size: var(--fs-sm);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.usage-ledger {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 8px;
  padding: 8px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
}

.usage-ledger > div {
  display: flex;
  flex-direction: column;
  gap: 3px;
  padding: 6px 8px;
  border-radius: var(--r-md);
}

.usage-ledger__total {
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
}

.usage-ledger__total b {
  color: var(--accent-strong);
}

.usage-ledger span {
  font-size: 11px;
  color: var(--text-muted);
}

.usage-ledger b {
  font-size: var(--fs-md);
  color: var(--text-strong);
}

.inspector-note {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  line-height: 1.55;
}

.timeline {
  list-style: none;
  position: relative;
  padding-left: 20px;
  display: flex;
  flex-direction: column;
  gap: 13px;
}

.timeline::before {
  content: '';
  position: absolute;
  left: 5px;
  top: 7px;
  bottom: 7px;
  width: 1.5px;
  background: var(--border);
}

.timeline__item {
  position: relative;
}

.timeline__item::before {
  content: '';
  position: absolute;
  left: -19px;
  top: 5px;
  width: 9px;
  height: 9px;
  border-radius: 50%;
  background: var(--accent);
  border: 2px solid var(--bg-elevated);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--accent) 30%, transparent);
}

.timeline__item--success::before {
  background: var(--success);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--success) 35%, transparent);
}

.timeline__item--warning::before {
  background: var(--warning);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--warning) 35%, transparent);
}

.timeline__item--danger::before {
  background: var(--danger);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--danger) 35%, transparent);
}

.timeline__head {
  display: flex;
  align-items: baseline;
  gap: 8px;
}

.timeline__time {
  font-size: 11px;
  color: var(--accent-strong);
  min-width: 56px;
}

.timeline__label {
  font-size: var(--fs-sm);
  color: var(--text-strong);
  font-weight: var(--fw-medium);
}

.timeline__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 10px;
  margin-top: 3px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.timeline__reason {
  margin-top: 5px;
  padding: 6px 10px;
  background: var(--bg-subtle);
  border-radius: var(--r-md);
  font-size: var(--fs-xs);
  color: var(--text);
  line-height: 1.5;
}

.attempt-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.attempt-card {
  padding: 10px 12px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.attempt-card__meta {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  overflow-wrap: anywhere;
}

.attempt-card__reason {
  font-size: var(--fs-xs);
  color: var(--warning-strong);
}

.inspector-preview {
  padding: 12px 14px;
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-lg);
  font-size: var(--fs-sm);
}

.preview-code {
  margin-top: 10px;
  padding: 10px;
  background: var(--bg-elevated);
  border: 1px solid var(--border-subtle);
  border-radius: var(--r-md);
  font-family: var(--font-mono);
  font-size: var(--fs-xs);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  max-height: 220px;
  overflow-y: auto;
}

@media (max-width: 768px) {
  .inspector-meta,
  .usage-ledger {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>

<script setup>
import { computed } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { dateTime, exact } from '@/services/format'

const store = useDashboardStore()
const data = computed(() => store.monitor)

const metrics = computed(() => [
  { label: '运行中请求', value: data.value.active_count, hint: '尚未结束的客户端请求', tone: 'accent', icon: 'monitor' },
  { label: '等待上游', value: data.value.waiting_count, hint: '已调用上游，等待有效输出', tone: 'neutral', icon: 'clock' },
  { label: '正在输出', value: data.value.streaming_count, hint: '已开始返回有效内容', tone: 'info', icon: 'zap' },
  { label: '重试等待', value: data.value.retrying_count, hint: '等待退避或下一次尝试', tone: 'warning', icon: 'refresh' },
  { label: '上游在途', value: data.value.upstream_active, hint: '并发与重试产生的实际调用', tone: 'neutral', icon: 'layers' },
  { label: '合并等待', value: data.value.coalesced_count, hint: '正在复用其他请求的结果', tone: 'neutral', icon: 'git-merge' },
])

const stageSegments = computed(() => {
  const waiting = Number(data.value.waiting_count || 0)
  const streaming = Number(data.value.streaming_count || 0)
  const retrying = Number(data.value.retrying_count || 0)
  const total = waiting + streaming + retrying
  if (!total) return null
  return {
    waiting: Math.round((waiting / total) * 100),
    streaming: Math.round((streaming / total) * 100),
    retrying: Math.max(0, 100 - Math.round((waiting / total) * 100) - Math.round((streaming / total) * 100)),
  }
})
</script>

<template>
  <section class="section runtime-overview" aria-label="实时运行状态">
    <div v-if="store.liveError" role="alert" class="banner banner--warning">
      <span>{{ store.liveError }}，当前保留上次同步结果。</span>
      <button class="btn btn--secondary btn--xs" @click="store.fetchLiveData">重试</button>
    </div>

    <div class="card">
      <div class="runtime-head">
        <div class="runtime-head__meta">
          <h2 class="card__title">实时并发链路</h2>
          <div class="runtime-head__sub">
            <span class="runtime-meta-sep" aria-hidden="true">·</span>
            <span class="runtime-meta-text">{{ data.scope || '当前进程' }}</span>
            <span v-if="data.instance_id" class="runtime-meta-dot" aria-hidden="true">·</span>
            <span v-if="data.instance_id" class="runtime-meta-text mono">{{ data.instance_id }}</span>
          </div>
        </div>
        <span class="pill" :class="store.liveError ? 'pill--warning' : 'pill--accent'">
          <span class="pill__dot" :class="{ 'pill__dot--pulse': !store.liveError }" />
          {{ store.liveError ? '同步异常' : '每 2 秒同步' }}
        </span>
      </div>

      <!-- Proportional live stage ribbon when active requests exist -->
      <div v-if="stageSegments" class="stage-ribbon" title="活跃请求阶段分布：等待上游 / 正在输出 / 重试等待">
        <span v-if="stageSegments.waiting" class="stage-ribbon__seg stage-ribbon__seg--wait" :style="{ width: stageSegments.waiting + '%' }" />
        <span v-if="stageSegments.streaming" class="stage-ribbon__seg stage-ribbon__seg--stream" :style="{ width: stageSegments.streaming + '%' }" />
        <span v-if="stageSegments.retrying" class="stage-ribbon__seg stage-ribbon__seg--retry" :style="{ width: stageSegments.retrying + '%' }" />
      </div>

      <div class="runtime-strip">
        <div
          v-for="metric in metrics"
          :key="metric.label"
          class="runtime-cell"
          :class="{
            'runtime-cell--active': Number(metric.value) > 0,
            [`runtime-cell--${metric.tone}`]: Number(metric.value) > 0,
          }"
          :title="metric.hint"
        >
          <div class="runtime-cell__head">
            <span class="runtime-cell__medallion">
              <AppIcon :name="metric.icon" :size="13" />
            </span>
            <span class="runtime-cell__label">{{ metric.label }}</span>
          </div>
          <strong class="runtime-cell__value tabular">
            {{ metric.value == null ? '—' : exact(metric.value) }}
          </strong>
        </div>
      </div>

      <div class="runtime-ledger">
        <div class="runtime-ledger__stats">
          <span class="ledger-chip">本周期收到 <b class="tabular">{{ exact(data.counts?.received || 0) }}</b></span>
          <span class="ledger-chip">成功 <b class="tabular">{{ exact(data.counts?.['成功'] || 0) }}</b></span>
          <span class="ledger-chip">失败 <b class="tabular" :class="{ 'text-danger': (data.counts?.['失败'] || 0) > 0 }">{{ exact(data.counts?.['失败'] || 0) }}</b></span>
          <span class="ledger-chip">中断 <b class="tabular">{{ exact(data.counts?.['中断'] || 0) }}</b></span>
          <span class="ledger-chip">缓存命中 <b class="tabular">{{ exact(data.counts?.cache_hits || 0) }}</b></span>
          <span class="ledger-chip">已知结果 Token <b class="tabular">{{ exact(data.tokens?.total_tokens || 0) }}</b></span>
        </div>
        <div class="runtime-ledger__note">
          <span>周期开始 {{ dateTime(data.period_started_at) }}</span>
          <span>密钥池 {{ exact(store.status.keyCount) }} · Vertex 凭证 {{ exact(store.status.credentialsCount || 0) }} · 缓存条目 {{ exact(store.status.cacheEntries || 0) }}</span>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.runtime-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 22px;
  border-bottom: 1px solid var(--border-subtle);
}

.runtime-head__meta {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
}

.runtime-head__sub {
  display: inline-flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 6px;
}

.runtime-meta-sep,
.runtime-meta-dot {
  color: var(--border-strong);
}

.runtime-meta-text {
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.stage-ribbon {
  display: flex;
  gap: 2px;
  height: 4px;
  width: 100%;
  background: var(--bg-subtle);
  overflow: hidden;
}

.stage-ribbon__seg {
  height: 100%;
  transition: width var(--dur-base) var(--ease-out);
}

.stage-ribbon__seg--wait {
  background: var(--text-subtle);
}

.stage-ribbon__seg--stream {
  background: var(--info);
}

.stage-ribbon__seg--retry {
  background: var(--warning);
}

.runtime-strip {
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
}

.runtime-cell {
  position: relative;
  padding: 18px 18px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  border-right: 1px solid var(--border-subtle);
  transition: background var(--dur-fast) var(--ease-out);
}

.runtime-cell:last-child {
  border-right: none;
}

.runtime-cell:hover {
  background: color-mix(in srgb, var(--bg-subtle) 65%, transparent);
}

.runtime-cell--active::after {
  content: '';
  position: absolute;
  left: 18px;
  right: 18px;
  bottom: 0;
  height: 2px;
  border-radius: var(--r-full) var(--r-full) 0 0;
  opacity: 0.45;
}

.runtime-cell--active.runtime-cell--accent {
  background: color-mix(in srgb, var(--accent-subtle) 42%, transparent);
}

.runtime-cell--active.runtime-cell--accent::after {
  background: var(--accent);
}

.runtime-cell--active.runtime-cell--info::after {
  background: var(--info);
}

.runtime-cell--active.runtime-cell--warning::after {
  background: var(--warning);
}

.runtime-cell__head {
  display: flex;
  align-items: center;
  gap: 7px;
}

.runtime-cell__medallion {
  width: 24px;
  height: 24px;
  border-radius: 7px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  background: var(--bg-subtle);
  color: var(--text-muted);
  flex-shrink: 0;
}

.runtime-cell--active.runtime-cell--accent .runtime-cell__medallion {
  background: var(--accent-subtle);
  color: var(--accent-strong);
}

.runtime-cell--active.runtime-cell--info .runtime-cell__medallion {
  background: var(--info-subtle);
  color: var(--info-strong);
}

.runtime-cell--active.runtime-cell--warning .runtime-cell__medallion {
  background: var(--warning-subtle);
  color: var(--warning-strong);
}

.runtime-cell__label {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  white-space: nowrap;
}

.runtime-cell__value {
  font-family: var(--font-serif);
  font-size: 28px;
  font-weight: var(--fw-semibold);
  letter-spacing: -0.02em;
  line-height: 1.05;
  color: var(--text-subtle);
}

.runtime-cell--active .runtime-cell__value {
  color: var(--text-strong);
}

.runtime-cell--active.runtime-cell--accent .runtime-cell__value {
  color: var(--accent-strong);
}

.runtime-cell--active.runtime-cell--warning .runtime-cell__value {
  color: var(--warning-strong);
}

.runtime-cell--active.runtime-cell--info .runtime-cell__value {
  color: var(--info-strong);
}

.runtime-ledger {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 13px 22px;
  border-top: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.runtime-ledger__stats {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 10px;
}

.ledger-chip {
  display: inline-flex;
  align-items: baseline;
  gap: 5px;
  padding: 3px 9px;
  border-radius: var(--r-md);
  background: var(--bg-elevated);
  border: 1px solid var(--border-subtle);
}

.ledger-chip b {
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.runtime-ledger__note {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  gap: 4px 16px;
  color: var(--text-subtle);
}

@media (max-width: 960px) {
  .runtime-strip {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
  .runtime-cell:nth-child(3n) {
    border-right: none;
  }
  .runtime-cell:nth-child(-n+3) {
    border-bottom: 1px solid var(--border-subtle);
  }
}

@media (max-width: 560px) {
  .runtime-head {
    padding: 12px 16px;
    align-items: flex-start;
  }
  .runtime-head__meta {
    flex-direction: column;
    align-items: flex-start;
    gap: 2px;
  }
  .runtime-meta-sep {
    display: none;
  }
  .runtime-strip {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .runtime-cell {
    padding: 14px;
    border-right: 1px solid var(--border-subtle);
    border-bottom: 1px solid var(--border-subtle);
  }
  .runtime-cell:nth-child(2n) {
    border-right: none;
  }
  .runtime-cell:nth-last-child(-n+2) {
    border-bottom: none;
  }
  .runtime-ledger {
    padding: 12px 16px;
  }
}
</style>

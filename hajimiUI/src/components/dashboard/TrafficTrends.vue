<script setup>
import { computed, defineAsyncComponent, ref } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'

const Chart = defineAsyncComponent(() => import('./status/ApiCallsChart.vue'))
const store = useDashboardStore()
const mode = ref('calls')

const points = computed(() => store.monitor.time_series || [])
const hasGatewayData = computed(() => points.value.some((p) => p.calls || p.tokens || p.failures))
const hasUpstreamData = computed(
  () =>
    !store.status.enableVertex &&
    Boolean(store.timeSeriesData.calls.length || store.timeSeriesData.tokens.length)
)

const hasData = computed(() => (mode.value === 'upstream' ? hasUpstreamData.value : hasGatewayData.value))

const series = computed(() => {
  if (mode.value === 'upstream') {
    return store.timeSeriesData
  }
  return {
    calls: points.value.map((p) => ({
      time: new Date(p.timestamp).toLocaleTimeString('zh-CN', {
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      }),
      value: p[mode.value] || 0,
    })),
    tokens: points.value.map((p) => ({ value: p.tokens || 0 })),
  }
})

const caption = computed(() => {
  if (mode.value === 'upstream') return '最近 30 分钟 · 上游密钥完成次数（左轴）· 已知用量 Token（右轴）'
  return `最近 30 分钟 · ${mode.value === 'calls' ? '客户端结束请求' : '失败与中断'}（左轴）· 已知结果 Token（右轴）`
})
</script>

<template>
  <section class="section" aria-label="网关请求趋势">
    <div class="card">
      <div class="card__header">
        <div>
          <h2 class="card__title">请求与令牌趋势</h2>
          <p class="card__subtitle">按本地时间聚合最近 30 分钟吞吐与用量，可切换统计口径。</p>
        </div>
        <div class="segmented" role="tablist" aria-label="趋势指标切换">
          <button
            type="button"
            class="segmented__item"
            :class="{ 'segmented__item--active': mode === 'calls' }"
            role="tab"
            :aria-selected="mode === 'calls'"
            @click="mode = 'calls'"
          >
            客户端完成
          </button>
          <button
            type="button"
            class="segmented__item"
            :class="{ 'segmented__item--active': mode === 'failures' }"
            role="tab"
            :aria-selected="mode === 'failures'"
            @click="mode = 'failures'"
          >
            失败与中断
          </button>
          <button
            v-if="!store.status.enableVertex"
            type="button"
            class="segmented__item"
            :class="{ 'segmented__item--active': mode === 'upstream' }"
            role="tab"
            :aria-selected="mode === 'upstream'"
            @click="mode = 'upstream'"
          >
            上游密钥调用
          </button>
        </div>
      </div>

      <Chart v-if="hasData" :series="series" :caption="caption" />
      <div v-else class="empty-state">
        <div class="empty-state__icon">
          <AppIcon name="monitor" :size="18" />
        </div>
        <div class="empty-state__title">暂无请求趋势</div>
        <div class="empty-state__desc">请求结束后将在此绘制曲线；未知用量不当作零消耗。</div>
      </div>
    </div>
  </section>
</template>

<style scoped>
@media (max-width: 640px) {
  .segmented {
    width: 100%;
  }
  .segmented__item {
    flex: 1;
    justify-content: center;
    padding: 0 6px;
    font-size: 11.5px;
  }
}
</style>

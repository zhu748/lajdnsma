<script setup>
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import * as echarts from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useDashboardStore } from '@/stores/dashboard'

echarts.use([LineChart, GridComponent, TooltipComponent, LegendComponent, CanvasRenderer])

const props = defineProps({
  series: { type: Object, default: null },
  caption: { type: String, default: '最近 30 分钟 · 上游完成次数与已知用量 · 分钟桶' },
  height: { type: String, default: '240px' },
})

const dashboardStore = useDashboardStore()
const chartContainer = ref(null)
let chart = null
let resizeObserver = null

const chartData = ref({
  timestamps: [],
  apiCalls: [],
  tokens: [],
})

const isDark = computed(() => dashboardStore.isDarkMode)

function readThemePalette(dark) {
  const styles =
    typeof window !== 'undefined' && typeof getComputedStyle === 'function'
      ? getComputedStyle(document.documentElement)
      : null
  const token = (name, fallback) => styles?.getPropertyValue(name)?.trim() || fallback
  return {
    primary: token('--accent', dark ? '#E07D5C' : '#B95335'),
    secondary: token('--info', dark ? '#7AA7D4' : '#3D6B99'),
    textColor: token('--text-muted', dark ? '#A49B90' : '#6C645A'),
    gridColor: token('--chart-grid', dark ? '#2D2823' : '#EBE4DA'),
    tooltipBg: token('--bg-elevated', dark ? '#1F1C19' : '#FFFFFF'),
    tooltipBorder: token('--border', dark ? '#3A342D' : '#E5DDD1'),
    tooltipText: token('--text-strong', dark ? '#F6F2EB' : '#1C1915'),
  }
}

function buildOption() {
  const dark = isDark.value
  const { primary, secondary, textColor, gridColor, tooltipBg, tooltipBorder, tooltipText } =
    readThemePalette(dark)

  return {
    animation: !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches,
    color: [primary, secondary],
    textStyle: { fontFamily: "Inter, -apple-system, 'PingFang SC', 'Noto Sans SC', sans-serif" },
    animationDuration: 520,
    animationDurationUpdate: 360,
    animationEasing: 'cubicOut',
    animationEasingUpdate: 'cubicInOut',
    grid: { left: 16, right: 16, top: 26, bottom: 34, containLabel: true },
    tooltip: {
      trigger: 'axis',
      backgroundColor: tooltipBg,
      borderColor: tooltipBorder,
      borderWidth: 1,
      padding: [8, 12],
      textStyle: { color: tooltipText, fontSize: 12 },
      axisPointer: {
        type: 'line',
        lineStyle: { color: primary, width: 1, type: 'dashed' },
      },
    },
    legend: {
      data: ['调用次数', '令牌数'],
      itemGap: 20,
      bottom: 0,
      icon: 'circle',
      itemWidth: 7,
      itemHeight: 7,
      textStyle: { color: textColor, fontSize: 11 },
    },
    xAxis: {
      type: 'category',
      boundaryGap: false,
      data: chartData.value.timestamps,
      axisLabel: { color: textColor, fontSize: 11, margin: 10 },
      axisLine: { lineStyle: { color: gridColor } },
      axisTick: { show: false },
      splitLine: { show: false },
    },
    yAxis: [
      {
        type: 'value',
        name: '次/分',
        nameTextStyle: { color: textColor, fontSize: 10, padding: [0, 0, 0, -8] },
        axisLabel: { color: textColor, fontSize: 11 },
        axisLine: { show: false },
        axisTick: { show: false },
        splitLine: { lineStyle: { color: gridColor, type: 'dashed' } },
      },
      {
        type: 'value',
        name: 'Token',
        nameTextStyle: { color: textColor, fontSize: 10, padding: [0, -8, 0, 0] },
        axisLabel: { color: textColor, fontSize: 11 },
        axisLine: { show: false },
        axisTick: { show: false },
        splitLine: { show: false },
      },
    ],
    series: [
      {
        name: '调用次数',
        type: 'line',
        smooth: 0.25,
        showSymbol: false,
        symbolSize: 6,
        data: chartData.value.apiCalls,
        lineStyle: { width: 2, color: primary },
        areaStyle: {
          color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
            { offset: 0, color: dark ? 'rgba(224, 125, 92, 0.22)' : 'rgba(185, 83, 53, 0.14)' },
            { offset: 1, color: dark ? 'rgba(224, 125, 92, 0.0)' : 'rgba(185, 83, 53, 0.0)' },
          ]),
        },
      },
      {
        name: '令牌数',
        type: 'line',
        yAxisIndex: 1,
        smooth: 0.25,
        showSymbol: false,
        symbolSize: 6,
        data: chartData.value.tokens,
        lineStyle: { width: 1.8, color: secondary },
        areaStyle: {
          color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
            { offset: 0, color: dark ? 'rgba(122, 167, 212, 0.14)' : 'rgba(61, 107, 153, 0.09)' },
            { offset: 1, color: dark ? 'rgba(122, 167, 212, 0.0)' : 'rgba(61, 107, 153, 0.0)' },
          ]),
        },
      },
    ],
  }
}

function refreshChart() {
  if (!chart) return
  const series = props.series || dashboardStore.timeSeriesData
  chartData.value = {
    timestamps: (series.calls || []).map((p) => p.time || ''),
    apiCalls: (series.calls || []).map((p) => p.value ?? p.count ?? 0),
    tokens: (series.tokens || []).map((p) => p.value ?? p.count ?? 0),
  }
  chart.setOption(buildOption(), { notMerge: true })
}

function initChart() {
  if (!chartContainer.value) return
  chart = echarts.init(chartContainer.value)
  refreshChart()
}

function handleResize() {
  chart?.resize()
}

// 当父组件传入自定义 series 时，仅追踪 props.series，避免 store 轮询触发无效重绘。
watch(
  () =>
    props.series
      ? [props.series]
      : [dashboardStore.timeSeriesData.calls, dashboardStore.timeSeriesData.tokens],
  () => {
    nextTick(refreshChart)
  }
)

watch(isDark, () => {
  nextTick(refreshChart)
})

onMounted(() => {
  initChart()
  if (typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(handleResize)
    resizeObserver.observe(chartContainer.value)
  }
  window.addEventListener('resize', handleResize)
})

onUnmounted(() => {
  window.removeEventListener('resize', handleResize)
  resizeObserver?.disconnect()
  if (chart) {
    chart.dispose()
    chart = null
  }
})
</script>

<template>
  <div class="chart-wrap">
    <p v-if="caption" class="chart-caption">{{ caption }}</p>
    <div
      ref="chartContainer"
      class="chart"
      :style="{ height }"
      role="img"
      aria-label="最近30分钟请求次数和Token趋势"
    />
  </div>
</template>

<style scoped>
.chart-wrap {
  padding: 12px 18px 14px;
}

.chart-caption {
  font-size: var(--fs-xs);
  color: var(--text-subtle);
  margin-bottom: 4px;
}

.chart {
  width: 100%;
}

@media (max-width: 768px) {
  .chart-wrap {
    padding: 10px 12px 12px;
  }
}
</style>

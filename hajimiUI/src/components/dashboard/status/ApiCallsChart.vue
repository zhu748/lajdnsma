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

function formatCompactAxis(val) {
  if (val >= 1e6) return `${(val / 1e6).toFixed(val % 1e6 === 0 ? 0 : 1)}M`
  if (val >= 1e3) return `${(val / 1e3).toFixed(val % 1e3 === 0 ? 0 : 1)}k`
  return String(val)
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
    grid: { left: 12, right: 12, top: 28, bottom: 34, containLabel: true },
    tooltip: {
      trigger: 'axis',
      backgroundColor: tooltipBg,
      borderColor: tooltipBorder,
      borderWidth: 1,
      padding: [10, 14],
      extraCssText: 'border-radius: 10px; box-shadow: 0 10px 26px -8px rgba(28, 22, 16, 0.18);',
      textStyle: { color: tooltipText, fontSize: 12 },
      axisPointer: {
        type: 'line',
        lineStyle: { color: primary, width: 1, type: 'dashed', opacity: 0.65 },
      },
      formatter(params) {
        if (!Array.isArray(params) || !params.length) return ''
        const title = params[0].axisValueLabel || ''
        const rows = params
          .map((item) => {
            const val = Number(item.value || 0).toLocaleString('zh-CN')
            return `<div style="display:flex;align-items:center;justify-content:space-between;gap:16px;margin-top:4px;">
              <span style="display:inline-flex;align-items:center;gap:6px;color:${textColor};">
                <span style="width:7px;height:7px;border-radius:50%;background:${item.color};display:inline-block;"></span>
                ${item.seriesName}
              </span>
              <strong style="font-family:var(--font-mono);font-variant-numeric:tabular-nums;color:${tooltipText};">${val}</strong>
            </div>`
          })
          .join('')
        return `<div style="font-size:11px;font-weight:600;color:${textColor};margin-bottom:4px;font-family:var(--font-mono);">${title}</div>${rows}`
      },
    },
    legend: {
      data: ['调用次数', '令牌数'],
      itemGap: 22,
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
      axisLabel: { color: textColor, fontSize: 11, margin: 11 },
      axisLine: { lineStyle: { color: gridColor } },
      axisTick: { show: false },
      splitLine: { show: false },
    },
    yAxis: [
      {
        type: 'value',
        name: '次/分',
        nameTextStyle: { color: textColor, fontSize: 10, padding: [0, 0, 0, -6] },
        axisLabel: { color: textColor, fontSize: 11, formatter: formatCompactAxis },
        axisLine: { show: false },
        axisTick: { show: false },
        splitLine: { lineStyle: { color: gridColor, type: 'dashed' } },
      },
      {
        type: 'value',
        name: 'Token',
        nameTextStyle: { color: textColor, fontSize: 10, padding: [0, -6, 0, 0] },
        axisLabel: { color: textColor, fontSize: 11, formatter: formatCompactAxis },
        axisLine: { show: false },
        axisTick: { show: false },
        splitLine: { show: false },
      },
    ],
    series: [
      {
        name: '调用次数',
        type: 'line',
        smooth: 0.32,
        symbol: 'circle',
        showSymbol: false,
        symbolSize: 7,
        data: chartData.value.apiCalls,
        lineStyle: { width: 2.2, color: primary },
        areaStyle: {
          color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
            { offset: 0, color: dark ? 'rgba(224, 125, 92, 0.24)' : 'rgba(185, 83, 53, 0.15)' },
            { offset: 0.85, color: dark ? 'rgba(224, 125, 92, 0.02)' : 'rgba(185, 83, 53, 0.01)' },
            { offset: 1, color: dark ? 'rgba(224, 125, 92, 0.0)' : 'rgba(185, 83, 53, 0.0)' },
          ]),
        },
      },
      {
        name: '令牌数',
        type: 'line',
        yAxisIndex: 1,
        smooth: 0.32,
        symbol: 'circle',
        showSymbol: false,
        symbolSize: 6,
        data: chartData.value.tokens,
        lineStyle: { width: 1.8, color: secondary },
        areaStyle: {
          color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
            { offset: 0, color: dark ? 'rgba(122, 167, 212, 0.15)' : 'rgba(61, 107, 153, 0.10)' },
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

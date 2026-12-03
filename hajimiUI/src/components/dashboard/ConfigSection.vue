<script setup>
import { useDashboardStore } from '../../stores/dashboard'
import { ref, computed } from 'vue'
import BasicConfig from './config/BasicConfig.vue'
import FeaturesConfig from './config/FeaturesConfig.vue'
import DeploymentInfo from './config/DeploymentInfo.vue'
import VertexConfig from './config/VertexConfig.vue'
import AppIcon from '../ui/AppIcon.vue'
import { useConfigSaveGuard } from '../../composables/configSaveGuard'

const props = defineProps({
  defaultExpanded: { type: Boolean, default: false },
})

const dashboardStore = useDashboardStore()
const beginSave = useConfigSaveGuard(dashboardStore)
const isExpanded = ref(props.defaultExpanded)
const activeTab = ref('basic')
const basicConfigRef = ref(null)
const featuresConfigRef = ref(null)
const sharedPassword = ref('')
const overallError = ref('')
const overallSuccess = ref('')
const isOverallSaving = ref(false)
const draftVersion = ref(0)

const settingTabs = [
  { id: 'basic', label: '基础与限流', icon: 'sliders' },
  { id: 'generation', label: '思考与生成', icon: 'sparkles' },
  { id: 'resilience', label: '重试与并发', icon: 'repeat' },
  { id: 'mapping', label: '模型映射', icon: 'layers' },
]

const dirty = computed(() => Boolean(basicConfigRef.value?.isDirty || featuresConfigRef.value?.isDirty))

function discardDraft() {
  draftVersion.value += 1
  overallError.value = ''
  overallSuccess.value = ''
  sharedPassword.value = ''
}

const enableVertex = computed(() => dashboardStore.status.enableVertex)

function toggleExpand() {
  isExpanded.value = !isExpanded.value
  if (isExpanded.value && !sharedPassword.value) {
    sharedPassword.value = dashboardStore.sessionPassword || ''
  }
}

async function handleSaveAll(group = 'all') {
  if (isOverallSaving.value) return
  if (!sharedPassword.value && !dashboardStore.isUnlocked) {
    overallError.value = '请输入管理密码'
    overallSuccess.value = ''
    return
  }
  isOverallSaving.value = true
  overallError.value = ''
  overallSuccess.value = ''
  const errors = []
  const successes = []
  const assertCurrent = beginSave()
  const submittedPassword = sharedPassword.value
  try {
    if (group !== 'features') basicConfigRef.value?.validateDraft()
    if (group !== 'basic') featuresConfigRef.value?.validateDraft()
    if (group !== 'features' && basicConfigRef.value?.saveComponentConfigs) {
      const r = await basicConfigRef.value.saveComponentConfigs(submittedPassword)
      if (r.success) successes.push(r.message)
      else errors.push(r.message)
    }
    assertCurrent()
    if (group !== 'basic' && featuresConfigRef.value?.saveComponentConfigs) {
      const r = await featuresConfigRef.value.saveComponentConfigs(submittedPassword)
      if (r.success) successes.push(r.message)
      else errors.push(r.message)
    }
    if (errors.length) overallError.value = errors.join('；')
    if (successes.length && !errors.length) {
      overallSuccess.value = '已保存：' + successes.join('；')
      dashboardStore.notify('配置已保存')
    } else if (successes.length && errors.length) {
      overallSuccess.value = '部分保存成功：' + successes.join('；')
    }
    await dashboardStore.fetchDashboardData()
  } catch (e) {
    overallError.value = e.message || '保存失败'
  } finally {
    isOverallSaving.value = false
    sharedPassword.value = ''
  }
}
</script>

<template>
  <section class="section">
    <div v-if="!defaultExpanded" class="section__header">
      <div>
        <h2 class="section__title">
          服务配置
          <span v-if="dirty" class="pill pill--warning">有未保存修改</span>
        </h2>
        <p class="section-description">调整限流、轮换策略、思考强度、并发重试与协议模型映射。</p>
      </div>
      <button
        v-if="!enableVertex"
        type="button"
        class="btn btn--secondary btn--sm"
        :disabled="isOverallSaving"
        @click="toggleExpand"
      >
        {{ isExpanded ? '收起' : '编辑' }}
      </button>
    </div>

    <!-- Vertex 模式 -->
    <template v-if="enableVertex">
      <VertexConfig />
      <DeploymentInfo />
    </template>

    <!-- AI Studio 模式 -->
    <template v-else>
      <!-- 折叠概览态（仅用于独立嵌入场景） -->
      <div v-if="!isExpanded" class="card">
        <div class="card__body">
          <div class="grid grid--3">
            <div class="kpi-mini">
              <div class="kpi-mini__label">RPM 限制</div>
              <div class="kpi-mini__value mono tabular">{{ dashboardStore.config.maxRequestsPerMinute }}</div>
            </div>
            <div class="kpi-mini">
              <div class="kpi-mini__label">单请求初始上游并发</div>
              <div class="kpi-mini__value mono tabular">{{ dashboardStore.config.concurrentRequests }}</div>
            </div>
            <div class="kpi-mini">
              <div class="kpi-mini__label">服务器时间</div>
              <div class="kpi-mini__value mono tabular" style="font-size:var(--fs-sm);">
                {{ dashboardStore.config.currentTime || '—' }}
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- 分组标签式配置编辑器 -->
      <div v-show="isExpanded" :key="draftVersion" class="card config-card">
        <div class="config-tabs-bar">
          <div class="segmented" role="tablist" aria-label="配置分类">
            <button
              v-for="tab in settingTabs"
              :key="tab.id"
              type="button"
              role="tab"
              class="segmented__item"
              :class="{ 'segmented__item--active': activeTab === tab.id }"
              :aria-selected="activeTab === tab.id"
              @click="activeTab = tab.id"
            >
              <AppIcon :name="tab.icon" :size="13" />
              <span>{{ tab.label }}</span>
            </button>
          </div>
          <div class="row" style="gap:8px;">
            <span v-if="dirty" class="pill pill--warning">有未保存修改</span>
            <span v-if="dashboardStore.config.currentTime" class="text-subtle mono" style="font-size:11px;">
              {{ dashboardStore.config.currentTime }}
            </span>
          </div>
        </div>

        <div class="card__body config-body">
          <div v-show="activeTab === 'basic'">
            <BasicConfig ref="basicConfigRef" />
          </div>
          <div v-show="activeTab !== 'basic'">
            <FeaturesConfig ref="featuresConfigRef" :active-group="activeTab === 'basic' ? 'generation' : activeTab" />
          </div>

          <div v-if="overallError" role="alert" class="banner banner--danger mt-4">{{ overallError }}</div>
          <div v-if="overallSuccess" role="status" class="banner banner--success mt-4">{{ overallSuccess }}</div>
        </div>

        <div class="card__footer save-row">
          <div class="save-row__pw">
            <label class="field__label" for="config-password">管理密码</label>
            <input
              id="config-password"
              v-model="sharedPassword"
              type="password"
              class="input"
              autocomplete="current-password"
              :placeholder="dashboardStore.isUnlocked ? '已登录会话，可留空直接保存' : '保存时必填'"
            >
          </div>
          <div class="row save-row__btns">
            <button
              type="button"
              class="btn btn--secondary btn--sm"
              :disabled="isOverallSaving || !dirty"
              @click="discardDraft"
            >
              取消修改
            </button>
            <button
              type="button"
              class="btn btn--primary btn--sm"
              :disabled="isOverallSaving"
              @click="handleSaveAll('all')"
            >
              {{ isOverallSaving ? '保存中…' : '全部保存' }}
            </button>
          </div>
        </div>
      </div>

      <DeploymentInfo />
    </template>
  </section>
</template>

<style scoped>
.kpi-mini {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.kpi-mini__label {
  font-size: var(--fs-xs);
  color: var(--text-muted);
  font-weight: var(--fw-medium);
}

.kpi-mini__value {
  font-size: var(--fs-lg);
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
}

.config-tabs-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 13px 20px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg);
}

.config-body {
  padding: 22px 24px;
}

.save-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px 16px;
}

.save-row__pw {
  display: flex;
  align-items: center;
  gap: 10px;
  flex: 1 1 260px;
  max-width: 360px;
}

.save-row__pw .field__label {
  white-space: nowrap;
}

.save-row__pw .input {
  background: var(--bg-elevated);
}

.save-row__btns {
  gap: 8px;
}

@media (max-width: 640px) {
  .config-tabs-bar {
    padding: 12px 14px;
  }
  .config-tabs-bar .segmented {
    width: 100%;
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 4px;
  }
  .config-tabs-bar .segmented__item {
    justify-content: center;
    padding: 0 8px;
  }
  .config-body {
    padding: 16px;
  }
  .save-row {
    flex-direction: column;
    align-items: stretch;
    gap: 12px;
  }
  .save-row__pw {
    flex: 0 0 auto;
    max-width: none;
    flex-direction: column;
    align-items: stretch;
    gap: 6px;
  }
  .save-row__btns {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 8px;
  }
  .save-row__btns .btn {
    width: 100%;
  }
}
</style>

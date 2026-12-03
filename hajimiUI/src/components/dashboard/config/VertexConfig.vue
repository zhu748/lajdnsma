<script setup>
import { reactive, ref, watch } from 'vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { createConfigDraft } from '@/composables/configDraft'
import { useConfigSaveGuard } from '@/composables/configSaveGuard'

const dashboardStore = useDashboardStore()
const beginSave = useConfigSaveGuard(dashboardStore)

const localConfig = reactive({
  fakeStreaming: false,
  enableVertexExpress: false,
  vertexExpressApiKey: '',
  googleCredentialsJson: '',
})
const secretKeys = ['vertexExpressApiKey', 'googleCredentialsJson']
const syncDraft = createConfigDraft(localConfig)

watch(
  () => [
    dashboardStore.isConfigLoaded,
    dashboardStore.config.fakeStreaming,
    dashboardStore.config.enableVertexExpress,
  ],
  ([loaded, fakeStreaming, enableVertexExpress]) => {
    if (loaded) syncDraft({ fakeStreaming, enableVertexExpress })
  },
  { immediate: true }
)

const password = ref('')
const errorMsg = ref('')
const successMsg = ref('')
const isSaving = ref(false)

async function saveAll() {
  if (isSaving.value) return
  if (!dashboardStore.isConfigLoaded) {
    errorMsg.value = '配置尚未加载，请稍后重试'
    return
  }
  if (!password.value && !dashboardStore.isUnlocked) {
    errorMsg.value = '请输入管理密码'
    return
  }
  const submitted = { ...localConfig }
  const submittedPassword = password.value
  const assertCurrent = beginSave()
  isSaving.value = true
  errorMsg.value = ''
  successMsg.value = ''
  try {
    for (const key of [...secretKeys, 'fakeStreaming', 'enableVertexExpress']) {
      const secret = secretKeys.includes(key)
      if (secret ? !submitted[key].trim() : submitted[key] === dashboardStore.config[key]) continue
      assertCurrent()
      await dashboardStore.updateConfig(key, submitted[key], submittedPassword)
      assertCurrent()
      if (!secret) syncDraft.acknowledge(key, submitted[key])
      dashboardStore.config[key] = secret ? true : submitted[key]
      if (secret && localConfig[key] === submitted[key]) localConfig[key] = ''
    }
    await dashboardStore.fetchDashboardData()
    assertCurrent()
    successMsg.value = '本次提交已保存；保存期间的新修改仍保留在表单中'
    dashboardStore.notify('Vertex 配置已保存')
    if (password.value === submittedPassword) password.value = ''
  } catch (e) {
    errorMsg.value = e.message || '保存失败'
  } finally {
    isSaving.value = false
  }
}

defineExpose({ saveAll })
</script>

<template>
  <div class="card">
    <div class="card__header">
      <div>
        <div class="card__title">Vertex AI 配置</div>
        <div class="card__subtitle">配置 Vertex Express API 密钥或 Google Cloud 服务账号 JSON 凭据。</div>
      </div>
    </div>

    <div class="card__body vertex-body">
      <div class="toggle-list">
        <ToggleRow
          v-model="localConfig.fakeStreaming"
          title="伪流式"
          description="将非流式响应分块以 SSE 回放给客户端。"
          aria-label="伪流式"
        />
        <ToggleRow
          v-model="localConfig.enableVertexExpress"
          title="Vertex Express 模式"
          description="使用 Vertex Express API 密钥直接鉴权。"
          aria-label="Vertex Express"
        />
      </div>

      <div class="field">
        <label class="field__label" for="vertex-key">Vertex Express API 密钥</label>
        <input
          id="vertex-key"
          v-model="localConfig.vertexExpressApiKey"
          type="password"
          class="input"
          :placeholder="dashboardStore.config.vertexExpressApiKey ? '已配置，留空保留现有密钥' : '粘贴 Vertex Express API 密钥'"
          autocomplete="off"
        >
      </div>

      <div class="field">
        <label class="field__label" for="vertex-credentials">Google 凭证 JSON</label>
        <textarea
          id="vertex-credentials"
          v-model="localConfig.googleCredentialsJson"
          class="textarea"
          rows="6"
          :placeholder="dashboardStore.config.googleCredentialsJson ? '已配置，留空保留现有凭证' : '粘贴服务账号 JSON 凭证'"
        />
        <div class="field__hint">支持一个或多个 JSON 凭证对象。留空保留已有凭证，保存成功后自动清空输入框。</div>
      </div>

      <div v-if="errorMsg" role="alert" class="banner banner--danger">{{ errorMsg }}</div>
      <div v-if="successMsg" role="status" class="banner banner--success">{{ successMsg }}</div>
    </div>

    <div class="card__footer save-row">
      <div class="save-row__pw">
        <label class="field__label" for="vertex-password">管理密码</label>
        <input
          id="vertex-password"
          v-model="password"
          type="password"
          class="input"
          autocomplete="current-password"
          :placeholder="dashboardStore.isUnlocked ? '已登录当前会话，可留空直接保存' : '保存时必填'"
        >
      </div>
      <button type="button" class="btn btn--primary btn--sm" :disabled="isSaving" @click="saveAll">
        {{ isSaving ? '保存中…' : '保存' }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.vertex-body {
  display: flex;
  flex-direction: column;
  gap: 18px;
}
</style>

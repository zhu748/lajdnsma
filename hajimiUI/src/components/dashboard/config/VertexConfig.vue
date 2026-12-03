<script setup>
import { useDashboardStore } from '../../../stores/dashboard'
import { createConfigDraft } from '../../../composables/configDraft'
import { useConfigSaveGuard } from '../../../composables/configSaveGuard'
import { ref, reactive, watch } from 'vue'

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
        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">伪流式</div>
            <div class="toggle-row__desc">将非流式响应分块以 SSE 回放给客户端。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.fakeStreaming }"
            role="switch"
            :aria-checked="localConfig.fakeStreaming"
            aria-label="伪流式"
            @click="localConfig.fakeStreaming = !localConfig.fakeStreaming"
          >
            <span class="toggle__thumb" />
          </button>
        </div>

        <div class="toggle-row">
          <div>
            <div class="toggle-row__title">Vertex Express 模式</div>
            <div class="toggle-row__desc">使用 Vertex Express API 密钥直接鉴权。</div>
          </div>
          <button
            type="button"
            class="toggle"
            :class="{ 'toggle--on': localConfig.enableVertexExpress }"
            role="switch"
            :aria-checked="localConfig.enableVertexExpress"
            aria-label="Vertex Express"
            @click="localConfig.enableVertexExpress = !localConfig.enableVertexExpress"
          >
            <span class="toggle__thumb" />
          </button>
        </div>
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

.toggle-list {
  border: 1px solid var(--border);
  border-radius: var(--r-lg);
  background: var(--bg);
  overflow: hidden;
}

.toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 13px 16px;
  border-bottom: 1px solid var(--border-subtle);
}

.toggle-row:last-child {
  border-bottom: none;
}

.toggle-row__title {
  font-size: var(--fs-base);
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.toggle-row__desc {
  margin-top: 2px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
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

@media (max-width: 640px) {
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
}
</style>

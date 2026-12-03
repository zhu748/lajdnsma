<script setup>
import { ref } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import BrandLockup from '@/components/layout/BrandLockup.vue'
import loginArtUrl from '@/assets/login-art.webp'
import { useDashboardStore } from '@/stores/dashboard'

defineProps({
  restoringSession: { type: Boolean, default: false },
})

const dashboardStore = useDashboardStore()

const pw = ref('')
const showPw = ref(false)
const rememberBrowser = ref(true)
const pwError = ref('')
const pwLoading = ref(false)

async function unlock() {
  if (!pw.value) {
    pwError.value = '请输入密码'
    return
  }
  pwLoading.value = true
  pwError.value = ''
  try {
    await dashboardStore.login(pw.value, { remember: rememberBrowser.value })
    pw.value = ''
    showPw.value = false
  } catch (e) {
    pwError.value = e.message || '密码验证失败'
  } finally {
    pwLoading.value = false
  }
}
</script>

<template>
  <div class="lock-shell">
    <div class="lock-atmosphere" aria-hidden="true" />

    <header class="lock-topbar">
      <BrandLockup />
      <button
        type="button"
        class="btn btn--secondary btn--sm"
        :aria-label="dashboardStore.isDarkMode ? '切换浅色模式' : '切换深色模式'"
        :title="dashboardStore.isDarkMode ? '切换浅色模式' : '切换深色模式'"
        @click="dashboardStore.toggleDarkMode()"
      >
        <AppIcon :name="dashboardStore.isDarkMode ? 'sun' : 'moon'" :size="14" />
        <span class="hidden-sm">{{ dashboardStore.isDarkMode ? '暖白纸感' : '暖炭夜色' }}</span>
      </button>
    </header>

    <main class="lock-stage">
      <div class="lock-folio">
        <section class="lock-showcase" aria-hidden="true">
          <img :src="loginArtUrl" alt="" class="lock-showcase__img">
          <div class="lock-showcase__veil" />

          <div class="lock-showcase__top">
            <span class="showcase-tag mono">HAJIMI GATEWAY · STUDIO</span>
          </div>

          <div class="lock-showcase__caption">
            <p class="showcase-eyebrow mono">UNIFIED AI ROUTER</p>
            <h2 class="showcase-heading">多协议统一路由工作台</h2>
            <p class="showcase-desc">
              一套清晰优雅的暖纸工作空间，实时掌控上游流式链路、密钥配额与多端模型映射。
            </p>
            <div class="showcase-protocols">
              <span>OpenAI Chat</span>
              <span>Responses</span>
              <span>Claude</span>
              <span>Gemini</span>
            </div>
          </div>
        </section>

        <section class="lock-pane">
          <div class="lock-pane__accent-line" aria-hidden="true" />

          <div class="lock-pane__head">
            <div class="lock-crest">
              <AppIcon name="lock" :size="19" />
            </div>
            <p class="lock-eyebrow mono">CONTROL ROOM ACCESS</p>
            <h1 class="lock-title">欢迎回到控制台</h1>
            <p class="lock-subtitle">
              {{ restoringSession ? '正在恢复此浏览器的登录状态…' : '输入管理密码以解锁服务监控、日志追踪与全局配置。' }}
            </p>
          </div>

          <form class="lock-form" @submit.prevent="unlock">
            <div class="field">
              <label class="field__label" for="lock-pw">管理密码</label>
              <div class="pw-box">
                <AppIcon name="keys" :size="15" class="pw-box__prefix" />
                <input
                  id="lock-pw"
                  v-model="pw"
                  :type="showPw ? 'text' : 'password'"
                  class="input pw-box__input"
                  placeholder="请输入管理密码"
                  autofocus
                  autocomplete="current-password"
                  :disabled="restoringSession"
                >
                <button
                  type="button"
                  class="pw-box__toggle"
                  :aria-label="showPw ? '隐藏密码' : '显示密码'"
                  :title="showPw ? '隐藏密码' : '显示密码'"
                  tabindex="-1"
                  @click="showPw = !showPw"
                >
                  <AppIcon :name="showPw ? 'eye-off' : 'eye'" :size="15" />
                </button>
              </div>
              <div v-if="pwError" role="alert" class="field__hint text-danger">
                {{ pwError }}
              </div>
            </div>

            <label class="remember-card" for="remember-browser">
              <input
                id="remember-browser"
                v-model="rememberBrowser"
                type="checkbox"
                :disabled="pwLoading || restoringSession"
              >
              <div class="remember-card__text">
                <strong>在此浏览器保持登录</strong>
                <span>关闭浏览器后自动恢复会话，无需反复输入密码</span>
              </div>
            </label>

            <button
              type="submit"
              class="btn btn--primary btn--lg lock-submit"
              :disabled="pwLoading || restoringSession"
            >
              <span>{{ restoringSession ? '恢复会话中…' : pwLoading ? '验证中…' : '解锁进入工作台' }}</span>
              <AppIcon v-if="!pwLoading && !restoringSession" name="arrow-right" :size="15" />
            </button>
          </form>

          <div class="lock-colophon">
            <AppIcon name="shield" :size="13" />
            <span>HttpOnly 签名会话保护 · 本地绝不存储明文密码</span>
          </div>
        </section>
      </div>
    </main>
  </div>
</template>

<style scoped>
.lock-shell {
  position: relative;
  min-height: 100vh;
  min-height: 100dvh;
  display: flex;
  flex-direction: column;
  background: var(--bg);
  overflow-x: hidden;
}

.lock-atmosphere {
  position: fixed;
  inset: 0;
  pointer-events: none;
  z-index: 0;
  background:
    radial-gradient(ellipse 65% 55% at 12% 8%, color-mix(in srgb, var(--accent) 10%, transparent), transparent 65%),
    radial-gradient(ellipse 55% 50% at 88% 92%, color-mix(in srgb, var(--warning) 9%, transparent), transparent 62%);
}

.lock-topbar {
  position: relative;
  z-index: 2;
  height: 60px;
  padding: 0 28px;
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.lock-stage {
  position: relative;
  z-index: 2;
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px 24px 44px;
}

.lock-folio {
  width: 100%;
  max-width: 920px;
  min-height: 556px;
  display: grid;
  grid-template-columns: 1.08fr 1fr;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: 22px;
  box-shadow: var(--shadow-xl);
  overflow: hidden;
  animation: view-enter 320ms var(--ease-out);
}

.lock-showcase {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  padding: 24px;
  background: var(--bg-subtle);
  border-right: 1px solid var(--border-subtle);
  overflow: hidden;
}

.lock-showcase__img {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  object-position: center 42%;
  filter: var(--showcase-img-filter);
  transition: filter var(--dur-base) var(--ease-out), transform 600ms var(--ease-out);
}

.lock-showcase__veil {
  position: absolute;
  inset: 0;
  background: var(--showcase-veil);
  pointer-events: none;
}

.lock-showcase__top {
  position: relative;
  z-index: 2;
  display: flex;
}

.showcase-tag {
  display: inline-flex;
  align-items: center;
  padding: 5px 11px;
  border-radius: var(--r-full);
  background: var(--showcase-tag-bg);
  backdrop-filter: blur(10px);
  border: 1px solid var(--showcase-tag-border);
  color: var(--showcase-tag-text);
  font-size: 10px;
  font-weight: var(--fw-semibold);
  letter-spacing: 0.12em;
}

.lock-showcase__caption {
  position: relative;
  z-index: 2;
  padding: 20px 22px;
  border-radius: 16px;
  background: var(--showcase-caption-bg);
  backdrop-filter: blur(16px);
  border: 1px solid var(--showcase-caption-border);
  box-shadow: 0 12px 28px -8px rgba(38, 28, 19, 0.22);
}

.showcase-eyebrow {
  font-size: 10px;
  letter-spacing: 0.16em;
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
}

.showcase-heading {
  margin-top: 6px;
  font-family: var(--font-serif);
  font-size: 22px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.015em;
  line-height: 1.3;
}

.showcase-desc {
  margin-top: 6px;
  font-size: var(--fs-xs);
  line-height: 1.6;
  color: var(--text-muted);
}

.showcase-protocols {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 14px;
}

.showcase-protocols span {
  padding: 3px 9px;
  border-radius: var(--r-full);
  background: color-mix(in srgb, var(--bg-elevated) 85%, transparent);
  border: 1px solid var(--border);
  font-family: var(--font-mono);
  font-size: 10px;
  color: var(--text);
}

.lock-pane {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: center;
  padding: 46px 44px 38px;
  background: linear-gradient(
    180deg,
    var(--bg-elevated) 0%,
    color-mix(in srgb, var(--bg-subtle) 35%, var(--bg-elevated)) 100%
  );
}

.lock-pane__accent-line {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  height: 3px;
  background: linear-gradient(
    90deg,
    var(--accent) 0%,
    color-mix(in srgb, var(--accent) 25%, transparent) 100%
  );
}

.lock-pane__head {
  margin-bottom: 26px;
}

.lock-crest {
  width: 44px;
  height: 44px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 12px;
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
  color: var(--accent-strong);
  box-shadow: var(--shadow-xs);
  margin-bottom: 18px;
}

.lock-eyebrow {
  font-size: 10px;
  letter-spacing: 0.16em;
  color: var(--accent-strong);
  font-weight: var(--fw-semibold);
}

.lock-title {
  margin-top: 6px;
  font-family: var(--font-serif);
  font-size: 27px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.02em;
  line-height: 1.25;
}

.lock-subtitle {
  margin-top: 8px;
  font-size: var(--fs-sm);
  color: var(--text-muted);
  line-height: 1.6;
}

.lock-form {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.pw-box {
  position: relative;
  display: flex;
  align-items: center;
}

.pw-box__prefix {
  position: absolute;
  left: 12px;
  color: var(--text-subtle);
  pointer-events: none;
}

.pw-box__input {
  height: 42px;
  padding-left: 36px;
  padding-right: 38px;
  background: var(--bg-elevated);
}

.pw-box__toggle {
  position: absolute;
  right: 6px;
  width: 30px;
  height: 30px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: var(--r-md);
  color: var(--text-muted);
  transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
}

.pw-box__toggle:hover {
  background: var(--bg-subtle);
  color: var(--text-strong);
}

.remember-card {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 11px 13px;
  border-radius: var(--r-lg);
  background: var(--bg);
  border: 1px solid var(--border-subtle);
  cursor: pointer;
  user-select: none;
  transition: border-color var(--dur-fast) var(--ease-out), background var(--dur-fast) var(--ease-out);
}

.remember-card:hover {
  border-color: var(--border);
  background: var(--bg-subtle);
}

.remember-card input[type='checkbox'] {
  margin-top: 2px;
  width: 15px;
  height: 15px;
  accent-color: var(--accent);
  cursor: pointer;
  flex-shrink: 0;
}

.remember-card__text {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.remember-card__text strong {
  font-size: var(--fs-xs);
  font-weight: var(--fw-medium);
  color: var(--text-strong);
}

.remember-card__text span {
  font-size: 11px;
  color: var(--text-muted);
  line-height: 1.4;
}

.lock-submit {
  width: 100%;
  margin-top: 4px;
  font-weight: var(--fw-semibold);
}

.lock-colophon {
  margin-top: 26px;
  padding-top: 16px;
  border-top: 1px solid var(--border-subtle);
  display: flex;
  align-items: center;
  gap: 7px;
  font-size: 11px;
  color: var(--text-subtle);
}

@media (max-width: 840px) {
  .lock-folio {
    max-width: 460px;
    min-height: auto;
    grid-template-columns: 1fr;
  }

  .lock-showcase {
    min-height: 185px;
    padding: 16px;
  }

  .showcase-desc,
  .showcase-protocols {
    display: none;
  }

  .lock-showcase__caption {
    padding: 13px 15px;
  }

  .showcase-heading {
    font-size: 17px;
  }

  .lock-pane {
    padding: 28px 24px 26px;
  }

  .lock-title {
    font-size: 23px;
  }
}

@media (max-width: 640px) {
  .lock-topbar {
    padding: 0 16px;
  }

  .lock-stage {
    padding: 10px 16px 32px;
  }
}
</style>

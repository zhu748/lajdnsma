<script setup>
import { computed, ref } from 'vue'
import AppIcon from '@/components/ui/AppIcon.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useClipboard } from '@/composables/useClipboard'

defineProps({
  hideHeader: { type: Boolean, default: false },
})

const store = useDashboardStore()
const feedback = ref('')
const { copiedKey, copy: copyToClipboard } = useClipboard({ duration: 1800 })

const backend = computed(() => (store.config.enableVertex ? 'Vertex AI' : 'AI Studio'))

const protocols = [
  {
    name: 'OpenAI Chat',
    path: '/v1/chat/completions',
    base: '/v1',
    label: '标准对话、流式输出与工具调用',
    symbol: '01',
    clients: 'OpenAI SDK · SillyTavern · Cherry Studio · Cursor',
  },
  {
    name: 'Responses',
    path: '/v1/responses',
    base: '/v1',
    label: 'OpenAI 新一代响应接口与函数工具',
    symbol: '02',
    clients: 'Codex CLI · OpenAI Responses SDK',
  },
  {
    name: 'Claude Messages',
    path: '/v1/messages',
    base: '/v1',
    label: 'Anthropic 消息协议与多模态内容块',
    symbol: '03',
    clients: 'Claude Code · Anthropic SDK',
  },
  {
    name: 'Gemini 原生',
    path: '/v1beta/models/{model}:generateContent',
    base: '/v1beta',
    label: '原生 Gemini 生成与流式生成接口',
    symbol: '04',
    clients: 'Google GenAI SDK · 原生客户端',
    native: true,
  },
]

async function copy(protocol, base = false) {
  const key = `${protocol.symbol}:${base ? 'base' : 'full'}`
  const url = `${window.location.origin}${base ? (protocol.native ? '/v1beta' : '/v1') : protocol.path}`
  const ok = await copyToClipboard(url, { key, successMessage: '', errorMessage: '' })
  if (ok) {
    feedback.value = `${protocol.name} ${base ? 'Base URL' : '接口地址'}已复制`
    store.notify(feedback.value)
  } else {
    feedback.value = '复制失败，请选择下方地址手动复制'
  }
}
</script>

<template>
  <section class="section" aria-label="协议接入入口">
    <div v-if="!hideHeader" class="section__header">
      <div>
        <h2 id="protocol-title" class="section__title">协议接入入口</h2>
        <p class="section-description">
          为客户端选择对应协议地址，鉴权密钥使用网关配置的访问密码。
        </p>
      </div>
      <span class="pill">4 个协议入口</span>
    </div>

    <div class="protocol-grid">
      <article v-for="protocol in protocols" :key="protocol.path" class="card protocol-card">
        <span class="protocol-watermark" aria-hidden="true">{{ protocol.symbol }}</span>

        <div class="protocol-card__top">
          <span class="protocol-number mono">{{ protocol.symbol }}</span>
          <span class="pill protocol-backend">{{ protocol.native ? 'AI Studio' : backend }}</span>
        </div>

        <h3 class="protocol-card__name">{{ protocol.name }}</h3>
        <p class="protocol-card__desc">{{ protocol.label }}</p>

        <div class="protocol-code-strip">
          <span class="protocol-code-strip__method mono">POST</span>
          <code class="mono">{{ protocol.path }}</code>
        </div>

        <div class="protocol-card__clients">适用客户端：{{ protocol.clients }}</div>

        <div class="protocol-card__actions">
          <button
            type="button"
            class="btn btn--secondary btn--xs"
            :aria-label="`复制 ${protocol.name} 接口地址`"
            @click="copy(protocol)"
          >
            <AppIcon :name="copiedKey === `${protocol.symbol}:full` ? 'check' : 'copy'" :size="12" />
            <span>{{ copiedKey === `${protocol.symbol}:full` ? '已复制接口' : '复制接口地址' }}</span>
          </button>
          <button
            type="button"
            class="btn btn--ghost btn--xs"
            :aria-label="`复制 ${protocol.name} Base URL`"
            @click="copy(protocol, true)"
          >
            <AppIcon :name="copiedKey === `${protocol.symbol}:base` ? 'check' : 'connect'" :size="12" />
            <span>{{ copiedKey === `${protocol.symbol}:base` ? '已复制 Base' : '复制 Base URL' }}</span>
          </button>
        </div>
      </article>
    </div>

    <div v-if="feedback" class="banner banner--info" role="status">
      <span>{{ feedback }}</span>
    </div>

    <div class="protocol-callout">
      <AppIcon name="info" :size="15" />
      <p>
        客户端要求填写 Base URL 时请使用基础地址（<code>/v1</code> 或 <code>/v1beta</code>）；Gemini 完整接口中的
        <code>{model}</code> 需替换为实际模型名。Responses 协议需传完整会话历史；Gemini 原生入口始终直连 AI Studio。
      </p>
    </div>
  </section>
</template>

<style scoped>
.protocol-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
}

.protocol-card {
  position: relative;
  padding: 22px 24px 20px;
  display: flex;
  flex-direction: column;
  transition: border-color var(--dur-fast) var(--ease-out),
    box-shadow var(--dur-base) var(--ease-out),
    transform var(--dur-base) var(--ease-out);
}

.protocol-card:hover {
  border-color: var(--border-strong);
  box-shadow: var(--surface-highlight), var(--shadow-md);
  transform: translateY(-1px);
}

.protocol-watermark {
  position: absolute;
  right: 20px;
  bottom: 54px;
  font-family: var(--font-serif);
  font-size: 62px;
  font-weight: var(--fw-semibold);
  line-height: 1;
  color: var(--accent);
  opacity: 0.055;
  pointer-events: none;
  user-select: none;
  transition: opacity var(--dur-base) var(--ease-out), transform var(--dur-base) var(--ease-out);
}

.protocol-card:hover .protocol-watermark {
  opacity: 0.09;
  transform: translateY(-2px);
}

.protocol-card__top {
  position: relative;
  z-index: 1;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.protocol-number {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 22px;
  border-radius: 6px;
  background: var(--accent-subtle);
  border: 1px solid var(--accent-border);
  font-size: 11px;
  font-weight: var(--fw-semibold);
  color: var(--accent-strong);
}

.protocol-card__name {
  position: relative;
  z-index: 1;
  margin-top: 14px;
  font-family: var(--font-serif);
  font-size: 19px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.015em;
}

.protocol-card__desc {
  position: relative;
  z-index: 1;
  margin-top: 4px;
  font-size: var(--fs-sm);
  color: var(--text-muted);
}

.protocol-code-strip {
  position: relative;
  z-index: 1;
  margin-top: 16px;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 11px 14px;
  background: var(--code-ink-bg);
  border: 1px solid var(--code-ink-border);
  border-radius: var(--r-md);
  color: var(--code-ink-text);
  overflow-x: auto;
  scrollbar-width: thin;
  transition: border-color var(--dur-fast) var(--ease-out);
}

.protocol-card:hover .protocol-code-strip {
  border-color: color-mix(in srgb, var(--accent) 42%, var(--code-ink-border));
}

.protocol-code-strip__method {
  padding: 2px 6px;
  border-radius: 4px;
  background: rgba(224, 125, 92, 0.2);
  color: #f2a48a;
  font-size: 10px;
  font-weight: var(--fw-semibold);
  flex-shrink: 0;
}

.protocol-code-strip code {
  font-size: 12px;
  color: var(--code-ink-text);
  white-space: nowrap;
  user-select: all;
}

.protocol-card__clients {
  margin-top: 11px;
  font-size: var(--fs-xs);
  color: var(--text-subtle);
}

.protocol-card__actions {
  margin-top: 14px;
  padding-top: 14px;
  border-top: 1px solid var(--border-subtle);
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.protocol-callout {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 14px 16px;
  border-radius: var(--r-lg);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  font-size: var(--fs-xs);
  line-height: 1.65;
  color: var(--text-muted);
}

.protocol-callout code {
  font-family: var(--font-mono);
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--bg-elevated);
  border: 1px solid var(--border-subtle);
  color: var(--text-strong);
}

@media (max-width: 720px) {
  .protocol-grid {
    grid-template-columns: 1fr;
  }

  .protocol-card {
    padding: 18px 18px 16px;
  }

  .protocol-code-strip code {
    font-size: 11px;
  }

  .protocol-card__actions {
    display: grid;
    grid-template-columns: 1fr 1fr;
  }

  .protocol-card__actions .btn {
    width: 100%;
    height: 34px;
  }
}

@media (max-width: 440px) {
  .protocol-code-strip {
    padding: 9px 11px;
    gap: 8px;
  }

  .protocol-code-strip code {
    font-size: 10.5px;
  }
}
</style>

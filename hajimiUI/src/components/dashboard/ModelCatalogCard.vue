<script setup>
import { computed, ref } from 'vue'
import { useDashboardStore } from '../../stores/dashboard'
import AppIcon from '../ui/AppIcon.vue'

const store = useDashboardStore()
const query = ref('')
const copiedModel = ref('')
let copiedTimer = null

const models = computed(() => {
  const q = query.value.trim().toLowerCase()
  const standard = []
  const search = []
  for (const raw of store.availableModels || []) {
    if (raw === 'all') continue
    const clean = raw.replace('models/', '')
    if (q && !clean.toLowerCase().includes(q)) continue
    if (clean.endsWith('-search')) search.push(clean)
    else standard.push(clean)
  }
  return { standard, search, total: standard.length + search.length }
})

async function copyName(name) {
  try {
    await navigator.clipboard.writeText(name)
    copiedModel.value = name
    clearTimeout(copiedTimer)
    copiedTimer = setTimeout(() => {
      copiedModel.value = ''
    }, 1500)
    store.notify(`已复制模型名：${name}`)
  } catch {
    store.notify('复制失败，请手动复制')
  }
}
</script>

<template>
  <div v-if="!store.status.enableVertex" class="card">
    <div class="card__header">
      <div>
        <h2 class="card__title">
          可用模型目录
          <span class="pill tabular" style="margin-left:6px;">{{ models.total }}</span>
        </h2>
        <p class="card__subtitle">点击任意模型名称即可复制到剪贴板，用于客户端配置或模型别名映射。</p>
      </div>
      <div class="catalog-search">
        <AppIcon name="search" :size="14" class="catalog-search__icon" />
        <input
          v-model="query"
          class="input catalog-search__input"
          placeholder="搜索模型…"
          aria-label="搜索可用模型目录"
        >
      </div>
    </div>

    <div class="card__body">
      <div v-if="models.standard.length" class="catalog-group">
        <div class="catalog-group__label">标准模型（{{ models.standard.length }}）</div>
        <div class="catalog-grid">
          <button
            v-for="m in models.standard"
            :key="m"
            type="button"
            class="model-chip mono"
            @click="copyName(m)"
          >
            <span>{{ m }}</span>
            <AppIcon :name="copiedModel === m ? 'check' : 'copy'" :size="12" class="model-chip__icon" />
          </button>
        </div>
      </div>

      <div v-if="models.search.length" class="catalog-group">
        <div class="catalog-group__label">联网搜索模型（{{ models.search.length }}）</div>
        <div class="catalog-grid">
          <button
            v-for="m in models.search"
            :key="m"
            type="button"
            class="model-chip model-chip--accent mono"
            @click="copyName(m)"
          >
            <span>{{ m }}</span>
            <AppIcon :name="copiedModel === m ? 'check' : 'copy'" :size="12" class="model-chip__icon" />
          </button>
        </div>
      </div>

      <div v-if="!models.total" class="empty-state" style="padding:28px 16px;">
        <div class="empty-state__icon"><AppIcon name="inbox" :size="18" /></div>
        <div class="empty-state__title">{{ query ? '没有匹配的模型' : '尚未加载模型列表' }}</div>
        <div class="empty-state__desc">{{ query ? '请更换筛选关键词。' : '添加有效 API 密钥后，模型目录会自动同步。' }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.catalog-search {
  position: relative;
  width: 220px;
}

.catalog-search__icon {
  position: absolute;
  left: 10px;
  top: 50%;
  transform: translateY(-50%);
  color: var(--text-subtle);
  pointer-events: none;
}

.catalog-search__input {
  padding-left: 32px;
  height: 30px;
}

.catalog-group + .catalog-group {
  margin-top: 18px;
  padding-top: 18px;
  border-top: 1px solid var(--border-subtle);
}

.catalog-group__label {
  font-size: var(--fs-xs);
  font-weight: var(--fw-semibold);
  color: var(--text-muted);
  margin-bottom: 10px;
}

.catalog-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.model-chip {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 6px 11px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--r-md);
  font-size: var(--fs-xs);
  color: var(--text);
  transition: all var(--dur-fast) var(--ease-out);
}

.model-chip:hover {
  border-color: var(--border-strong);
  background: var(--bg-subtle);
  color: var(--text-strong);
}

.model-chip--accent {
  background: var(--accent-subtle);
  border-color: var(--accent-border);
  color: var(--accent-strong);
}

.model-chip__icon {
  opacity: 0.5;
}

.model-chip:hover .model-chip__icon {
  opacity: 1;
}

@media (max-width: 640px) {
  .catalog-search {
    width: 100%;
  }
}
</style>

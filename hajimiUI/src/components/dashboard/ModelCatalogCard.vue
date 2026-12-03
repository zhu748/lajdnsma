<script setup>
import { computed, ref } from 'vue'
import ModelChipList from '@/components/ui/ModelChipList.vue'
import SearchInput from '@/components/ui/SearchInput.vue'
import { useDashboardStore } from '@/stores/dashboard'
import { useClipboard } from '@/composables/useClipboard'

const store = useDashboardStore()
const query = ref('')
const { copiedKey: copiedModel, copy } = useClipboard({ notify: store.notify, duration: 1500 })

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

function copyName(name) {
  copy(name, {
    key: name,
    successMessage: `已复制模型名：${name}`,
  })
}
</script>

<template>
  <div v-if="!store.status.enableVertex" class="card">
    <div class="card__header">
      <div>
        <h2 class="card__title">
          可用模型目录
          <span class="pill tabular" style="margin-left: 6px;">{{ models.total }}</span>
        </h2>
        <p class="card__subtitle">点击任意模型名称即可复制到剪贴板，用于客户端配置或模型别名映射。</p>
      </div>
      <SearchInput
        v-model="query"
        class="catalog-search"
        compact
        placeholder="搜索模型…"
        aria-label="搜索可用模型目录"
      />
    </div>

    <div class="card__body">
      <ModelChipList
        :standard="models.standard"
        :search="models.search"
        :copied-model="copiedModel"
        show-copy-icon
        :empty-title="query ? '没有匹配的模型' : '尚未加载模型列表'"
        :empty-desc="query ? '请更换筛选关键词。' : '添加有效 API 密钥后，模型目录会自动同步。'"
        @select="copyName"
      />
    </div>
  </div>
</template>

<style scoped>
.catalog-search {
  flex: 0 0 220px;
  max-width: 220px;
}

@media (max-width: 640px) {
  .catalog-search {
    flex: 1 1 100%;
    max-width: none;
  }
}
</style>

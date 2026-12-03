<script setup>
import AppIcon from '@/components/ui/AppIcon.vue'

defineProps({
  items: { type: Array, required: true },
  activeView: { type: String, required: true },
  activeRequestsCount: { type: Number, default: 0 },
  debugMode: { type: Boolean, default: false },
})

const emit = defineEmits(['navigate'])
</script>

<template>
  <nav class="mobile-tabbar" aria-label="移动端底部导航">
    <button
      v-for="item in items"
      :key="`mob-${item.id}`"
      type="button"
      class="mobile-tabbar__item"
      :class="{ 'mobile-tabbar__item--active': activeView === item.id }"
      :aria-current="activeView === item.id ? 'page' : undefined"
      @click="emit('navigate', item.id)"
    >
      <span class="mobile-tabbar__icon-wrap">
        <AppIcon :name="item.icon" :size="17" />
        <span
          v-if="item.id === 'monitor' && activeRequestsCount > 0"
          class="mobile-tabbar__dot mobile-tabbar__dot--accent"
        />
        <span
          v-else-if="item.id === 'monitor' && debugMode"
          class="mobile-tabbar__dot mobile-tabbar__dot--warn"
        />
      </span>
      <span class="mobile-tabbar__label">{{ item.shortLabel }}</span>
    </button>
  </nav>
</template>

<style scoped>
.mobile-tabbar {
  display: none;
}

@media (max-width: 768px) {
  .mobile-tabbar {
    position: fixed;
    left: 0;
    right: 0;
    bottom: 0;
    z-index: 55;
    display: grid;
    grid-template-columns: repeat(5, minmax(0, 1fr));
    padding: 6px 8px calc(7px + env(safe-area-inset-bottom, 0px));
    background: color-mix(in srgb, var(--bg-elevated) 92%, transparent);
    backdrop-filter: saturate(150%) blur(16px);
    -webkit-backdrop-filter: saturate(150%) blur(16px);
    border-top: 1px solid var(--border);
    box-shadow: 0 -8px 24px -12px rgba(28, 22, 16, 0.14);
  }

  .mobile-tabbar__item {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 2px;
    padding: 3px 2px;
    border-radius: var(--r-md);
    color: var(--text-muted);
    transition: color var(--dur-fast) var(--ease-out);
    -webkit-tap-highlight-color: transparent;
  }

  .mobile-tabbar__icon-wrap {
    position: relative;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 44px;
    height: 28px;
    border-radius: var(--r-full);
    transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
  }

  .mobile-tabbar__item--active {
    color: var(--accent-strong);
  }

  .mobile-tabbar__item--active .mobile-tabbar__icon-wrap {
    background: var(--accent-subtle);
    color: var(--accent-strong);
  }

  .mobile-tabbar__label {
    font-size: 10px;
    font-weight: var(--fw-medium);
    line-height: 1.2;
  }

  .mobile-tabbar__item--active .mobile-tabbar__label {
    font-weight: var(--fw-semibold);
  }

  .mobile-tabbar__dot {
    position: absolute;
    top: 4px;
    right: 9px;
    width: 6px;
    height: 6px;
    border-radius: 50%;
    box-shadow: 0 0 0 2px var(--bg-elevated);
  }

  .mobile-tabbar__dot--accent {
    background: var(--accent);
  }

  .mobile-tabbar__dot--warn {
    background: var(--warning);
  }
}
</style>

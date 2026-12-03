<script setup>
import { onBeforeUnmount, watch } from 'vue'
import AppIcon from './AppIcon.vue'

const props = defineProps({
  modelValue: Boolean,
  title: { type: String, required: true },
  subtitle: { type: String, default: '' },
  width: { type: String, default: '560px' },
})
const emit = defineEmits(['update:modelValue'])

function close() {
  emit('update:modelValue', false)
}

function onKeydown(e) {
  if (e.key === 'Escape') close()
}

watch(
  () => props.modelValue,
  (open) => {
    if (open) {
      document.addEventListener('keydown', onKeydown)
    } else {
      document.removeEventListener('keydown', onKeydown)
    }
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  document.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <Transition name="drawer-fade">
    <div v-if="modelValue" class="drawer-backdrop" @click.self="close">
      <aside
        class="drawer-panel"
        :style="{ maxWidth: width }"
        role="dialog"
        aria-modal="true"
        :aria-label="title"
      >
        <header class="drawer-header">
          <div class="drawer-header__titles">
            <h3 class="drawer-title">{{ title }}</h3>
            <p v-if="subtitle" class="drawer-subtitle mono">{{ subtitle }}</p>
          </div>
          <button
            type="button"
            class="btn btn--ghost btn--sm btn--icon"
            aria-label="关闭抽屉"
            @click="close"
          >
            <AppIcon name="close" :size="16" />
          </button>
        </header>
        <div class="drawer-body">
          <slot :close="close" />
        </div>
      </aside>
    </div>
  </Transition>
</template>

<style scoped>
.drawer-backdrop {
  position: fixed;
  inset: 0;
  z-index: 110;
  background: rgba(24, 20, 16, 0.36);
  backdrop-filter: blur(3px);
  display: flex;
  justify-content: flex-end;
}

.drawer-panel {
  width: 100%;
  height: 100%;
  background: var(--bg-elevated);
  border-left: 1px solid var(--border);
  box-shadow: var(--shadow-xl);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.drawer-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 20px 24px 18px;
  border-bottom: 1px solid var(--border);
  background: var(--grad-masthead);
}

.drawer-header__titles {
  min-width: 0;
}

.drawer-title {
  font-family: var(--font-serif);
  font-size: 19px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.015em;
  line-height: 1.3;
}

.drawer-subtitle {
  margin-top: 4px;
  font-size: var(--fs-xs);
  color: var(--text-muted);
  overflow-wrap: anywhere;
}

.drawer-body {
  flex: 1;
  overflow-y: auto;
  padding: 20px 22px 28px;
}

.drawer-fade-enter-active,
.drawer-fade-leave-active {
  transition: opacity var(--dur-base) var(--ease-out);
}
.drawer-fade-enter-active .drawer-panel,
.drawer-fade-leave-active .drawer-panel {
  transition: transform var(--dur-base) var(--ease-out);
}
.drawer-fade-enter-from,
.drawer-fade-leave-to {
  opacity: 0;
}
.drawer-fade-enter-from .drawer-panel,
.drawer-fade-leave-to .drawer-panel {
  transform: translateX(28px);
}

@media (max-width: 640px) {
  .drawer-backdrop {
    align-items: flex-end;
  }
  .drawer-panel {
    max-width: none !important;
    height: 90vh;
    height: 90dvh;
    border-left: none;
    border-top: 1px solid var(--border);
    border-radius: 20px 20px 0 0;
  }
  .drawer-header {
    position: relative;
    padding: 22px 16px 14px;
  }
  .drawer-header::before {
    content: '';
    position: absolute;
    top: 8px;
    left: 50%;
    transform: translateX(-50%);
    width: 36px;
    height: 4px;
    border-radius: var(--r-full);
    background: var(--border-strong);
  }
  .drawer-body {
    padding: 16px 16px calc(24px + env(safe-area-inset-bottom, 0px));
  }
  .drawer-fade-enter-from .drawer-panel,
  .drawer-fade-leave-to .drawer-panel {
    transform: translateY(28px);
  }
}
</style>

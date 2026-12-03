<script setup>
import { useDashboardStore } from '../../stores/dashboard'

const store = useDashboardStore()
</script>

<template>
  <Transition name="toast-rise">
    <div v-if="store.toastMessage" class="global-toast" role="status" aria-live="polite">
      {{ store.toastMessage }}
    </div>
  </Transition>
</template>

<style scoped>
.global-toast {
  position: fixed;
  left: 50%;
  bottom: calc(28px + env(safe-area-inset-bottom, 0px));
  transform: translateX(-50%);
  z-index: 220;
  padding: 9px 16px;
  background: var(--bg-inverse);
  color: var(--text-inverse);
  border-radius: var(--r-full);
  font-size: var(--fs-sm);
  font-weight: var(--fw-medium);
  box-shadow: var(--shadow-lg);
  pointer-events: none;
  max-width: calc(100vw - 32px);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.toast-rise-enter-active,
.toast-rise-leave-active {
  transition: opacity var(--dur-base) var(--ease-out), transform var(--dur-base) var(--ease-out);
}
.toast-rise-enter-from,
.toast-rise-leave-to {
  opacity: 0;
  transform: translateX(-50%) translateY(10px);
}

@media (max-width: 768px) {
  .global-toast {
    bottom: calc(80px + env(safe-area-inset-bottom, 0px));
  }
}
</style>

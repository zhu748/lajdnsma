<script setup>
import AppIcon from '@/components/ui/AppIcon.vue'

defineProps({
  stacked: { type: Boolean, default: false },
})
</script>

<template>
  <div class="brand-lockup">
    <span class="brand-mark">
      <AppIcon name="terminal" :size="15" />
    </span>
    <div v-if="stacked" class="brand-stack">
      <span class="brand-name">Hajimi</span>
      <span class="brand-caption">网关控制台</span>
    </div>
    <template v-else>
      <span class="brand-name">Hajimi</span>
      <span class="brand-sep">/</span>
      <span class="brand-sub">网关控制台</span>
    </template>
  </div>
</template>

<style scoped>
.brand-lockup {
  display: flex;
  align-items: center;
  gap: 10px;
}

.brand-mark {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: 9px;
  background: var(--grad-accent);
  color: var(--accent-contrast);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.25), var(--shadow-xs);
  flex-shrink: 0;
}

.brand-stack {
  display: flex;
  flex-direction: column;
  line-height: 1.15;
}

.brand-name {
  font-family: var(--font-serif);
  font-size: 17px;
  font-weight: var(--fw-semibold);
  color: var(--text-strong);
  letter-spacing: -0.015em;
}

.brand-caption {
  font-size: 11px;
  color: var(--text-muted);
  margin-top: 1px;
}

.brand-sep {
  color: var(--border-strong);
}

.brand-sub {
  font-size: var(--fs-sm);
  color: var(--text-muted);
}
</style>

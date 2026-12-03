<script setup>
import DashboardView from '@/views/DashboardView.vue'
import ToastHost from '@/components/ui/ToastHost.vue'
</script>

<template>
  <DashboardView />
  <ToastHost />
</template>

<style>
/* App-level layout shell — main.css already imports base tokens & reset. */
html,
body,
#app {
  height: 100%;
}

#app {
  display: flex;
  flex-direction: column;
}
</style>

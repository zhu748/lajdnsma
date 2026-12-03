import { onUnmounted, ref, watch } from 'vue'

// On-demand reactive clock that only ticks while `enabled` is true.
export function useNowTick(enabled, intervalMs = 1000) {
  const now = ref(Date.now())
  let timer = null

  function stop() {
    if (timer) {
      clearInterval(timer)
      timer = null
    }
  }

  function start() {
    if (timer) return
    now.value = Date.now()
    timer = setInterval(() => {
      now.value = Date.now()
    }, intervalMs)
  }

  watch(
    enabled,
    (active) => {
      if (active) start()
      else stop()
    },
    { immediate: true }
  )

  onUnmounted(stop)
  return now
}

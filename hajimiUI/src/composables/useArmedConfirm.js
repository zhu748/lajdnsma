import { onUnmounted, ref } from 'vue'

// Reusable two-click destructive action confirmation with auto-disarm timeout.
export function useArmedConfirm(timeoutMs = 3000) {
  const armed = ref(false)
  let timer = null

  function disarm() {
    armed.value = false
    clearTimeout(timer)
    timer = null
  }

  function arm() {
    armed.value = true
    clearTimeout(timer)
    timer = setTimeout(disarm, timeoutMs)
  }

  onUnmounted(disarm)
  return { armed, arm, disarm }
}

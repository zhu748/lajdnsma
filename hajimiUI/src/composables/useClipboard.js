import { onUnmounted, ref } from 'vue'

// Reusable clipboard copy with optional temporary copied key and automatic cleanup.
export function useClipboard({ notify, duration = 1600 } = {}) {
  const copiedKey = ref('')
  let timer = null

  function clear() {
    clearTimeout(timer)
    timer = null
    copiedKey.value = ''
  }

  async function copy(text, { key = '', successMessage = '已复制到剪贴板', errorMessage = '复制失败，请手动复制' } = {}) {
    try {
      await navigator.clipboard.writeText(text)
      if (key) {
        copiedKey.value = key
        clearTimeout(timer)
        timer = setTimeout(() => {
          copiedKey.value = ''
          timer = null
        }, duration)
      }
      if (successMessage) notify?.(successMessage)
      return true
    } catch {
      if (errorMessage) notify?.(errorMessage)
      return false
    }
  }

  onUnmounted(clear)
  return { copiedKey, copy, clear }
}

import { ref, watch } from 'vue'

function applyDarkMode(isDark) {
  if (typeof document === 'undefined') return
  document.documentElement.classList.toggle('dark-mode', Boolean(isDark))
  document.documentElement.classList.toggle('light-mode', !isDark)
}

// Theme preference + transient global toast notifications.
export function createUiSlice() {
  const isDarkMode = ref(localStorage.getItem('darkMode') === 'true')
  watch(isDarkMode, (value) => {
    localStorage.setItem('darkMode', value)
    applyDarkMode(value)
  })
  applyDarkMode(isDarkMode.value)

  function toggleDarkMode() {
    isDarkMode.value = !isDarkMode.value
  }

  const toastMessage = ref('')
  let toastTimer = null
  function notify(message, ms = 2200) {
    toastMessage.value = message
    clearTimeout(toastTimer)
    toastTimer = setTimeout(() => {
      toastMessage.value = ''
    }, ms)
  }

  return { isDarkMode, toggleDarkMode, toastMessage, notify }
}

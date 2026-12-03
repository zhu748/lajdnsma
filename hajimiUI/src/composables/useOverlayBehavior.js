import { nextTick, onBeforeUnmount, watch } from 'vue'

// Shared reference-counted body scroll lock across all mounted dialogs & drawers.
let scrollLocks = 0
let originalOverflow = ''

const FOCUSABLE_SELECTOR =
  'button:not([disabled]), a[href], input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex="0"]'
const INITIAL_FOCUS_SELECTOR =
  'input:not([disabled]), textarea:not([disabled]), select:not([disabled])'

// Shared accessibility behavior for modal dialogs and slide-over drawers:
// reference-counted scroll lock, Escape dismissal, Tab focus trap, and opener restoration.
export function useOverlayBehavior({
  isOpen,
  panelRef,
  onClose,
  isBusy = () => false,
  autoFocusInput = true,
}) {
  let previousFocus = null
  let listening = false

  function tryClose() {
    if (!isBusy()) onClose()
  }

  function onKeydown(event) {
    const panel = panelRef.value
    if (!panel) return
    if (event.key === 'Escape') {
      if (panel.contains(document.activeElement) || document.activeElement === document.body) {
        event.preventDefault()
        tryClose()
      }
      return
    }
    if (event.key !== 'Tab' || !panel.contains(document.activeElement)) return
    const elements = [...panel.querySelectorAll(FOCUSABLE_SELECTOR)].filter(
      (el) => !el.hidden && el.getAttribute('aria-hidden') !== 'true'
    )
    const first = elements[0] || panel
    const last = elements.at(-1) || panel
    if (event.shiftKey && (document.activeElement === first || document.activeElement === panel)) {
      event.preventDefault()
      last.focus()
    } else if (
      !event.shiftKey &&
      (document.activeElement === last || document.activeElement === panel)
    ) {
      event.preventDefault()
      first.focus()
    }
  }

  function cleanup() {
    if (!listening) return
    document.removeEventListener('keydown', onKeydown)
    scrollLocks = Math.max(0, scrollLocks - 1)
    if (scrollLocks === 0) {
      document.body.style.overflow = originalOverflow
    }
    listening = false
    if (previousFocus?.isConnected) {
      previousFocus.focus()
    }
    previousFocus = null
  }

  watch(
    isOpen,
    async (open) => {
      if (!open) {
        cleanup()
        return
      }
      previousFocus = document.activeElement
      if (scrollLocks === 0) {
        originalOverflow = document.body.style.overflow
      }
      scrollLocks += 1
      document.body.style.overflow = 'hidden'
      listening = true
      document.addEventListener('keydown', onKeydown)
      await nextTick()
      if (isOpen() && panelRef.value) {
        const target = autoFocusInput
          ? panelRef.value.querySelector(INITIAL_FOCUS_SELECTOR) || panelRef.value
          : panelRef.value
        target?.focus?.()
      }
    },
    { immediate: true }
  )

  onBeforeUnmount(cleanup)
  return { tryClose }
}

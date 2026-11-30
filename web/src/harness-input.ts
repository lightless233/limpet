import type { SessionStatus } from './attention.ts'

export function harnessInput(textarea: HTMLTextAreaElement | undefined | null, send: (bytes: string) => void) {
  let composing = false
  let compositionGen = 0
  let compositionTimer: ReturnType<typeof setTimeout> | undefined

  function start() {
    compositionGen++
    composing = true
    clearTimeout(compositionTimer)
  }
  function end() {
    const gen = compositionGen
    clearTimeout(compositionTimer)
    // xterm's CompositionHelper queues a timer to flush the committed text.
    // Leave a task boundary even if its listener ran after this one.
    compositionTimer = setTimeout(() => {
      compositionTimer = setTimeout(() => {
        if (gen === compositionGen) composing = false
      }, 0)
    }, 0)
  }

  textarea?.addEventListener('compositionstart', start)
  textarea?.addEventListener('compositionend', end)

  return {
    handle(event: KeyboardEvent, harness: SessionStatus['harness']) {
      if (harness !== 'agy' && harness !== 'codex' || event.key !== 'Enter' || !event.shiftKey ||
          event.ctrlKey || event.altKey || event.metaKey || composing || event.isComposing || event.keyCode === 229) return true
      if (event.type === 'keydown') {
        event.preventDefault()
        send('\x1b[13;2u')
        return false
      }
      return event.type !== 'keypress'
    },
    dispose() {
      compositionGen++
      clearTimeout(compositionTimer)
      textarea?.removeEventListener('compositionstart', start)
      textarea?.removeEventListener('compositionend', end)
    },
  }
}

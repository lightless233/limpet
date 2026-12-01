import type { SessionStatus } from './attention.ts'

export function terminalIme(host: HTMLElement, textarea: HTMLTextAreaElement, options: {
  coarsePointer: MediaQueryList
  sendControl: (bytes: string) => void
  commitText: (text: string) => void
}) {
  const { coarsePointer, sendControl, commitText } = options
  const listeners = new AbortController()
  let pending = false
  let composing = false
  let compositionGen = 0
  let compositionTimer: ReturnType<typeof setTimeout> | undefined

  function start() {
    pending = false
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

  const { signal } = listeners
  textarea.addEventListener('compositionstart', start, { signal })
  textarea.addEventListener('compositionend', end, { signal })
  textarea.addEventListener('blur', () => { pending = false }, { signal })
  // Capture before xterm's textarea listener, which drops composed input after
  // keydown but can send the same text itself when composed is false.
  host.addEventListener('input', (event) => {
    if (event.target !== textarea || !pending || coarsePointer.matches || composing) return
    const input = event as InputEvent
    if (input.isComposing || input.inputType !== 'insertText' || !input.data) return
    pending = false
    input.stopPropagation()
    textarea.value = ''
    commitText(input.data)
  }, { capture: true, signal })

  return {
    handle(event: KeyboardEvent, harness: SessionStatus['harness']) {
      const imeActive = composing || event.isComposing || event.keyCode === 229
      const modified = event.ctrlKey || event.altKey || event.metaKey
      // Leave the browser's default action intact so it can produce the final character.
      pending = event.type === 'keydown' && !coarsePointer.matches && !imeActive && !modified &&
        event.key.length === 1 && event.keyCode >= 48
      if (pending) return false
      if (harness !== 'agy' && harness !== 'codex' || event.key !== 'Enter' || !event.shiftKey ||
          modified || imeActive) return true
      if (event.type === 'keydown') {
        event.preventDefault()
        sendControl('\x1b[13;2u')
        return false
      }
      return event.type !== 'keypress'
    },
    dispose() {
      pending = false
      compositionGen++
      clearTimeout(compositionTimer)
      listeners.abort()
    },
  }
}

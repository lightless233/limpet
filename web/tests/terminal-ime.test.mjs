import assert from 'node:assert/strict'
import { test } from 'node:test'
import { terminalIme } from '../src/terminal-ime.ts'

function setup(t, coarse = false) {
  const host = new EventTarget()
  const textarea = Object.assign(new EventTarget(), { value: '' })
  const committed = []
  const control = []
  const ime = terminalIme(host, textarea, {
    coarsePointer: { matches: coarse },
    sendControl: (bytes) => control.push(bytes),
    commitText: (text) => committed.push(text),
  })
  t.after(ime.dispose)

  function key(type, key, keyCode, modifiers, harness) {
    const event = Object.assign(new Event(type, { cancelable: true }), { key, keyCode, ...modifiers })
    return { allowed: ime.handle(event, harness), canceled: event.defaultPrevented }
  }

  function input(data, options) {
    const { composed = true, ...fields } = options ?? {}
    const event = Object.assign(new Event('input', { bubbles: true, composed }), {
      data, inputType: 'insertText', ...fields,
    })
    Object.defineProperty(event, 'target', { value: textarea })
    textarea.value += data ?? ''
    host.dispatchEvent(event)
    return event.cancelBubble
  }

  function composition(type, data) {
    textarea.dispatchEvent(Object.assign(new Event(type), { data }))
  }

  return { key, input, composition, textarea, committed, control, dispose: ime.dispose }
}

for (const [pressed, keyCode, final] of [['a', 65, 'a'], [',', 188, '，']]) {
  test(`delegates ${pressed} → ${final} to xterm keypress without a second commit from input`, (t) => {
    const { key, input, committed } = setup(t)
    assert.deepEqual(key('keydown', pressed, keyCode), { allowed: false, canceled: false })
    assert.equal(key('keypress', final, final.charCodeAt(0)).allowed, true)
    assert.equal(input(final), false)
    assert.deepEqual(committed, [])
  })
}

test('composition takes ownership of the punctuation after a deferred keydown', (t) => {
  const { key, input, composition, textarea, committed } = setup(t)
  assert.equal(key('keydown', ',', 188).allowed, false)
  composition('compositionstart', '')
  assert.equal(input('，', { inputType: 'insertCompositionText', isComposing: true }), false)
  composition('compositionend', '，')
  assert.equal(input('。'), false)
  assert.equal(textarea.value, '，。', 'leave the browser text for CompositionHelper')
  assert.deepEqual(committed, [])
})

test('commits input-only punctuation once and clears the textarea before xterm handles input', (t) => {
  const { key, input, textarea, committed } = setup(t)
  for (const composed of [true, false]) {
    assert.deepEqual(key('keydown', ',', 188), { allowed: false, canceled: false })
    assert.equal(input('', { composed }), false)
    assert.equal(input('，', { composed }), true)
    assert.equal(textarea.value, '')
    assert.equal(input('，', { composed }), false)
  }
  assert.deepEqual(committed, ['，', '，'])
})

test('passes control keys, shortcuts and dead keys through', (t) => {
  const { key, input, committed, control } = setup(t)
  for (const [name, code, modifiers] of [
    ['Enter', 13], ['Escape', 27], ['Tab', 9], ['Backspace', 8], ['ArrowUp', 38], ['F1', 112], ['Dead', 219],
    ['c', 67, { ctrlKey: true }], ['v', 86, { ctrlKey: true }],
    ['b', 66, { altKey: true }], ['c', 67, { metaKey: true }],
  ]) {
    assert.deepEqual(key('keydown', name, code, modifiers, 'codex'), { allowed: true, canceled: false })
    assert.equal(input('x'), false)
  }
  assert.deepEqual(committed, [])
  assert.deepEqual(control, [])
})

test('preserves Shift+Enter for agy and codex and delegates it for shell and active IME', (t) => {
  const { key, input, control } = setup(t)
  const shift = { shiftKey: true }
  for (const harness of ['agy', 'codex']) {
    assert.equal(key('keydown', ',', 188).allowed, false)
    assert.deepEqual(key('keydown', 'Enter', 13, shift, harness), { allowed: false, canceled: true })
    assert.equal(key('keypress', 'Enter', 13, shift, harness).allowed, false)
    assert.equal(input('，'), false)
  }
  assert.deepEqual(key('keydown', 'Enter', 13, shift), { allowed: true, canceled: false })
  assert.equal(key('keydown', 'Enter', 229, shift, 'agy').allowed, true)
  assert.equal(key('keydown', 'Enter', 13, { ...shift, isComposing: true }, 'codex').allowed, true)
  assert.deepEqual(control, ['\x1b[13;2u', '\x1b[13;2u'])
})

test('repeated keydowns delegate each keypress and commit each input-only event', (t) => {
  const { key, input, committed } = setup(t)
  for (const repeat of [false, true, true]) {
    assert.equal(key('keydown', '1', 49, { repeat }).allowed, false)
    assert.equal(key('keypress', '1', 49, { repeat }).allowed, true)
    assert.equal(input('1'), false)
  }
  for (const repeat of [false, true, true]) {
    assert.equal(key('keydown', '?', 191, { repeat, shiftKey: true }).allowed, false)
    assert.equal(input('？'), true)
  }
  assert.deepEqual(committed, ['？', '？', '？'])
})

test('does not defer pinyin composition keys or consume an actively composing input', (t) => {
  const { key, input, composition, committed } = setup(t)
  assert.equal(key('keydown', 'n', 229).allowed, true)
  assert.equal(key('keydown', 'i', 73, { isComposing: true }).allowed, true)
  assert.equal(key('keydown', 'n', 78).allowed, false)
  assert.equal(input('n', { isComposing: true }), false)
  composition('compositionstart', '')
  assert.equal(key('keydown', 'i', 73).allowed, true)
  composition('compositionend', '你')
  assert.equal(input('你'), false)
  assert.deepEqual(committed, [])
})

test('clears pending input on keyup, next keydown, blur and disposal', (t) => {
  const { key, input, textarea, committed, dispose } = setup(t)
  for (const clear of [
    () => key('keyup', ',', 188),
    () => key('keydown', 'Escape', 27),
    () => textarea.dispatchEvent(new Event('blur')),
    dispose,
  ]) {
    assert.equal(key('keydown', ',', 188).allowed, false)
    clear()
    assert.equal(input('，'), false)
  }
  assert.deepEqual(committed, [])
})

test('leaves printable input on coarse pointers to the original path', (t) => {
  const { key, input, committed } = setup(t, true)
  assert.deepEqual(key('keydown', ',', 188), { allowed: true, canceled: false })
  assert.equal(input('，'), false)
  assert.deepEqual(committed, [])
})

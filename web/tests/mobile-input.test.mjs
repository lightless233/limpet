import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  INPUT_SENTINEL, canStartPinch, clampFontSize, encodePaste, inputText, isBurstPaste,
  navigationInput, pinchFontSize, readStoredFontSize, realtimeEdit, stickyControl,
} from '../src/mobile-input.ts'

test('remove one sentinel only, preserving user zero-width characters on either side', () => {
  const s = INPUT_SENTINEL
  assert.equal(inputText(s, 1), '')
  assert.equal(inputText(s + s, 2), s)
  assert.equal(inputText(s + '文' + s, 3), '文' + s)
  assert.equal(inputText('文' + s + s, 2), '文' + s)
  assert.equal(inputText(s + '文' + s, 2), s + '文')
  assert.equal(inputText('文', 1), '文')
})

test('empty backspace sends one DEL and a redundant input sends no text', () => {
  for (const raw of ['', INPUT_SENTINEL]) {
    assert.deepEqual(realtimeEdit('deleteContentBackward', inputText(raw, raw.length), false),
      { kind: 'control', text: '\x7f' })
  }
  assert.deepEqual(realtimeEdit('insertText', '', false), { kind: 'text', text: '' })
})

test('navigation permits browser handling when any modifier is held', () => {
  const plain = { ctrlKey: false, altKey: false, metaKey: false, shiftKey: false }
  for (const [key, payload] of Object.entries({
    Escape: '\x1b', Tab: '\t', ArrowUp: '\x1b[A', ArrowDown: '\x1b[B',
    ArrowLeft: '\x1b[D', ArrowRight: '\x1b[C', Home: '\x1b[H', End: '\x1b[F',
  })) {
    assert.equal(navigationInput({ key, ...plain }), payload)
    for (const modifier of Object.keys(plain)) {
      assert.equal(navigationInput({ key, ...plain, [modifier]: true }), undefined)
    }
  }
  assert.equal(navigationInput({ key: 'Enter', ...plain }), undefined)
})

test('paste encodes single and multiline text in both terminal modes', () => {
  const wrap = (text) => '\x1b[200~' + text + '\x1b[201~'
  for (const [text, normalized] of [['abc', 'abc'], ['a\r\nb\nc\rd', 'a\rb\rc\rd']]) {
    assert.equal(encodePaste(text, false), normalized)
    assert.equal(encodePaste(text, true), wrap(normalized))
  }
  for (const bracketed of [true, false]) assert.equal(encodePaste('', bracketed), '')
  assert.equal(encodePaste('a' + wrap('b') + 'c', true), wrap('abc'))
  assert.equal(encodePaste(wrap(''), true), '')
  assert.equal(encodePaste(wrap('b'), false), wrap('b'))
})

test('explicit paste keeps a single newline and discards mixed preedit', () => {
  assert.deepEqual(realtimeEdit('insertFromPaste', '未提交paste', true), { kind: 'paste', text: '' })
  assert.equal(realtimeEdit('insertText', '未提交', true), undefined)
  for (const text of ['\n', '\r']) {
    assert.deepEqual(realtimeEdit('insertFromPaste', text, false), { kind: 'paste', text })
    assert.deepEqual(realtimeEdit('insertText', text, false), { kind: 'control', text: '\r' })
  }
})

test('burst paste uses line breaks and the number of Unicode code points', () => {
  for (const text of ['', '😀'.repeat(31), '中'.repeat(31)]) assert.equal(isBurstPaste(text), false)
  for (const text of ['a\nb', '\r', '中'.repeat(31) + '😀']) assert.equal(isBurstPaste(text), true)
})

test('sticky Ctrl accepts only the terminal ASCII range', () => {
  assert.deepEqual(stickyControl('c'), Uint8Array.of(3))
  assert.deepEqual(stickyControl('C'), Uint8Array.of(3))
  assert.deepEqual(stickyControl('@'), Uint8Array.of(0))
  assert.deepEqual(stickyControl('_'), Uint8Array.of(31))
  for (const key of ['ß', 'ſ', 'ab', 'Enter', '9', '😀']) assert.equal(stickyControl(key), undefined)
})

test('font settings and pinch share 8–22 px bounds and a start-relative dead zone', () => {
  assert.equal(readStoredFontSize('8', 11), 8)
  assert.equal(readStoredFontSize('22', 13), 22)
  for (const invalid of [null, '', 'abc', '7', '23', '13.5', 'Infinity']) {
    assert.equal(readStoredFontSize(invalid, 11), 11)
  }
  assert.equal(clampFontSize(13.5), 14)
  assert.equal(canStartPinch(19.9), false)
  assert.equal(canStartPinch(20), true)
  assert.equal(pinchFontSize(11, 19, 100), 11)
  assert.equal(pinchFontSize(11, 20, 27.9), 11)
  assert.equal(pinchFontSize(11, 20, 27.9, true), 15)
  assert.equal(pinchFontSize(11, 20, 28), 15)
  assert.equal(pinchFontSize(13, 100, 150), 20)
  assert.equal(pinchFontSize(13, 100, 50), 8)
  assert.equal(pinchFontSize(13, 100, 200), 22)
})

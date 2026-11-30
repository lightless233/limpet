import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  INPUT_SENTINEL, canCommitComposition, canStartPinch, clampFontSize, inputDelta, inputText,
  multilinePaste, navigationInput, pinchFontSize, readStoredFontSize, stickyControl, syncInput,
} from '../src/mobile-input.ts'

test('sync sends only the changed Unicode tail, with deletes and inserts in one payload', () => {
  for (const [before, after, delta] of [
    ['a', 'abc', 'bc'], ['中文', '中文选词', '选词'], ['abc', 'aXbc', '\x7f\x7fXbc'],
    ['a😀', 'a', '\x7f'], ['你好呀', '您好呀', '\x7f\x7f\x7f您好呀'], ['abc', 'abc', ''],
  ]) {
    const sent = []
    assert.equal(inputDelta(before, after), delta)
    assert.equal(syncInput(before, after, true, (data) => { sent.push(data); return true }), after)
    assert.deepEqual(sent, delta ? [delta] : [])
  }
})

test('disconnection and failed queueing invalidate the baseline and old compositions', () => {
  assert.equal(syncInput('a', 'ab', false, () => assert.fail('offline send')), null)
  const sent = []
  assert.equal(syncInput('abc', 'ax', true, (data) => { sent.push(data); return false }), null)
  assert.deepEqual(sent, ['\x7f\x7fx'])
  assert.equal(canCommitComposition(7, 7, true), true)
  assert.equal(canCommitComposition(7, 7, false), false)
  assert.equal(canCommitComposition(7, 8, true), false)
  assert.equal(canCommitComposition(undefined, 8, true), false)
})

test('only the component sentinel is removed, whether before or after inserted text', () => {
  const s = INPUT_SENTINEL
  assert.equal(inputText(s, true), '')
  assert.equal(inputText(s + '文' + s, true), '文' + s)
  assert.equal(inputText('文' + s + s, true), '文' + s)
  assert.equal(inputText(s + '文' + s, true, 2), s + '文')
  assert.equal(inputText('文', true), '文')
  assert.equal(inputText(s + '文' + s, false), s + '文' + s)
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

test('paste encodes multiline text and sticky Ctrl accepts only the terminal ASCII range', () => {
  assert.equal(multilinePaste('abc', true), undefined)
  assert.equal(multilinePaste('a\r\nb\nc\rd', false), 'a\rb\rc\rd')
  assert.equal(multilinePaste('a\nb', true), '\x1b[200~a\rb\x1b[201~')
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

import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  INPUT_SENTINEL, canCommitComposition, canStartPinch, clampFontSize, encodePaste, inputDelta,
  inputEdit, inputSelection, inputText, isBurstPaste, navigationInput, pasteAfterInput, pasteEdit, pinchFontSize,
  readStoredFontSize, stickyControl, syncInput,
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

test('paste editing counts code points and keeps the replayed suffix outside the paste block', () => {
  const marker = INPUT_SENTINEL
  assert.deepEqual(inputSelection(marker, true, 1, 1), { start: 0, end: 0 })
  assert.deepEqual(inputSelection(marker + 'a😀b', true, 2, 4), { start: 1, end: 2 })
  assert.deepEqual(inputSelection('a😀b' + marker, true, 1, 3), { start: 1, end: 2 })
  assert.equal(pasteEdit('', { start: 0, end: 0 }, '新', true), '\x1b[200~新\x1b[201~')
  assert.equal(pasteEdit('a😀', { start: 2, end: 2 }, 'x', true), '\x1b[200~x\x1b[201~')
  assert.equal(pasteEdit('a😀bc', { start: 1, end: 3 }, 'x\ny', true), '\x7f\x7f\x7f\x1b[200~x\ry\x1b[201~c')
  assert.equal(pasteEdit('a😀bc', { start: 1, end: 3 }, 'x\ny', false), '\x7f\x7f\x7fx\ryc')
})

test('input paste consumes its recorded selection or reconstructs the edited interval', () => {
  const selection = { start: 1, end: 2 }
  const sameValue = '\x7f\x7f\x1b[200~😀\x1b[201~c'
  assert.equal(pasteAfterInput('a😀c', 'a😀c', '😀', 2, selection, false, true), sameValue)
  assert.equal(pasteAfterInput('a😀c', 'a😀c', null, 2, selection, false, true), sameValue)
  assert.equal(pasteAfterInput('a😀c', 'a😀c', '😀', 2, undefined, false, true), sameValue)
  assert.equal(pasteAfterInput('abc', 'aXYc', null, 3, selection, false, true), '\x7f\x7f\x1b[200~XY\x1b[201~c')
  assert.equal(pasteAfterInput('abc', 'aXYc', 'X\nY', 3, selection, false, true), '\x7f\x7f\x1b[200~X\rY\x1b[201~c')
  assert.equal(pasteAfterInput('a😀c', 'aXYc', null, 3, undefined, false, true), '\x7f\x7f\x1b[200~XY\x1b[201~c')
  assert.equal(pasteAfterInput('a😀c', 'a😀c', null, 2, undefined, false, true), '')
  assert.equal(pasteAfterInput('aaba', 'aabba', 'abb', 4, undefined, false, true), '\x7f\x7f\x7f\x1b[200~abb\x1b[201~a')
})

test('input-only paste discards mixed preedit and pasted text while composition is pending', () => {
  for (const data of [null, 'paste']) {
    assert.equal(pasteAfterInput('a', 'a未提交paste', data, 9, undefined, true, true), '')
  }
})

test('burst paste uses line breaks and the number of Unicode code points', () => {
  for (const text of ['', '😀'.repeat(31), '中'.repeat(31)]) assert.equal(isBurstPaste(text), false)
  for (const text of ['a\nb', '\r', '中'.repeat(31) + '😀']) assert.equal(isBurstPaste(text), true)
})

test('input edits only count the inserted text, excluding cumulative input, deletions and retained suffixes', () => {
  for (let length = 0; length < 40; length++) {
    const edit = inputEdit('字'.repeat(length), '字'.repeat(length + 1), '字', length + 1)
    assert.equal(edit.inserted, '字')
    assert.equal(isBurstPaste(edit.inserted), false)
  }
  const suffix = '尾'.repeat(40)
  assert.deepEqual(inputEdit('a' + suffix, 'a甲' + suffix, null, 2), { start: 1, end: 1, inserted: '甲' })
  assert.deepEqual(inputEdit('a甲' + suffix, 'a' + suffix, null, 1), { start: 1, end: 2, inserted: '' })
  assert.equal(inputEdit('abc', 'abc', null, 1), undefined)
})

test('input edits validate a recorded selection and recover implicit replacement and stripped newlines', () => {
  const raw = INPUT_SENTINEL + 'a😀c'
  const selection = inputSelection(raw, true, 2, 4)
  const text = '字'.repeat(31) + '😀'
  for (const previousSelection of [selection, { start: 2, end: 2 }]) {
    const edit = inputEdit(inputText(raw, true), 'a' + text + 'c', text, 33, previousSelection)
    assert.deepEqual(edit, { start: 1, end: 2, inserted: text })
    assert.equal(isBurstPaste(edit.inserted), true)
    assert.equal(pasteEdit('a😀c', edit, edit.inserted, true), '\x7f\x7f\x1b[200~' + text + '\x1b[201~c')
  }
  const edit = inputEdit('abc', 'aXYc', 'X\r\nY', 3, { start: 1, end: 2 })
  assert.deepEqual(edit, { start: 1, end: 2, inserted: 'X\r\nY' })
  assert.equal(pasteEdit('abc', edit, edit.inserted, true), '\x7f\x7f\x1b[200~X\rY\x1b[201~c')
  assert.equal(syncInput('abc', 'aXYc', true, (bytes) => bytes === '\x7f\x7fXYc'), 'aXYc')
  assert.equal(pasteEdit('', inputEdit('', 'x\x1b[200~y', null, 8), 'x\x1b[200~y', true), '\x1b[200~xy\x1b[201~')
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

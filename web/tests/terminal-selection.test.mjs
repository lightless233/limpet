import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  expandSelectionWindow, initialSelectionWindow, isTouchContextMenu, remainingSelectionRows, selectionWindowText, snapshotSelection,
} from '../src/terminal-selection.ts'

function buffer(length, viewportY, baseY, text = String, wraps = () => false) {
  return {
    length, viewportY, baseY,
    getLine(row) {
      assert.ok(row >= 0 && row < length)
      return {
        isWrapped: wraps(row),
        translateToString(trim) {
          assert.equal(trim, true)
          return text(row)
        },
      }
    },
  }
}

test('snapshot merges wrapped wide characters and preserves a wrapped row zero', () => {
  const text = ['一二', '三\u00a0四', '', '五', ' ', '']
  const snapshot = snapshotSelection(buffer(6, 1, 4, (row) => text[row], (row) => row <= 1), 2)
  assert.deepEqual(snapshot.lines, [
    { start: 0, end: 2, text: '一二三 四' },
    { start: 2, end: 3, text: '' },
    { start: 3, end: 4, text: '五' },
  ])
  text[0] = 'mutated after snapshot'
  assert.equal(snapshot.lines[0].text, '一二三 四')
  assert.equal(snapshot.anchorIndex, 0)
  assert.equal(snapshot.atBottom, false)
  const tail = snapshotSelection(buffer(6, 4, 5, (row) => text[row]), 2)
  assert.equal(tail.anchorIndex, 3)
  assert.equal(tail.atBottom, true)
  const empty = snapshotSelection(buffer(6, 0, 4, () => ''), 2)
  assert.deepEqual(empty.lines, [])
  assert.equal(empty.anchorIndex, -1)
  assert.deepEqual(initialSelectionWindow(empty), { start: 0, end: 0 })
  assert.deepEqual(remainingSelectionRows(empty, initialSelectionWindow(empty)), { before: 0, after: 0 })
  assert.deepEqual(selectionWindowText(empty, initialSelectionWindow(empty)), { before: '', fromAnchor: '' })
})

test('window text splits at the anchor without adding or losing line breaks', () => {
  const text = ['外', '一', '二', '', '锚', '后', '界外']
  const snapshot = snapshotSelection(buffer(7, 4, 6, (row) => text[row], (row) => row === 2), 2)
  assert.deepEqual(selectionWindowText(snapshot, { start: 1, end: 5 }), {
    before: '一二\n\n', fromAnchor: '锚\n后',
  })
  assert.deepEqual(selectionWindowText(snapshot, { start: 3, end: 4 }), {
    before: '', fromAnchor: '锚',
  })
  const blankAnchor = snapshotSelection(buffer(7, 3, 6, (row) => text[row]), 2)
  assert.deepEqual(selectionWindowText(blankAnchor, { start: 2, end: 5 }), {
    before: '二\n', fromAnchor: '\n锚',
  })
})

test('freeze uses the half-open viewport with separate hard limits for each wrapped edge', () => {
  const snapshot = snapshotSelection(buffer(25_000, 11_000, 24_950), 40)
  assert.equal(snapshot.freezeStart, 1000)
  assert.equal(snapshot.freezeEnd, 13_040)
  assert.equal(snapshot.truncatedBefore, true)
  assert.equal(snapshot.lines.at(-1).start, 13_039)

  const aligned = snapshotSelection(buffer(25_000, 11_000, 24_950, String,
    (row) => row >= 995 && row <= 1000 || row >= 13_040 && row < 13_043), 40)
  assert.equal(aligned.freezeStart, 994)
  assert.equal(aligned.freezeEnd, 13_043)

  const huge = snapshotSelection(buffer(25_000, 11_000, 24_950, () => 'x', () => true), 40)
  assert.equal(huge.freezeStart, 800)
  assert.equal(huge.freezeEnd, 13_240)
  assert.deepEqual(huge.lines, [{ start: 800, end: 13_240, text: 'x'.repeat(12_440) }])
  assert.deepEqual(initialSelectionWindow(huge), { start: 0, end: 1 })
})

test('window aligns to whole lines and reports actual rows within the freeze', () => {
  const snapshot = snapshotSelection(buffer(25_000, 11_000, 24_950, String,
    (row) => row >= 9497 && row <= 9502 || row >= 11_498 && row <= 11_503), 40)
  let window = initialSelectionWindow(snapshot)
  assert.equal(snapshot.lines[window.start].start, 9496)
  assert.equal(snapshot.lines[window.end - 1].end, 11_504)
  assert.deepEqual(remainingSelectionRows(snapshot, window), { before: 8496, after: 1536 })
  window = expandSelectionWindow(snapshot, window, 'after')
  assert.deepEqual(remainingSelectionRows(snapshot, window), { before: 8496, after: 0 })
  window = expandSelectionWindow(snapshot, window, 'before')
  assert.deepEqual(remainingSelectionRows(snapshot, window), { before: 6496, after: 0 })
  for (let i = 0; i < 4; i++) window = expandSelectionWindow(snapshot, window, 'before')
  assert.deepEqual(remainingSelectionRows(snapshot, window), { before: 0, after: 0 })
  assert.equal(snapshot.truncatedBefore, true)
})

test('expanding past the budget still shows an entire long frozen logical line', () => {
  const snapshot = snapshotSelection(buffer(10_000, 5000, 9950, () => 'x',
    (row) => row > 100 && row < 3400 || row > 5600), 40)
  const window = initialSelectionWindow(snapshot)
  const before = expandSelectionWindow(snapshot, window, 'before')
  const after = expandSelectionWindow(snapshot, window, 'after')
  assert.equal(snapshot.lines[before.start].start, 100)
  assert.equal(snapshot.lines[after.end - 1].end, snapshot.freezeEnd)
})

test('contextmenu respects explicit, non-pointer, recent, then device signals in order', () => {
  const now = 2000
  const touch = { source: 'touch', time: now - 100 }
  const keyboard = { source: 'keyboard', time: now - 100 }
  const mouse = { source: 'mouse', time: now - 100 }
  const stale = { source: 'touch', time: now - 1501 }
  const block = (event, prior, coarse = true, anyFine = false) =>
    isTouchContextMenu(event, prior, now, coarse, anyFine)
  assert.ok(block({ pointerType: 'touch' }, keyboard))
  assert.ok(block({ pointerType: 'pen' }, mouse, false, true))
  assert.equal(block({ pointerType: 'mouse' }, touch), false)
  assert.equal(block({ pointerType: '', pointerId: -1 }, touch), false)
  assert.ok(block({}, touch, false, true))
  assert.equal(block({}, keyboard), false)
  assert.equal(block({}, mouse), false)
  assert.ok(block({}, stale))
  assert.equal(block({}, stale, true, true), false)
  assert.ok(block({}, undefined))
  assert.equal(block({}, undefined, false, true), false)
})

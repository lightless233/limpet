import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  clippedSelectionText, expandSelectionWindow, initialSelectionWindow, isTouchContextMenu, remainingSelectionRows,
  dragSelection, edgeScrollDistance, projectCell, selectionLength, selectionOverlay, selectLogicalLines, selectWord, visibleGrid,
  selectionWindowText, snapshotSelection,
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

function selectionFixture() {
  const header = '已连接'
  const beforeAnchor = '甲乙\n'
  const afterAnchor = '丙丁'
  const text = header + beforeAnchor + afterAnchor + 'Ctrl+C'
  const start = header.length
  const anchorOffset = start + beforeAnchor.length
  const end = anchorOffset + afterAnchor.length
  const top = { start: 0 }
  const before = { start }
  const anchor = { start: anchorOffset }
  const after = { start: anchorOffset }
  const bottom = { start: end }
  const root = {}
  const pre = {
    childNodes: [before, anchor, after],
    contains(node) { return node === this || this.childNodes.includes(node) },
  }
  const offset = (node, index) => {
    if (node === pre) return [start, anchorOffset, anchorOffset, end][index]
    return node === root ? [0, text.length][index] : node.start + index
  }

  // Node's test runner has no DOM. Model boundary offsets independently of the clipping code.
  function range(startContainer, startOffset, endContainer, endOffset) {
    return {
      startContainer,
      endContainer,
      get collapsed() { return this.startContainer === this.endContainer && startOffset === endOffset },
      intersectsNode(node) {
        assert.equal(node, pre)
        return offset(this.startContainer, startOffset) < end && offset(this.endContainer, endOffset) > start
      },
      cloneRange() { return range(this.startContainer, startOffset, this.endContainer, endOffset) },
      setStart(node, index) {
        this.startContainer = node
        startOffset = index
      },
      setEnd(node, index) {
        this.endContainer = node
        endOffset = index
      },
      toString() { return text.slice(offset(this.startContainer, startOffset), offset(this.endContainer, endOffset)) },
    }
  }
  return { pre, range, root, top, before, after, bottom }
}

test('copy leaves a selection within the pre to the browser', () => {
  const { pre, range, before, after } = selectionFixture()
  assert.equal(clippedSelectionText(pre, range(before, 1, after, 1)), undefined)
  assert.equal(clippedSelectionText(pre, range(pre, 0, pre, pre.childNodes.length)), undefined)
})

test('copy clips either out-of-bounds endpoint without changing the original range', () => {
  const { pre, range, top, before, after, bottom } = selectionFixture()
  const fromHeader = range(top, 1, after, 1)
  assert.equal(clippedSelectionText(pre, fromHeader), '甲乙\n丙')
  assert.equal(fromHeader.toString(), '连接甲乙\n丙')
  const toFooter = range(before, 1, bottom, 2)
  assert.equal(clippedSelectionText(pre, toFooter), '乙\n丙丁')
  assert.equal(toFooter.toString(), '乙\n丙丁Ct')
})

test('copy clips a page-wide selection to the complete pre text', () => {
  const { pre, range, root, top, bottom } = selectionFixture()
  assert.equal(clippedSelectionText(pre, range(root, 0, root, 1)), '甲乙\n丙丁')
  assert.equal(clippedSelectionText(pre, range(top, 1, bottom, 2)), '甲乙\n丙丁')
})

test('copy leaves ranges outside the pre or touching an edge without text to the browser', () => {
  const { pre, range, top, bottom } = selectionFixture()
  assert.equal(clippedSelectionText(pre, range(top, 0, top, 2)), undefined)
  assert.equal(clippedSelectionText(pre, range(bottom, 1, bottom, 4)), undefined)
  assert.equal(clippedSelectionText(pre, range(top, 0, pre, 0)), undefined)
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

function gridBuffer(lines, viewportY = 0) {
  const cell = (chars = '', width = 1) => ({ getChars: () => chars, getWidth: () => width })
  return {
    length: lines.length, viewportY,
    getNullCell: cell,
    getLine(row) {
      const entry = lines[row]
      return entry && {
        isWrapped: Boolean(entry.wrapped),
        getCell(col) {
          const item = entry.cells[col]
          return Array.isArray(item) ? cell(...item) : cell(item)
        },
      }
    },
  }
}

const gridRow = (text, wrapped = false) => ({ cells: [...text], wrapped })
const p = (x, y) => ({ x, y })
const rect = (left, top, right, bottom) => ({ left, top, right, bottom })

test('projection clamps to partially visible grid cells, including at the right edge', () => {
  const buffer = gridBuffer(Array.from({ length: 8 }, () => gridRow('')), 3)
  const grid = visibleGrid(rect(-20, -15, 80, 65), rect(0, 0, 65, 40), 10, 4, buffer)
  assert.deepEqual(projectCell(grid, -100, -100), p(2, 3))
  assert.deepEqual(projectCell(grid, 100, 100), p(8, 5))
  assert.deepEqual(projectCell(grid, 0, 5), p(2, 4))
  assert.equal(visibleGrid(rect(-20, -15, 80, 65), rect(0, 65, 65, 90), 10, 4, buffer), undefined)
})

test('long press joins wrapped identifiers and selects paths, wide Han cells and blanks', () => {
  const buffer = gridBuffer([
    gridRow('val_name'),
    gridRow('42 /a-b ', true),
    { cells: [['汉', 2], ['', 0], ['字', 2], ['', 0], '。', 'a'] },
  ])
  const word = selectWord(buffer, p(1, 1), 8)
  assert.deepEqual(word, { start: p(0, 0), end: p(2, 1) })
  assert.equal(selectionLength(word, 8), 10)
  assert.deepEqual(selectWord(buffer, p(5, 1), 8), { start: p(3, 1), end: p(7, 1) })
  assert.deepEqual(selectWord(buffer, p(1, 2), 8), { start: p(0, 2), end: p(4, 2) })
  assert.deepEqual(selectWord(buffer, p(7, 2), 8), { start: p(7, 2), end: p(8, 2) })
})

test('dragging across the anchor reverses ends without dropping the touched cell', () => {
  const buffer = gridBuffer([{ cells: ['a', ['汉', 2], ['', 0], 'b'] }, gridRow('next')])
  assert.deepEqual(dragSelection(buffer, p(3, 0), p(2, 0), 4), {
    side: 'start', range: { start: p(1, 0), end: p(3, 0) },
  })
  assert.deepEqual(dragSelection(buffer, p(3, 0), p(3, 0), 4), {
    side: 'end', range: { start: p(3, 0), end: p(4, 0) },
  })
  assert.deepEqual(dragSelection(buffer, p(4, 0), p(0, 1), 4), {
    side: 'end', range: { start: p(0, 1), end: p(1, 1) },
  })
  assert.deepEqual(dragSelection(buffer, p(1, 0), p(1, 0), 4), {
    side: 'end', range: { start: p(1, 0), end: p(3, 0) },
  })
})

test('whole logical lines include wrapped continuations even when end is at cols', () => {
  const buffer = gridBuffer([gridRow('one!'), gridRow('more', true), gridRow('two!'),
    gridRow('more', true), gridRow('stop')])
  assert.deepEqual(selectLogicalLines(buffer, { start: p(1, 1), end: p(4, 2) }, 4), {
    start: p(0, 0), end: p(4, 3),
  })
})

test('overlay follows the transformed grid, hides clipped handles and avoids visible rows', () => {
  const buffer = gridBuffer(Array.from({ length: 30 }, () => gridRow('')), 5)
  const clip = rect(20, 100, 200, 300)
  const screen = rect(0, 96, 200, 296)
  const grid = visibleGrid(screen, clip, 20, 10, buffer)
  const selection = { start: p(1, 9), end: p(20, 9) }
  assert.deepEqual(selectionOverlay(grid, clip, selection), {
    start: undefined, end: p(200, 196), toolbar: p(110, 128),
  })
  const nearTop = { start: p(4, 5), end: p(8, 5) }
  assert.deepEqual(selectionOverlay(grid, clip, nearTop).toolbar, p(86, 164))
  const shifted = visibleGrid(rect(0, 102, 200, 302), clip, 20, 10, buffer)
  assert.deepEqual(selectionOverlay(shifted, clip, selection).end, p(200, 202))
  for (const range of [{ start: p(0, 4), end: p(0, 22) }, { start: p(0, 21), end: p(2, 22) }]) {
    assert.deepEqual(selectionOverlay(grid, clip, range).toolbar, p(110, 104))
  }
})

test('edge speed is four to twenty-four rows per second with capped frame time', () => {
  const clip = rect(0, 100, 300, 500)
  assert.equal(edgeScrollDistance(250, clip, 20, 100), 0)
  assert.equal(edgeScrollDistance(140, clip, 20, 100), -2.56)
  assert.equal(edgeScrollDistance(120, clip, 20, 32), -8.96)
  assert.equal(edgeScrollDistance(80, clip, 20, 100), -15.36)
  assert.equal(edgeScrollDistance(530, clip, 20, 100), 15.36)
  assert.equal(Math.abs(edgeScrollDistance(530, clip, 20, -1)), 0)
})

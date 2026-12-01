import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  dragSelection, edgeScrollDistance, isTouchContextMenu, projectCell, selectionLength, selectionOverlay,
  selectLogicalLines, selectWord, visibleGrid,
} from '../src/terminal-selection.ts'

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
  assert.deepEqual(selectionOverlay(grid, clip, nearTop).toolbar, p(60, 164))
  const shifted = visibleGrid(rect(0, 102, 200, 302), clip, 20, 10, buffer)
  assert.deepEqual(selectionOverlay(shifted, clip, selection).end, p(200, 202))
  for (const range of [{ start: p(0, 4), end: p(0, 22) }, { start: p(0, 21), end: p(2, 22) }]) {
    assert.deepEqual(selectionOverlay(grid, clip, range).toolbar, p(110, 104))
  }
})

test('the last fully visible row keeps both handle anchors at the clipping edge', () => {
  const buffer = gridBuffer(Array.from({ length: 30 }, () => gridRow('')), 5)
  const clip = rect(0, 100, 200, 300)
  const grid = visibleGrid(clip, clip, 20, 10, buffer)
  const selection = { start: p(4, 14), end: p(14, 14) }
  const { start, end } = selectionOverlay(grid, clip, selection)
  assert.deepEqual([start, end], [p(40, 300), p(140, 300)])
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

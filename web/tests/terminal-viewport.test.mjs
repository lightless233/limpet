import assert from 'node:assert/strict'
import { test } from 'node:test'
import { activeContentScrollTop, needsMobileFit } from '../src/terminal-viewport.ts'

test('same-width keyboard and draft height changes preserve rows through the recovery animation', () => {
  const baseline = { width: 363, fontSize: 11 }
  for (const [width, rows] of [[363, 25], [362, 32], [364, 43], [363, 50]]) {
    assert.equal(needsMobileFit(baseline, { width, fontSize: 11 }, rows, 50), false)
  }
  assert.equal(needsMobileFit(baseline, baseline, 51, 50), true)
  assert.equal(needsMobileFit(baseline, baseline, 50, 25), true)
})

test('first attach, width changes and font changes can fit a shorter viewport', () => {
  const baseline = { width: 363, fontSize: 11 }
  assert.equal(needsMobileFit(undefined, baseline, 25, 50), true)
  assert.equal(needsMobileFit(baseline, { ...baseline, width: 800 }, 25, 50), true)
  assert.equal(needsMobileFit(baseline, { ...baseline, fontSize: 12 }, 25, 50), true)
})

test('active row positioning uses the cursor and the last nonempty line in the displayed grid', () => {
  const buffer = (cursorY, content, type = 'normal') => ({
    cursorY, type, baseY: 40,
    getLine(index) {
      assert.ok(index >= 40 && index < 60, 'only inspect current screen rows')
      return { translateToString: () => content[index - 40] ?? '' }
    },
  })
  const top = (cursorY, content, type) => activeContentScrollTop(buffer(cursorY, content, type), 20, 10, 91, 109)
  assert.equal(top(0, { 0: '$ ', 19: ' ' }), 0)
  assert.equal(top(12, { 0: '$ ' }), 39)
  assert.equal(top(0, { 15: 'last output' }), 69)
  assert.equal(top(0, { 19: 'status' }), 109)
  assert.equal(top(0, {}, 'alternate'), 109)
  assert.equal(activeContentScrollTop(buffer(19, {}), 20, 10, 90, 108), 108)
})

test('direct input keeps trailing status lines visible without scrolling the cursor offscreen', () => {
  const buffer = {
    baseY: 0, cursorY: 15, type: 'normal',
    getLine: row => ({ translateToString: () => row === 18 ? 'status' : '' }),
  }
  assert.equal(activeContentScrollTop(buffer, 20, 13, 130, 130, true), 117)
  assert.equal(activeContentScrollTop(buffer, 20, 13, 39, 221, true), 195)
  buffer.type = 'alternate'
  assert.equal(activeContentScrollTop(buffer, 20, 13, 130, 130, true), 130)
  buffer.cursorY = 0
  assert.equal(activeContentScrollTop(buffer, 20, 13, 130, 130, true), 0)
})

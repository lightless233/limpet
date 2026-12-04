import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  canExpandWidth, legacyWidthIsWidest, reconcileWidth, terminalViewport, wantsFullWidth, widthLaunch,
} from '../src/full-width.ts'

test('default full width follows the available columns and yields to an explicit preference', () => {
  assert.equal(wantsFullWidth(null, 79), true)
  assert.equal(wantsFullWidth(null, 80), false)
  assert.equal(wantsFullWidth('false', 42), false)
  assert.equal(wantsFullWidth('true', 180), true)
})

test('explicit adaptive launches avoid starting a new request and locked launch checks the new snapshot', () => {
  assert.equal(widthLaunch('auto', true, null, 42, 80), 'request')
  assert.equal(widthLaunch('adaptive', true, 'true', 42, 120), 'adaptive')
  assert.equal(widthLaunch('adaptiveImmediate', true, 'true', 42, 120), 'adaptive')
  assert.equal(widthLaunch('locked', true, 'false', 100, 160), 'locked')
  assert.equal(widthLaunch('locked', true, 'true', 100, 100), 'fallback')
})

test('keepalive reconciles worker mode and changed preferences without reopening settled adaptive fallback', () => {
  assert.equal(reconcileWidth(false, true, 'true', 'true', 42), 'locked')
  assert.equal(reconcileWidth(true, false, 'true', 'true', 150), 'adaptive')
  assert.equal(reconcileWidth(false, true, 'true', 'false', 42), 'adaptive')
  assert.equal(reconcileWidth(false, false, 'true', 'true', 42), undefined)
  assert.equal(reconcileWidth(false, false, 'false', 'true', 42), 'auto')
  assert.equal(reconcileWidth(true, true, 'true', 'false', 42), 'adaptive')
})

test('viewport columns and rows are bounded and only physical widening can trigger automatic exit', () => {
  assert.deepEqual(terminalViewport(900, 480, 7.5, 16), { cols: 120, rows: 30 })
  assert.deepEqual(terminalViewport(8000, 5000, 8, 16), { cols: 500, rows: 200 })
  assert.deepEqual(terminalViewport(10, 12, 8, 16), { cols: 2, rows: 2 })
  assert.equal(terminalViewport(0, 0, 0, 0), undefined)
  assert.equal(canExpandWidth(900, 900, 140, 120), false)
  assert.equal(canExpandWidth(901, 900, 120, 120), false)
  assert.equal(canExpandWidth(930, 900, 119, 120), false)
  assert.equal(canExpandWidth(930, 900, 120, 120), true)
  assert.equal(canExpandWidth(960, 930, 150, 150), true)
})

test('old workers stay on the existing lock or adaptive paths', () => {
  assert.equal(widthLaunch('auto', false, 'true', 42), 'adaptive')
  assert.equal(widthLaunch('auto', false, 'true', 42, 120), 'legacyLock')
  assert.equal(widthLaunch('auto', false, 'true', 42, 42), 'adaptive')
  assert.equal(widthLaunch('locked', false, 'true', 42, 42, true), 'locked')
  assert.equal(widthLaunch('adaptive', false, 'true', 130, 120), 'adaptive')
  assert.equal(legacyWidthIsWidest(100, 100), true)
  assert.equal(legacyWidthIsWidest(100, 140), false)
  assert.equal(legacyWidthIsWidest(42, 42), false)
})

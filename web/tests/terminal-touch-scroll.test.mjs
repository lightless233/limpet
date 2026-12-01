import assert from 'node:assert/strict'
import { test } from 'node:test'
import { decayVelocity, moveHistory, moveOuterScroll, releaseVelocity, sampleMotion } from '../src/terminal-touch-scroll.ts'

test('release velocity samples the recent motion rather than a long drag or stationary hold', () => {
  const samples = []
  sampleMotion(samples, 0, 0)
  sampleMotion(samples, 100, 10)
  sampleMotion(samples, 160, -120)
  sampleMotion(samples, 200, -80)
  assert.equal(releaseVelocity(samples, 220), -1.6)
  assert.equal(releaseVelocity(samples, 300), 0)
  const slow = [{ time: 200, position: 0 }, { time: 250, position: 3 }]
  assert.equal(releaseVelocity(slow, 250), 0)
})

test('inertial displacement decays across frames and caps a resumed tab frame', () => {
  const longFrame = decayVelocity(-2, 10_000)
  assert.deepEqual(longFrame, decayVelocity(-2, 32))
  let speed = longFrame.speed
  let last = Math.abs(longFrame.delta)
  let frames = 0
  while (speed && frames++ < 100) {
    const step = decayVelocity(speed, 16)
    assert.ok(step.delta < 0 && Math.abs(step.delta) < last)
    speed = step.speed
    last = Math.abs(step.delta)
  }
  assert.ok(frames > 1 && frames < 100)
  assert.equal(speed, 0)
})

test('a single drag moves outer pixels first and transfers the remainder to terminal history', () => {
  const outer = moveOuterScroll(85, 85, -30)
  assert.deepEqual(outer, { top: 55, remaining: 0 })
  const handoff = moveOuterScroll(outer.top, 85, -73)
  assert.deepEqual(handoff, { top: 0, remaining: -18 })
  assert.deepEqual(moveHistory(0, handoff.remaining, 12, 50, 50),
    { lines: -1, offset: -6, atBoundary: false })
})

test('history offset crosses integer rows in both directions and resets at either edge', () => {
  const first = moveHistory(0, 6, 12, 8, 12)
  assert.deepEqual(first, { lines: 0, offset: 6, atBoundary: false })
  assert.deepEqual(moveHistory(first.offset, 10, 12, 8, 12), { lines: 1, offset: 4, atBoundary: false })
  assert.deepEqual(moveHistory(4, -19, 12, 9, 12), { lines: -1, offset: -3, atBoundary: false })
  assert.deepEqual(moveHistory(-5, -9, 12, 1, 12), { lines: -1, offset: 0, atBoundary: true })
  assert.deepEqual(moveHistory(5, 99, 12, 10, 12), { lines: 2, offset: 0, atBoundary: true })
  assert.deepEqual(moveHistory(0, -5, 12, 0, 12), { lines: 0, offset: 0, atBoundary: true })
  assert.deepEqual(moveHistory(0, 5, 12, 12, 12), { lines: 0, offset: 0, atBoundary: true })
})

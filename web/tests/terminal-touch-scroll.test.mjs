import assert from 'node:assert/strict'
import { test } from 'node:test'
import { decayVelocity, moveHistory, releaseVelocity, sampleMotion, stepVerticalScroll } from '../src/terminal-touch-scroll.ts'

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

function scrollState(cells, changes) {
  return { outerTop: 85, outerMax: 85, viewportY: cells, baseY: cells, cellHeight: 12, offset: 0, ...changes }
}

function advance(state, delta) {
  const step = stepVerticalScroll(state, delta)
  state.outerTop = step.outerTop
  state.viewportY += step.lines
  state.offset = step.offset
  return { moved: step.moved, atBoundary: step.atBoundary }
}

test('outer-only drag releases with velocity and continues through several inertial frames', () => {
  const state = scrollState(50, { outerTop: 327, outerMax: 358 })
  const samples = [{ time: 0, position: 0 }]
  for (const time of [20, 40]) {
    assert.deepEqual(advance(state, -16), { moved: true, atBoundary: false })
    sampleMotion(samples, time, -16)
  }
  assert.equal(state.outerTop, 295)
  let speed = releaseVelocity(samples, 40)
  assert.equal(speed, -0.8)
  for (let i = 0; i < 8; i++) {
    const before = state.outerTop
    const frame = decayVelocity(speed, 16)
    assert.deepEqual(advance(state, frame.delta), { moved: true, atBoundary: false })
    assert.ok(state.outerTop < before)
    assert.equal(state.offset, 0)
    speed = frame.speed
  }
  assert.equal(state.viewportY, 50)
})

test('a disabled history hands the full displacement to the outer frame in both directions', () => {
  const state = scrollState(0, { outerTop: 42 })
  for (const [delta, outerTop, atBoundary] of [[-15.5, 26.5, false], [20, 46.5, false], [60, 85, true], [-90, 0, true]]) {
    const step = stepVerticalScroll(state, delta)
    assert.deepEqual([step.outerTop, step.lines, step.offset, step.atBoundary], [outerTop, 0, 0, atBoundary])
    state.outerTop = step.outerTop
  }
})

test('one trajectory continues from outer to history and in reverse back to the outer bottom', () => {
  const state = scrollState(50, { outerTop: 28 })
  const samples = [{ time: 0, position: 0 }]
  for (const [time, delta] of [[20, -20], [40, -26]]) {
    assert.deepEqual(advance(state, delta), { moved: true, atBoundary: false })
    sampleMotion(samples, time, delta)
  }
  assert.deepEqual(state, scrollState(50, { outerTop: 0, viewportY: 49, offset: -6 }))
  assert.equal(releaseVelocity(samples, 40), -1.15)

  const reverseSamples = [{ time: 50, position: 0 }]
  const reverse = 10
  assert.deepEqual(advance(state, reverse), { moved: true, atBoundary: false })
  sampleMotion(reverseSamples, 60, reverse)
  assert.deepEqual(state, scrollState(50, { outerTop: 0, viewportY: 49, offset: 4 }))
  const frame = decayVelocity(releaseVelocity(reverseSamples, 60), 16)
  assert.deepEqual(advance(state, frame.delta), { moved: true, atBoundary: false })
  assert.equal(state.viewportY, 50)
  assert.equal(state.offset, 0)
  assert.ok(Math.abs(state.outerTop - (frame.delta - 8)) < 1e-8)
  assert.deepEqual(advance(state, 100), { moved: true, atBoundary: true })
  assert.deepEqual(state, scrollState(50))
})

test('reverse pullback clears the fractional offset before moving the other layer', () => {
  const state = scrollState(50, { outerTop: 0, offset: -7 })
  assert.deepEqual(advance(state, 4), { moved: true, atBoundary: false })
  assert.equal(state.offset, -3)
  assert.equal(state.outerTop, 0)
  assert.deepEqual(advance(state, 8), { moved: true, atBoundary: false })
  assert.equal(state.offset, 0)
  assert.equal(state.outerTop, 5)

  const top = scrollState(50, { outerTop: 0, viewportY: 0, offset: 7 })
  assert.deepEqual(advance(top, -4), { moved: true, atBoundary: false })
  assert.equal(top.offset, 3)
  assert.deepEqual(advance(top, -8), { moved: true, atBoundary: true })
  assert.equal(top.offset, 0)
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

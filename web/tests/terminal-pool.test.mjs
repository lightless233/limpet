import assert from 'node:assert/strict'
import { test } from 'node:test'
import { isConnectionTimedOut, TerminalPool, TERMINAL_POOL_CAPACITY, WebglRecovery } from '../src/terminal-pool.ts'

const ids = (pool) => pool.mounted.map(({ id }) => id)

function filledPool() {
  const pool = new TerminalPool()
  for (const id of ['A', 'B', 'C', 'D', 'E', 'F']) pool.activate(id, `name-${id}`)
  return pool
}

test('the seventh session evicts the least recently used slot without altering unread state', () => {
  assert.equal(TERMINAL_POOL_CAPACITY, 6)
  const pool = filledPool()
  const unread = new Set(['A'])
  pool.activate('G')
  assert.deepEqual(ids(pool), ['B', 'C', 'D', 'E', 'F', 'G'])
  assert.equal(unread.has('A'), true)
})

test('a hit keeps the same slot and mounted order while promoting it in the LRU', () => {
  const pool = filledPool()
  const original = pool.mounted[0]
  pool.activate('A')
  assert.equal(original.initialName, 'name-A')
  pool.activate('A', 'renamed')
  assert.deepEqual(ids(pool), ['A', 'B', 'C', 'D', 'E', 'F'])
  assert.equal(pool.mounted[0], original)
  assert.equal(original.initialName, 'renamed')
  pool.activate('G')
  assert.deepEqual(ids(pool), ['A', 'C', 'D', 'E', 'F', 'G'])
})

test('background end removes a slot and active end retains it until departure', () => {
  const pool = filledPool()
  pool.leave('C')
  assert.equal(pool.mounted[2].ended, false)
  pool.end('B', 'C')
  pool.remove('B')
  pool.end('C', 'C')
  pool.end('C', 'C')
  assert.deepEqual(ids(pool), ['A', 'C', 'D', 'E', 'F'])
  assert.equal(pool.mounted[1].ended, true)
  pool.leave('C')
  pool.remove('C')
  assert.deepEqual(ids(pool), ['A', 'D', 'E', 'F'])
})

test('auth expiry can discard all background slots with or without an active session', () => {
  const pool = filledPool()
  const current = pool.mounted[2]
  pool.retainActive('C')
  assert.deepEqual(pool.mounted, [current])
  pool.retainActive(undefined)
  assert.deepEqual(pool.mounted, [])
})

test('first dial and reconnect handshake have the same absolute deadline despite pings', () => {
  const dial = { startedAt: 10_000, lastMsgAt: 69_999, ready: false }
  for (const status of ['connecting', 'reconnecting']) {
    assert.equal(isConnectionTimedOut(status, dial, 70_000), false)
    assert.equal(isConnectionTimedOut(status, dial, 70_001), true)
  }
  assert.equal(isConnectionTimedOut('reconnecting', undefined, 70_001), false)
})

test('ready connections use the last incoming frame and terminal states never time out', () => {
  const dial = { startedAt: 10_000, lastMsgAt: 69_999, ready: true }
  assert.equal(isConnectionTimedOut('connected', dial, 129_999), false)
  assert.equal(isConnectionTimedOut('connected', dial, 130_000), true)
  for (const status of ['ended', 'authExpired', 'error']) {
    assert.equal(isConnectionTimedOut(status, dial, 130_000), false)
    assert.equal(isConnectionTimedOut(status, { ...dial, ready: false }, 130_000), false)
  }
})

test('WebGL retries stop after the third failed attach', () => {
  const recovery = new WebglRecovery()
  assert.equal(recovery.onLoss(), 500)
  for (const [delay, next] of [[500, 1500], [1500, 4000], [4000, null]]) {
    assert.equal(recovery.nextDelay(), delay)
    recovery.consumeAttempt()
    assert.equal(recovery.onFailedAttempt(), next)
  }
  assert.equal(recovery.stopped, true)
  assert.equal(recovery.pending, false)
  assert.equal(recovery.onLoss(), null)
})

test('WebGL attempts survive unstable attaches but a healthy third attach can stabilize', () => {
  for (const loseThird of [false, true]) {
    const recovery = new WebglRecovery()
    for (const delay of [500, 1500, 4000]) {
      assert.equal(recovery.onLoss(), delay)
      recovery.consumeAttempt()
      recovery.onAttached()
      assert.equal(recovery.hasAttempts, true)
      assert.equal(recovery.stopped, false)
      assert.equal(recovery.pending, false)
      assert.equal(recovery.nextDelay(), null)
    }
    if (loseThird) {
      assert.equal(recovery.onLoss(), null)
      assert.equal(recovery.stopped, true)
    } else {
      recovery.onStable()
      assert.equal(recovery.hasAttempts, false)
      assert.equal(recovery.onLoss(), 500)
    }
  }
})

test('visibility and activation can read the same backoff without consuming an attempt', () => {
  const recovery = new WebglRecovery()
  assert.equal(recovery.onLoss(), 500)
  assert.equal(recovery.nextDelay(), 500)
  assert.equal(recovery.nextDelay(), 500)
  assert.equal(recovery.hasAttempts, false)
  recovery.consumeAttempt()
  assert.equal(recovery.onFailedAttempt(), 1500)
  assert.equal(recovery.nextDelay(), 1500)
  recovery.cancel()
  assert.equal(recovery.pending, false)
  assert.equal(recovery.nextDelay(), null)
  assert.equal(recovery.hasAttempts, true)
})

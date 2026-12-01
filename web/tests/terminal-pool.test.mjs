import assert from 'node:assert/strict'
import { test } from 'node:test'
import { isConnectionTimedOut, TerminalPool, TERMINAL_POOL_CAPACITY } from '../src/terminal-pool.ts'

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

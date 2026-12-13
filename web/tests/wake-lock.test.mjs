import assert from 'node:assert/strict'
import { getEventListeners } from 'node:events'
import { test } from 'node:test'
import { createWakeLock } from '../src/wake-lock.ts'

function setup({ standalone = false, ios = false, stored = null, visibility = 'visible', supported = true } = {}) {
  const document = Object.assign(new EventTarget(), { visibilityState: visibility })
  const requests = []
  const writes = []
  const wakeLock = {
    request(type) {
      const pending = Promise.withResolvers()
      requests.push({ type, ...pending })
      return pending.promise
    },
  }
  const lock = createWakeLock({
    document,
    navigator: { standalone: ios, wakeLock: supported ? wakeLock : undefined },
    matchMedia: query => ({ matches: standalone && query === '(display-mode: standalone)' }),
    localStorage: {
      getItem: key => key === 'limpet.wakeLock' ? stored : null,
      setItem: (key, value) => writes.push([key, value]),
    },
  })
  lock.initWakeLock()
  return {
    ...lock, requests, writes,
    fire: type => document.dispatchEvent(new Event(type)),
    visibility(state) {
      document.visibilityState = state
      document.dispatchEvent(new Event('visibilitychange'))
    },
    listeners: () => ['pointerup', 'keydown'].map(type => getEventListeners(document, type).length),
  }
}

async function grant(request) {
  const sentinel = new EventTarget()
  sentinel.releases = 0
  sentinel.release = async () => { sentinel.releases++ }
  request.resolve(sentinel)
  await request.promise
  return sentinel
}

async function deny(request) {
  request.reject(new Error('denied'))
  await assert.rejects(request.promise, /denied/)
}

test('standalone and iOS default on, tabs default off, and saved choices override both without writing', () => {
  for (const [options, expected] of [
    [{}, false], [{ standalone: true }, true], [{ ios: true }, true],
    [{ stored: 'true' }, true], [{ standalone: true, stored: 'false' }, false],
  ]) {
    const lock = setup(options)
    assert.equal(lock.wakeLockEnabled.value, expected)
    assert.deepEqual(lock.requests.map(r => r.type), expected ? ['screen'] : [])
    assert.deepEqual(lock.writes, [])
  }
})

test('only explicit changes persist, with one pending or held lock and immediate release on disable', async () => {
  const lock = setup()
  lock.setWakeLockEnabled(false)
  lock.setWakeLockEnabled(true)
  lock.visibility('visible')
  const held = await grant(lock.requests[0])
  lock.visibility('visible')
  lock.setWakeLockEnabled(true)
  assert.deepEqual(lock.requests.map(r => r.type), ['screen'])
  lock.setWakeLockEnabled(false)
  assert.equal(held.releases, 1)
  assert.deepEqual(lock.writes, [['limpet.wakeLock', 'true'], ['limpet.wakeLock', 'false']])
  lock.visibility('visible')
  assert.equal(lock.requests.length, 1)
})

for (const change of ['disable', 'hide']) {
  test(`a request that completes after ${change} releases its lock immediately`, async () => {
    const lock = setup({ standalone: true })
    if (change === 'disable') lock.setWakeLockEnabled(false)
    else lock.visibility('hidden')
    const late = await grant(lock.requests[0])
    assert.equal(late.releases, 1)
    assert.equal(lock.requests.length, 1)
    if (change === 'disable') lock.setWakeLockEnabled(true)
    else lock.visibility('visible')
    assert.equal(lock.requests.length, 2)
  })
}

test('hidden startup waits for visibility, system release waits for the next visible event', async () => {
  const lock = setup({ stored: 'true', visibility: 'hidden' })
  assert.equal(lock.requests.length, 0)
  lock.visibility('visible')
  const held = await grant(lock.requests[0])
  held.dispatchEvent(new Event('release'))
  assert.equal(lock.requests.length, 1)
  lock.visibility('visible')
  assert.equal(lock.requests.length, 2)
})

test('a delayed release event from the previous lock cannot clear its replacement', async () => {
  const lock = setup({ ios: true })
  const old = await grant(lock.requests[0])
  lock.visibility('hidden')
  lock.visibility('visible')
  const current = await grant(lock.requests[1])
  old.dispatchEvent(new Event('release'))
  lock.setWakeLockEnabled(false)
  assert.equal(current.releases, 1)
})

for (const gesture of ['pointerup', 'keydown']) {
  test(`first automatic denial retries on ${gesture} only once, even after further denials`, async () => {
    const lock = setup({ ios: true })
    await deny(lock.requests[0])
    assert.deepEqual(lock.listeners(), [1, 1])
    lock.fire(gesture)
    assert.deepEqual(lock.listeners(), [0, 0])
    await deny(lock.requests[1])
    lock.fire('pointerup')
    lock.fire('keydown')
    assert.equal(lock.requests.length, 2)
    lock.visibility('visible')
    await deny(lock.requests[2])
    assert.deepEqual(lock.listeners(), [0, 0])
  })
}

test('disabling removes both gesture listeners and prevents a late denial from installing them', async () => {
  for (const beforeDenial of [false, true]) {
    const lock = setup({ standalone: true })
    if (beforeDenial) lock.setWakeLockEnabled(false)
    await deny(lock.requests[0])
    if (!beforeDenial) lock.setWakeLockEnabled(false)
    assert.deepEqual(lock.listeners(), [0, 0])
    lock.fire('keydown')
    assert.equal(lock.requests.length, 1)
  }
})

test('a gesture while hidden consumes the retry without requesting a lock', async () => {
  const lock = setup({ ios: true })
  await deny(lock.requests[0])
  lock.visibility('hidden')
  lock.fire('pointerup')
  assert.deepEqual(lock.listeners(), [0, 0])
  assert.equal(lock.requests.length, 1)
})

test('reselecting the default on retries a denied request without saving a preference or duplicating locks', async () => {
  const lock = setup({ standalone: true })
  await deny(lock.requests[0])
  lock.setWakeLockEnabled(true)
  assert.deepEqual(lock.requests.map(r => r.type), ['screen', 'screen'])
  lock.setWakeLockEnabled(true)
  await grant(lock.requests[1])
  lock.setWakeLockEnabled(true)
  assert.equal(lock.requests.length, 2)
  assert.deepEqual(lock.writes, [])
})

test('manual denial and unsupported browsers do not install gesture retries', async () => {
  const tab = setup()
  tab.setWakeLockEnabled(true)
  await deny(tab.requests[0])
  assert.deepEqual(tab.listeners(), [0, 0])
  const unsupported = setup({ ios: true, supported: false })
  assert.equal(unsupported.wakeLockSupported, false)
  unsupported.visibility('visible')
  assert.equal(unsupported.requests.length, 0)
  assert.deepEqual(unsupported.listeners(), [0, 0])
})

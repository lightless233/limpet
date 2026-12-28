import assert from 'node:assert/strict'
import { setImmediate, setTimeout } from 'node:timers/promises'
import { test } from 'node:test'
import { tabAttention } from '../src/attention.ts'
import { terminalIme } from '../src/terminal-ime.ts'
import { formatCompactTime, treeBranches, formatRelativeTime, groupSessions, workspaceSessionIds, undeliveredTask, parseValidTime, useSessions } from '../src/sessions.ts'

const status = (id, statusSeq, state, attentionSeq = 0) => ({
  id, statusSeq, attentionSeq,
  harness: 'codex',
  status: state ? { state, updatedAt: statusSeq } : null,
})
const row = (id, fields = {}) => ({ id, name: id, created: '2026-11-30T00:00:00Z', attached: false, ...fields })
const seenKey = 'limpet.seen-status'

function browser(t) {
  const document = new EventTarget()
  const window = new EventTarget()
  document.visibilityState = 'visible'
  let focused = false
  let active
  document.hasFocus = () => focused
  window.setTimeout = globalThis.setTimeout
  window.setInterval = globalThis.setInterval
  const sockets = []
  const lists = []
  const writes = []
  const auth = []
  const orderReads = []
  const workspaceCloses = []
  const requests = []
  const storage = new Map()
  class Socket {
    static OPEN = 1
    readyState = Socket.OPEN
    sent = []
    constructor(url) {
      assert.equal(url, 'ws://limpet.test/api/ws/events')
      sockets.push(this)
    }
    send(payload) { this.sent.push(JSON.parse(payload)) }
    message(body) { this.onmessage?.({ data: JSON.stringify(body) }) }
    disconnect(code = 1006) { this.onclose?.({ code }) }
    close() { this.readyState = 3 }
  }

  const globals = {
    document, window, location: { protocol: 'http:', host: 'limpet.test' }, WebSocket: Socket,
    sessionStorage: { getItem: (key) => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value) },
    fetch: (path, init) => {
      assert.equal(init.redirect, 'manual')
      requests.push(path)
      if (path === '/api/order') {
        if (init.method === 'PUT') return Promise.resolve(Response.json(JSON.parse(init.body)))
        return orderReads.shift() ?? Promise.resolve(Response.json({ workspaces: [], sessions: {} }))
      }
      const response = Promise.withResolvers()
      if (path === '/api/settings') auth.push({ ...response, signal: init.signal })
      else if (path.endsWith('/seen')) writes.push({ ...response, path, body: JSON.parse(init.body) })
      else if (path === '/api/workspaces/close') workspaceCloses.push({ ...response, body: JSON.parse(init.body) })
      else {
        assert.equal(path, '/api/term')
        lists.push({ reply: (items, status = 200) => response.resolve(Response.json(items, { status })) })
      }
      return response.promise
    },
  }
  const originals = Object.keys(globals).map((key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)])
  for (const [key, value] of Object.entries(globals)) {
    Object.defineProperty(globalThis, key, { value, configurable: true, writable: true })
  }
  let stop
  t.after(() => {
    stop?.()
    for (const [key, descriptor] of originals) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor)
      else delete globalThis[key]
    }
  })

  return {
    sockets, lists, writes, auth, requests, storage, orderReads, workspaceCloses,
    connect(store) {
      stop?.()
      stop = store.startAutoRefresh(() => active)
      return sockets.at(-1)
    },
    setActive(store, id) {
      active = id
      store.syncFocus(id)
    },
    focus(next) {
      focused = next
      window.dispatchEvent(new Event(next ? 'focus' : 'blur'))
    },
    online() { window.dispatchEvent(new Event('online')) },
    seen() { return JSON.parse(storage.get(seenKey) ?? 'null') },
  }
}

test('historical unread survives HTTP, first snapshot and reload without a sweep', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  const initial = store.refresh({ silent: true })
  const historical = status('a', 2, 'done', 2)
  env.lists[0].reply([row('a', historical)])
  await initial
  assert.equal(env.seen(), null)
  assert.deepEqual([...store.unread.value], ['a'])
  assert.equal(store.completions.size, 0)

  ws.message({ type: 'snapshot', items: [historical] })
  assert.equal(env.seen(), null)
  assert.deepEqual([...store.unread.value], ['a'])
  assert.equal(store.completions.size, 0)
  const fresh = status('a', 3, 'done', 3)
  ws.message({ type: 'status', ...fresh })
  assert.deepEqual([...store.unread.value], ['a'])
  assert.equal(store.completions.get('a'), 3)
  ws.message({ type: 'status', ...status('a', 4, 'blocked', 4) })
  ws.message({ type: 'status', ...status('a', 5, 'done', 2), seenSeq: 2 })
  assert.equal(store.unread.value.size, 0)
  assert.equal(store.completions.has('a'), false)

  ws.message({ type: 'status', ...fresh, statusSeq: 6 })
  const reloaded = useSessions()
  const reloadWS = env.connect(reloaded)
  reloadWS.message({ type: 'snapshot', items: [{ ...fresh, statusSeq: 6 }] })
  assert.deepEqual([...reloaded.unread.value], ['a'])
  assert.equal(reloaded.completions.size, 0)
  assert.equal(env.seen(), null)
})

test('empty first snapshot fixes the baseline and later snapshots count new alerts', (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  assert.equal(env.seen(), null)

  ws.disconnect(4001)
  assert.equal(env.auth.length, 1)
  env.online()
  const again = env.sockets[1]
  again.message({ type: 'snapshot', items: [status('b', 2, 'error', 1)] })
  assert.equal(env.auth[0].signal.aborted, true)
  assert.deepEqual([...store.unread.value], ['b'])
  again.message({ type: 'ping' })
  assert.deepEqual(again.sent, [{ type: 'pong' }])
  again.message({ type: 'session_ended', id: 'b' })
  assert.equal(store.unread.value.size, 0)
})

test('focus without a message, opening an unread row, and foreground receipt all persist seen', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  const initial = store.refresh({ silent: true })
  env.lists[0].reply([row('a'), row('b')])
  await initial

  env.setActive(store, 'a')
  ws.message({ type: 'status', ...status('a', 1, 'done', 1) })
  assert.deepEqual([...store.unread.value], ['a'])
  env.focus(true)
  assert.equal(store.unread.value.size, 0)
  assert.equal(env.seen().seen.a, 1)
  env.focus(false)
  assert.equal(store.unread.value.size, 0)

  ws.message({ type: 'status', ...status('b', 1, 'blocked', 3) })
  store.markSeen('b') // The list click marks seen even before focus changes.
  env.setActive(store, 'b')
  assert.equal(store.unread.value.size, 0)
  assert.equal(env.seen().seen.b, 3)
  env.focus(true)
  ws.message({ type: 'status', ...status('b', 2, 'done', 4) })
  assert.equal(store.completions.get('b'), 4)
  assert.equal(env.seen().seen.b, 4)
  env.focus(false)
  assert.equal(store.unread.value.size, 0)
})

test('a slow old HTTP list cannot roll back a clear or revive an ended session', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  const first = store.refresh({ silent: true })
  const a = row('a', status('a', 2, 'done', 1))
  const b = row('b', status('b', 2, 'blocked', 1))
  const c = row('c', status('c', 2, 'error', 1))
  env.lists[0].reply([a, b, c])
  await first
  assert.equal(store.unread.value.size, 3)
  const delayed = store.refresh()
  ws.message({ type: 'status', ...status('a', 3, null), harness: '' })
  ws.message({ type: 'session_ended', id: 'b' })
  store.endSession('c')
  assert.equal(store.unread.value.size, 0)
  env.lists[1].reply([a, b, c])
  await delayed
  assert.deepEqual(store.sessions.value.map((s) => [s.id, s.status, s.harness, s.statusSeq]), [['a', null, '', 3]])
  assert.equal(store.unread.value.size, 0)
})

test('snapshot absence removes only IDs known at connect and shields them from a slow GET', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  const existing = store.refresh({ silent: true })
  const old = row('old', status('old', 2, 'done', 1))
  env.lists[0].reply([old])
  await existing
  assert.equal(store.unread.value.size, 1)
  ws.disconnect()
  env.online()
  const again = env.sockets[1]
  env.lists[1].reply([old, row('new-shell', { cmd: 'bash' })])
  await setImmediate()
  const delayed = store.refresh()
  again.message({ type: 'snapshot', items: [] })
  assert.deepEqual(store.sessions.value.map((s) => s.id), ['new-shell'])
  assert.equal(store.unread.value.size, 0)
  env.lists[2].reply([old, row('new-shell', { cmd: 'bash' })])
  await delayed
  assert.deepEqual(store.sessions.value.map((s) => s.id), ['new-shell'])
})

test('unknown IDs schedule one follow-up list and merge their highest WS status', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  const initial = store.refresh({ silent: true })
  ws.message({ type: 'status', ...status('a', 2, 'working') })
  ws.message({ type: 'status', ...status('a', 4, 'done', 2) })
  ws.message({ type: 'status', ...status('a', 1, 'idle') })
  assert.equal(env.lists.length, 1)
  assert.equal(store.refreshing.value, false)
  env.lists[0].reply([])
  await initial
  assert.equal(env.lists.length, 2)
  env.lists[1].reply([row('a', status('a', 3, 'blocked', 1))])
  await setImmediate()
  assert.equal(env.lists.length, 2)
  assert.equal(store.sessions.value[0].statusSeq, 4)
  assert.equal(store.sessions.value[0].status.state, 'done')
})

test('adjacent visibility and focus coalesce while an unknown WS ID still queues a refill', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  const returnToPage = () => {
    document.visibilityState = 'hidden'
    document.dispatchEvent(new Event('visibilitychange'))
    env.focus(false)
    document.visibilityState = 'visible'
    document.dispatchEvent(new Event('visibilitychange'))
    env.focus(true)
  }

  returnToPage()
  assert.equal(env.lists.length, 1)
  env.lists[0].reply([])
  await setImmediate()
  assert.deepEqual(env.requests, ['/api/order', '/api/term'])

  returnToPage()
  ws.message({ type: 'status', ...status('new', 1, 'idle') })
  assert.equal(env.lists.length, 2)
  env.lists[1].reply([])
  await setImmediate()
  assert.equal(env.lists.length, 3)
  env.lists[2].reply([row('new')])
  await setImmediate()
  assert.equal(store.sessions.value[0].status.state, 'idle')
  assert.equal(env.lists.length, 3)
})

for (const manualFirst of [true, false]) {
  test(`silent/manual completion order, manual first=${manualFirst}`, async (t) => {
    const env = browser(t)
    const store = useSessions()
    const silent = store.refresh({ silent: true })
    assert.equal(store.refreshing.value, false)
    const manual = store.refresh()
    assert.equal(store.refreshing.value, true)
    if (manualFirst) {
      env.lists[1].reply([row('manual')])
      await manual
      assert.equal(store.refreshing.value, false)
      env.lists[0].reply([row('silent')])
      await silent
    } else {
      env.lists[0].reply([row('silent')])
      await silent
      assert.equal(store.refreshing.value, true)
      env.lists[1].reply([row('manual')])
      await manual
    }
    assert.equal(store.refreshing.value, false)
    assert.deepEqual(store.sessions.value.map((s) => s.id), ['manual'])
    const next = store.refresh({ silent: true })
    assert.equal(env.lists.length, 3)
    env.lists[2].reply([row('current')])
    await next
    assert.equal(store.sessions.value[0].id, 'current')
  })
}

test('auth redirect cancels the event retry and closes any in-progress socket', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  ws.disconnect()
  assert.equal(env.auth.length, 1)
  assert.deepEqual(env.requests, ['/api/settings'])
  env.online()
  assert.equal(env.sockets.length, 2)
  env.auth[0].resolve({ type: 'opaqueredirect' })
  await setImmediate()
  assert.equal(store.authExpired.value, true)
  assert.equal(env.sockets[1].readyState, 3)
  assert.equal(env.auth[0].signal.aborted, true)
  env.online()
  assert.equal(env.sockets.length, 2)
})

test('visibility and online recovery leave a healthy socket alone and replace a silent one', (t) => {
  const env = browser(t)
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const store = useSessions()
  const ws = env.connect(store)
  ws.message({ type: 'snapshot', items: [] })
  document.visibilityState = 'hidden'
  document.dispatchEvent(new Event('visibilitychange'))
  assert.equal(ws.readyState, 1)
  now += 50_000
  ws.message({ type: 'ping' })
  env.online()
  assert.equal(env.sockets.length, 1)
  now += 61_000
  document.visibilityState = 'visible'
  document.dispatchEvent(new Event('visibilitychange'))
  assert.equal(env.sockets.length, 2)
  assert.equal(ws.readyState, 3)
  assert.equal(env.auth.length, 1)
})

test('favicon uses newest unread count and restores the SVG type', async () => {
  const attrs = new Map()
  const doc = { title: '', querySelector: () => ({ setAttribute: (key, value) => attrs.set(key, value) }) }
  const image = Promise.withResolvers()
  let builds = 0
  const render = tabAttention(doc, () => { builds++; return image.promise })
  render(0)
  render(1)
  assert.equal(doc.title, '(1) Limpet')
  render(0)
  image.resolve({ href: 'data:image/png;base64,cG5n', type: 'image/png' })
  await setImmediate()
  assert.deepEqual(Object.fromEntries(attrs), { type: 'image/svg+xml', href: '/limpet.svg' })
  assert.equal(doc.title, 'Limpet')
  render(3)
  assert.equal(builds, 1)
  assert.equal(doc.title, '(3) Limpet')
  assert.equal(attrs.get('type'), 'image/png')
  render(0)
  assert.equal(attrs.get('type'), 'image/svg+xml')

  const fallback = tabAttention({ ...doc, createElement: () => ({ getContext: () => null }) })
  fallback(1)
  await setImmediate()
  assert.equal(attrs.get('type'), 'image/svg+xml')
  assert.match(attrs.get('href'), /^data:image\/svg\+xml,/)
})

test('harness Shift+Enter respects modifiers, key event type, and IME flush generations', async () => {
  const textarea = new EventTarget()
  const sent = []
  const input = terminalIme(new EventTarget(), textarea, {
    coarsePointer: { matches: false },
    sendControl: (data) => sent.push(data),
    commitText: () => assert.fail('Shift+Enter must not commit text'),
  })
  const key = (options = {}) => ({
    type: 'keydown', key: 'Enter', shiftKey: true, isComposing: false,
    preventDefault() { this.prevented = true },
    ...options,
  })
  assert.equal(input.handle(key(), undefined), true)
  assert.equal(input.handle(key(), ''), true)
  const down = key()
  assert.equal(input.handle(down, 'codex'), false)
  assert.equal(down.prevented, true)
  assert.equal(input.handle(key({ type: 'keypress' }), 'agy'), false)
  assert.equal(input.handle(key({ type: 'keyup' }), 'codex'), true)
  for (const field of ['ctrlKey', 'altKey', 'metaKey', 'isComposing']) {
    assert.equal(input.handle(key({ [field]: true }), 'codex'), true)
  }
  assert.equal(input.handle(key({ keyCode: 229 }), 'codex'), true)
  assert.equal(input.handle(key({ shiftKey: false }), 'codex'), true)

  textarea.dispatchEvent(new Event('compositionstart'))
  assert.equal(input.handle(key(), 'codex'), true)
  textarea.dispatchEvent(new Event('compositionend'))
  await Promise.resolve()
  assert.equal(input.handle(key(), 'codex'), true)
  await setTimeout(0)
  assert.equal(input.handle(key(), 'codex'), true)
  textarea.dispatchEvent(new Event('compositionstart'))
  await setTimeout(5)
  assert.equal(input.handle(key(), 'codex'), true)
  textarea.dispatchEvent(new Event('compositionend'))
  await setTimeout(10)
  assert.equal(input.handle(key(), 'agy'), false)
  assert.deepEqual(sent, ['\x1b[13;2u', '\x1b[13;2u'])
  input.dispose()
})

test('relative activity time uses elapsed seconds and local calendar dates at the boundaries', () => {
  const date = new Date(2026, 5, 20, 12)
  const iso = date.toISOString()
  assert.equal(parseValidTime(iso), +date)
  assert.equal(parseValidTime(undefined), undefined)
  assert.equal(parseValidTime('bad date'), undefined)
  assert.equal(formatRelativeTime('bad date', +date), '')
  for (const [ms, expected] of [
    [-1000, '刚刚'], [0, '刚刚'], [59999, '刚刚'], [60000, '1 分钟前'],
    [3599999, '59 分钟前'], [3600000, '1 小时前'], [86399999, '23 小时前'],
    [86400000, '1 天前'], [604799999, '6 天前'], [604800000, '6/20'],
  ]) assert.equal(formatRelativeTime(iso, +date + ms), expected)
  assert.equal(formatRelativeTime(iso, +new Date(2027, 0, 1)), '2026/6/20')
})

test('activity sorting handles legacy rows and uses created and id to break ties', () => {
  const older = '2026-12-02T00:00:01Z'
  const newer = '2026-12-02T00:00:02Z'
  const activity = '2026-12-02T00:00:03.125Z'
  const a = row('a', { created: older, lastActive: activity })
  const b = row('b', { created: newer, lastActive: activity })
  const c = row('c', { created: newer, lastActive: activity })
  const legacy = row('legacy', { created: newer, lastActive: 'bad date' })
  const quiet = row('quiet', { created: older, cwd: '~/quiet' })
  const group = row('group', { created: older, lastActive: activity, cwd: '~/group' })
  const list = [a, c, legacy, b, quiet, group]
  const ids = (groups) => groups.find(({ key }) => key === '').items.map(({ id }) => id)
  assert.deepEqual(ids(groupSessions(list)), ['b', 'c', 'a', 'legacy'])
  assert.deepEqual(groupSessions(list).map(({ key }) => key), ['', '~/group', '~/quiet'])
  const ordered = groupSessions(list, { workspaces: ['~/quiet', '~/group', ''], sessions: { '': ['a', 'c', 'b', 'legacy'] } })
  assert.deepEqual(ordered.map(({ key }) => key), ['~/quiet', '~/group', ''])
  assert.deepEqual(ids(ordered), ['a', 'c', 'b', 'legacy'])
})

test('dynamic groups use checkout keys and sort tmp like every other directory', () => {
  assert.deepEqual(groupSessions([]), [])
  const sessions = [
    row('a', { cwd: '~/work/api/src', workspace: '~/work/api' }),
    row('b', { cwd: '~/personal/api' }),
    row('c', { cwd: '/tmp', created: '2026-12-02T00:00:00Z' }),
    row('d', { cwd: '/tmp/sub' }),
    row('e', { cwd: '~/foo/tmp' }),
    row('f', { cwd: '~/foo/~' }),
    row('g', { cwd: '/previous', workspace: '' }),
  ]
  const groups = groupSessions(sessions)
  assert.equal(groups[0].key, '/tmp')
  assert.deepEqual(Object.fromEntries(groups.map(group => [group.key, group.title])), {
    '~/work/api': 'work/api', '~/personal/api': 'personal/api', '/tmp': '/tmp',
    '/tmp/sub': 'sub', '~/foo/tmp': 'foo/tmp', '~/foo/~': 'foo/~', '': '~',
  })
  const manual = { workspaces: ['', '/tmp', '/tmp/sub'], sessions: {} }
  const list = sessions.slice(2, 4).concat(sessions[6])
  assert.deepEqual(groupSessions(list, manual).map(g => g.key), manual.workspaces)
  assert.deepEqual(groupSessions(list, undefined, { frozen: manual }).map(g => g.key), manual.workspaces)
  assert.equal(groupSessions([sessions[2]])[0].title, 'tmp')
  assert.deepEqual(workspaceSessionIds(sessions, '~/work/api'), ['a'])
})

test('events move a session home and a lower first snapshot requests fresh metadata', async t => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  const initial = store.refresh()
  const item = row('a', { statusSeq: 5, cwd: '/repo/src', workspace: '/repo', cmd: 'sh' })
  env.lists[0].reply([item])
  await initial
  ws.message({ type: 'snapshot', items: [{ id: 'a', statusSeq: 2 }] })
  assert.equal(env.lists.length, 2)
  assert.equal(store.sessions.value[0].workspace, '/repo')
  env.lists[1].reply([item])
  await setImmediate()
  ws.message({ type: 'status', id: 'a', statusSeq: 6, workspace: '', cwd: '~', cmd: 'codex' })
  ws.message({ type: 'status', id: 'a', statusSeq: 7 })
  ws.message({ type: 'status', ...item })
  assert.deepEqual(groupSessions(store.sessions.value).map(g => g.key), [''])
  assert.equal(store.sessions.value[0].cwd, '~')
  assert.equal(store.sessions.value[0].cmd, 'codex')
})

test('workspace close suppresses stale order and session reads before another drag', async (t) => {
  const env = browser(t)
  const ended = []
  const store = useSessions(id => ended.push(id))
  const workspace = { key: '/tmp' }
  const old = { workspaces: ['/tmp', '/other'], sessions: { '/tmp': ['a'], '/other': ['z'] } }
  env.orderReads.push(Promise.resolve(Response.json(old)))
  const session = row('a', { cwd: workspace.key })

  const initial = store.refresh()

  env.lists[0].reply([session])
  await initial
  await setImmediate()
  assert.deepEqual(store.order.value, old)
  const late = Promise.withResolvers()
  env.orderReads.push(late.promise, late.promise)

  const stale = store.refresh()
  const closing = store.closeWorkspace(workspace.key, [session.id])
  assert.deepEqual(env.workspaceCloses[0].body, { key: workspace.key, expectedSessionIds: ['a'] })
  const duringClose = store.refresh()
  env.workspaceCloses[0].resolve(Response.json({ closedIds: ['a'], removed: true }))
  assert.equal(await closing, true)
  assert.deepEqual(ended, ['a'])
  assert.deepEqual(store.sessions.value, [])
  late.resolve(Response.json(old))
  await setImmediate()
  assert.deepEqual(store.order.value, { workspaces: ['/other'], sessions: { '/other': ['z'] } })
  await store.saveOrder({ ...store.order.value, workspaces: ['/other', '/new'] })
  assert.deepEqual(store.order.value.sessions, { '/other': ['z'] })
  env.lists[1].reply([session])
  env.lists[2].reply([session])
  await Promise.all([stale, duringClose])
  assert.equal(env.lists.length, 4)
  assert.deepEqual(store.sessions.value, [])
  env.lists[3].reply([])
  await setImmediate()
})

test('workspace close reconciles confirmed IDs even on a failed final cleanup', async (t) => {
  const env = browser(t)
  const ended = []
  const store = useSessions((id) => ended.push(id))
  const closing = store.closeWorkspace('~/project', ['a'])
  env.workspaceCloses[0].resolve(Response.json({ closedIds: ['a'], removed: false, error: '清理失败' }, { status: 500 }))
  await assert.rejects(closing, /清理失败/)
  assert.deepEqual(ended, ['a'])
  env.lists[0].reply([])
  await setImmediate()
})

test('root order moves a whole subtree; closing uses actual directories', () => {
  const root = row('root', { cwd: '/a' })
  const child = row('child', { parent: 'root', cwd: '/b' })
  const grand = row('grand', { parent: 'child', cwd: '/c' })
  const other = row('other', { cwd: '/a' })
  const all = [grand, other, root, child]
  const grouped = (order) => groupSessions(all, { workspaces: [], sessions: { '/a': order } })[0].items
  assert.deepEqual(grouped(['root', 'other']).map(s => s.id), ['root', 'child', 'grand', 'other'])
  assert.deepEqual(grouped(['grand', 'other', 'root']).map(s => [s.id, !!s.child]),
    [['other', false], ['root', false], ['child', true], ['grand', true]])
  assert.deepEqual(workspaceSessionIds(all, '/a'), ['other', 'root'])
  assert.deepEqual(workspaceSessionIds(all, '/b'), ['child'])
  assert.deepEqual(groupSessions([grand, child]).map(g => [g.key, g.items.map(s => s.id)]), [['/b', ['child', 'grand']]])
  const cycle = groupSessions([row('a', { parent: 'b' }), row('b', { parent: 'a' }), row('c', { parent: 'c' })])
  assert.deepEqual(cycle.flatMap(g => g.items.map(s => s.id)).sort(), ['a', 'b', 'c'])
})

test('explicit turns coalesce, retry after failure and merge server reads monotonically', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  const item = { ...status('a', 9, 'done', 4), seenSeq: 2 }
  ws.message({ type: 'snapshot', items: [item, status('b', 1, 'blocked', 0)] })
  env.lists[0].reply([row('a', item), row('b', status('b', 1, 'blocked', 0))])
  await setImmediate()
  assert.deepEqual([...store.unread.value], ['a'])
  store.markSeen('b')
  store.markSeen('a')
  env.setActive(store, 'a')
  env.focus(true)
  assert.equal(env.writes.length, 1)
  assert.equal(env.writes[0].path, '/api/term/a/seen')
  assert.deepEqual(env.writes[0].body, { turn: 4 })
  env.writes[0].resolve(Response.json({}, { status: 503 }))
  await setImmediate()
  store.markSeen('a')
  assert.equal(env.writes.length, 2)
  env.writes[1].resolve(Response.json({ seenSeq: 4 }))
  await setImmediate()
  env.focus(false)
  ws.message({ type: 'status', ...status('a', 10, 'done', 5), seenSeq: 3 })
  assert.equal(store.sessions.value[0].seenSeq, 4)
  assert.deepEqual([...store.unread.value], ['a'])
  ws.message({ type: 'status', ...status('a', 11, 'done', 5), seenSeq: 5 })
  assert.equal(store.unread.value.size, 0)
})

test('gateway restart resets status version, replaces old HTTP and keeps polling available', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  const old = row('a', status('a', 98, 'working'))
  ws.message({ type: 'snapshot', items: [old] })
  env.lists[0].reply([old])
  await setImmediate()
  ws.disconnect()
  env.online()
  const next = env.sockets[1]
  next.message({ type: 'backend', available: true })
  next.message({ type: 'snapshot', items: [{ ...status('a', 1, 'done', 6), parent: 'p' }] })
  assert.equal(store.sessions.value[0].statusSeq, 1)
  assert.equal(store.sessions.value[0].parent, 'p')
  next.message({ type: 'status', ...status('a', 2, 'blocked', 7) })
  env.lists[2].reply([row('a', status('a', 1, 'idle'))])
  env.lists[1].reply([old])
  await setImmediate()
  assert.equal(store.sessions.value[0].status.state, 'blocked')
  assert.equal(store.loading.value, false)
  const poll = store.refresh({ silent: true })
  env.lists[3].reply([row('a', status('a', 3, 'working'))])
  await poll
  assert.equal(store.sessions.value[0].statusSeq, 3)
})

test('silent 503 and backend outage preserve rows and allow recovery', async (t) => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  const list = [row('a')]
  const initial = store.refresh()
  env.lists[0].reply(list)
  await initial
  const silent = store.refresh({ silent: true })
  env.lists[1].reply({ error: 'core offline' }, 503)
  await silent
  assert.equal(store.loadError.value, 'core offline')
  assert.equal(store.sessions.value.length, 1)
  const delayed = store.refresh({ silent: true })
  ws.message({ type: 'backend', available: false, error: 'offline' })
  env.lists[2].reply([])
  await delayed
  ws.message({ type: 'snapshot', items: [] })
  assert.equal(store.sessions.value.length, 1)
  assert.equal(store.authExpired.value, false)
  assert.equal(store.loadError.value, 'offline')
  ws.message({ type: 'backend', available: true })
  ws.message({ type: 'snapshot', items: list })
  assert.equal(store.loadError.value, '')
})

test('unsent first message retains the original task and reason', () => {
  const task = '  original\ntask'
  assert.deepEqual(undeliveredTask({ firstMessage: { sent: false, reason: 'busy' } }, task), { reason: 'busy', task })
  assert.equal(undeliveredTask({ firstMessage: { sent: true } }, task), undefined)
  assert.equal(undeliveredTask({}, ''), undefined)
})

test('compact activity times retain calendar boundaries', () => {
  const date = new Date(2026, 5, 20)
  for (const [seconds, label] of [[59, '刚刚'], [60, '1m'], [3599, '59m'], [3600, '1h'],
    [86399, '23h'], [86400, '1d'], [604799, '6d'], [604800, '6/20']]) {
    assert.equal(formatCompactTime(date.toISOString(), +date + seconds * 1000), label)
  }
  assert.equal(formatCompactTime(date.toISOString(), +new Date(2027, 0, 1)), '2026/6/20')
  assert.equal(formatCompactTime('bad date', +date), '')
})

test('drag freezes roots while new descendants stay with their current parent', () => {
  const roots = [row('a'), row('b', { lastActive: '2026-12-01T00:00:00Z' })]
  const opts = { frozen: { workspaces: [''], sessions: { '': ['a', 'b'] } } }
  assert.equal(groupSessions(roots)[0].items[0].id, 'b')
  const frozen = list => groupSessions(list, undefined, opts)[0].items
  assert.deepEqual(frozen(roots).map(item => item.id), ['a', 'b'])
  const list = [...roots, row('c', { parent: 'a' }), row('d', { parent: 'c' }), row('e', { parent: 'a' })]
  assert.deepEqual(frozen(list).map(({ id, depth, branches }) => [id, depth, branches.map(branch => branch.shape)]), [
    ['a', 0, ['tee']], ['c', 1, ['pipe', 'tee']], ['d', 2, ['pipe', 'pipe', 'elbow']],
    ['e', 1, ['pipe', 'elbow']], ['b', 0, ['elbow']],
  ])
})

test('visual depth caps without losing ancestry or continuing past the last sibling', () => {
  const list = [row('0')]
  for (let i = 1; i <= 5; i++) list.push(row(String(i), { parent: String(i - 1) }))
  const items = groupSessions(list)[0].items
  assert.equal(items.at(-1).depth, 5)
  assert.deepEqual(treeBranches(items).slice(-3).map(slots => slots.map(branch => branch.shape)), [
    ['blank', 'blank', 'blank', 'tee'], ['blank', 'blank', 'blank', 'tee'], ['blank', 'blank', 'blank', 'elbow'],
  ])
})

test('fork identity clears over stale rows and converges after a lower reconnect snapshot', async t => {
  const env = browser(t)
  const store = useSessions()
  const ws = env.connect(store)
  const old = row('a', { statusSeq: 4, harness: 'agy', conversationId: 'C', forkAncestors: ['P'] })
  const fresh = row('a', { statusSeq: 5, harness: '', cmd: 'zsh' })
  const initial = store.refresh()
  env.lists[0].reply([old])
  await initial
  ws.message({ type: 'snapshot', items: [old] })
  assert.deepEqual(store.sessions.value[0].forkAncestors, ['P'])
  const late = store.refresh()
  ws.message({ type: 'status', ...fresh })
  const cleared = () => {
    assert.equal(store.sessions.value[0].conversationId, undefined)
    assert.equal(store.sessions.value[0].forkAncestors, undefined)
  }
  cleared()
  env.lists[1].reply([old])
  await late
  cleared()
  ws.disconnect()
  env.online()
  env.sockets[1].message({ type: 'snapshot', items: [old] })
  assert.equal(store.sessions.value[0].conversationId, 'C')
  env.lists.at(-1).reply([fresh])
  await setImmediate()
  cleared()
})

test('forks stop at a remote parent, skip closed parents and prefer local representatives', () => {
  const grand = row('g', { workspace: '/a', conversationId: 'G' })
  const child = row('c', { workspace: '/a', conversationId: 'C', forkAncestors: ['G', 'P'] })
  const parent = row('p', { workspace: '/a', conversationId: 'P', forkAncestors: ['G'] })
  const remote = { ...parent, workspace: '/b', id: 'remote' }
  const local = (...others) => groupSessions([child, grand, ...others]).find(group => group.key === '/a')
    .items.map(item => [item.id, item.depth])
  assert.deepEqual(local(remote), [['c', 0], ['g', 0]])
  assert.deepEqual(local(), [['g', 0], ['c', 1]])
  for (const extra of [[], [remote]]) {
    assert.deepEqual(local(parent, ...extra), [['g', 0], ['p', 1], ['c', 2]])
  }
  const later = { ...parent, id: 'a', created: '2026-12-01' }
  assert.deepEqual(local(later, { ...parent, id: 'z' }, parent),
    [['a', 0], ['g', 0], ['p', 1], ['c', 2], ['z', 0]])
  const cycle = groupSessions([child, { ...parent, forkAncestors: ['C'] }])[0].items
  assert.deepEqual(cycle.map(item => item.id).sort(), ['c', 'p'])
  assert.deepEqual(cycle.map(item => item.depth), [0, 1])
})

test('family activity includes helpers, fork siblings use creation order and drag freezes only roots', () => {
  const root = row('r', { conversationId: 'R' })
  const other = row('o', { lastActive: '2026-12-10' })
  const first = row('f', { conversationId: 'F', forkAncestors: ['R'], created: '2026-12-01' })
  const second = row('b', { conversationId: 'B', forkAncestors: ['R'], created: '2026-12-02', lastActive: '2026-12-04' })
  const helper = row('h', { parent: 'r', workspace: '/else', conversationId: 'H', forkAncestors: ['F'] })
  const nested = row('n', { parent: 'h' })
  const active = row('x', { parent: 'f', lastActive: '2026-12-12' })
  const list = [other, second, first, nested, root, helper, active]
  const group = groupSessions(list)[0]
  assert.equal(group.latest, Date.parse(active.lastActive))
  assert.deepEqual(group.items.map(item => [item.id, item.track, !!item.fork]), [
    ['r', 'workspace', false], ['h', 'helper', false], ['n', 'helper', false],
    ['f', 'fork', true], ['x', 'helper', false], ['b', 'fork', true], ['o', 'workspace', false],
  ])
  assert.deepEqual(group.items[1].branches[1], { shape: 'tee', track: 'helper' })
  assert.deepEqual(group.items[2].branches[1], { shape: 'pipe', track: 'fork' })
  assert.deepEqual(group.items[5].branches[1], { shape: 'elbow', track: 'fork' })
  const manual = { workspaces: [], sessions: { '': ['o', 'r'] } }
  const ids = groups => groups[0].items.map(item => item.id)
  assert.deepEqual(ids(groupSessions(list, manual)), ['o', 'r', 'h', 'n', 'f', 'x', 'b'])
  assert.deepEqual(ids(groupSessions(list, undefined, { frozen: manual })), ['o', 'r', 'h', 'n', 'f', 'x', 'b'])
  assert.deepEqual(ids(groupSessions([root, other, { ...first, lastActive: active.lastActive }])), ['r', 'f', 'o'])
  const deep = [root]
  for (const sid of ['A', 'B', 'C', 'D']) deep.push(row(sid, { conversationId: sid, forkAncestors: [deep.at(-1).conversationId] }))
  const last = groupSessions(deep)[0].items.at(-1)
  assert.equal(last.depth, 4)
  assert.equal(last.branches.length, 4)
  assert.deepEqual(last.branches.at(-1), { shape: 'elbow', track: 'fork' })
})

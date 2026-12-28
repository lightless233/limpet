import { computed, ref, shallowReactive, watch } from 'vue'
import { useAttention, type SessionStatus, type StatusItem } from './attention.ts'

export interface SessionItem extends SessionStatus {
  id: string
  name: string
  created: string
  lastActive?: string
  attached: boolean
}

function workspaceKey(session: SessionItem) {
  return session.workspace ?? (session.cwd && session.cwd !== '~' ? session.cwd : '')
}

export interface SessionOrder {
  workspaces: string[]
  sessions: Record<string, string[]>
}

type Track = 'workspace' | 'fork' | 'helper'
type TreeBranch = { shape: 'pipe' | 'blank' | 'tee' | 'elbow'; track: Track }
type TreeItem = SessionItem & {
  depth: number
  child?: boolean
  fork?: boolean
  track: Track
  branches: TreeBranch[]
}

export interface WorkspaceGroup {
  key: string
  title: string
  items: TreeItem[]
  latest: number
  parts: string[]
}

const EMPTY_ORDER: SessionOrder = { workspaces: [], sessions: {} }

export interface GroupOptions {
  frozen?: SessionOrder
}

export function parseValidTime(iso?: string): number | undefined {
  if (!iso) return
  const timestamp = Date.parse(iso)
  return Number.isFinite(timestamp) ? timestamp : undefined
}

export function formatRelativeTime(iso: string, nowMs: number): string {
  return relativeTime(iso, nowMs, false)
}

export function formatCompactTime(iso: string, nowMs: number): string {
  return relativeTime(iso, nowMs, true)
}

function relativeTime(iso: string, nowMs: number, compact: boolean) {
  const timestamp = parseValidTime(iso)
  if (timestamp === undefined) return ''
  const seconds = Math.floor((nowMs - timestamp) / 1000)
  if (seconds < 60) return '刚刚'
  if (seconds < 3600) return Math.floor(seconds / 60) + (compact ? 'm' : ' 分钟前')
  if (seconds < 86400) return Math.floor(seconds / 3600) + (compact ? 'h' : ' 小时前')
  if (seconds < 604800) return Math.floor(seconds / 86400) + (compact ? 'd' : ' 天前')
  const date = new Date(timestamp)
  const monthDay = (date.getMonth() + 1) + '/' + date.getDate()
  return date.getFullYear() === new Date(nowMs).getFullYear() ? monthDay : date.getFullYear() + '/' + monthDay
}

function sessionActivityTime(session: SessionItem): number {
  return parseValidTime(session.lastActive) ?? parseValidTime(session.created) ?? 0
}

function byCreatedAsc(a: SessionItem, b: SessionItem) {
  return (parseValidTime(a.created) ?? 0) - (parseValidTime(b.created) ?? 0) ||
    (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)
}

function byActivityDesc(a: SessionItem, b: SessionItem, latest?: Map<string, number>): number {
  const diff = (latest?.get(b.id) ?? sessionActivityTime(b)) - (latest?.get(a.id) ?? sessionActivityTime(a)) ||
    (parseValidTime(b.created) ?? 0) - (parseValidTime(a.created) ?? 0)
  if (diff) return diff
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
}

function byLatestDesc(a: WorkspaceGroup, b: WorkspaceGroup): number {
  return b.latest - a.latest || (a.key < b.key ? -1 : 1)
}

// sortGroupItems 组内排序：有手动列表时，列表外的新会话按时间倒序置顶、列表内的按手动顺序
// 排在下面；没有手动列表时整体按活动时间倒序。
function sortGroupItems(items: TreeItem[], latest: Map<string, number>, manual?: string[]) {
  const compare = (a: TreeItem, b: TreeItem) => byActivityDesc(a, b, latest)
  if (manual?.length) {
    const rank = new Map(manual.map((id, i) => [id, i]))
    const head = items.filter((item) => !rank.has(item.id)).sort(compare)
    const tail = items.filter((item) => rank.has(item.id)).sort((a, b) => rank.get(a.id)! - rank.get(b.id)!)
    items.length = 0
    items.push(...head, ...tail)
    return
  }
  items.sort(compare)
}

function sortGroups(groups: WorkspaceGroup[], manual?: string[]) {
  if (manual?.length) {
    const rank = new Map(manual.map((key, i) => [key, i]))
    const head = groups.filter((group) => !rank.has(group.key)).sort(byLatestDesc)
    const tail = groups.filter((group) => rank.has(group.key)).sort((a, b) => rank.get(a.key)! - rank.get(b.key)!)
    groups.length = 0
    groups.push(...head, ...tail)
  } else {
    groups.sort(byLatestDesc)
  }
}

export function workspaceSessionIds(sessions: SessionItem[], key: string) {
  return sessions.filter((s) => workspaceKey(s) === key).map((s) => s.id)
}

export interface CreatedSession {
  id: string
  name: string
  cwd: string
  cmd: string
  firstMessage?: { sent: boolean; reason?: string }
}

export function undeliveredTask(created: CreatedSession, task: string) {
  if (created.firstMessage?.sent === false) {
    return { task, reason: created.firstMessage.reason || '未提供原因' }
  }
}

// 从后往前记录下一个同级项；越过父项后，下一棵子树的记录不再适用。
export function treeBranches(items: Pick<TreeItem, 'depth' | 'track'>[]): TreeBranch[][] {
  const nextTrack: Track[] = []
  const branches: TreeBranch[][] = []
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i]!
    const depth = Math.min(item.depth, 3)
    nextTrack.length = depth + 1
    const slots: TreeBranch[] = []
    for (let level = 0; level < depth; level++) {
      const track = nextTrack[level]
      slots.push(track ? { shape: 'pipe', track } : { shape: 'blank', track: 'workspace' })
    }
    slots.push({ shape: nextTrack[depth] ? 'tee' : 'elbow', track: item.track })
    branches[i] = slots
    nextTrack[depth] = item.track
  }
  return branches
}

function freezeOrder<T>(items: T[], keys: string[], keyFor: (item: T) => string) {
  const rank = new Map(keys.map((key, index) => [key, index]))
  items.sort((a, b) => (rank.get(keyFor(a)) ?? keys.length) - (rank.get(keyFor(b)) ?? keys.length))
}

export function groupSessions(sessions: SessionItem[], order: SessionOrder = EMPTY_ORDER, opts: GroupOptions = {}) {
  const groups = new Map<string, WorkspaceGroup>()
  const byLeaf = new Map<string, string[][]>()
  function addGroup(key: string, latest: number): WorkspaceGroup {
    const parts = key.split('/').filter(Boolean)
    const title = parts.at(-1) ?? (key || '~')
    const group = { key, title, items: [], latest, parts }
    groups.set(key, group)
    if (key) {
      const siblings = byLeaf.get(title)
      if (siblings) siblings.push(parts)
      else byLeaf.set(title, [parts])
    }
    return group
  }
  const live = new Set(sessions.map((session) => session.id))
  const children = new Map<string, SessionItem[]>()
  const roots: SessionItem[] = []
  for (const session of sessions) {
    if (!session.parent || !live.has(session.parent)) {
      roots.push(session)
      continue
    }
    const siblings = children.get(session.parent) ?? []
    siblings.push(session)
    children.set(session.parent, siblings)
  }
  // 只有进程根能代表对话。同组代表优先，异组存活祖先阻止继续跳级。
  const allLiveSids = new Set<string>()
  const representatives = new Map<string, Map<string, SessionItem>>()
  for (const root of roots) {
    const sid = root.conversationId
    if (!sid) continue
    allLiveSids.add(sid)
    const key = workspaceKey(root)
    const bySid = representatives.get(key) ?? new Map<string, SessionItem>()
    const previous = bySid.get(sid)
    if (!previous || byCreatedAsc(root, previous) < 0) bySid.set(sid, root)
    representatives.set(key, bySid)
  }
  const forks = new Map<string, SessionItem[]>()
  const nestedForks = new Set<string>()
  for (const bySid of representatives.values()) {
    for (const [sid, item] of bySid) {
      const ancestors = item.forkAncestors
      if (!ancestors) continue
      for (let index = ancestors.length - 1; index >= 0; index--) {
        const ancestor = ancestors[index]!
        if (ancestor === sid || !allLiveSids.has(ancestor)) continue
        const parent = bySid.get(ancestor)
        if (parent) {
          const siblings = forks.get(parent.id) ?? []
          siblings.push(item)
          forks.set(parent.id, siblings)
          nestedForks.add(item.id)
        }
        break
      }
    }
  }

  const visited = new Set<string>()
  const subtrees = new Map<string, TreeItem[]>()
  const familyLatest = new Map<string, number>()
  function addTree(root: SessionItem) {
    if (visited.has(root.id)) return
    const key = workspaceKey(root)
    const group = groups.get(key) ?? addGroup(key, 0)
    const subtree: TreeItem[] = []
    subtrees.set(root.id, subtree)
    let latest = sessionActivityTime(root)
    const stack: { item: SessionItem; depth: number; track: Track }[] = [{ item: root, depth: 0, track: 'workspace' }]
    while (stack.length) {
      const { item, depth, track } = stack.pop()!
      if (visited.has(item.id)) continue
      visited.add(item.id)
      latest = Math.max(latest, sessionActivityTime(item))
      const row: TreeItem = { ...item, depth, track, child: depth > 0 || undefined, fork: track === 'fork' || undefined, branches: [] }
      if (depth) subtree.push(row)
      else group.items.push(row)
      // 后进先出，先展开 helper 子树。
      for (const child of forks.get(item.id)?.sort(byCreatedAsc).reverse() ?? []) {
        stack.push({ item: child, depth: depth + 1, track: 'fork' })
      }
      for (const child of children.get(item.id)?.sort(byActivityDesc).reverse() ?? []) {
        stack.push({ item: child, depth: depth + 1, track: 'helper' })
      }
    }
    familyLatest.set(root.id, latest)
    group.latest = Math.max(group.latest, latest)
  }
  for (const root of roots) if (!nestedForks.has(root.id)) addTree(root)
  // 缺少根的循环引用同样只展示每个终端一次。
  for (const session of sessions) if (!visited.has(session.id)) addTree(session)
  for (const group of groups.values()) {
    const siblings = byLeaf.get(group.title)
    if (!group.key || !siblings || (siblings.length === 1 && group.title !== '~')) continue
    group.title = group.key
    for (let depth = 2; depth <= group.parts.length; depth++) {
      const suffix = group.parts.slice(-depth).join('/')
      if (siblings.every((parts) => parts === group.parts || parts.slice(-depth).join('/') !== suffix)) {
        group.title = suffix
        break
      }
    }
  }
  const list = [...groups.values()]
  for (const group of list) {
    sortGroupItems(group.items, familyLatest, order.sessions?.[group.key])
    if (opts.frozen) freezeOrder(group.items, opts.frozen.sessions[group.key] ?? [], item => item.id)
    group.items = group.items.flatMap(root => [root, ...subtrees.get(root.id)!])
    const branches = treeBranches(group.items)
    group.items.forEach((item, index) => { item.branches = branches[index]! })
  }
  sortGroups(list, order.workspaces)
  if (opts.frozen) freezeOrder(list, opts.frozen.workspaces, group => group.key)
  return list
}

const POLL_INTERVAL_MS = 5000
const EVENTS_TIMEOUT_MS = 60_000
const EVENTS_MAX_BACKOFF_MS = 30_000
export const MAX_SCROLLBACK = 1_000_000

export interface ScrollbackResult {
  scrollback: number
  applied: number
  unsupported: number
  failed: number
}

export function useSessions(onSessionEnded?: (id: string) => void) {
  const rows = ref<SessionItem[]>([])
  const statuses = shallowReactive(new Map<string, SessionStatus>())
  const sessions = computed(() => rows.value.map((row) => ({ ...row, ...statuses.get(row.id) })))
  const attention = useAttention(statuses, async (id, turn) => {
    const res = await request('/api/term/' + encodeURIComponent(id) + '/seen', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ turn }), signal: AbortSignal.timeout(5000),
    })
    if (!res?.ok) throw new Error('已读同步失败')
    const data: { seenSeq: number } = await res.json()
    return data.seenSeq
  })
  const loading = ref(true)
  const refreshing = ref(false)
  const loadError = ref('')
  const authExpired = ref(false)
  const scrollback = ref(10_000)
  const order = ref<SessionOrder>({ workspaces: [], sessions: {} })
  let settingsVersion = 0
  let appliedSettingsVersion = 0
  let refreshVersion = 0
  let offlineThrough = 0
  let manualVersion = 0
  const inFlight = new Set<number>()
  const endedVersion = new Map<string, number>()
  let pendingRefetch = false
  let orderVersion = 0
  let appliedOrderVersion = 0
  let savingOrder = false
  let scheduleNextPoll: (() => void) | undefined

  async function request(url: string, init?: RequestInit) {
    const res = await fetch(url, { ...init, redirect: 'manual', cache: 'no-store' })
    if (init?.signal?.aborted) return
    if (res.type === 'opaqueredirect') {
      authExpired.value = true
      return
    }
    return res
  }

  async function loadScrollback() {
    if (authExpired.value) return scrollback.value
    const version = ++settingsVersion
    try {
      const res = await request('/api/settings', { signal: AbortSignal.timeout(2000) })
      if (res?.ok) {
        const data: Pick<ScrollbackResult, 'scrollback'> = await res.json()
        if (version > appliedSettingsVersion) {
          scrollback.value = data.scrollback
          appliedSettingsVersion = version
        }
      }
    } catch {
      // A failed read leaves the last successful value (or the default) usable.
    }
    return scrollback.value
  }

  async function saveScrollback(lines: number) {
    const res = await request('/api/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ scrollback: lines }),
    })
    if (!res) throw new Error('登录已失效')
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error ?? 'HTTP ' + res.status)
    }
    const result: ScrollbackResult = await res.json()
    appliedSettingsVersion = ++settingsVersion
    scrollback.value = result.scrollback
    return result
  }

  // normalizeOrder 只保留合法的手动排序：过滤 workspaces 里的重复项，
  // 过滤每组会话 ID 的空串与重复项，清掉空数组 key（与服务端 order.json 的规范一致）。
  function normalizeOrder(data: SessionOrder): SessionOrder {
    const workspaces: string[] = []
    for (const key of Array.isArray(data?.workspaces) ? data.workspaces : []) {
      if (typeof key === 'string' && !workspaces.includes(key)) {
        workspaces.push(key)
      }
    }
    const sessions: Record<string, string[]> = {}
    for (const [key, ids] of Object.entries(data?.sessions ?? {})) {
      if (!Array.isArray(ids)) continue
      const cleaned: string[] = []
      for (const id of ids) {
        if (typeof id === 'string' && id && !cleaned.includes(id)) cleaned.push(id)
      }
      if (cleaned.length) sessions[key] = cleaned
    }
    return { workspaces, sessions }
  }

  // loadOrder 拉取服务端手动排序（手机/电脑自动同步）。递增版本号保证：
  // 刚刚 PUT 的本地结果不会被还在路上的旧 GET 响应覆盖。
  async function loadOrder() {
    if (authExpired.value || savingOrder) return
    const version = ++orderVersion
    try {
      const res = await request('/api/order', { signal: AbortSignal.timeout(2000) })
      if (!res?.ok) return
      const data: SessionOrder = await res.json()
      if (version > appliedOrderVersion) {
        order.value = normalizeOrder(data)
        appliedOrderVersion = version
      }
    } catch {
      // 排序读取失败（多为瞬态网络问题）保留当前值，下一轮轮询会再试。
    }
  }

  async function closeWorkspace(key: string, expectedSessionIds: string[]) {
    try {
      const res = await request('/api/workspaces/close', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ key, expectedSessionIds }),
      })
      if (!res) return false
      const data: { closedIds?: string[]; error?: string } =
        await res.json().catch((error) => {
          if (res.ok) throw error
          return {}
        })
      for (const id of data.closedIds ?? []) endSession(id)
      if (!res.ok) throw new Error(data.error ?? 'HTTP ' + res.status)
      appliedOrderVersion = ++orderVersion
      order.value.workspaces = order.value.workspaces.filter(item => item !== key)
      delete order.value.sessions[key]
      return true
    } finally {
      refetchMissingMetadata()
    }
  }

  // saveOrder 乐观更新本地排序并 PUT 到服务端；失败回滚并抛错供界面提示。
  async function saveOrder(next: SessionOrder) {
    const normalized = normalizeOrder(next)
    const previous = order.value
    savingOrder = true
    order.value = normalized
    appliedOrderVersion = ++orderVersion
    try {
      const res = await request('/api/order', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(normalized),
      })
      if (!res) throw new Error('登录已失效')
      if (!res.ok) {
        const data = await res.json().catch(() => ({}))
        throw new Error(data.error ?? 'HTTP ' + res.status)
      }
      const saved: SessionOrder = await res.json()
      order.value = normalizeOrder(saved)
    } catch (e) {
      order.value = previous
      appliedOrderVersion = ++orderVersion
      throw e
    } finally {
      savingOrder = false
    }
  }

  async function resetOrder() {
    await saveOrder({ workspaces: [], sessions: {} })
  }

  function applyStatus(item: StatusItem, reset = false) {
    if (!reset && (item.statusSeq ?? 0) < (statuses.get(item.id)?.statusSeq ?? 0)) return
    const status: SessionStatus = {
      harness: item.harness, status: item.status, parent: item.parent,
      conversationId: item.conversationId, forkAncestors: item.forkAncestors,
      seenSeq: Math.max(statuses.get(item.id)?.seenSeq ?? 0, item.seenSeq ?? 0),
      statusSeq: item.statusSeq, attentionSeq: item.attentionSeq,
    }
    for (const field of ['cwd', 'workspace', 'cmd'] as const) {
      const value = item[field] ?? statuses.get(item.id)?.[field]
      if (value !== undefined) status[field] = value
    }
    statuses.set(item.id, status)
    attention.observe(item.id, status)
  }

  function pruneEndedVersions() {
    const oldestRequest = Math.min(...inFlight)
    for (const [id, ended] of endedVersion) {
      if (oldestRequest > ended) endedVersion.delete(id)
    }
  }

  function endSession(id: string) {
    endedVersion.set(id, refreshVersion)
    rows.value = rows.value.filter((row) => row.id !== id)
    statuses.delete(id)
    attention.remove(id)
    pruneEndedVersions()
    onSessionEnded?.(id)
  }

  function syncFocus(id?: string) {
    attention.setFocused(document.visibilityState === 'visible' && document.hasFocus() ? id : undefined)
  }

  async function refresh(opts?: { silent?: boolean; replace?: boolean }) {
    if (authExpired.value) return
    const silent = opts?.silent === true
    if (silent && !opts?.replace && inFlight.has(refreshVersion)) return
    const version = ++refreshVersion
    pendingRefetch = false
    inFlight.add(version)
    if (!silent) {
      manualVersion = version
      refreshing.value = true
    }
    void loadOrder()
    if (!rows.value.length) loading.value = true
    try {
      const res = await request('/api/term')
      if (!res) return
      if (res.status === 503) {
        const data = await res.json().catch(() => ({}))
        if (version === refreshVersion && version > offlineThrough) loadError.value = data.error || 'herdr-core 不可用'
        return
      }
      if (!res.ok) throw new Error('HTTP ' + res.status)
      const list: SessionItem[] = await res.json()
      if (version === refreshVersion && version > offlineThrough && !authExpired.value) {
        const next = list.filter((row) => version > (endedVersion.get(row.id) ?? -1))
        const nextIds = new Set(next.map((row) => row.id))
        for (const row of rows.value) {
          if (!nextIds.has(row.id)) endSession(row.id)
        }
        for (const row of next) applyStatus(row)
        rows.value = next
        loadError.value = ''
      }
    } catch (e) {
      if (version === refreshVersion && version > offlineThrough && (!silent || !rows.value.length)) {
        loadError.value = e instanceof Error ? e.message : String(e)
      }
    } finally {
      inFlight.delete(version)
      pruneEndedVersions()
      if (version === manualVersion) refreshing.value = false
      if (version === refreshVersion) {
        loading.value = false
        if (pendingRefetch && !authExpired.value) void refresh({ silent: true })
        else scheduleNextPoll?.()
      }
    }
  }

  function refetchMissingMetadata() {
    if (inFlight.has(refreshVersion)) pendingRefetch = true
    else void refresh({ silent: true })
  }

  function startAutoRefresh(activeSession: () => string | undefined) {
    let stopped = false
    let timer = 0
    let socket: WebSocket | undefined
    let lastMsgAt = 0
    let retryTimer = 0
    let retryDelay = 1000
    let authProbe: AbortController | undefined

    function closeSocket() {
      const current = socket
      socket = undefined
      if (current) {
        current.onmessage = current.onclose = null
        current.close()
      }
    }

    function clearRetry() {
      clearTimeout(retryTimer)
      retryTimer = 0
    }

    function cancelAuthProbe() {
      authProbe?.abort()
      authProbe = undefined
    }

    async function probeAuth() {
      if (authProbe || stopped || authExpired.value) return
      const probe = authProbe = new AbortController()
      try {
        await request('/api/settings', { signal: AbortSignal.any([probe.signal, AbortSignal.timeout(5000)]) })
      } catch {
        // Without a redirect the next connection attempt can recover.
      } finally {
        if (authProbe === probe) authProbe = undefined
      }
    }

    function disconnected() {
      closeSocket()
      if (stopped || authExpired.value) return
      clearRetry()
      retryTimer = window.setTimeout(connect, retryDelay)
      retryDelay = Math.min(retryDelay * 2, EVENTS_MAX_BACKOFF_MS)
      void probeAuth()
    }

    function connect() {
      clearRetry()
      if (stopped || authExpired.value || socket) return
      let firstSnapshot = true
      let available = true
      const knownAtConnect = new Set([...rows.value.map((row) => row.id), ...statuses.keys()])
      const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
      const current = socket = new WebSocket(`${protocol}//${location.host}/api/ws/events`)
      lastMsgAt = Date.now()
      current.onclose = () => { if (socket === current) disconnected() }
      current.onmessage = (message) => {
        if (socket !== current || typeof message.data !== 'string') return
        lastMsgAt = Date.now()
        let event: { type: 'ping' } | { type: 'session_ended'; id: string } |
          { type: 'backend'; available: boolean; error?: string } |
          { type: 'snapshot'; items: StatusItem[] } | ({ type: 'status' } & StatusItem)
        try { event = JSON.parse(message.data) } catch { return }
        switch (event?.type) {
          case 'ping':
            if (current.readyState === WebSocket.OPEN) current.send('{"type":"pong"}')
            break
          case 'backend':
            available = event.available
            if (!available) {
              offlineThrough = refreshVersion
              loadError.value = event.error || 'herdr-core 不可用'
            }
            break
          case 'session_ended':
            endSession(event.id)
            break
          case 'status':
            if (endedVersion.has(event.id)) return
            applyStatus(event)
            if (!rows.value.some((row) => row.id === event.id)) refetchMissingMetadata()
            break
          case 'snapshot': {
            if (!available) return
            loadError.value = ''
            retryDelay = 1000
            cancelAuthProbe()
            const present = new Set(event.items.map((item) => item.id))
            for (const id of firstSnapshot ? knownAtConnect : [...statuses.keys()]) {
              if (!present.has(id)) endSession(id)
            }
            const regressed = firstSnapshot && event.items.some(item =>
              (item.statusSeq ?? 0) < (statuses.get(item.id)?.statusSeq ?? 0))
            for (const item of event.items) {
              if (!endedVersion.has(item.id)) applyStatus(item, firstSnapshot)
            }
            attention.baseline()
            const metadata = new Set(rows.value.map((row) => row.id))
            attention.pruneSeen(new Set([...metadata, ...statuses.keys()]))
            if (firstSnapshot && inFlight.has(refreshVersion)) void refresh({ silent: true, replace: true })
            else if (regressed || event.items.some((item) => !metadata.has(item.id))) refetchMissingMetadata()
            firstSnapshot = false
            break
          }
        }
      }
    }

    function checkLiveness() {
      if (socket && Date.now() - lastMsgAt > EVENTS_TIMEOUT_MS) disconnected()
    }

    function resumeEvents() {
      checkLiveness()
      if (!socket) connect()
    }

    const clearPoll = () => {
      clearTimeout(timer)
      timer = 0
    }

    const schedule = () => {
      clearPoll()
      if (stopped || authExpired.value || document.visibilityState !== 'visible') return
      timer = window.setTimeout(() => {
        timer = 0
        void refresh({ silent: true })
      }, POLL_INTERVAL_MS)
    }

    scheduleNextPoll = schedule

    const onVisibility = () => {
      syncFocus(activeSession())
      if (document.visibilityState === 'visible') {
        resumeEvents()
        clearPoll()
        void refresh({ silent: true })
      } else {
        clearPoll()
      }
    }
    const onFocus = () => {
      syncFocus(activeSession())
      if (document.visibilityState === 'visible') {
        resumeEvents()
        void refresh({ silent: true })
      }
    }
    const onBlur = () => attention.setFocused()
    const onOnline = () => {
      resumeEvents()
      void refresh({ silent: true })
    }

    const watchdog = window.setInterval(checkLiveness, 1000)
    function stopConnections() {
      clearInterval(watchdog)
      clearPoll()
      clearRetry()
      cancelAuthProbe()
      closeSocket()
    }
    const stopAuthWatch = watch(authExpired, (expired) => {
      if (expired) stopConnections()
    }, { flush: 'sync' })
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('focus', onFocus)
    window.addEventListener('blur', onBlur)
    window.addEventListener('online', onOnline)
    syncFocus(activeSession())
    connect()
    schedule()

    return () => {
      stopped = true
      scheduleNextPoll = undefined
      stopAuthWatch()
      stopConnections()
      attention.dispose()
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('focus', onFocus)
      window.removeEventListener('blur', onBlur)
      window.removeEventListener('online', onOnline)
    }
  }

  return {
    sessions, loading, refreshing, loadError, authExpired, request, refresh, startAutoRefresh,
    endSession, syncFocus, markSeen: attention.markSeen, unread: attention.unread, completions: attention.completions,
    harnessFor: (id: string | undefined) => id ? statuses.get(id)?.harness : undefined,
    scrollback, loadScrollback, saveScrollback, order, saveOrder, resetOrder, closeWorkspace,
  }
}

import { computed, ref, shallowReactive } from 'vue'

export interface HarnessStatus {
  state: 'idle' | 'working' | 'done' | 'blocked' | 'error'
  kind?: 'permission' | 'question' | 'auth'
  app?: string
  progress?: number
  message?: string
  updatedAt: number
}

export interface SessionStatus {
  cwd?: string
  workspace?: string
  cmd?: string
  parent?: string
  conversationId?: string
  forkAncestors?: string[]
  template?: string
  seenSeq?: number
  harness?: 'agy' | 'codex' | ''
  status?: HarnessStatus | null
  statusSeq?: number
  attentionSeq?: number
}

export type StatusItem = SessionStatus & { id: string }

export function visibleStatus(status: HarnessStatus | null | undefined, showDone: boolean) {
  const state = status?.state
  return state === 'idle' || state === 'done' && !showDone ? undefined : state
}

const SEEN_KEY = 'limpet.seen-status'
const DONE_HIGHLIGHT_MS = 1200

function isAttention(status?: HarnessStatus | null) {
  return status?.state === 'done' || status?.state === 'blocked' || status?.state === 'error'
}

export function useAttention(statuses: Map<string, SessionStatus>, syncSeen: (id: string, turn: number) => Promise<number>) {
  const seen = shallowReactive(new Map<string, number>())
  let initialized = false
  const pending = new Set<string>()
  const focusedId = ref<string>()
  const completions = shallowReactive(new Map<string, number>())
  const completionTimers = new Map<string, ReturnType<typeof setTimeout>>()
  const highestAlert = new Map<string, number>()

  try {
    const saved: { seen?: Record<string, number> } | null =
      JSON.parse(sessionStorage.getItem(SEEN_KEY) ?? 'null')
    for (const [id, seq] of Object.entries(saved?.seen ?? {})) {
      if (Number.isSafeInteger(seq) && seq > 0) seen.set(id, seq)
    }
  } catch { /* Keep the current tab usable with storage blocked or corrupted. */ }

  function persist() {
    try {
      sessionStorage.setItem(SEEN_KEY, JSON.stringify({ seen: Object.fromEntries(seen) }))
    } catch { /* Keep the in-memory seen sequence for this document. */ }
  }

  function effectiveSeen(id: string) {
    return Math.max(seen.get(id) ?? 0, statuses.get(id)?.seenSeq ?? 0)
  }

  function markSeen(id: string) {
    const status = statuses.get(id)
    const turn = status?.attentionSeq ?? 0
    if (!turn || !isAttention(status?.status)) return
    if (turn > (seen.get(id) ?? 0)) {
      seen.set(id, turn)
      persist()
    }
    const key = id + ':' + turn
    if (turn <= (status?.seenSeq ?? 0) || pending.has(key)) return
    pending.add(key)
    void syncSeen(id, turn).then((seenSeq) => {
      const current = statuses.get(id)
      if (current && seenSeq > (current.seenSeq ?? 0)) statuses.set(id, { ...current, seenSeq })
    }).catch(() => {
      // 本标签已读仍有效，下次聚焦或打开时再同步。
    }).finally(() => pending.delete(key))
  }

  function setFocused(id?: string) {
    focusedId.value = id
    if (id) markSeen(id)
  }

  function baseline() {
    initialized = true
  }

  function clearCompletion(id: string) {
    clearTimeout(completionTimers.get(id))
    completionTimers.delete(id)
    completions.delete(id)
  }

  function observe(id: string, status: SessionStatus) {
    const seq = status.attentionSeq ?? 0
    const previous = highestAlert.get(id) ?? 0
    if (seq > previous) highestAlert.set(id, seq)
    if (status.status?.state !== 'done' || completions.get(id) !== seq) clearCompletion(id)
    if (initialized && status.status?.state === 'done' && seq > Math.max(previous, effectiveSeen(id))) {
      completions.set(id, seq)
      completionTimers.set(id, setTimeout(() => clearCompletion(id), DONE_HIGHLIGHT_MS))
    }
    if (focusedId.value === id) markSeen(id)
  }

  function remove(id: string) {
    clearCompletion(id)
    highestAlert.delete(id)
    if (seen.delete(id)) persist()
  }

  function pruneSeen(live: Set<string>) {
    let changed = false
    for (const id of seen.keys()) {
      if (!live.has(id)) {
        seen.delete(id)
        changed = true
      }
    }
    if (changed) persist()
  }

  const unread = computed(() => {
    const ids = new Set<string>()
    for (const [id, state] of statuses) {
      if (id !== focusedId.value && isAttention(state.status) && (state.attentionSeq ?? 0) > effectiveSeen(id)) {
        ids.add(id)
      }
    }
    return ids
  })

  function dispose() {
    for (const timer of completionTimers.values()) clearTimeout(timer)
    completionTimers.clear()
    completions.clear()
  }

  return { unread, completions, markSeen, setFocused, baseline, observe, remove, pruneSeen, dispose }
}

interface Icon {
  href: string
  type: 'image/png' | 'image/svg+xml'
}

const defaultIcon: Icon = { href: '/limpet.svg', type: 'image/svg+xml' }
const dotSvg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 192 192">' +
  '<rect width="192" height="192" rx="36" fill="#121417"/>' +
  '<rect x="32" y="45" width="128" height="102" rx="14" fill="#181b20" stroke="#8b94a3" stroke-width="5"/>' +
  '<path d="m58 76 22 20-22 20m38 0h37" fill="none" stroke="#34d399" stroke-width="8" stroke-linecap="round" stroke-linejoin="round"/>' +
  '<circle cx="153" cy="39" r="25" fill="#ef4444" stroke="white" stroke-width="6"/></svg>'
const badgeFallback: Icon = { href: 'data:image/svg+xml,' + encodeURIComponent(dotSvg), type: 'image/svg+xml' }

async function makeUnreadIcon(doc: Document): Promise<Icon> {
  const canvas = doc.createElement('canvas')
  canvas.width = canvas.height = 64
  const ctx = canvas.getContext('2d')
  if (!ctx) return badgeFallback
  const image = new Image()
  image.src = defaultIcon.href
  await image.decode()
  ctx.drawImage(image, 0, 0, 64, 64)
  ctx.beginPath()
  ctx.arc(51, 13, 8.33, 0, Math.PI * 2)
  ctx.fillStyle = '#ef4444'
  ctx.fill()
  ctx.lineWidth = 2
  ctx.strokeStyle = '#ffffff'
  ctx.stroke()
  const href = canvas.toDataURL('image/png')
  return href.startsWith('data:image/png,') || href.startsWith('data:image/png;')
    ? { href, type: 'image/png' }
    : badgeFallback
}

export function tabAttention(doc: Document, build = makeUnreadIcon) {
  let count = 0
  let badge: Icon | undefined
  let building = false
  const icon = doc.querySelector<HTMLLinkElement>('link[rel="icon"]')
  function apply(next: Icon) {
    icon?.setAttribute('type', next.type)
    icon?.setAttribute('href', next.href)
  }
  return (unreadCount: number) => {
    count = unreadCount
    doc.title = count > 0 ? `(${count}) Limpet` : 'Limpet'
    if (count === 0) {
      apply(defaultIcon)
    } else if (badge) {
      apply(badge)
    } else if (!building) {
      building = true
      void build(doc).catch(() => badgeFallback).then((next) => {
        badge = next
        if (count > 0) apply(badge)
      })
    }
  }
}

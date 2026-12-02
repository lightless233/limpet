<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, useId, useTemplateRef, watch } from 'vue'
import { tabAttention } from './attention'
import AppIcon from './components/AppIcon.vue'
import SessionList from './components/SessionList.vue'
import TerminalView from './components/TerminalView.vue'
import { useSessions } from './sessions'
import { TerminalPool } from './terminal-pool'
import {
  clampSidebarWidth, commitSidebarDrag, DEFAULT_WIDTH, MAX_EXPANDED_WIDTH, MIN_EXPANDED_WIDTH,
  parseSidebarLayout, previewSidebarDrag, RAIL_WIDTH, serializeSidebarLayout, SIDEBAR_LAYOUT_KEY,
  type SidebarLayout,
} from './sidebar-layout'

const activeId = ref<string>()
const pool = reactive(new TerminalPool())
const store = useSessions((id) => pool.end(id, activeId.value))
const list = useTemplateRef('list')
let stopAutoRefresh: (() => void) | undefined
const renderAttention = tabAttention(document)
watch(() => store.unread.value.size, renderAttention, { immediate: true })
watch(activeId, store.syncFocus, { flush: 'sync' })
watch(store.authExpired, (expired) => {
  if (expired) pool.retainActive(activeId.value)
}, { flush: 'sync' })

const sidebarId = useId()
const desktopMedia = matchMedia('(min-width: 64rem)')
const desktop = ref(desktopMedia.matches)
const committed = ref(readSidebarLayout())
const dragPreview = ref<SidebarLayout | null>(null)
const effective = computed(() => dragPreview.value ?? committed.value)
const isRail = computed(() => desktop.value && effective.value.collapsed)
const sidebarResizing = computed(() => dragPreview.value !== null)
const sidebarWidth = computed(() => isRail.value ? RAIL_WIDTH : effective.value.width)
let pointer: { id: number; handle: HTMLElement; startX: number; startWidth: number } | undefined
let clickReleases = 0

function readSidebarLayout() {
  try {
    return parseSidebarLayout(localStorage.getItem(SIDEBAR_LAYOUT_KEY))
  } catch {
    return parseSidebarLayout(null)
  }
}

function saveSidebarLayout(layout: SidebarLayout) {
  committed.value = layout
  try {
    localStorage.setItem(SIDEBAR_LAYOUT_KEY, serializeSidebarLayout(layout))
  } catch { /* Keep the preference in this tab when storage is unavailable. */ }
}

function onDesktopChange(e: MediaQueryListEvent) {
  if (!e.matches) cancelDrag()
  desktop.value = e.matches
}

function onSidebarStorage(e: StorageEvent) {
  if (e.key !== SIDEBAR_LAYOUT_KEY && e.key !== null) return
  cancelDrag()
  committed.value = readSidebarLayout()
}

function onResizeEscape(e: KeyboardEvent) {
  if (e.key !== 'Escape') return
  e.preventDefault()
  e.stopImmediatePropagation()
  cancelDrag()
}

function cancelDrag() {
  const active = pointer
  pointer = undefined
  dragPreview.value = null
  clickReleases = 0
  window.removeEventListener('keydown', onResizeEscape, true)
  if (active?.handle.hasPointerCapture(active.id)) active.handle.releasePointerCapture(active.id)
}

function startSidebarDrag(e: PointerEvent) {
  if (pointer || !desktop.value || !e.isPrimary || e.button !== 0) return
  const handle = e.currentTarget as HTMLElement
  const startWidth = handle.getBoundingClientRect().right - handle.parentElement!.getBoundingClientRect().left - 3
  pointer = { id: e.pointerId, handle, startX: e.clientX, startWidth }
  handle.setPointerCapture(e.pointerId)
}

function moveSidebarDrag(e: PointerEvent) {
  if (pointer?.id !== e.pointerId) return
  const delta = e.clientX - pointer.startX
  if (!dragPreview.value) {
    if (Math.abs(delta) < 3) return
    window.addEventListener('keydown', onResizeEscape, true)
  }
  dragPreview.value = previewSidebarDrag(effective.value, pointer.startWidth + delta)
}

function finishSidebarDrag(e: PointerEvent) {
  if (pointer?.id !== e.pointerId) return
  const preview = dragPreview.value
  const releases = preview ? 0 : Math.min(2, clickReleases + 1)
  if (preview) saveSidebarLayout(commitSidebarDrag(committed.value, preview))
  cancelDrag()
  clickReleases = releases
}

function interruptSidebarDrag(e: PointerEvent) {
  if (pointer?.id === e.pointerId) cancelDrag()
}

function resetSidebarWidth() {
  if (clickReleases !== 2) return
  clickReleases = 0
  saveSidebarLayout({ width: isRail.value ? committed.value.width : DEFAULT_WIDTH, collapsed: false })
}

function resizeSidebarByKey(e: KeyboardEvent) {
  const { width, collapsed } = committed.value
  const step = e.shiftKey ? 48 : 16
  let next: SidebarLayout
  switch (e.key) {
    case 'ArrowLeft':
      next = { width: clampSidebarWidth(width - (collapsed ? 0 : step)), collapsed: collapsed || width === MIN_EXPANDED_WIDTH }
      break
    case 'ArrowRight':
      next = { width: clampSidebarWidth(width + (collapsed ? 0 : step)), collapsed: false }
      break
    case 'Enter':
    case ' ':
      next = { width, collapsed: !collapsed }
      break
    case 'Home':
      next = { width, collapsed: true }
      break
    case 'End':
      next = { width: DEFAULT_WIDTH, collapsed: false }
      break
    default:
      return
  }
  e.preventDefault()
  if (!pointer) saveSidebarLayout(next)
}

function activateSession(id?: string, name?: string) {
  const previous = activeId.value
  if (previous && previous !== id) pool.leave(previous)
  if (id) pool.activate(id, name)
  activeId.value = id
  if (store.authExpired.value) pool.retainActive(id)
}

function open(id: string, name: string) {
  const entering = !activeId.value
  const switching = activeId.value !== undefined && activeId.value !== id
  activateSession(id, name)
  store.markSeen(id)
  // PWA/浏览器的返回手势依赖历史栈：进终端压一条记录；终端间切换原地替换，
  // 保证无论切过几个会话，一次返回都直接回到会话列表。不改 URL 路径。
  if (entering) history.pushState({ limpetSession: id, limpetName: name }, '')
  else if (switching) history.replaceState({ limpetSession: id, limpetName: name }, '')
}

function back() {
  // 有本页压入的历史记录时交给 popstate 回列表（弹掉该记录，避免残留前进项）。
  if (history.state?.limpetSession) {
    history.back()
    return
  }
  activateSession()
  void store.refresh({ silent: true })
}

function onPopState(e: PopStateEvent) {
  const state = e.state as { limpetSession?: string; limpetName?: string } | null
  activateSession(state?.limpetSession, state?.limpetName)
  if (!state?.limpetSession) void store.refresh({ silent: true })
}

onMounted(() => {
  // 刷新/重载后历史条目可能残留上一轮的会话标记：清掉，让返回手势仍等价于回列表。
  if (history.state?.limpetSession) history.replaceState(null, '')
  window.addEventListener('popstate', onPopState)
  desktopMedia.addEventListener('change', onDesktopChange)
  window.addEventListener('storage', onSidebarStorage)
  void store.refresh({ silent: true })
  void store.loadScrollback()
  stopAutoRefresh = store.startAutoRefresh(() => activeId.value)
})

onBeforeUnmount(() => {
  window.removeEventListener('popstate', onPopState)
  desktopMedia.removeEventListener('change', onDesktopChange)
  window.removeEventListener('storage', onSidebarStorage)
  cancelDrag()
  stopAutoRefresh?.()
  renderAttention(0)
})
</script>

<template>
  <div class="limpet-layout relative grid h-dvh min-w-0 grid-cols-[minmax(0,1fr)]"
    :style="{ '--limpet-sidebar-width': isRail ? `calc(${RAIL_WIDTH}px + var(--limpet-safe-left))` : `${sidebarWidth}px` }"
    :data-sidebar-resizing="sidebarResizing || undefined">
    <SessionList
      ref="list"
      :class="activeId ? 'hidden lg:flex' : 'flex'"
      :store="store"
      :active-id="activeId"
      :sidebar-id="sidebarId"
      :is-rail="isRail"
      :sidebar-resizing="sidebarResizing"
      @toggle-sidebar="desktop && !pointer && saveSidebarLayout({ ...committed, collapsed: !committed.collapsed })"
      @open="open"
    />
    <div class="terminal-stage" :data-list-view="!activeId || undefined">
      <TerminalView
        v-for="slot in pool.mounted"
        :key="slot.id"
        :active="slot.id === activeId"
        :ended="slot.ended"
        :session-id="slot.id"
        :session-name="store.sessions.value.find((session) => session.id === slot.id)?.name ?? slot.initialName"
        :active-harness="store.harnessFor(slot.id)"
        :sessions="store.sessions.value"
        :unread="store.unread.value"
        :sessions-loading="store.loading.value"
        :sessions-refreshing="store.refreshing.value"
        :sessions-error="store.loadError.value"
        :auth-expired="store.authExpired.value"
        :scrollback="store.scrollback.value"
        :sidebar-resizing="sidebarResizing"
        :order="store.order.value"
        :load-scrollback="store.loadScrollback"
        :save-scrollback="store.saveScrollback"
        @refresh-sessions="store.refresh"
        @session-auth-expired="store.authExpired.value = true"
        @evict="pool.remove(slot.id)"
        @open-session="open"
        @back="back"
      />
      <main v-if="!activeId" class="hidden h-full place-items-center lg:grid">
        <div class="grid justify-items-center gap-3 text-[13px] text-[var(--limpet-muted)]">
          <span class="grid size-11 place-items-center rounded-lg border border-[var(--limpet-line)] bg-[var(--limpet-hover-soft)]">
            <AppIcon name="terminal" :size="20" />
          </span>
          <p>选择一个会话开始</p>
          <button v-if="!store.authExpired.value" type="button"
            class="inline-flex h-8 items-center gap-1.5 rounded-[7px] border border-[var(--limpet-line)] bg-[color-mix(in_srgb,var(--limpet-control)_55%,transparent)] px-3 text-[12.5px] text-[var(--limpet-text-secondary)] hover:bg-[var(--limpet-hover)] hover:text-[var(--limpet-text)] active:bg-[var(--limpet-pressed)]"
            @click="list?.openCreate()">
            <AppIcon name="add" /> 新建会话
          </button>
        </div>
      </main>
    </div>
    <div class="sidebar-resizer hidden lg:block" role="separator" aria-orientation="vertical" tabindex="0"
      aria-label="调整侧边栏宽度" :aria-controls="sidebarId" :aria-valuemin="RAIL_WIDTH"
      :aria-valuemax="MAX_EXPANDED_WIDTH" :aria-valuenow="sidebarWidth"
      :aria-valuetext="isRail ? `已收起（${RAIL_WIDTH}px）` : `${sidebarWidth}px`"
      @pointerdown="startSidebarDrag" @pointermove="moveSidebarDrag" @pointerup="finishSidebarDrag"
      @pointercancel="interruptSidebarDrag" @lostpointercapture="interruptSidebarDrag"
      @dblclick="resetSidebarWidth" @keydown="resizeSidebarByKey" />
  </div>
</template>

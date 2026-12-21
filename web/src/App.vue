<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, onBeforeUnmount, onMounted, reactive, ref, useId, useTemplateRef, watch } from 'vue'
import { tabAttention } from './attention'
import AppIcon from './components/AppIcon.vue'
import SessionList from './components/SessionList.vue'
import TerminalView from './components/TerminalView.vue'
import { useSessions } from './sessions'
import type { ProjectLocation } from './project-api'
import { clampProjectWidth, DEFAULT_PROJECT_WIDTH, MIN_PROJECT_WIDTH, PROJECT_PANEL_KEY, projectPanelWidths } from './project-panel-layout'
import { TerminalPool } from './terminal-pool'
import {
  clampSidebarWidth, commitSidebarDrag, DEFAULT_WIDTH, MAX_EXPANDED_WIDTH, MIN_EXPANDED_WIDTH,
  parseSidebarLayout, previewSidebarDrag, RAIL_WIDTH, serializeSidebarLayout, SIDEBAR_LAYOUT_KEY,
  type SidebarLayout,
} from './sidebar-layout'

const ProjectPanel = defineAsyncComponent(() => import('./components/ProjectPanel.vue'))

const activeId = ref<string>()
const pool = reactive(new TerminalPool())
function onSessionEnded(id: string) {
  pool.end(id, activeId.value)
  if (id === activeId.value && projectOpen.value) closeProject()
}
const store = useSessions(onSessionEnded)
const list = useTemplateRef('list')
let stopAutoRefresh: (() => void) | undefined
const renderAttention = tabAttention(document)
watch(() => store.unread.value.size, renderAttention, { immediate: true })
watch(activeId, store.syncFocus, { flush: 'sync' })
watch(store.authExpired, (expired) => {
  if (expired) pool.retainActive(activeId.value)
}, { flush: 'sync' })

const keysOpen = ref(false)
const keysPreference = 'limpet.terminal.keysOpen'
try {
  keysOpen.value = localStorage.getItem(keysPreference) === '1'
} catch { /* Storage may be unavailable. */ }
watch(keysOpen, (open) => {
  try {
    localStorage.setItem(keysPreference, open ? '1' : '0')
  } catch { /* Keep the preference in this tab. */ }
})

const sidebarId = useId()
const desktopMedia = matchMedia('(min-width: 64rem)')
const desktop = ref(desktopMedia.matches)
const committed = ref(readSidebarLayout())
const dragPreview = ref<SidebarLayout | null>(null)
const effective = computed(() => dragPreview.value ?? committed.value)
const isRail = computed(() => desktop.value && effective.value.collapsed)
const sidebarResizing = computed(() => dragPreview.value !== null)
const viewport = ref(document.documentElement.clientWidth)
const projectWidth = ref(loadProjectWidth())
const projectPreview = ref<number>()
const projectResizing = computed(() => projectPreview.value !== undefined)
const layoutResizing = computed(() => sidebarResizing.value || projectResizing.value)
const projectOpen = ref(false)
const projectLocation = ref<ProjectLocation>()
const projectId = useId()
const projectModal = useTemplateRef<HTMLElement>('projectModal')
const mobileProject = computed(() => projectOpen.value && !!activeId.value && !desktop.value)
const desktopProject = computed(() => projectOpen.value && !!activeId.value && desktop.value)
const widths = computed(() => {
  const sidebar = isRail.value ? RAIL_WIDTH : effective.value.width
  const panel = projectPreview.value ?? projectWidth.value
  return desktopProject.value ? projectPanelWidths(viewport.value, sidebar, panel, isRail.value ? RAIL_WIDTH : MIN_EXPANDED_WIDTH) : { sidebar, panel }
})
const sidebarWidth = computed(() => widths.value.sidebar)
let pointer: { id: number; handle: HTMLElement; startX: number; startWidth: number } | undefined
let projectPointer: typeof pointer
let clickReleases = 0
let projectInvoker: HTMLElement | undefined

function loadProjectWidth() {
  try {
    const value = Number(localStorage.getItem(PROJECT_PANEL_KEY))
    if (value >= MIN_PROJECT_WIDTH && value <= 720) return value
  } catch { /* Keep the default when storage is unavailable. */ }
  return DEFAULT_PROJECT_WIDTH
}

function saveProjectWidth(width: number) {
  projectWidth.value = width
  try {
    localStorage.setItem(PROJECT_PANEL_KEY, String(width))
  } catch { /* Keep the preference in this tab when storage is unavailable. */ }
}

function updateViewport() {
  viewport.value = document.documentElement.clientWidth
}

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
  updateViewport()
  if (e.matches && consumePanel(() => { projectOpen.value = !!activeId.value })) {
    desktop.value = true
    return
  }
  if (!e.matches) {
    cancelDrag()
    hideProject()
  }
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
  if (pointer || projectPointer || !desktop.value || !e.isPrimary || e.button !== 0) return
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
  if (!pointer && !projectPointer) saveSidebarLayout(next)
}

function cancelProjectDrag() {
  const active = projectPointer
  projectPointer = undefined
  projectPreview.value = undefined
  window.removeEventListener('keydown', onProjectResizeEscape, true)
  if (active?.handle.hasPointerCapture(active.id)) active.handle.releasePointerCapture(active.id)
}

function onProjectResizeEscape(e: KeyboardEvent) {
  if (e.key !== 'Escape') return
  e.preventDefault()
  e.stopImmediatePropagation()
  cancelProjectDrag()
}

function startProjectDrag(e: PointerEvent) {
  if (pointer || projectPointer || !e.isPrimary || e.button !== 0) return
  const handle = e.currentTarget as HTMLElement
  projectPointer = { id: e.pointerId, handle, startX: e.clientX, startWidth: widths.value.panel }
  handle.setPointerCapture(e.pointerId)
}

function moveProjectDrag(e: PointerEvent) {
  if (projectPointer?.id !== e.pointerId) return
  const delta = projectPointer.startX - e.clientX
  if (projectPreview.value === undefined) {
    if (Math.abs(delta) < 3) return
    window.addEventListener('keydown', onProjectResizeEscape, true)
  }
  projectPreview.value = clampProjectWidth(projectPointer.startWidth + delta, viewport.value)
}

function stopProjectDrag(e: PointerEvent) {
  if (projectPointer?.id !== e.pointerId) return
  if (e.type === 'pointerup' && projectPreview.value !== undefined) saveProjectWidth(projectPreview.value)
  cancelProjectDrag()
}

function resizeProjectByKey(e: KeyboardEvent) {
  if (pointer || projectPointer) return
  const step = e.shiftKey ? 48 : 16
  if (e.key === 'ArrowLeft') saveProjectWidth(clampProjectWidth(widths.value.panel + step, viewport.value))
  else if (e.key === 'ArrowRight') saveProjectWidth(clampProjectWidth(widths.value.panel - step, viewport.value))
  else if (e.key === 'Home') saveProjectWidth(MIN_PROJECT_WIDTH)
  else if (e.key === 'End') saveProjectWidth(DEFAULT_PROJECT_WIDTH)
  else return
  e.preventDefault()
}

function activateSession(id?: string, name?: string) {
  const previous = activeId.value
  if (previous !== id) {
    projectLocation.value = undefined
    if (previous) pool.leave(previous)
  }
  if (!id) hideProject()
  if (id) pool.activate(id, name)
  activeId.value = id
  if (store.authExpired.value) pool.retainActive(id)
}

type PageState = { limpetEpoch: string; limpetSession?: string; limpetName?: string; limpetPanel?: true }
const pageEpoch = crypto.randomUUID?.() ?? `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
let panelBackPending = false
let afterPanelBack: (() => void) | undefined

function consumePanel(next?: () => void) {
  const state: PageState | null = history.state
  if (state?.limpetEpoch !== pageEpoch || !state.limpetPanel) return false
  if (next) afterPanelBack = next
  if (!panelBackPending) {
    panelBackPending = true
    history.back()
  }
  return true
}

function hideProject() {
  projectOpen.value = false
  projectLocation.value = undefined
  cancelProjectDrag()
}

function closeProject() {
  if (!consumePanel()) hideProject()
}

function showProject(location?: ProjectLocation) {
  const id = activeId.value
  if (!id || (location && location.sessionId !== id)) return
  if (!projectOpen.value && !desktop.value) {
    const state: PageState | null = history.state
    if (state?.limpetEpoch !== pageEpoch || state.limpetSession !== id || state.limpetPanel) return
    projectInvoker = document.activeElement instanceof HTMLElement ? document.activeElement : undefined
    history.pushState({ ...state, limpetPanel: true } satisfies PageState, '')
  }
  projectLocation.value = location
  projectOpen.value = true
}

function toggleProject() {
  if (projectOpen.value) closeProject()
  else showProject()
}

function projectModalKey(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    closeProject()
  } else if (e.key === 'Tab') {
    const modal = projectModal.value
    if (!modal) return
    const controls = [...modal.querySelectorAll<HTMLElement>('button:enabled, input:enabled, a[href], [tabindex="0"]')]
      .filter((el) => el.getClientRects().length > 0)
    const index = controls.indexOf(document.activeElement as HTMLElement)
    if (index === -1 || (e.shiftKey ? index === 0 : index === controls.length - 1)) {
      e.preventDefault()
      const target = e.shiftKey ? controls.at(-1) : controls[0]
      target?.focus()
    }
  }
}

watch(mobileProject, async (open) => {
  const invoker = projectInvoker
  if (!open) projectInvoker = undefined
  await nextTick()
  if (open && mobileProject.value) projectModal.value?.focus()
  else if (!open && !mobileProject.value && !desktop.value && activeId.value) {
    if (invoker?.isConnected) invoker.focus({ preventScroll: true })
    else document.querySelector<HTMLElement>('[data-terminal-active="true"] [aria-label="项目文件"]')?.focus()
  }
})

function open(id: string, name: string) {
  if (id !== activeId.value && consumePanel(() => open(id, name))) return
  const entering = !activeId.value
  const switching = !entering && activeId.value !== id
  activateSession(id, name)
  store.markSeen(id)
  // PWA/浏览器的返回手势依赖历史栈：进终端压一条记录；终端间切换原地替换，
  // 保证无论切过几个会话，一次返回都直接回到会话列表。不改 URL 路径。
  const state: PageState = { limpetSession: id, limpetName: name, limpetEpoch: pageEpoch }
  if (entering) history.pushState(state, '')
  else if (switching) history.replaceState(state, '')
}

function back() {
  if (consumePanel(back)) return
  // 有本页压入的历史记录时交给 popstate 回列表（弹掉该记录，避免残留前进项）。
  if (history.state?.limpetEpoch === pageEpoch && history.state?.limpetSession) {
    history.back()
    return
  }
  activateSession()
  void store.refresh({ silent: true })
}

function onPopState(e: PopStateEvent) {
  const state: PageState | null = e.state
  const next = afterPanelBack
  afterPanelBack = undefined
  panelBackPending = false
  if (state?.limpetEpoch !== pageEpoch) {
    history.replaceState({ limpetEpoch: pageEpoch } satisfies PageState, '')
    activateSession()
    void store.refresh({ silent: true })
    return
  }
  if (state.limpetPanel) {
    if (!desktop.value && state.limpetSession === activeId.value) {
      projectInvoker = document.activeElement instanceof HTMLElement ? document.activeElement : undefined
      projectOpen.value = true
    } else {
      consumePanel()
    }
    return
  }
  if (projectOpen.value && !desktop.value) hideProject()
  activateSession(state.limpetSession, state.limpetName)
  if (!state.limpetSession) void store.refresh({ silent: true })
  next?.()
}

function cancelLayoutDrags() {
  cancelDrag()
  cancelProjectDrag()
}

onMounted(() => {
  // 刷新/重载后历史条目可能残留上一轮的会话标记：清掉，让返回手势仍等价于回列表。
  history.replaceState({ limpetEpoch: pageEpoch } satisfies PageState, '')
  window.addEventListener('popstate', onPopState)
  desktopMedia.addEventListener('change', onDesktopChange)
  window.addEventListener('storage', onSidebarStorage)
  window.addEventListener('resize', updateViewport)
  window.addEventListener('blur', cancelLayoutDrags)
  void store.refresh({ silent: true })
  void store.loadScrollback()
  stopAutoRefresh = store.startAutoRefresh(() => activeId.value)
})

onBeforeUnmount(() => {
  window.removeEventListener('popstate', onPopState)
  desktopMedia.removeEventListener('change', onDesktopChange)
  window.removeEventListener('storage', onSidebarStorage)
  window.removeEventListener('resize', updateViewport)
  window.removeEventListener('blur', cancelLayoutDrags)
  cancelLayoutDrags()
  stopAutoRefresh?.()
  renderAttention(0)
})
</script>

<template>
  <div class="limpet-layout relative grid h-dvh min-w-0 grid-cols-[minmax(0,1fr)]"
    :style="{ '--limpet-sidebar-width': isRail ? `calc(${RAIL_WIDTH}px + var(--limpet-safe-left))` : `${sidebarWidth}px`,
      '--limpet-project-width': `${widths.panel}px` }"
    :data-sidebar-resizing="sidebarResizing || undefined" :data-project-resizing="projectResizing || undefined"
    :data-project-panel="desktopProject || undefined">
    <SessionList
      ref="list"
      :class="activeId ? 'hidden lg:flex' : 'flex'"
      :store="store"
      :active-id="activeId"
      :sidebar-id="sidebarId"
      :is-rail="isRail"
      :sidebar-resizing="sidebarResizing"
      :inert="mobileProject"
      @toggle-sidebar="desktop && !pointer && !projectPointer && saveSidebarLayout({ ...committed, collapsed: !committed.collapsed })"
      @open="open"
    />
    <div class="terminal-stage" :data-list-view="!activeId || undefined" :inert="mobileProject">
      <TerminalView
        v-for="slot in pool.mounted"
        :key="slot.id"
        v-model:keys-open="keysOpen"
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
        :sidebar-resizing="layoutResizing"
        :project-panel-open="slot.id === activeId && projectOpen"
        :project-request="store.request"
        :order="store.order.value"
        :open-workspaces="store.openWorkspaces.value"
        :load-scrollback="store.loadScrollback"
        :save-scrollback="store.saveScrollback"
        @refresh-sessions="store.refresh"
        @session-auth-expired="store.authExpired.value = true"
        @session-ended="onSessionEnded(slot.id)"
        @evict="pool.remove(slot.id)"
        @open-session="open"
        @toggle-project="toggleProject"
        @open-project="showProject"
        @back="back"
      />
      <main v-if="!activeId" class="hidden h-full place-items-center lg:grid">
        <div class="grid justify-items-center gap-3 text-[13px] text-[var(--limpet-muted)]">
          <span class="grid size-11 place-items-center rounded-lg border border-[var(--limpet-line)] bg-[var(--limpet-hover-soft)]">
            <AppIcon name="terminal" :size="20" />
          </span>
          <p>选择一个会话开始</p>
          <button v-if="!store.authExpired.value" type="button" class="btn-surface" @click="list?.openCreate()">
            <AppIcon name="add" /> 新建会话
          </button>
        </div>
      </main>
    </div>
    <component :is="desktop ? 'aside' : 'div'" v-if="projectOpen && activeId" :id="projectId"
      ref="projectModal" :class="desktop ? 'project-dock' : 'project-modal'"
      aria-label="项目文件" :role="desktop ? undefined : 'dialog'" :aria-modal="mobileProject || undefined"
      :tabindex="mobileProject ? -1 : undefined" @keydown="mobileProject && projectModalKey($event)">
      <ProjectPanel :session-id="activeId" :request="store.request" :auth-expired="store.authExpired.value"
        :location="projectLocation" @close="closeProject" />
    </component>
    <div class="sidebar-resizer hidden lg:block" role="separator" aria-orientation="vertical" tabindex="0"
      aria-label="调整侧边栏宽度" :aria-controls="sidebarId" :aria-valuemin="RAIL_WIDTH"
      :aria-valuemax="MAX_EXPANDED_WIDTH" :aria-valuenow="sidebarWidth"
      :aria-valuetext="isRail ? `已收起（${RAIL_WIDTH}px）` : `${sidebarWidth}px`"
      @pointerdown="startSidebarDrag" @pointermove="moveSidebarDrag" @pointerup="finishSidebarDrag"
      @pointercancel="interruptSidebarDrag" @lostpointercapture="interruptSidebarDrag"
      @dblclick="resetSidebarWidth" @keydown="resizeSidebarByKey" />
    <div v-if="desktopProject" class="project-resizer" role="separator" aria-orientation="vertical" tabindex="0"
      aria-label="调整项目面板宽度" :aria-controls="projectId" :aria-valuemin="MIN_PROJECT_WIDTH"
      :aria-valuemax="Math.round(clampProjectWidth(720, viewport))" :aria-valuenow="Math.round(widths.panel)"
      @pointerdown="startProjectDrag" @pointermove="moveProjectDrag" @pointerup="stopProjectDrag"
      @pointercancel="stopProjectDrag" @lostpointercapture="stopProjectDrag"
      @dblclick="saveProjectWidth(DEFAULT_PROJECT_WIDTH)" @keydown="resizeProjectByKey" />
  </div>
</template>

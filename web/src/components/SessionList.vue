<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, toRaw, useId, useTemplateRef, watch } from 'vue'
import { formatCompactTime, formatRelativeTime, groupSessions, parseValidTime, workspaceSessionIds, undeliveredTask, type CreatedSession, type SessionItem, type SessionOrder, type WorkspaceGroup, type useSessions } from '../sessions'
import { visibleStatus } from '../attention'
import { aggregateSidebarStatus, toggleWorkspaces, workspaceColor } from '../sidebar-layout'
import { resolvedTheme, toggleTheme } from '../theme'
import HarnessIcon from './HarnessIcon.vue'
import AppIcon from './AppIcon.vue'
import SessionStatus, { statusLabel } from './SessionStatus.vue'

const props = defineProps<{
  store: ReturnType<typeof useSessions>; activeId?: string
  sidebarId: string; isRail: boolean; sidebarResizing: boolean
}>()
const emit = defineEmits<{ open: [id: string, name: string]; toggleSidebar: [] }>()
const { sessions, loading, refreshing, loadError, authExpired, request, refresh, order, saveOrder, resetOrder,
  endSession, unread, completions, closeWorkspace } = props.store
const busy = ref(false)
const closing = ref(new Set<string>())
const closingWorkspaces = ref(new Set<string>())
const closeError = ref('')
const createError = ref('')
const creating = ref(new Set<string>())
const homeBusy = computed(() => createBlocked(''))
const dragOrder = shallowRef<SessionOrder>()
const workspaces = computed(() => groupSessions(sessions.value, order.value, { frozen: dragOrder.value }))
const sidebar = useTemplateRef<HTMLElement>('sidebar')
const createButton = useTemplateRef<HTMLButtonElement>('createButton')
const expandSidebar = useTemplateRef<HTMLButtonElement>('expandSidebar')
const collapseSidebar = useTemplateRef<HTMLButtonElement>('collapseSidebar')
const themeToggleLabel = computed(() => resolvedTheme.value === 'dark' ? '切换浅色模式' : '切换深色模式')
const nowMs = ref(Date.now())
let clockTimer: number | undefined

function syncClock() {
  window.clearInterval(clockTimer)
  clockTimer = undefined
  if (document.visibilityState !== 'visible') return
  nowMs.value = Date.now()
  clockTimer = window.setInterval(() => { nowMs.value = Date.now() }, 30_000)
}

function rowStatus(session: SessionItem) {
  return visibleStatus(session.status, unread.value.has(session.id) || completions.has(session.id))
}

const orderDirty = computed(() => order.value.workspaces.length > 0 || Object.keys(order.value.sessions).length > 0)
const restoring = ref(false)
const orderError = ref('')
const railError = computed(() => [loadError.value, createError.value, closeError.value, orderError.value].filter(Boolean).join('；'))

async function toggleSidebar() {
  const wasRail = props.isRail
  hideTip()
  emit('toggleSidebar')
  await nextTick()
  if (wasRail !== props.isRail) (props.isRail ? expandSidebar.value : collapseSidebar.value)?.focus()
}

function railSessionStatus(session: SessionItem) {
  return session.status && rowStatus(session) ? statusLabel(session.status) : '空闲'
}

function openRailSession(session: SessionItem) {
  hideTip()
  emit('open', session.id, session.name)
}

async function openRailWorkspace(event: MouseEvent, group: WorkspaceGroup) {
  const section = (event.currentTarget as HTMLElement).parentElement
  hideTip()
  setCollapsed(group.key, false)
  if (event.detail === 0) {
    await nextTick()
    section?.querySelector<HTMLButtonElement>('.rail-session:not(:disabled)')?.focus()
  }
}

async function resetToTimeOrder() {
  if (restoring.value) return
  restoring.value = true
  orderError.value = ''
  try {
    await resetOrder()
  } catch (e) {
    orderError.value = '恢复排序失败：' + (e instanceof Error ? e.message : String(e))
  } finally {
    restoring.value = false
  }
}

// 细指针直拖行，粗指针仅在手柄上起拖。
interface DragVisual {
  kind: 'session' | 'workspace'
  groupKey: string // 会话拖拽：所属工作区 key；工作区拖拽：''
  id: string // 会话 ID 或工作区 key
  index: number // 当前插入位置（相对渲染列表，-1 未计算）
  active: boolean // 是否已越过触发阈值
}
const drag = ref<DragVisual | null>(null)
let dragCleanup: (() => void) | null = null
let dragClickPointer: number | undefined
const fineHoverPointer = window.matchMedia('(hover: hover) and (pointer: fine)')
const coarsePointer = matchMedia('(pointer: coarse)')

function clearDragClick(e: PointerEvent) {
  if (e.isTrusted) dragClickPointer = undefined
}

function suppressDragClick(e: PointerEvent) {
  if (!e.detail || e.pointerId !== dragClickPointer) return
  dragClickPointer = undefined
  e.preventDefault()
  e.stopImmediatePropagation()
}

function sessionClosing(id: string, key: string) {
  return closing.value.has(id) || closingWorkspaces.value.has(key)
}

function dragSourceValid(source: DragVisual) {
  if (props.isRail || authExpired.value) return false
  if (source.kind === 'workspace') {
    return !closingWorkspaces.value.has(source.id) && workspaces.value.some((group) => group.key === source.id)
  }
  return !sessionClosing(source.id, source.groupKey) && !collapsed.value.has(source.groupKey) &&
    workspaces.value.some((group) => group.key === source.groupKey && group.items.some((item) => !item.child && item.id === source.id))
}

function startDrag(e: PointerEvent, target: { kind: 'session'; groupKey: string; id: string } | { kind: 'workspace'; key: string }) {
  if (dragCleanup || !e.isPrimary || e.button !== 0) return
  const row = e.currentTarget as HTMLElement
  const pressed = e.target as Element
  if (pressed.closest('.row-action-trigger')) return
  if ((coarsePointer.matches || e.pointerType === 'touch') && !pressed.closest('.drag-handle')) return
  const visual = reactive<DragVisual>(target.kind === 'session'
    ? { kind: 'session', groupKey: target.groupKey, id: target.id, index: -1, active: false }
    : { kind: 'workspace', groupKey: '', id: target.key, index: -1, active: false })
  if (!dragSourceValid(visual)) return
  const listEl = target.kind === 'session'
    ? row.closest('ul')
    : (row.closest('section.workspace-group')?.parentElement ?? null)
  const onMove = (ev: PointerEvent) => {
    if (ev.pointerId !== e.pointerId) return
    if (!(ev.buttons & 1)) {
      cleanup()
      return
    }
    if (!visual.active) {
      if (Math.abs(ev.clientY - e.clientY) < 6) return
      visual.active = true
      const groups = workspaces.value
      dragOrder.value = {
        workspaces: groups.map((group) => group.key),
        sessions: Object.fromEntries(groups.map((group) => [group.key, group.items.filter(item => !item.child).map(item => item.id)])),
      }
      dragClickPointer = e.pointerId
      row.setPointerCapture(e.pointerId)
      window.addEventListener('keydown', onDragKeydown, true)
      closeActionMenu()
    }
    visual.index = computeInsertIndex(listEl, ev.clientY, visual.kind)
  }
  const cleanup = () => {
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
    window.removeEventListener('pointercancel', onCancel)
    window.removeEventListener('blur', cleanup)
    window.removeEventListener('keydown', onDragKeydown, true)
    row.removeEventListener('lostpointercapture', onLost)
    if (row.hasPointerCapture(e.pointerId)) row.releasePointerCapture(e.pointerId)
    dragCleanup = null
    drag.value = null
    dragOrder.value = undefined
  }
  const onUp = (ev: PointerEvent) => {
    if (ev.pointerId !== e.pointerId) return
    try {
      if (visual.active && visual.index >= 0 && dragSourceValid(visual)) commitDrag(visual, visual.index)
    } finally {
      cleanup()
    }
  }
  const onCancel = (ev: PointerEvent) => { if (ev.pointerId === e.pointerId) cleanup() }
  const onLost = (ev: PointerEvent) => { if (ev.target === row) onCancel(ev) }
  const onDragKeydown = (ev: KeyboardEvent) => {
    if (ev.key !== 'Escape') return
    ev.preventDefault()
    ev.stopImmediatePropagation()
    cleanup()
  }
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
  window.addEventListener('pointercancel', onCancel)
  window.addEventListener('blur', cleanup)
  row.addEventListener('lostpointercapture', onLost)
  dragCleanup = cleanup
  drag.value = visual
}

watch(() => drag.value && !dragSourceValid(drag.value), (invalid) => { if (invalid) dragCleanup?.() })

// computeInsertIndex 按指针 Y 与各行中点比较，返回「插到第几行之前」（等于行数＝插到最后）。
// 高度为 0 的行（折叠组等）跳过。
function computeInsertIndex(listEl: HTMLElement | null, y: number, kind: 'session' | 'workspace'): number {
  if (!listEl) return -1
  const selector = kind === 'session' ? ':scope > li[data-session-id]' : ':scope > section[data-workspace-key]'
  const rows = [...listEl.querySelectorAll(selector)]
  let index = rows.length
  for (let i = 0; i < rows.length; i++) {
    const rect = rows[i].getBoundingClientRect()
    if (rect.height <= 0 || rows[i].hasAttribute('data-child')) continue
    if (y < rect.top + rect.height / 2) {
      index = i
      break
    }
  }
  return index
}

async function saveOrderSafe(next: SessionOrder) {
  orderError.value = ''
  try {
    await saveOrder(next)
  } catch (e) {
    orderError.value = '保存排序失败：' + (e instanceof Error ? e.message : String(e))
  }
}

function commitDrag(visual: DragVisual, index: number) {
  if (visual.kind === 'session') {
    const group = workspaces.value.find((g) => g.key === visual.groupKey)
    if (!group) return
    const ids = group.items.filter((item) => !item.child).map((item) => item.id)
    index = group.items.slice(0, index).filter((item) => !item.child).length
    const from = ids.indexOf(visual.id)
    if (from < 0) return
    let to = index <= from ? index : index - 1
    to = Math.max(0, Math.min(to, ids.length - 1))
    if (to === from) return
    ids.splice(from, 1)
    ids.splice(to, 0, visual.id)
    void saveOrderSafe({ workspaces: [...order.value.workspaces], sessions: { ...order.value.sessions, [visual.groupKey]: ids } })
    return
  }
  const keys = workspaces.value.map((g) => g.key)
  const from = keys.indexOf(visual.id)
  if (from < 0) return
  let to = index <= from ? index : index - 1
  to = Math.max(0, Math.min(to, keys.length - 1))
  if (to === from) return
  keys.splice(from, 1)
  keys.splice(to, 0, visual.id)
  void saveOrderSafe({ workspaces: keys, sessions: { ...order.value.sessions } })
}

function sessionBefore(groupKey: string, i: number): boolean {
  const d = drag.value
  return d?.kind === 'session' && d.groupKey === groupKey && d.index === i
}

function sessionAfter(groupKey: string, count: number, i: number): boolean {
  const d = drag.value
  return d?.kind === 'session' && d.groupKey === groupKey && d.index >= count && i === count - 1
}

function isDraggingSession(groupKey: string, id: string): boolean {
  const d = drag.value
  return !!d?.active && d.kind === 'session' && d.groupKey === groupKey && d.id === id
}

function workspaceBefore(i: number): boolean {
  const d = drag.value
  return d?.kind === 'workspace' && d.index === i
}

function workspaceAfter(i: number, total: number): boolean {
  const d = drag.value
  return d?.kind === 'workspace' && d.index >= total && i === total - 1
}

function isDraggingWorkspace(key: string): boolean {
  const d = drag.value
  return !!d?.active && d.kind === 'workspace' && d.id === key
}
const collapsedKey = 'limpet.collapsed-workspaces'
const collapsed = ref(new Set<string>())
try {
  const saved: unknown = JSON.parse(localStorage.getItem(collapsedKey) ?? '[]')
  if (Array.isArray(saved)) collapsed.value = new Set(saved.filter((key): key is string => typeof key === 'string'))
} catch { /* Use the default expanded state when storage is unavailable. */ }

function setCollapsed(key: string, next: boolean) {
  if (collapsed.value.has(key) === next) return
  if (next) {
    collapsed.value.add(key)
    if (menuTarget.value?.groupKey === key) closeActionMenu()
  } else collapsed.value.delete(key)
}

watch(collapsed, () => {
  try {
    localStorage.setItem(collapsedKey, JSON.stringify([...collapsed.value]))
  } catch { /* The current page still keeps its collapse state. */ }
}, { deep: true })

const bulk = computed(() => toggleWorkspaces(workspaces.value.map(group => group.key), collapsed.value))
const bulkLabel = computed(() => bulk.value.collapse ? '收起全部工作区' : '展开全部工作区')

function toggleAll() {
  if (bulk.value.collapse) closeActionMenu()
  collapsed.value = bulk.value.next
}

function groupStatus(group: WorkspaceGroup) {
  return aggregateSidebarStatus(group.items.map(item => visibleStatus(item.status, unread.value.has(item.id))))
}

const activeWorkspace = computed(() => workspaces.value.find((group) => group.items.some((item) => item.id === props.activeId)))
watch([() => props.activeId, () => activeWorkspace.value?.key], ([id, key]) => {
  if (id && key !== undefined) setCollapsed(key, false)
})

const presets = [
  { id: 'shell', label: 'Shell', flag: '' },
  { id: 'codex', label: 'Codex', flag: '--no-daemon --yolo' },
  { id: 'agy', label: 'agy', flag: '--dangerously-skip-permissions' },
] as const
type Preset = typeof presets[number]['id']
const templates = ref<{ name: string; description: string }[]>([])
const delivery = ref<ReturnType<typeof undeliveredTask>>()
const deliveryDialog = useTemplateRef<HTMLDialogElement>('deliveryDialog')
const copyTaskButton = useTemplateRef<HTMLButtonElement>('copyTaskButton')

async function loadOptions(target: MenuTarget | Action, kind: 'templates' | 'workspaces') {
  try {
    const response = await request('/api/' + kind, { signal: AbortSignal.timeout(3000) })
    if (!response?.ok) return
    const options = await response.json()
    if (authExpired.value) return
    if ('trigger' in target) {
      if (menuTarget.value !== target || !actionMenu.value?.matches(':popover-open')) return
    } else if (toRaw(action.value) !== target || !dialog.value?.open) return
    if (kind === 'templates') templates.value = options
    else workspaceHistory.value = options
  } catch {
    // 可选项加载失败时仍可使用预设和手动目录。
    return
  }
  await nextTick()
  if ('trigger' in target && menuTarget.value === target && actionMenu.value?.matches(':popover-open')) {
    positionActionMenu(actionMenu.value, target.trigger)
  }
}
const workspaceHistory = ref<string[]>([])
const workspaceListId = useId()
const actionMenuId = useId()
const actionMenu = useTemplateRef<HTMLDivElement>('actionMenu')
type MenuTarget = { trigger: HTMLButtonElement } & (
  { kind: 'header-create'; groupKey?: never } |
  { kind: 'session'; sessionId: string; groupKey: string } |
  { kind: 'workspace-create' | 'workspace-actions'; groupKey: string }
)
const menuTarget = shallowRef<MenuTarget>()
const menuGroup = computed(() => workspaces.value.find((group) => group.key === menuTarget.value?.groupKey))
const menuSession = computed(() => {
  const target = menuTarget.value
  if (target?.kind === 'session') return menuGroup.value?.items.find((session) => session.id === target.sessionId)
})
let returnMenuFocus = false

function restoreActionFocus(trigger: HTMLButtonElement) {
  const destination = [trigger, createButton.value, collapseSidebar.value, expandSidebar.value]
    .find((button) => button?.isConnected && !button.disabled && button.getClientRects().length)
  destination?.focus({ preventScroll: true })
}

function ownsMenuFocus(target: MenuTarget) {
  return document.activeElement === target.trigger || actionMenu.value?.contains(document.activeElement)
}

function closeActionMenu(restoreFocus?: boolean) {
  const target = menuTarget.value
  if (!target) return
  const restore = restoreFocus ?? (returnMenuFocus || ownsMenuFocus(target))
  returnMenuFocus = false
  menuTarget.value = undefined
  const el = actionMenu.value
  if (el?.matches(':popover-open')) el.hidePopover()
  if (restore) void nextTick(() => {
    if (!menuTarget.value && !action.value && !document.querySelector('dialog[open], [popover]:not([role="tooltip"]):popover-open')) {
      restoreActionFocus(target.trigger)
    }
  })
}

function onMenuBeforeToggle(event: ToggleEvent) {
  const target = menuTarget.value
  if (event.newState === 'closed' && target) returnMenuFocus = !!ownsMenuFocus(target)
}

function onMenuToggle() {
  if (!actionMenu.value?.matches(':popover-open')) closeActionMenu()
}

function openSessionContextMenu(event: MouseEvent, groupKey: string, sessionId: string) {
  if (!fineHoverPointer.matches || authExpired.value || sessionClosing(sessionId, groupKey)) return
  const trigger = (event.currentTarget as HTMLElement).querySelector<HTMLButtonElement>('.session-menu-trigger')
  if (trigger) void toggleActionMenu(event, { kind: 'session', groupKey, sessionId, trigger }, { x: event.clientX, y: event.clientY })
}

async function toggleActionMenu(event: MouseEvent, target: MenuTarget, point?: { x: number; y: number }) {
  event.preventDefault()
  const { trigger } = target
  const el = actionMenu.value!
  if (!point && el.matches(':popover-open') && menuTarget.value?.trigger === trigger) {
    closeActionMenu(true)
    return
  }
  const focusItem = (!point && event.detail === 0) || el.contains(document.activeElement)
  returnMenuFocus = false
  if (target.kind === 'header-create' || target.kind === 'workspace-create') {
    templates.value = []
    workspaceHistory.value = []
  }
  menuTarget.value = target
  hideTip()
  await nextTick()
  if (menuTarget.value !== target) return
  if (!el.matches(':popover-open')) el.showPopover({ source: trigger })
  positionActionMenu(el, trigger, point)
  if (target.kind === 'header-create' || target.kind === 'workspace-create') void loadOptions(target, 'templates')
  if (target.kind === 'header-create') void loadOptions(target, 'workspaces')
  if (focusItem) el.querySelector<HTMLButtonElement>('button:not(:disabled)')?.focus({ preventScroll: true })
}

function positionActionMenu(el: HTMLElement, trigger: HTMLElement, point?: { x: number; y: number }) {
  const anchor = trigger.getBoundingClientRect()
  const width = el.offsetWidth
  const height = el.offsetHeight
  const margin = 8
  const gap = 4
  const bottom = point?.y ?? anchor.bottom
  const topEdge = point?.y ?? anchor.top
  const below = bottom + gap
  const above = topEdge - height - gap
  const maxTop = window.innerHeight - height - margin
  const top = below > maxTop && topEdge > window.innerHeight - bottom ? above : below
  const right = (point?.x ?? anchor.right) + gap
  const maxLeft = window.innerWidth - width - margin
  const left = right <= maxLeft ? right : (point?.x ?? anchor.right) - width
  el.style.top = `${Math.max(margin, Math.min(top, maxTop))}px`
  el.style.left = `${Math.max(margin, Math.min(left, maxLeft))}px`
}

function toggleWorkspaceMenu(event: MouseEvent, groupKey: string, kind: 'workspace-create' | 'workspace-actions') {
  return toggleActionMenu(event, { kind, groupKey, trigger: event.currentTarget as HTMLButtonElement })
}

function toggleSessionMenu(event: MouseEvent, groupKey: string, sessionId: string) {
  return toggleActionMenu(event, { kind: 'session', groupKey, sessionId, trigger: event.currentTarget as HTMLButtonElement })
}

watch(() => {
  const target = menuTarget.value
  const group = menuGroup.value
  if (!target) return false
  if (props.isRail || authExpired.value) return true
  if (target.kind === 'header-create') return false
  if (!group || closingWorkspaces.value.has(target.groupKey)) return true
  if (target.kind === 'session') {
    return !menuSession.value || closing.value.has(target.sessionId) || collapsed.value.has(target.groupKey)
  }
  return target.kind === 'workspace-create' && creating.value.has(target.groupKey)
}, (invalid) => { if (invalid) closeActionMenu() })

let sidebarObserver: ResizeObserver
onMounted(() => {
  document.addEventListener('visibilitychange', syncClock)
  syncClock()
  let width = sidebar.value!.getBoundingClientRect().width
  sidebarObserver = new ResizeObserver(() => {
    const next = sidebar.value!.getBoundingClientRect().width
    if (next === width) return
    width = next
    closeActionMenu()
    if (!width) dragCleanup?.()
  })
  sidebarObserver.observe(sidebar.value!)
  window.addEventListener('pointerdown', clearDragClick, true)
  window.addEventListener('click', suppressDragClick, true)
})
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', syncClock)
  window.clearInterval(clockTimer)
  sidebarObserver.disconnect()
  closeActionMenu(false)
  dragCleanup?.()
  window.removeEventListener('pointerdown', clearDragClick, true)
  window.removeEventListener('click', suppressDragClick, true)
})

function createKey(cwd: string) {
  return cwd === '~' || !cwd.trim() ? '' : cwd
}

function createBlocked(cwd: string) {
  const key = createKey(cwd)
  return creating.value.has(key) || closingWorkspaces.value.has(key)
}

async function requestCreate(cwd: string, preset: Preset, template = '', task = ''): Promise<CreatedSession | undefined> {
  if (authExpired.value || createBlocked(cwd)) return
  const key = createKey(cwd)
  creating.value.add(key)
  createError.value = ''
  try {
    const res = await request('/api/term', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cwd: key || '~', ...(template ? { template, task } : { preset }) }),
    })
    if (!res || authExpired.value) return
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error ?? 'HTTP ' + res.status)
    }
    return await res.json()
  } finally {
    creating.value.delete(key)
  }
}

function openCreated(created: CreatedSession, task = '') {
  emit('open', created.id, created.name)
  const failed = undeliveredTask(created, task)
  if (failed) {
    delivery.value = failed
    void nextTick(() => deliveryDialog.value?.showModal())
  }
  void refresh({ silent: true })
}

async function quickCreate(preset: Preset = 'shell', cwd = '~') {
  closeActionMenu(false)
  try {
    const created = await requestCreate(cwd, preset)
    if (created) openCreated(created)
  } catch (error) {
    createError.value = '新建失败：' + (error instanceof Error ? error.message : String(error))
  }
}

const railTip = useTemplateRef<HTMLDivElement>('railTip')
const railTipId = useId()
type Tip = { kind: 'workspace'; group: WorkspaceGroup } |
  { kind: 'session'; group: WorkspaceGroup; session: SessionItem }
const tip = ref<Tip>()
const liveTipSession = computed(() => {
  const current = tip.value
  if (current?.kind === 'session') {
    return sessions.value.find((session) => session.id === current.session.id) ?? current.session
  }
})
let tipRequest: { target: HTMLElement; content: Tip } | undefined
let showTipTimer = 0
let hideTipTimer = 0

function hideTip() {
  const el = railTip.value
  tipRequest = undefined
  clearTimeout(showTipTimer)
  showTipTimer = 0
  cancelHideTip()
  tip.value = undefined
  if (el?.matches(':popover-open')) el.hidePopover()
}

function cancelHideTip() {
  clearTimeout(hideTipTimer)
  hideTipTimer = 0
}

function scheduleHideTip(e: Event) {
  const request = tipRequest
  if (!request) return
  const el = railTip.value
  if (e.currentTarget !== request.target && e.currentTarget !== el) return
  cancelHideTip()
  if (request.target.matches(':focus-visible') || e.type === 'blur' && request.target.matches(':hover')) return
  clearTimeout(showTipTimer)
  showTipTimer = 0
  hideTipTimer = window.setTimeout(() => {
    hideTipTimer = 0
    if (!request.target.matches(':hover, :focus-visible') && !el?.matches(':hover')) hideTip()
  }, 120)
}

function showTip(e: PointerEvent | FocusEvent, content: Tip) {
  const target = e.currentTarget as HTMLElement
  if (props.sidebarResizing || (e instanceof PointerEvent ? e.pointerType !== 'mouse' : !target.matches(':focus-visible'))) return
  const el = railTip.value!
  if (tipRequest?.target === target && (showTipTimer || el.matches(':popover-open'))) {
    cancelHideTip()
    return
  }
  hideTip()
  const request = tipRequest = { target, content }
  showTipTimer = window.setTimeout(async () => {
    showTipTimer = 0
    if (!target.isConnected) return
    tip.value = content
    await nextTick()
    if (tipRequest !== request || !target.isConnected || !el.isConnected || !el.showPopover) return
    const rect = target.getBoundingClientRect()
    if (!rect.width || !rect.height) return
    el.showPopover()
    const tipRect = el.getBoundingClientRect()
    const margin = 8
    const maxTop = window.innerHeight - tipRect.height - margin
    el.style.top = `${Math.max(margin, Math.min(rect.top, maxTop))}px`
    el.style.left = `${rect.right + 8}px`
  }, 180)
}

function onWindowKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') hideTip()
}

function onTipToggle(e: ToggleEvent) {
  const el = railTip.value
  if (tip.value && e.newState === 'closed' && e.currentTarget === el && !el?.matches(':popover-open')) hideTip()
}

watch(() => props.isRail, () => hideTip())
watch(() => props.sidebarResizing, (resizing) => { if (resizing) hideTip() })
onMounted(() => window.addEventListener('keydown', onWindowKeydown, true))
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onWindowKeydown, true)
  hideTip()
})

type Action = { mode: 'create'; cwd: string; preset: Preset; template: string; task: string } |
  { mode: 'rename' | 'close'; id: string; name: string } |
  { mode: 'close-workspace'; key: string; title: string; expectedIds: string[]; stale: boolean } |
  { mode: 'details'; id: string; snapshot: SessionItem }
const action = ref<Action | null>(null)
const actionError = ref('')
const dialog = useTemplateRef('dialog')
let dialogTrigger: HTMLButtonElement | undefined
const actionTitle = computed(() => {
  switch (action.value?.mode) {
    case 'create': return '新建会话'
    case 'rename': return '重命名会话'
    case 'close': return '关闭会话'
    case 'close-workspace': return '关闭全部会话'
    case 'details': return '会话详情'
    default: return ''
  }
})
const workspaceToClose = computed(() => {
  const current = action.value
  if (current?.mode === 'close-workspace') return workspaces.value.find((group) => group.key === current.key)
})
const confirmingClose = computed(() => action.value?.mode === 'close' || action.value?.mode === 'close-workspace')
const workspaceCloseBusy = computed(() => action.value?.mode === 'close-workspace' && closingWorkspaces.value.has(action.value.key))
const targetsToClose = computed(() => {
  const current = action.value
  if (current?.mode !== 'close-workspace') return []
  return workspaceSessionIds(sessions.value, current.key)
})

watch([targetsToClose, workspaceToClose], ([ids, group]) => {
  const current = action.value
  if (current?.mode !== 'close-workspace') return
  if (!group || ids.length !== current.expectedIds.length || ids.some(id => !current.expectedIds.includes(id))) {
    current.stale = true
  }
}, { flush: 'sync' })

function refreshTargets() {
  const current = action.value
  if (current?.mode !== 'close-workspace' || !workspaceToClose.value) return
  current.expectedIds = targetsToClose.value
  current.title = workspaceToClose.value.title
  current.stale = false
  actionError.value = ''
}

const workspaceCloseMessage = computed(() => {
  const current = action.value
  if (current?.mode !== 'close-workspace') return ''
  const visible = workspaceToClose.value?.items ?? []
  const elsewhere = current.expectedIds.filter(id => !visible.some(item => item.id === id))
  const names = elsewhere.map(id => {
    const name = sessions.value.find(item => item.id === id)?.name
    return name ? `${name} (${id})` : id
  })
  let text = `关闭工作区「${current.title}」的全部 ${current.expectedIds.length} 个会话将终止其进程。`
  if (names.length) text += '包括在其他工作区展示的子会话：' + names.join('、') + '。'
  if (visible.some(item => !current.expectedIds.includes(item.id))) text += '随父会话显示在本组的其他工作区子会话不在关闭范围内。'
  return text
})
const liveDetails = computed(() => {
  const current = action.value
  if (current?.mode === 'details') return sessions.value.find((session) => session.id === current.id)
})
watch(liveDetails, (session) => {
  if (session && action.value?.mode === 'details') action.value.snapshot = session
}, { flush: 'sync' })
const detailsStatus = computed(() => {
  const session = liveDetails.value
  if (!session) return '已结束'
  const status = session.status && statusLabel(session.status)
  return status || (session.attached ? '使用中' : '空闲')
})

function selectSessionAction(mode: 'rename' | 'close' | 'details') {
  const session = menuSession.value
  const trigger = menuTarget.value?.trigger
  if (!session || !trigger) return
  closeActionMenu(true)
  void openAction(mode === 'details' ? { mode, id: session.id, snapshot: session } :
    { mode, id: session.id, name: session.name }, trigger)
}

function selectWorkspaceClose() {
  const group = menuGroup.value
  const target = menuTarget.value
  if (!group || target?.kind !== 'workspace-actions' || closingWorkspaces.value.has(group.key)) return
  closeActionMenu(true)
  void openAction({
    mode: 'close-workspace', key: group.key, title: group.title,
    expectedIds: workspaceSessionIds(sessions.value, group.key), stale: false,
  }, target.trigger)
}

const copyFeedback = shallowRef<{ button: HTMLButtonElement; text: string }>()
let copyTimer = 0

async function copyText(event: MouseEvent, value: string) {
  const button = event.currentTarget as HTMLButtonElement
  const container = button.closest<HTMLElement>('dialog[open], [popover]:popover-open') ?? document.body
  const feedback = { button, text: '' }
  clearTimeout(copyTimer)
  copyFeedback.value = feedback
  let copied = false
  try {
    if (navigator.clipboard) {
      await navigator.clipboard.writeText(value)
      copied = true
    }
  } catch { /* Use the focused overlay for the legacy copy command below. */ }
  if (!copied && copyFeedback.value === feedback && button.isConnected &&
    (container === document.body || container.matches('dialog[open], :popover-open'))) {
    const previousFocus = document.activeElement as HTMLElement | null
    const input = document.createElement('textarea')
    input.value = value
    input.readOnly = true
    input.style.cssText = 'position: fixed; opacity: 0; pointer-events: none;'
    container.append(input)
    try {
      input.focus({ preventScroll: true })
      input.select()
      copied = document.execCommand('copy')
    } catch { /* Report failure when the copy command is rejected. */ }
    finally {
      input.remove()
      previousFocus?.focus({ preventScroll: true })
    }
  }
  if (copyFeedback.value !== feedback || !button.isConnected) return
  copyFeedback.value = { button, text: copied ? '已复制' : '复制失败' }
  copyTimer = window.setTimeout(() => { copyFeedback.value = undefined }, 1200)
}

function copyLabel(button: HTMLButtonElement | null) {
  return copyFeedback.value?.button === button && copyFeedback.value.text || '复制'
}

const copyDirButton = useTemplateRef<HTMLButtonElement>('copyDirButton')
const copyConversationButton = useTemplateRef<HTMLButtonElement>('copyConversationButton')
const copyIdButton = useTemplateRef<HTMLButtonElement>('copyIdButton')
onBeforeUnmount(() => clearTimeout(copyTimer))

type DirEntry = { name: string; path: string }
type DirListing = { path: string; parent: string; dirs: DirEntry[] }
const dirOpen = ref(false)
const dirInput = ref('')
const dirPath = ref('')
const dirParent = ref('')
const dirEntries = ref<DirEntry[]>([])
const dirLoading = ref(false)
const dirError = ref('')
const dirFilter = ref('')
const showHiddenDirs = ref(false)
const dirAddrInput = useTemplateRef<HTMLInputElement>('dirAddrInput')
const newDirOpen = ref(false)
const newDirName = ref('')
const newDirBusy = ref(false)
const newDirError = ref('')
const newDirInput = useTemplateRef<HTMLInputElement>('newDirInput')
let dirReqSeq = 0

const filteredDirEntries = computed(() => {
  const q = dirFilter.value.trim().toLowerCase()
  if (!q) return dirEntries.value
  return dirEntries.value.filter((item) => item.name.toLowerCase().includes(q))
})

function cancelNewDir() {
  newDirOpen.value = false
  newDirName.value = ''
  newDirError.value = ''
  newDirBusy.value = false
}

function resetDirBrowser() {
  dirReqSeq++
  dirOpen.value = false
  dirInput.value = ''
  dirPath.value = ''
  dirParent.value = ''
  dirEntries.value = []
  dirLoading.value = false
  dirError.value = ''
  dirFilter.value = ''
  showHiddenDirs.value = false
  cancelNewDir()
}

async function browseDir(target: string) {
  const seq = ++dirReqSeq
  dirLoading.value = true
  dirError.value = ''
  const params = new URLSearchParams()
  if (target) params.set('path', target)
  if (showHiddenDirs.value) params.set('hidden', '1')
  try {
    const res = await request('/api/dirs?' + params.toString())
    if (seq !== dirReqSeq || !res) return
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error ?? 'HTTP ' + res.status)
    }
    const data: DirListing = await res.json()
    if (seq !== dirReqSeq) return
    if (data.path !== dirPath.value) {
      dirFilter.value = ''
      cancelNewDir()
    }
    dirPath.value = data.path
    dirInput.value = data.path
    dirParent.value = data.parent
    dirEntries.value = data.dirs
  } catch (e) {
    if (seq !== dirReqSeq) return
    dirError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (seq === dirReqSeq) dirLoading.value = false
  }
}

function openDirPicker() {
  if (action.value?.mode !== 'create') return
  const initial = action.value.cwd.trim() || '~'
  dirOpen.value = true
  dirInput.value = initial
  dirFilter.value = ''
  cancelNewDir()
  void browseDir(initial)
  void nextTick(() => dirAddrInput.value?.focus())
}

function closeDirPicker() {
  dirReqSeq++
  dirOpen.value = false
  dirLoading.value = false
  cancelNewDir()
}

function jumpDir() {
  void browseDir(dirInput.value.trim() || '~')
}

function confirmDirPicker() {
  if (action.value?.mode === 'create') {
    const chosen = dirInput.value.trim() || dirPath.value
    if (chosen) action.value.cwd = chosen
  }
  closeDirPicker()
}

function toggleHiddenDirs() {
  showHiddenDirs.value = !showHiddenDirs.value
  void browseDir(dirPath.value || dirInput.value.trim() || '~')
}

function toggleNewDir() {
  if (newDirOpen.value) {
    cancelNewDir()
    return
  }
  if (!dirPath.value || dirLoading.value) return
  newDirOpen.value = true
  newDirName.value = ''
  newDirError.value = ''
  void nextTick(() => newDirInput.value?.focus())
}

async function submitNewDir() {
  if (newDirBusy.value || !dirPath.value) return
  const name = newDirName.value.trim()
  if (!name) {
    newDirError.value = '请输入文件夹名称'
    return
  }
  newDirBusy.value = true
  newDirError.value = ''
  try {
    const res = await request('/api/dirs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ parent: dirPath.value, name }),
    })
    if (!res) return
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error ?? 'HTTP ' + res.status)
    }
    const created: DirEntry = await res.json()
    cancelNewDir()
    await browseDir(created.path)
  } catch (e) {
    newDirError.value = e instanceof Error ? e.message : String(e)
  } finally {
    newDirBusy.value = false
  }
}

function onNewDirEnter(e: KeyboardEvent) {
  if (e.isComposing || e.keyCode === 229) return
  e.preventDefault()
  void submitNewDir()
}

function onDialogCancel(e: Event) {
  if (!dirOpen.value) return
  e.preventDefault()
  if (newDirOpen.value) {
    cancelNewDir()
    return
  }
  closeDirPicker()
}

function reloadPage() {
  location.reload()
}

async function openAction(next: Action, trigger?: HTMLButtonElement) {
  hideTip()
  if (busy.value || authExpired.value || ('id' in next && closing.value.has(next.id))) return
  resetDirBrowser()
  dialogTrigger = trigger
  action.value = next
  actionError.value = ''
  await nextTick()
  if (toRaw(action.value) === next && !dialog.value?.open) dialog.value?.showModal()
}

async function openCreate(template = '') {
  const target = menuTarget.value
  if (target?.kind !== 'workspace-create' && target?.kind !== 'header-create') return
  closeActionMenu(false)
  const next: Action = { mode: 'create', cwd: target.groupKey || '~', preset: 'shell', template, task: '' }
  await openAction(next, target.trigger)
  if (toRaw(action.value) !== next) return
  if (!template) void loadOptions(next, 'templates')
  void loadOptions(next, 'workspaces')
}

defineExpose({ quickCreate, homeBusy })

function onDialogClose() {
  const el = dialog.value
  if (!el || el.open) return
  el.returnValue = ''
  const trigger = dialogTrigger
  resetDirBrowser()
  action.value = null
  dialogTrigger = undefined
  if (trigger) void nextTick(() => {
    if (authExpired.value || action.value || menuTarget.value ||
        document.querySelector('dialog[open], [popover]:not([role="tooltip"]):popover-open')) return
    restoreActionFocus(trigger)
  })
}

watch(authExpired, (expired) => {
  if (expired) {
    hideTip()
    dialog.value?.close()
  }
})

function preventComposingSubmit(e: KeyboardEvent) {
  if (e.isComposing || e.keyCode === 229) e.preventDefault()
}

async function submitAction() {
  const current = action.value
  if (!current || current.mode === 'details' || !dialog.value?.open || busy.value || authExpired.value) return
  if (current.mode === 'close') {
    dialog.value?.close()
    await closeSession(current.id)
    return
  }
  if (current.mode === 'close-workspace') {
    const { key, expectedIds } = current
    if (current.stale || closingWorkspaces.value.has(key)) return
    closingWorkspaces.value.add(key)
    actionError.value = ''
    closeError.value = ''
    try {
      if (await closeWorkspace(key, expectedIds)) {
        setCollapsed(key, false)
        if (action.value === current) dialog.value?.close()
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      if (action.value === current && dialog.value?.open) actionError.value = message
      else closeError.value = message
    } finally {
      closingWorkspaces.value.delete(key)
    }
    return
  }
  if (current.mode === 'rename' && closing.value.has(current.id)) return
  busy.value = true
  actionError.value = ''
  try {
    if (current.mode === 'create') {
      const { cwd, preset, template, task } = current
      const created = await requestCreate(cwd, preset, template, task)
      if (created) {
        if (action.value === current) dialog.value?.close()
        openCreated(created, task)
      }
      return
    }
    const res = await request('/api/term/' + encodeURIComponent(current.id) + '/rename', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: current.name.trim() }),
    })
    if (!res) return
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error ?? 'HTTP ' + res.status)
    }
    if (action.value === current) dialog.value?.close()
    await refresh({ silent: true })
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function closeSession(id: string) {
  if (closing.value.has(id) || authExpired.value) return
  closing.value.add(id)
  closeError.value = ''
  try {
    const res = await request('/api/term/' + encodeURIComponent(id) + '/close', { method: 'POST' })
    if (!res) return
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error ?? 'HTTP ' + res.status)
    }
    endSession(id)
    await refresh({ silent: true })
  } catch (e) {
    closeError.value = '关闭失败：' + (e instanceof Error ? e.message : String(e))
  } finally {
    closing.value.delete(id)
  }
}

function fmtTime(iso: string) {
  const timestamp = parseValidTime(iso)
  if (timestamp === undefined) return '—'
  const d = new Date(timestamp)
  const now = new Date()
  const hm = String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0')
  return d.toDateString() === now.toDateString()
    ? '今天 ' + hm
    : (d.getMonth() + 1) + '/' + d.getDate() + ' ' + hm
}
</script>

<template>
  <aside :id="sidebarId" ref="sidebar" aria-label="会话列表" :data-sidebar-mode="isRail ? 'rail' : 'expanded'"
    class="session-list min-h-0 min-w-0 flex-col bg-[var(--limpet-surface)] lg:border-r lg:border-[var(--limpet-line)]">
    <template v-if="isRail">
      <header class="rail-tools border-b border-[var(--limpet-line)]">
        <button ref="expandSidebar" class="icon-btn rail-tool" aria-label="展开侧边栏" title="展开侧边栏" @click="toggleSidebar">
          <AppIcon name="panelOpen" :size="18" />
        </button>
        <button v-if="!authExpired" class="icon-btn rail-tool" aria-label="新建会话" title="新建会话"
          :disabled="homeBusy" :aria-busy="creating.has('')" @click="quickCreate()">
          <AppIcon :name="creating.has('') ? 'activity' : 'add'" :size="18" />
        </button>
      </header>
      <div class="rail-scroll min-h-0 flex-1 overflow-y-auto overscroll-contain py-2" @scroll.passive="hideTip">
        <button v-if="authExpired" class="control mx-auto text-[var(--limpet-danger)]" aria-label="刷新页面"
          title="登录已失效，点击刷新页面" @click="reloadPage">
          <AppIcon name="alert" :size="18" />
        </button>
        <template v-else>
          <button v-if="railError" class="icon-btn rail-tool mb-2 text-[var(--limpet-danger)]" aria-label="展开侧边栏查看错误"
            :title="railError" @click="toggleSidebar">
            <AppIcon name="alert" :size="18" />
          </button>
          <section v-for="group in workspaces" :key="group.key" :aria-label="group.title" class="rail-group">
            <button v-if="collapsed.has(group.key)" type="button" class="rail-folder"
              :aria-label="`${group.title}，${group.items.length} 个会话`"
              :aria-describedby="tip?.kind === 'workspace' && tip.group.key === group.key ? railTipId : undefined"
              :data-session-status="groupStatus(group)"
              @pointerenter="showTip($event, { kind: 'workspace', group })" @pointerleave="scheduleHideTip"
              @focus="showTip($event, { kind: 'workspace', group })" @blur="scheduleHideTip"
              @click="openRailWorkspace($event, group)">
              <span class="ws-swatch" :style="{ background: workspaceColor(group.key) }"></span>
              <span class="rail-count" aria-hidden="true">{{ group.items.length }}</span>
              <span class="rail-indicator rail-group-status" aria-hidden="true"></span>
            </button>
            <template v-else>
              <button v-for="s in group.items" :key="s.id" type="button" class="rail-session"
                :aria-label="`${s.name}，${railSessionStatus(s)}`"
                :aria-describedby="tip?.kind === 'session' && tip.session.id === s.id ? railTipId : undefined"
                :aria-current="activeId === s.id ? 'true' : undefined" :disabled="sessionClosing(s.id, group.key)"
                :data-session-id="s.id" :data-child="s.child" :data-fork="s.fork" :data-unread="unread.has(s.id) || undefined" :data-session-status="rowStatus(s)"
                @pointerenter="showTip($event, { kind: 'session', group, session: s })" @pointerleave="scheduleHideTip"
                @focus="showTip($event, { kind: 'session', group, session: s })" @blur="scheduleHideTip"
                @click="openRailSession(s)">
                <span v-if="s.child" aria-hidden="true" class="rail-child"></span>
                <AppIcon v-if="s.fork" name="branch" class="fork-icon" :size="18" />
                <HarnessIcon v-else :command="s.harness || s.cmd" :app="s.status?.app" />
                <SessionStatus v-if="rowStatus(s)" class="rail-indicator" ring
                  :status="s.status" :unread="unread.has(s.id)"
                  :new-completion="completions.get(s.id)" aria-hidden="true" />
              </button>
            </template>
          </section>
        </template>
      </div>
      <footer v-if="!authExpired" class="rail-tools border-t border-[var(--limpet-line)]">
        <button class="icon-btn rail-tool" aria-label="刷新列表" title="刷新列表" :disabled="refreshing" @click="refresh()">
          <AppIcon name="refresh" :size="18" :class="{ 'motion-safe:animate-spin': refreshing }" />
        </button>
        <button class="icon-btn rail-tool" :aria-label="themeToggleLabel" :title="themeToggleLabel" @click="toggleTheme">
          <AppIcon :size="18" :name="resolvedTheme === 'dark' ? 'sun' : 'moon'" />
        </button>
      </footer>
    </template>

    <header v-else class="sidebar-header">
      <h1>Limpet</h1>
      <span class="session-count">· {{ sessions.length }}</span>
      <div class="header-actions">
        <button v-if="!authExpired && workspaces.length" type="button" class="icon-btn"
          :aria-label="bulkLabel" :title="bulkLabel" @click="toggleAll">
          <AppIcon :name="bulk.collapse ? 'collapseAll' : 'expandAll'" :size="14" />
        </button>
        <div v-if="!authExpired" class="sidebar-create">
          <button ref="createButton" type="button" aria-label="新建会话" :disabled="homeBusy"
            :aria-busy="creating.has('')" @click="quickCreate()">
            <AppIcon v-if="creating.has('')" name="activity" :size="12" class="motion-safe:animate-spin" />
            <AppIcon v-else name="add" :size="12" /> 新建
          </button>
          <button type="button" aria-label="更多新建选项" :popovertarget="actionMenuId"
            :aria-expanded="menuTarget?.kind === 'header-create'"
            @click="toggleActionMenu($event, { kind: 'header-create', trigger: $event.currentTarget as HTMLButtonElement })">
            <AppIcon name="down" :size="14" />
          </button>
        </div>
        <button ref="collapseSidebar" type="button" class="icon-btn hidden lg:inline-flex"
          aria-label="收起侧边栏" title="收起侧边栏" @click="toggleSidebar">
          <AppIcon name="panelClose" :size="14" />
        </button>
      </div>
    </header>

    <div v-if="!isRail && authExpired" class="min-h-0 flex-1 space-y-2 overflow-y-auto px-3 py-3">
      <p role="alert" class="text-sm text-[var(--limpet-danger)]">登录已失效</p>
      <button class="control text-sm" @click="reloadPage">刷新页面</button>
    </div>

    <div v-else-if="!isRail" class="session-groups min-h-0 min-w-0 flex-1 overflow-y-auto overscroll-contain p-2" @scroll.passive="closeActionMenu()">
      <p v-if="createError" role="alert" class="wrap-anywhere p-2 text-sm text-[var(--limpet-danger)]">{{ createError }}</p>
      <p v-if="closeError" role="alert" class="wrap-anywhere p-2 text-sm text-[var(--limpet-danger)]">{{ closeError }}</p>
      <p v-if="loadError" role="alert" class="p-2 text-sm text-[var(--limpet-danger)]">
        {{ loadError }} <button class="control" :disabled="refreshing" @click="refresh()">
          <AppIcon v-if="refreshing" name="refresh" class="motion-safe:animate-spin" /> 重试
        </button>
      </p>
      <p v-else-if="loading && !sessions.length" class="p-2 text-sm text-[var(--limpet-muted)]">加载中…</p>
      <p v-else-if="!sessions.length" class="p-2 text-sm text-[var(--limpet-muted)]">还没有会话</p>

      <div v-if="orderDirty" class="order-restore mx-1 mb-1 flex items-center gap-2 rounded-md px-2 py-1 text-xs">
        <span class="min-w-0 flex-1 truncate text-[var(--limpet-muted)]">已自定义排序</span>
        <button type="button" class="shrink-0 text-[11.5px] text-[var(--limpet-muted)] hover:text-[var(--limpet-text)] disabled:opacity-50" :disabled="restoring" @click="resetToTimeOrder">
          恢复按时间排序
        </button>
      </div>
      <p v-if="orderError" role="alert" class="wrap-anywhere p-2 text-xs text-[var(--limpet-danger)]">{{ orderError }}</p>

      <section v-for="(group, index) in workspaces" :key="group.key" :data-workspace-key="group.key"
        class="workspace-group min-w-0"
        :class="{
          'drag-dragging': isDraggingWorkspace(group.key),
          'drag-target-before': workspaceBefore(index),
          'drag-target-after': workspaceAfter(index, workspaces.length),
        }">
        <div class="workspace-heading relative flex min-w-0 items-center"
          @pointerdown="startDrag($event, { kind: 'workspace', key: group.key })">
          <h2 class="min-w-0 flex-1">
            <button type="button" class="workspace-toggle flex w-full min-w-0 items-center text-left"
              :aria-expanded="!collapsed.has(group.key)" :aria-controls="workspaceListId + '-' + index"
              @click="setCollapsed(group.key, !collapsed.has(group.key))">
              <AppIcon :name="collapsed.has(group.key) ? 'right' : 'down'" :size="12" class="shrink-0 text-[var(--limpet-subtle)]" />
              <span class="ws-swatch" :style="{ background: workspaceColor(group.key) }"></span>
              <bdi class="min-w-0 flex-1 truncate" dir="ltr" :title="group.key || '~'">{{ group.title }}</bdi>
              <span v-if="collapsed.has(group.key)" class="workspace-dot" :data-session-status="groupStatus(group)" aria-hidden="true"></span>
              <span class="workspace-count shrink-0 tabular-nums text-[var(--limpet-subtle)]"
                aria-hidden="true">{{ group.items.length }}</span>
            </button>
          </h2>
          <div class="workspace-actions flex shrink-0 items-center self-stretch">
            <button type="button" class="icon-btn-inline row-action-trigger workspace-menu-trigger"
              :aria-label="`在此工作区新建：${group.title}`" :popovertarget="actionMenuId"
              :aria-expanded="menuTarget?.groupKey === group.key && menuTarget.kind === 'workspace-create'"
              :aria-busy="creating.has(group.key)" :disabled="creating.has(group.key) || closingWorkspaces.has(group.key)"
              @click="toggleWorkspaceMenu($event, group.key, 'workspace-create')">
              <AppIcon v-if="creating.has(group.key)" name="activity" :size="14" class="motion-safe:animate-spin" />
              <AppIcon v-else name="add" :size="14" />
            </button>
            <span class="drag-handle" aria-hidden="true">
              <AppIcon name="grip" :size="14" />
            </span>
            <button type="button"
              class="icon-btn-inline row-action-trigger workspace-actions-trigger"
              :aria-label="`工作区操作：${group.title}`" :popovertarget="actionMenuId"
              :aria-expanded="menuTarget?.groupKey === group.key && menuTarget.kind === 'workspace-actions'"
              :aria-busy="closingWorkspaces.has(group.key)" :disabled="closingWorkspaces.has(group.key)"
              @click="toggleWorkspaceMenu($event, group.key, 'workspace-actions')">
              <AppIcon name="more" :size="14" />
            </button>
          </div>
        </div>
        <ul v-show="!collapsed.has(group.key)" :id="workspaceListId + '-' + index" class="workspace-items min-w-0">
          <li v-for="(s, si) in group.items" :key="s.id" :data-session-id="s.id" :data-child="s.child" :data-fork="s.fork" :data-unread="unread.has(s.id) || undefined"
            class="session-row flex min-w-0" :data-depth="s.depth"
            :data-session-status="rowStatus(s)"
            @pointerdown="!s.child && startDrag($event, { kind: 'session', groupKey: group.key, id: s.id })"
            @contextmenu="openSessionContextMenu($event, group.key, s.id)"
            :class="{
              'session-row-active': activeId === s.id,
              'drag-dragging': isDraggingSession(group.key, s.id),
              'drag-target-before': sessionBefore(group.key, si),
              'drag-target-after': sessionAfter(group.key, group.items.length, si),
            }">
            <!-- Keep right-clicks inside the native light-dismiss boundary while using the same menu. -->
            <button
              class="session-entry tree-entry min-w-0 flex-1 text-left disabled:opacity-50"
              :aria-current="activeId === s.id ? 'true' : undefined"
              :disabled="sessionClosing(s.id, group.key)"
              :popovertarget="menuTarget ? actionMenuId : undefined"
              @click.prevent="closeActionMenu(false); emit('open', s.id, s.name)"
            >
              <span v-for="(branch, level) in s.branches" :key="level" class="tree-line" :data-branch="branch.shape" :data-track="branch.track"
                :class="{ 'tree-start': !si || level > group.items[si - 1]!.depth }" aria-hidden="true"></span>
              <AppIcon v-if="s.fork" name="branch" class="fork-icon" :size="15" />
              <HarnessIcon v-else :command="s.harness || s.cmd" :app="s.status?.app" />
              <span :title="s.name" class="session-name">{{ s.name }}</span>
              <time v-if="!s.child || s.fork || rowStatus(s)" :datetime="s.lastActive || s.created"
                :title="`最近活动：${new Date(s.lastActive || s.created).toLocaleString()}`">{{ formatCompactTime(s.lastActive || s.created, nowMs) }}</time>
              <SessionStatus ring :status="s.status" :unread="unread.has(s.id)" :new-completion="completions.get(s.id)" />
            </button>
            <span v-if="!s.child" class="drag-handle" :data-disabled="sessionClosing(s.id, group.key) || undefined" aria-hidden="true">
              <AppIcon name="grip" :size="14" />
            </span>
            <span v-else class="drag-placeholder" aria-hidden="true"></span>
            <button type="button" class="icon-btn-inline row-action-trigger session-menu-trigger"
              :aria-label="`会话操作：${s.name}`" :aria-expanded="menuTarget?.kind === 'session' && menuTarget.sessionId === s.id"
              :popovertarget="actionMenuId" :disabled="sessionClosing(s.id, group.key)" @click="toggleSessionMenu($event, group.key, s.id)">
              <AppIcon name="more" :size="14" />
            </button>
          </li>
        </ul>
      </section>
    </div>

    <footer v-if="!isRail && !authExpired" class="sidebar-footer flex shrink-0 items-center justify-between gap-1 border-t border-[var(--limpet-line)] px-3 py-1.5">
      <button type="button" class="icon-btn -ms-1.5" aria-label="刷新列表" :disabled="refreshing" @click="refresh()">
        <AppIcon name="refresh" :size="14" :class="{ 'motion-safe:animate-spin': refreshing }" /> 刷新
      </button>
      <button type="button" class="icon-btn -me-1.5 flex-row-reverse" :aria-label="themeToggleLabel" @click="toggleTheme">
        <AppIcon :name="resolvedTheme === 'dark' ? 'sun' : 'moon'" :size="14" /> {{ resolvedTheme === 'dark' ? '浅色' : '深色' }}
      </button>
    </footer>

    <div :id="actionMenuId" ref="actionMenu" popover="auto" class="action-popover"
      @beforetoggle="onMenuBeforeToggle" @toggle="onMenuToggle">
      <div v-if="menuSession" :key="menuSession.id" class="grid">
        <button type="button" class="action-item" @click="selectSessionAction('rename')">
          <AppIcon name="edit" :size="14" /> 重命名
        </button>
        <button type="button" class="action-item" @click="selectSessionAction('details')">
          <AppIcon name="info" :size="14" /> 会话详情
        </button>
        <hr class="action-divider" />
        <button type="button" class="action-item action-danger" @click="selectSessionAction('close')">
          <AppIcon name="close" :size="14" /> 关闭会话
        </button>
      </div>
      <div v-else-if="menuTarget?.kind === 'header-create' || menuTarget?.kind === 'workspace-create'" class="grid min-w-0">
        <span v-if="menuTarget.kind === 'header-create'" class="menu-caption">在 ~ 启动</span>
        <button v-for="preset in presets" :key="preset.id" type="button" class="action-item"
          :disabled="createBlocked(menuTarget.groupKey ?? '')"
          @click="quickCreate(preset.id, menuTarget.groupKey)">
          <HarnessIcon :command="preset.id" /> {{ preset.label }}
          <span v-if="preset.flag" class="min-w-0 wrap-anywhere text-[length:var(--limpet-size-meta)] text-[var(--limpet-subtle)] [font-family:var(--limpet-mono)]">{{ preset.flag }}</span>
        </button>
        <template v-if="menuTarget.kind === 'header-create' && workspaceHistory.length">
          <hr class="action-divider" />
          <span class="menu-caption">最近目录</span>
          <button v-for="path in workspaceHistory.slice(0, 5)" :key="path" type="button"
            class="action-item min-w-0" :disabled="createBlocked(path)" @click="quickCreate('shell', path)">
            <AppIcon name="folder" :size="14" /><bdi class="truncate" :title="path">{{ path }}</bdi>
          </button>
        </template>
        <template v-if="templates.length">
          <hr class="action-divider" />
          <span class="menu-caption">hc 模板</span>
          <button v-for="entry in templates" :key="entry.name" type="button" class="action-item min-w-0"
            @click="openCreate(entry.name)">
            <HarnessIcon :command="entry.name" /><span class="truncate">{{ entry.name }}</span>
          </button>
        </template>
        <template v-if="menuTarget.kind === 'header-create'">
          <hr class="action-divider" />
          <button type="button" class="action-item" @click="openCreate()">
            <AppIcon name="folderPlus" :size="14" /> 指定目录新建…
          </button>
        </template>
      </div>
      <div v-else-if="menuGroup && menuTarget?.kind === 'workspace-actions'" class="grid">
        <button type="button" class="action-item action-danger" @click="selectWorkspaceClose">
          <AppIcon name="close" :size="14" /> 关闭全部会话
        </button>
      </div>
    </div>

    <dialog ref="dialog" closedby="closerequest" class="session-dialog" aria-labelledby="session-action-title"
      @cancel="onDialogCancel" @close="onDialogClose">
      <div v-if="action && !dirOpen" class="mb-3 flex min-w-0 items-center justify-between gap-2">
        <h2 id="session-action-title" class="font-semibold">{{ actionTitle }}</h2>
        <button type="button" class="icon-btn shrink-0" aria-label="关闭窗口" title="关闭" @click="dialog?.close()">
          <AppIcon name="close" class="size-4" />
        </button>
      </div>
      <div v-if="action?.mode === 'create' && dirOpen" class="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3">
        <div class="flex min-w-0 items-center gap-1.5">
          <button type="button" class="icon-btn shrink-0" aria-label="返回新建会话" title="返回" @click="closeDirPicker">
            <AppIcon name="back" class="size-4" />
          </button>
          <h2 id="session-action-title" class="truncate font-semibold">选择文件夹</h2>
        </div>

        <form class="flex min-w-0 gap-1.5" @submit.prevent="jumpDir">
          <input ref="dirAddrInput" v-model="dirInput" autocomplete="off" spellcheck="false" enterkeyhint="go"
            aria-label="文件夹路径" placeholder="~"
            class="min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-3 py-1.5 text-[length:var(--limpet-size-ui)] [font-family:var(--limpet-mono)] focus-visible:outline-[var(--limpet-accent)]"
            @keydown.enter="preventComposingSubmit" />
          <button type="submit" class="control shrink-0 text-[length:var(--limpet-size-ui)]" :disabled="dirLoading">跳转</button>
        </form>

        <div class="flex min-w-0 items-center gap-1.5">
          <div class="dir-filter flex min-h-8 min-w-0 flex-1 items-center gap-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-2 py-1 pointer-coarse:min-h-11">
            <input v-model="dirFilter" type="search" autocomplete="off" spellcheck="false"
              aria-label="筛选当前目录" placeholder="筛选当前目录…"
              class="min-w-0 flex-1 bg-transparent text-xs"
              @keydown.enter.prevent="preventComposingSubmit" />
            <button v-if="dirFilter" type="button" class="shrink-0 text-[var(--limpet-muted)] hover:text-[var(--limpet-text)]"
              aria-label="清空筛选" @click="dirFilter = ''">
              <AppIcon name="close" class="size-3.5" />
            </button>
          </div>
          <button type="button" class="control shrink-0 text-xs" :aria-expanded="newDirOpen"
            :disabled="dirLoading || !dirPath" @click="toggleNewDir">
            <AppIcon name="folderPlus" class="size-4" /> 新建
          </button>
          <button type="button" class="control shrink-0 text-xs"
            :class="{ 'text-[var(--limpet-accent)]': showHiddenDirs }"
            :aria-pressed="showHiddenDirs" :disabled="dirLoading" @click="toggleHiddenDirs">
            显示隐藏
          </button>
        </div>

        <form v-if="newDirOpen" class="space-y-1.5 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] p-2"
          @submit.prevent="submitNewDir">
          <div class="flex min-w-0 gap-1.5">
            <input ref="newDirInput" v-model="newDirName" autocomplete="off" spellcheck="false"
              aria-label="新文件夹名称" placeholder="输入新文件夹名称…"
              class="min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-surface)] px-2.5 py-1.5 text-[length:var(--limpet-size-ui)] focus-visible:outline-[var(--limpet-accent)]"
              :disabled="newDirBusy" @keydown.enter="onNewDirEnter" @keydown.escape.stop.prevent="cancelNewDir" />
            <button type="submit" class="control control-primary shrink-0 text-xs" :disabled="newDirBusy">
              {{ newDirBusy ? '创建中…' : '创建' }}
            </button>
            <button type="button" class="control shrink-0 text-xs" :disabled="newDirBusy" @click="cancelNewDir">
              取消
            </button>
          </div>
          <p v-if="newDirError" role="alert" class="wrap-anywhere text-xs text-[var(--limpet-danger)]">{{ newDirError }}</p>
        </form>

        <div class="h-72 max-h-[45dvh] overflow-y-auto overscroll-contain rounded-lg border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] p-1 [scrollbar-width:thin]">
          <div v-if="dirError" role="alert" class="space-y-2 p-3 text-xs text-[var(--limpet-danger)]">
            <p class="wrap-anywhere">{{ dirError }}</p>
            <div class="flex gap-1.5">
              <button type="button" class="control text-xs text-[var(--limpet-text)]"
                @click="browseDir(dirInput.trim() || dirPath || '~')">重试</button>
              <button type="button" class="control text-xs text-[var(--limpet-text)]"
                @click="browseDir('~')">回到 ~</button>
            </div>
          </div>
          <p v-else-if="dirLoading && !dirEntries.length && !dirParent" class="p-4 text-center text-xs text-[var(--limpet-muted)]">加载中…</p>
          <ul v-else class="grid min-w-0 gap-0.5">
            <li v-if="dirParent && !dirFilter.trim()" class="min-w-0">
              <button type="button"
                class="dir-entry flex min-h-8 w-full min-w-0 items-center gap-2 rounded px-2.5 py-1 text-left text-[length:var(--limpet-size-ui)] hover:bg-[var(--limpet-pressed)] active:bg-[var(--limpet-pressed)]"
                :disabled="dirLoading" @click="browseDir(dirParent)">
                <AppIcon name="folder" class="size-4 shrink-0 text-[var(--limpet-muted)]" />
                <span class="min-w-0 flex-1 font-medium [font-family:var(--limpet-mono)]">..</span>
              </button>
            </li>
            <li v-for="entry in filteredDirEntries" :key="entry.path" class="min-w-0">
              <button type="button"
                class="dir-entry group flex min-h-8 w-full min-w-0 items-center gap-2 rounded px-2.5 py-1 text-left text-[length:var(--limpet-size-ui)] hover:bg-[var(--limpet-pressed)] active:bg-[var(--limpet-pressed)]"
                :disabled="dirLoading" @click="browseDir(entry.path)">
                <AppIcon name="folder" class="size-4 shrink-0 text-[var(--limpet-muted)] group-hover:text-[var(--limpet-accent)]" />
                <bdi class="min-w-0 flex-1 truncate" dir="ltr">{{ entry.name }}</bdi>
                <AppIcon name="right" class="size-3.5 shrink-0 text-[var(--limpet-muted)] opacity-0 transition-opacity group-hover:opacity-100" />
              </button>
            </li>
            <li v-if="!dirEntries.length" class="p-4 text-center text-xs text-[var(--limpet-muted)]">
              当前目录下没有子目录
            </li>
            <li v-else-if="!filteredDirEntries.length" class="p-4 text-center text-xs text-[var(--limpet-muted)]">
              没有匹配的子目录
            </li>
          </ul>
        </div>

        <div class="flex justify-end gap-2 text-[length:var(--limpet-size-ui)]">
          <button type="button" class="control" @click="closeDirPicker">取消</button>
          <button type="button" class="control control-primary" :disabled="dirLoading" @click="confirmDirPicker">
            选择文件夹
          </button>
        </div>
      </div>

      <div v-else-if="action?.mode === 'details'" class="grid min-w-0 gap-3">
        <dl class="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-3 gap-y-2 text-[length:var(--limpet-size-ui)] [&>dt]:text-[var(--limpet-muted)] [&>dd]:wrap-anywhere">
          <dt>会话名</dt>
          <dd><bdi>{{ action.snapshot.name }}</bdi></dd>
          <dt>状态</dt>
          <dd>{{ detailsStatus }}</dd>
          <dt>工作目录</dt>
          <dd class="flex min-w-0 items-start gap-1">
            <bdi dir="ltr" class="min-w-0 flex-1 py-1.5 [font-family:var(--limpet-mono)]">{{ action.snapshot.cwd || '~' }}</bdi>
            <button ref="copyDirButton" type="button" class="icon-btn shrink-0 text-xs" aria-label="复制工作目录"
              @click="copyText($event, action.snapshot.cwd || '~')">
              <AppIcon name="copy" class="size-4" /> <span aria-live="polite">{{ copyLabel(copyDirButton) }}</span>
            </button>
          </dd>
          <dt>命令 / Harness</dt>
          <dd><bdi>{{ action.snapshot.harness || action.snapshot.cmd || '—' }}</bdi></dd>
          <dt>创建时间</dt>
          <dd>
            <time v-if="parseValidTime(action.snapshot.created) !== undefined"
              :datetime="action.snapshot.created">{{ new Date(action.snapshot.created).toLocaleString() }}</time>
            <template v-else>—</template>
          </dd>
          <dt>最近活动</dt>
          <dd>
            <time v-if="parseValidTime(action.snapshot.lastActive) !== undefined" :datetime="action.snapshot.lastActive">
              {{ formatRelativeTime(action.snapshot.lastActive!, nowMs) }}（{{ new Date(action.snapshot.lastActive!).toLocaleString() }}）
            </time>
            <template v-else>—</template>
          </dd>
          <template v-if="action.snapshot.conversationId">
            <dt>对话 ID</dt>
            <dd class="flex min-w-0 items-center gap-1">
              <bdi dir="ltr" class="min-w-0 flex-1 truncate [font-family:var(--limpet-mono)]"
                :title="action.snapshot.conversationId">{{ action.snapshot.conversationId }}</bdi>
              <button ref="copyConversationButton" type="button" class="icon-btn shrink-0 text-xs" aria-label="复制对话 ID"
                @click="copyText($event, action.snapshot.conversationId)">
                <AppIcon name="copy" class="size-4" /> <span aria-live="polite">{{ copyLabel(copyConversationButton) }}</span>
              </button>
            </dd>
          </template>
          <dt>会话 ID</dt>
          <dd class="flex min-w-0 items-start gap-1">
            <bdi dir="ltr" class="min-w-0 flex-1 py-1.5 [font-family:var(--limpet-mono)]">{{ action.id }}</bdi>
            <button ref="copyIdButton" type="button" class="icon-btn shrink-0 text-xs" aria-label="复制会话 ID"
              @click="copyText($event, action.id)">
              <AppIcon name="copy" class="size-4" /> <span aria-live="polite">{{ copyLabel(copyIdButton) }}</span>
            </button>
          </dd>
        </dl>
        <div class="flex justify-end">
          <button type="button" class="control text-[length:var(--limpet-size-ui)]" autofocus @click="dialog?.close()">关闭</button>
        </div>
      </div>

      <form v-else-if="action" class="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3" @submit.prevent="submitAction">
        <p v-if="action.mode === 'close'" class="min-w-0 wrap-anywhere text-[length:var(--limpet-size-ui)] text-[var(--limpet-muted)]">
          关闭「{{ action.name }}」会终止其中的进程。
        </p>
        <p v-else-if="action.mode === 'close-workspace'" class="min-w-0 wrap-anywhere text-[length:var(--limpet-size-ui)] text-[var(--limpet-muted)]">
          {{ workspaceCloseMessage }}
        </p>
        <template v-if="action.mode === 'create'">
          <fieldset class="m-0 min-w-0 border-0 p-0">
            <legend class="sr-only">启动预设</legend>
            <div class="segmented grid w-full grid-cols-3">
              <label v-for="preset in presets" :key="preset.id" class="min-h-7" :title="preset.flag">
                <input :checked="!action.template && action.preset === preset.id" @change="action.preset = preset.id; action.template = ''" type="radio" name="preset" :value="preset.id" class="sr-only" />
                {{ preset.label }}
              </label>
            </div>
          </fieldset>
          <label v-if="templates.length" class="flex min-w-0 items-center gap-2">
            <span class="shrink-0 text-[var(--limpet-muted)]">hc 模板</span>
            <select v-model="action.template" class="min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] p-2">
              <option value="">使用预设</option>
              <option v-for="entry in templates" :key="entry.name" :value="entry.name">{{ entry.name }}{{ entry.description ? ' · ' + entry.description : '' }}</option>
            </select>
          </label>
          <textarea v-if="action.template" v-model="action.task" aria-label="初始任务" placeholder="初始任务（可选）"
            class="min-w-0 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-3 py-2" />
          <div class="flex min-w-0 gap-1.5">
            <input v-model="action.cwd" autocomplete="off" spellcheck="false" aria-label="工作目录" placeholder="~"
              class="min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-3 py-2 focus-visible:outline-[var(--limpet-accent)]"
              @keydown.enter="preventComposingSubmit" />
            <button type="button" class="control shrink-0 text-[length:var(--limpet-size-ui)]" @click="openDirPicker">
              <AppIcon name="folder" class="size-4" /> 选择
            </button>
          </div>
          <div v-if="workspaceHistory.length" class="flex min-w-0 flex-wrap gap-1">
            <button v-for="path in workspaceHistory" :key="path" type="button"
              class="workspace-chip flex max-w-full items-center" @click="action.cwd = path">
              <bdi class="min-w-0 truncate" dir="ltr">{{ path }}</bdi>
            </button>
          </div>
        </template>
        <input v-if="action.mode === 'rename'" v-model="action.name" autofocus autocomplete="off" spellcheck="false" enterkeyhint="done"
          class="min-w-0 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-3 py-2 focus-visible:outline-[var(--limpet-accent)]"
          aria-label="会话名" placeholder="输入新的会话名"
          @keydown.enter="preventComposingSubmit" />
        <p v-if="action.mode === 'close-workspace' && action.stale && !workspaceCloseBusy" role="alert" class="text-[var(--limpet-danger)]">
          {{ workspaceToClose ? '会话已变动，请刷新后重新确认。' : '工作区已消失，请关闭窗口。' }}
        </p>
        <p v-if="actionError" role="alert" class="wrap-anywhere text-[length:var(--limpet-size-ui)] text-[var(--limpet-danger)]">{{ actionError }}</p>
        <div class="flex justify-end gap-2 text-[length:var(--limpet-size-ui)]">
          <button v-if="confirmingClose" type="button" class="control" autofocus @click="dialog?.close()">取消</button>
          <button v-else type="button" class="control" @click="dialog?.close()">取消</button>
          <button v-if="action.mode === 'close-workspace' && action.stale && workspaceToClose && !workspaceCloseBusy"
            type="button" class="control" @click="refreshTargets">刷新会话</button>
          <button type="submit" class="control" :class="confirmingClose ? 'control-danger' : 'control-primary'" :disabled="busy || workspaceCloseBusy ||
            (action.mode === 'close-workspace' && action.stale) ||
            (action.mode === 'create' && createBlocked(action.cwd))">
            {{ workspaceCloseBusy ? '关闭中…' : confirmingClose ? '确认关闭' : '确定' }}
          </button>
        </div>
      </form>
    </dialog>

    <Teleport to="body">
      <dialog ref="deliveryDialog" class="session-dialog" aria-label="初始任务未送达" @close="delivery = undefined">
        <div v-if="delivery" class="grid min-w-0 gap-3">
          <h2>初始任务未送达</h2>
          <p role="alert" class="wrap-anywhere text-[var(--limpet-danger)]">{{ delivery.reason }}</p>
          <textarea v-if="delivery.task" readonly aria-label="未送达的任务" :value="delivery.task" class="min-w-0 rounded-md bg-[var(--limpet-canvas)] p-2" />
          <div class="flex justify-end gap-2">
            <button v-if="delivery.task" ref="copyTaskButton" class="control" @click="copyText($event, delivery.task)">{{ copyLabel(copyTaskButton) }}</button>
            <button class="control control-primary" @click="deliveryDialog?.close()">关闭</button>
          </div>
        </div>
      </dialog>
    </Teleport>
    <div :id="railTipId" ref="railTip" popover="hint" role="tooltip" class="rail-tooltip"
      @pointerenter="cancelHideTip" @pointerleave="scheduleHideTip" @toggle="onTipToggle">
      <template v-if="tip?.kind === 'session' && liveTipSession">
        <bdi class="block font-medium">{{ liveTipSession.name }}</bdi>
        <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[var(--limpet-muted)]">
          <SessionStatus v-if="liveTipSession.status && rowStatus(liveTipSession)" :status="liveTipSession.status" :compact="true" />
          <span v-else>{{ railSessionStatus(liveTipSession) }}</span>
          <bdi>{{ tip.group.title }}</bdi>
          <span v-if="liveTipSession.harness || liveTipSession.cmd"
            class="[font-family:var(--limpet-mono)]">{{ liveTipSession.harness || liveTipSession.cmd }}</span>
          <time v-if="parseValidTime(liveTipSession.lastActive) !== undefined" :datetime="liveTipSession.lastActive"
            :title="`最近活动：${new Date(liveTipSession.lastActive!).toLocaleString()}`">{{ formatRelativeTime(liveTipSession.lastActive!, nowMs) }}</time>
          <time v-else :datetime="liveTipSession.created">{{ fmtTime(liveTipSession.created) }}</time>
        </div>
      </template>
      <template v-else-if="tip?.kind === 'workspace'">
        <bdi class="font-medium">{{ tip.group.title }}</bdi>
        <span class="ms-2 text-[var(--limpet-muted)]">{{ tip.group.items.length }} 个会话</span>
        <bdi dir="ltr" class="block text-[var(--limpet-muted)] [font-family:var(--limpet-mono)]">{{ tip.group.key || '~' }}</bdi>
      </template>
    </div>
  </aside>
</template>

<style scoped>
.session-list {
  padding: env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left);
  container: sidebar / inline-size;
}

.session-list > header,
.session-groups,
.rail-scroll {
  -webkit-user-select: none;
  user-select: none;
}

.sidebar-footer { font-size: var(--limpet-size-ui); }

.session-list[data-sidebar-mode="rail"] { padding-inline: var(--limpet-safe-left) 0; }

.sidebar-header {
  display: flex;
  align-items: center;
  flex: none;
  gap: 6px;
  padding: 9px 10px 8px 12px;
  border-bottom: 1px solid var(--limpet-line);
}
.sidebar-header h1 { font-size: 14px; font-weight: 600; }
.session-count { font-size: 11.5px; color: var(--limpet-muted); white-space: nowrap; }
.header-actions { display: flex; gap: 4px; align-items: center; margin-left: auto; }
.header-actions .icon-btn { min-inline-size: 24px; min-block-size: 24px; padding: 0; }
.sidebar-create {
  display: inline-flex;
  border-radius: 6px;
  font-size: 12px;
  font-weight: 500;
  background: var(--tree-selection);
  white-space: nowrap;
  transition: background-color 110ms ease;
}
.sidebar-create button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 26px;
  gap: 3px;
  padding-inline: 7px;
  border-radius: 6px 0 0 6px;
}
.sidebar-create button + button {
  padding-inline: 4px;
  border-left: 1px solid var(--limpet-line);
  border-radius: 0 6px 6px 0;
}
.sidebar-create button:hover { background: var(--limpet-pressed); }
.menu-caption { padding: 4px 8px; font-size: 12px; color: var(--limpet-muted); }
.action-item:disabled, .sidebar-create button:disabled { opacity: .55; }

.rail-tools {
  display: grid;
  flex-shrink: 0;
  gap: 4px;
  padding-block: 6px;
}
.rail-scroll { scrollbar-width: none; }
.rail-scroll::-webkit-scrollbar { display: none; }
.rail-group { display: grid; gap: 4px; }
.rail-group + .rail-group {
  margin-block-start: 6px;
  padding-block-start: 6px;
  border-block-start: 1px solid var(--limpet-divider);
}
.rail-tool, .rail-folder, .rail-session { margin-inline: auto; }
.rail-tool { inline-size: 36px; block-size: 36px; }

.rail-folder, .rail-session {
  position: relative;
  display: grid;
  place-items: center;
  inline-size: 40px;
  block-size: 40px;
  border-radius: 6px;
  transition: background-color 110ms ease;
}

.rail-folder { background: var(--limpet-control); }
.rail-folder:hover { background: var(--limpet-pressed); }
.rail-session { background: var(--limpet-elevated); }
.rail-session .harness-icon { width: 18px; height: 18px; }
.rail-child {
  position: absolute;
  inset: 0 auto auto -3px;
  width: 8px;
  height: 50%;
  border: solid var(--limpet-tree);
  border-width: 0 0 1.5px 1.5px;
  border-bottom-left-radius: 6px;
}
.rail-session[data-fork] .rail-child { border-color: var(--limpet-accent); }
.rail-session[data-child] { width: 34px; height: 34px; margin-right: 7px; }
.rail-session:disabled { opacity: 0.5; }
.rail-indicator, .rail-count { position: absolute; }
.rail-indicator { inset: 1px 1px auto auto; transform: scale(.75); transform-origin: top right; }
.rail-group-status, .workspace-dot {
  flex: none;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--limpet-warn);
}
.rail-group-status { inset: 4px 4px auto auto; transform: none; }
.rail-folder:not([data-session-status]) .rail-group-status, .workspace-dot:not([data-session-status]) { display: none; }
.rail-folder[data-session-status="error"] .rail-group-status, .workspace-dot[data-session-status="error"] { background: var(--limpet-danger); }
.rail-folder[data-session-status="done"] .rail-group-status, .workspace-dot[data-session-status="done"] { background: var(--limpet-accent); }
.rail-count {
  inset: auto 2px 2px auto;
  min-width: 12px;
  max-width: 36px;
  overflow: hidden;
  border-radius: 4px;
  padding-inline: 2px;
  background: var(--limpet-pressed);
  color: var(--limpet-text);
  font-size: 9px;
  line-height: 12px;
  font-variant-numeric: tabular-nums;
}

.session-row { position: relative; isolation: isolate; height: 30px; align-items: center; }
.session-row[data-child]:not([data-fork]) { height: 28px; }
.session-row::before {
  content: "";
  position: absolute;
  inset: 1px 0;
  z-index: -1;
  border-radius: 7px;
  transition: background-color 110ms ease;
}
.session-row:is(:hover, :has(.session-menu-trigger[aria-expanded="true"]))::before { background: var(--limpet-hover); }
.session-row.session-row-active::before { background: var(--tree-selection); }
.session-entry { --entry-pad-end: 6px; height: 100%; padding-inline: calc(28px - var(--indent) / 2) var(--entry-pad-end); }
.session-entry time { font-size: 11px; color: var(--limpet-subtle); font-variant-numeric: tabular-nums; }
.workspace-heading { padding-inline: 6px; border-radius: 7px; transition: background-color 110ms ease; }
.workspace-heading:is(:hover, :has(.workspace-actions > button[aria-expanded="true"])) { background: var(--limpet-hover); }
.workspace-group + .workspace-group { margin-top: 10px; }
.workspace-toggle { min-height: 28px; gap: 5px; font-size: 13px; font-weight: 600; }
.workspace-count { font-size: 11px; font-weight: 400; padding-right: 2px; }
.drag-handle, .drag-placeholder { display: none; }
.drag-handle { touch-action: none; color: var(--limpet-muted); }
.drag-handle[data-disabled] { opacity: 0.5; }

@container sidebar (width <= 264px) {
  .session-count { display: none; }
}

@container sidebar (width <= 236px) {
  .sidebar-header { padding-inline: 6px 4px; gap: 3px; }
  .header-actions { gap: 2px; }
  .sidebar-create button { padding-inline: 3px; gap: 2px; }
  .session-row[data-child] time { display: none; }
  .workspace-heading { padding-inline: 4px; }
  .session-entry { --indent: 16px; --tree-gap: 5px; --entry-pad-end: 5px; padding-inline: 18px var(--entry-pad-end); }
}

@media (pointer: coarse) {
  .header-actions .icon-btn { min-inline-size: 32px; min-block-size: 32px; }
  .sidebar-create button { min-height: 36px; min-width: 32px; }
  .workspace-toggle { min-height: 38px; }
  .workspace-count { display: none; }
  .session-row { height: 40px; }
  .session-row[data-child]:not([data-fork]) { height: 38px; }
  .drag-handle, .drag-placeholder {
    display: grid;
    min-inline-size: 32px;
    align-self: stretch;
    place-items: center;
  }
  .session-entry { padding-right: 0; }
  @container sidebar (width <= 280px) {
    .session-entry { --indent: 12px; --tree-gap: 3px; padding-left: 6px; }
  }
}

@media (pointer: fine) {
  .workspace-actions {
    position: absolute;
    inset-block: 0;
    right: 3px;
    opacity: 0;
    pointer-events: none;
  }
  .session-menu-trigger {
    position: absolute;
    inset-block: 0;
    right: 3px;
    margin-block: auto;
    opacity: 0;
    pointer-events: none;
  }
  .session-entry:not(:has(.status-ring)) {
    padding-inline-end: calc(15px + var(--tree-gap) + var(--entry-pad-end));
  }
  .workspace-heading:is(:hover, :has(:focus-visible), :has(.workspace-actions > button:is([aria-expanded="true"], [aria-busy="true"]))) {
    & .workspace-toggle > bdi {
      mask-image: linear-gradient(to right, #000 calc(100% - 20px), transparent calc(100% - 10px));
    }
    &:has(.workspace-actions-trigger) .workspace-toggle > bdi {
      mask-image: linear-gradient(to right, #000 calc(100% - 42px), transparent calc(100% - 30px));
    }
    & .workspace-count, & .workspace-dot { opacity: 0; }
    & .workspace-actions { opacity: 1; pointer-events: auto; }
  }
  .session-row:is(:hover, :has(:focus-visible), :has(.session-menu-trigger[aria-expanded="true"])) {
    & .session-menu-trigger { opacity: 1; pointer-events: auto; }
    & .status-ring { opacity: 0; pointer-events: none; }
  }
  @media (prefers-reduced-motion: no-preference) {
    .workspace-actions, .workspace-count, .workspace-dot, .status-ring { transition: opacity 110ms ease; }
    .session-menu-trigger { transition: opacity 110ms ease, background-color 110ms ease, color 110ms ease; }
  }
}

.drag-dragging {
  opacity: 0.45;
  user-select: none;
}
/* 插入位置指示线：用 inset box-shadow 画在目标行边缘，不改变布局高度。 */
.drag-target-before {
  box-shadow: inset 0 2px 0 0 var(--limpet-accent);
}
.drag-target-after {
  box-shadow: inset 0 -2px 0 0 var(--limpet-accent);
}
.order-restore {
  background: var(--limpet-hover-soft);
}
.rail-session[aria-current="true"] {
  background-color: var(--limpet-control);
  outline: 2px solid var(--limpet-accent);
  outline-offset: 1px;
}
.rail-session:not(:disabled):is(:hover, :active) { background: var(--limpet-hover); }
.action-popover {
  position: fixed;
  inset: auto;
  margin: 0;
  width: max-content;
  min-width: 10.5rem;
  max-width: min(24rem, calc(100vw - 1rem));
  max-height: calc(100dvh - 16px);
  overflow: auto;
  overscroll-behavior: contain;
}

.action-divider { margin-block: 3px; border-color: var(--limpet-divider); }

.action-item {
  display: flex;
  align-items: center;
  gap: 6px;
  min-block-size: 28px;
  padding-inline: 8px;
  border-radius: 6px;
  color: var(--limpet-text-secondary);
  font-size: var(--limpet-size-ui);
  text-align: start;
  transition: background-color 110ms ease, color 110ms ease;
}

.action-item .harness-icon { width: 16px; height: 16px; }
.action-item:hover { background: var(--limpet-hover); color: var(--limpet-text); }
.action-item:active { background: var(--limpet-pressed); }

.action-danger {
  --action-danger: var(--limpet-danger);
  color: var(--action-danger);
}

:where(:root[data-theme="light"]) .action-danger { --action-danger: #991b1b; }
.action-danger:hover { color: var(--action-danger); }

@media (pointer: coarse) {
  .action-item { min-block-size: 40px; }
  .dir-entry { min-height: 2.75rem; }
}

.rail-tooltip {
  position: fixed;
  inset: auto;
  margin: 0;
  padding: 6px 8px;
  font-size: var(--limpet-size-ui);
  line-height: 1.4;
  max-width: min(20rem, calc(100vw - 72px));
  max-height: calc(100dvh - 16px);
  overflow: auto;
  overflow-wrap: anywhere;
}

.session-dialog {
  margin: auto;
  width: min(29rem, calc(100% - max(1rem, env(safe-area-inset-left)) - max(1rem, env(safe-area-inset-right))));
  max-height: calc(100% - max(1rem, env(safe-area-inset-top)) - max(1rem, env(safe-area-inset-bottom)));
  overflow: auto;
  font-size: var(--limpet-size-ui);
}

.session-dialog h2 { font-size: var(--limpet-size-title); }
@media (pointer: fine) {
  .session-dialog input { font-size: 13px; }
}
.session-dialog input:focus-visible {
  outline: 2px solid var(--limpet-accent);
  outline-offset: -2px;
}
.dir-filter > input:focus-visible { outline: none; }
.dir-filter:has(> input:focus-visible) {
  outline: 2px solid var(--limpet-accent);
  outline-offset: -2px;
}
.workspace-chip {
  height: 24px;
  padding-inline: 6px;
  border: 1px solid var(--limpet-line);
  border-radius: 5px;
  background: var(--limpet-hover-soft);
  color: var(--limpet-muted);
  font: var(--limpet-size-meta) var(--limpet-mono);
}
.workspace-chip:hover { background: var(--limpet-hover); color: var(--limpet-text); }
</style>

<script lang="ts">
// 模块级：WebGL2 探测结果按浏览器会话缓存一次。
let rendererProbe: 'dom' | 'webgl' | null = null
let webglReprobeNeeded = false

// 挂载 WebGL addon 前探测硬件加速：
// 需要 OffscreenCanvas（含 transferToImageBitmap）与可用的 webgl2 上下文；
// 软件渲染器（RDP/虚拟机里的 SwiftShader、llvmpipe 等）跑 webgl 反而更慢，
// 必须回退 dom。任何异常一律静默回退 dom。
const SOFTWARE_RENDERER_PATTERNS = ['swiftshader', 'llvmpipe', 'softpipe', 'software', 'microsoft basic render']

function loseWebglContext(gl: WebGL2RenderingContext) {
  if (!gl.isContextLost()) gl.getExtension('WEBGL_lose_context')?.loseContext()
}

function probeRenderer(): 'dom' | 'webgl' {
  try {
    if (typeof OffscreenCanvas === 'undefined' || !OffscreenCanvas.prototype.transferToImageBitmap) return 'dom'
    // failIfMajorPerformanceCaveat 让软件实现（SwiftShader/llvmpipe）直接创建失败：
    // 隐私策略可能屏蔽 WEBGL_debug_renderer_info，仅靠字符串会漏判。
    const gl = new OffscreenCanvas(1, 1).getContext('webgl2', { failIfMajorPerformanceCaveat: true })
    if (!gl) return 'dom'
    try {
      let names = String(gl.getParameter(gl.RENDERER) ?? '')
      const debug = gl.getExtension('WEBGL_debug_renderer_info')
      if (debug) names += ' ' + String(gl.getParameter(debug.UNMASKED_RENDERER_WEBGL) ?? '')
      const lowered = names.toLowerCase()
      if (!gl.isContextLost() && !SOFTWARE_RENDERER_PATTERNS.some((p) => lowered.includes(p))) return 'webgl'
    } finally {
      loseWebglContext(gl)
    }
  } catch { /* 探测失败一律回退 dom */ }
  return 'dom'
}
</script>

<script setup lang="ts">
// 终端视图：xterm.js ↔ WebSocket ↔ Go(worker PTY)。
// 帧约定：二进制帧 = 终端 I/O；文本帧 = 控制 JSON（后端→ready/size/ping，前端→resize/pong）。
// 接入由调用方给定的会话 ID 直接进行（会话已在列表中创建）。
// 断线自动重连（spec 005）：网络抖动、切网、锁屏恢复、server 重启之后自动接回原会话。
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, useId, useTemplateRef, watch } from 'vue'
import { FitAddon } from '@xterm/addon-fit'
import { Unicode11Addon } from '@xterm/addon-unicode11'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { WebglAddon } from '@xterm/addon-webgl'
import { Terminal, type IBufferRange, type ITheme } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { groupSessions, MAX_SCROLLBACK, type OpenWorkspace, type ScrollbackResult, type SessionItem, type SessionOrder } from '../sessions'
import { visibleStatus, type SessionStatus as SessionStatusFields } from '../attention'
import { terminalIme } from '../terminal-ime'
import { isConnectionTimedOut, WebglRecovery, WEBGL_STABLE_WINDOW_MS, type TerminalStatus } from '../terminal-pool'
import {
  INPUT_SENTINEL, MAX_FONT_SIZE, MIN_FONT_SIZE, canCommitComposition, clampFontSize, encodePaste,
  inputEdit, inputSelection, inputText, isBurstPaste, navigationInput, pasteAfterInput, pasteEdit, pinchFontSize,
  readStoredFontSize, stickyControl, syncInput, type PasteSelection,
} from '../mobile-input'
import { clamp, isTouchContextMenu, type ContextGesture } from '../terminal-selection'
import { terminalCanvasSelection, type CanvasSelection, type SelectionOverlay } from '../terminal-canvas-selection'
import { terminalTouchGesture, TOUCH_DEAD_ZONE } from '../terminal-touch-gesture'
import { projectURL, requestProject, type ProjectLocation, type ProjectRequest, type ProjectResolution } from '../project-api'
import {
  parseProjectOscURI, projectCellAtPoint, projectPathAtPoint, projectRangeContains, projectTerminalLinks,
  type ProjectOscLink, type ProjectPathTarget,
} from '../project-terminal-links'
import { activeContentScrollTop, needsMobileFit, type MobileFitBaseline } from '../terminal-viewport'
import {
  cancelClipboardCandidate, clipboardBusy, nextClipboardEntryId, parseOsc52,
  queueClipboardCandidate, registerClipboardOsc, writeClipboard,
} from '../osc52'
import { resolvedTheme, setThemeMode, themeMode, type ResolvedTheme, type ThemeMode } from '../theme'
import {
  FULL_WIDTH_KEY, canExpandWidth, legacyWidthIsWidest, reconcileWidth, terminalViewport, widthLaunch,
  type LaunchMode, type WidthPreference,
} from '../full-width'
import AppIcon from './AppIcon.vue'
import SessionStatus from './SessionStatus.vue'

const props = defineProps<{
  active: boolean; ended: boolean
  sessionId: string; sessionName: string; sessions: SessionItem[]
  activeHarness?: SessionStatusFields['harness']
  unread: ReadonlySet<string>
  sessionsLoading: boolean; sessionsRefreshing: boolean; sessionsError: string; authExpired: boolean
  scrollback: number
  sidebarResizing?: boolean
  projectPanelOpen: boolean
  projectRequest: ProjectRequest
  order: SessionOrder
  openWorkspaces: OpenWorkspace[]
  loadScrollback: () => Promise<number>
  saveScrollback: (lines: number) => Promise<ScrollbackResult>
}>()
const emit = defineEmits<{
  back: []; openSession: [id: string, name: string]; evict: []
  refreshSessions: [options?: { silent: boolean }]; sessionAuthExpired: []
  toggleProject: []; openProject: [location: ProjectLocation]
}>()
// 快速切换弹窗与侧边栏共用一套分组排序：「临时工作区」有会话时才出现且排最底
// （不传 includeEmptyTemp，空分组不占位）。
const workspaces = computed(() => groupSessions(props.sessions, props.order, { openWorkspaces: props.openWorkspaces }))
const workspaceTitle = computed(() => workspaces.value.find((group) => group.items.some((session) => session.id === props.sessionId))?.title)

function switchStatus(session: SessionItem) {
  return visibleStatus(session.status, props.unread.has(session.id))
}

const BACKOFF_START_MS = 1000
const BACKOFF_MAX_MS = 30_000
const WRITE_HIGH_WATERMARK = 16 * 1024 * 1024
const OPEN_OVERLAY = 'dialog[open], .project-modal[aria-modal="true"], [popover]:not([role="tooltip"]):popover-open'
const LOCK_WIDTH = '{"type":"resize","cols":0,"rows":0}'
const RESTORE_WIDTH = '{"type":"resize","cols":0,"rows":0,"restore":true}'
const WIDEST_FEEDBACK = '当前已是最宽终端'
const OSC_TAP_WINDOW_MS = 500
const SHIFT_ENTER = '\x1b[13;2u'

const idPrefix = useId()
const switchId = idPrefix + '-quick-switch'
const quickSwitch = useTemplateRef<HTMLElement>('quickSwitch')
const desktopMedia = matchMedia('(min-width: 64rem)')
const toolsId = idPrefix + '-terminal-tools'
const scrollbackId = idPrefix + '-terminal-scrollback'
const scrollbackHintId = idPrefix + '-scrollback-hint'
const scrollbackErrorId = idPrefix + '-scrollback-error'
const keysOpen = defineModel<boolean>('keysOpen', { required: true })
const keyRow = useTemplateRef('keyRow')
const desktopInput = matchMedia('(min-width: 768px) and (pointer: fine)')
const desktopInputActive = ref(desktopInput.matches)
function syncDesktopInput() {
  desktopInputActive.value = desktopInput.matches
  if (desktopInput.matches) closeEditor()
}
const terminalPage = useTemplateRef('terminalPage')
const terminalFrame = useTemplateRef('terminalFrame')
const terminalHost = useTemplateRef('terminalHost')
const composerInput = useTemplateRef('composerInput')
const editorDialog = useTemplateRef('editorDialog')
const editorId = idPrefix + '-editor'
const fullscreen = ref(false)
const realtimeInput = shallowRef<HTMLTextAreaElement>()
const preedit = useTemplateRef('preedit')
const canvasOverlay = useTemplateRef('canvasOverlay')
const startHandle = useTemplateRef('startHandle')
const endHandle = useTemplateRef('endHandle')
const canvasToolbar = useTemplateRef('canvasToolbar')
const copyFeedback = ref('')
let copyFeedbackTimer = 0
const clipboardOwner = Symbol()
const clipboardBar = useTemplateRef<HTMLElement>('clipboardBar')
const clipboardOffer = shallowRef<{ id: number; text: string; current: Connection; epoch: number }>()
const projectOffer = shallowRef<{ location: ProjectLocation; caption: string }>()
let projectResolve: AbortController | undefined
let projectOfferTimer = 0
let clipboardEpoch = 1
let clipboardRequest = 0
let clipboardTimer = 0
let clipboardRemaining = 0
let clipboardVisibleSince: number | undefined
const term = shallowRef<Terminal>()
const fatalError = ref('')
const scrollbackInput = useTemplateRef('scrollbackInput')
const scrollbackDraft = ref(String(props.scrollback))
const scrollbackDirty = ref(false)
const scrollbackSaving = ref(false)
const scrollbackInvalid = ref(false)
const scrollbackError = ref('')
const scrollbackFeedback = ref('')

// reconnecting 包含退避等待。ended / authExpired 是终态，不再重连。
const status = ref<TerminalStatus>('connecting')
type Dimensions = { cols: number; rows: number }
type WidthStatus = 'enabled' | 'already_widest' | 'exited'
type WidthRequest = { ui: boolean } & ({ kind: 'open' | 'enable' } | { kind: 'expand'; borderWidth: number })
type WidthLaunchOptions = { persistOnConfirm?: boolean; legacyRestore?: boolean; notifyWidest?: boolean }
type Delivery = Uint8Array | Dimensions | 'fit' | { clipboardEpoch: number }
type WebglRenderer = { addon: WebglAddon; gl: WebGL2RenderingContext; listeners: AbortController; contextLost: boolean }
type Connection = {
  generation: number
  socket: WebSocket
  startedAt: number
  lastMsgAt: number
  ready: boolean
  live: boolean
  receivedClipboardEpoch: number
  parsedClipboardEpoch: number
  launchMode: LaunchMode
  widthOptions: WidthLaunchOptions
  preferenceSnapshot: WidthPreference
  remoteSize?: Dimensions
  fullWidthProtocol: boolean
  mountedLocked: boolean
  serverLocked: boolean
  widthRequest?: WidthRequest
  widthBaseline: number
  immediateSent: boolean
  queue: Delivery[]
  writingBytes: number
  scrollback: number
  draining: boolean
  resizing: boolean
  fit: FitAddon
  fitFrame: number
  fitTimer?: number
  fitQueued: boolean
  pendingFit: boolean
  reportedSize: Dimensions | null
  mobileFit?: MobileFitBaseline
  screen?: HTMLElement
  hoveredOsc?: { parsed: ProjectOscLink; range: IBufferRange }
  cleanTap?: { x: number; y: number; time: number; path: boolean }
  webgl?: WebglRenderer
  webglRecovery: WebglRecovery
  webglRecoveryTimer?: number
  webglStableTimer?: number
  touch?: ReturnType<typeof terminalTouchGesture>
  canvas?: CanvasSelection
  followOuter?: (force?: boolean) => void
  cancelFollow?: () => void
  syncLockedLayout?: () => void
  stopLayout?: () => void
  stopInput?: () => void
}
const encoder = new TextEncoder()
let connection: Connection | undefined
const supportsFullWidth = ref<boolean | null>(null)
const fullWidthActive = ref(false)
const coarsePointer = matchMedia('(pointer: coarse)')
const finePointerAvailable = matchMedia('(any-pointer: fine)')
const defaultFontSize = () => matchMedia('(min-width: 768px)').matches ? 13 : 11
const fontSizeKey = 'limpet.font-size'
const initialFontSize = localStorage.getItem(fontSizeKey)
const fontSize = ref(readStoredFontSize(initialFontSize, defaultFontSize()))
const fontSizeOverridden = ref(initialFontSize !== null)
const pinchLabel = ref(false)
let pinching: { distance: number; size: number; pastDeadZone: boolean } | undefined
let pinchLabelTimer = 0
const viewportHeight = ref<number>()
const viewportTop = ref(0)

// 终端配色：深色沿用原值；浅色按纸底（#f3f2ee）专门调校 ANSI 16 色，
// yellow/green/cyan/bright* 都用较深的饱和色，保证在浅灰底上清晰可读、不发荧光泛白。
const DARK_TERMINAL_THEME: ITheme = {
  background: '#121417', foreground: '#e6eaf0', cursor: '#34d399',
  selectionBackground: '#60a5fa66',
  black: '#242830', red: '#f87171', green: '#34d399', yellow: '#fbbf24',
  blue: '#60a5fa', magenta: '#c084fc', cyan: '#22d3ee', white: '#d8dde6',
  brightBlack: '#80899a', brightRed: '#fca5a5', brightGreen: '#6ee7b7', brightYellow: '#fde68a',
  brightBlue: '#93c5fd', brightMagenta: '#d8b4fe', brightCyan: '#67e8f9', brightWhite: '#f4f6fa',
}
const LIGHT_TERMINAL_THEME: ITheme = {
  background: '#f3f2ee', foreground: '#1f242c', cursor: '#0d9468', cursorAccent: '#f8faf9',
  selectionBackground: '#bfd8f2',
  black: '#333a44', red: '#c13033', green: '#116329', yellow: '#8a6500',
  blue: '#316dca', magenta: '#a03d9a', cyan: '#0b7a8b', white: '#8b929c',
  brightBlack: '#68707c', brightRed: '#d4443a', brightGreen: '#1a7f37', brightYellow: '#a97a0b',
  brightBlue: '#4383dd', brightMagenta: '#ad4bab', brightCyan: '#1188a0', brightWhite: '#565e6a',
}

function terminalTheme(theme: ResolvedTheme): ITheme {
  return theme === 'light' ? LIGHT_TERMINAL_THEME : DARK_TERMINAL_THEME
}

// 主题切换实时联动：只换配色，不断连 WebSocket、不重建终端实例。
watch(resolvedTheme, (theme) => {
  if (term.value) term.value.options.theme = terminalTheme(theme)
})

// 终端工具弹窗里的三态主题控件。
const THEME_MODES: { id: ThemeMode; label: string }[] = [
  { id: 'system', label: '系统' },
  { id: 'dark', label: '深色' },
  { id: 'light', label: '浅色' },
]

// 重连状态。gen 是接入代数：旧连接的异步核对与交付回调不得触及新实例。
let gen = 0
let waitingToReconnect = false
let reconnectDelay = 0
let reconnectTimer = 0
let watchdog = 0
let sessionCheck: AbortController | undefined
let unmounted = false

onMounted(() => {
  window.addEventListener('online', reconnectNow)
  desktopMedia.addEventListener('change', closeDesktopQuickSwitch)
  desktopInput.addEventListener('change', syncDesktopInput)
  document.addEventListener('keydown', selectionEscape, true)
  document.addEventListener('visibilitychange', reconnectNow)
  document.addEventListener('visibilitychange', syncClipboardTimer)
  document.addEventListener('visibilitychange', resumeWebglRecovery)
  window.visualViewport?.addEventListener('resize', syncViewport)
  window.visualViewport?.addEventListener('scroll', syncViewport)
  syncViewport()
  watchdog = window.setInterval(checkLiveness, 1000)
  void connect()
})

onBeforeUnmount(() => {
  unmounted = true
  invalidatePaste()
  window.removeEventListener('online', reconnectNow)
  desktopMedia.removeEventListener('change', closeDesktopQuickSwitch)
  desktopInput.removeEventListener('change', syncDesktopInput)
  document.removeEventListener('keydown', selectionEscape, true)
  document.removeEventListener('visibilitychange', reconnectNow)
  document.removeEventListener('visibilitychange', syncClipboardTimer)
  document.removeEventListener('visibilitychange', resumeWebglRecovery)
  window.visualViewport?.removeEventListener('resize', syncViewport)
  window.visualViewport?.removeEventListener('scroll', syncViewport)
  clearInterval(watchdog)
  clearTimeout(compositionTimer)
  sessionCheck?.abort()
  disposeConnection()
})

function disposeConnection() {
  clearProjectOffer()
  invalidateClipboard()
  if (!composerOpen.value) invalidatePaste()
  gen++
  clearTimeout(reconnectTimer)
  reconnectTimer = 0
  waitingToReconnect = false
  sessionCheck = undefined
  const previous = connection
  connection = undefined
  endPinch(false)
  resetRealtimeInput()
  if (previous) {
    previous.hoveredOsc = undefined
    previous.queue.length = 0
    cancelAnimationFrame(previous.fitFrame)
    clearTimeout(previous.fitTimer)
    previous.stopLayout?.()
    previous.stopInput?.()
    clearWebglTimers(previous)
    previous.webglRecovery.cancel()
    if (isWebglLost(previous.webgl)) webglReprobeNeeded = true
    releaseWebgl(previous, previous.webgl?.addon)
    closeTerminalSocket(previous)
  }
  term.value?.dispose()
  term.value = undefined
  if (terminalHost.value) {
    terminalHost.value.replaceChildren()
    terminalHost.value.style.removeProperty('width')
  }
}

function closeTerminalSocket({ socket }: Connection) {
  socket.onopen = socket.onmessage = socket.onclose = null
  socket.close()
}

function widthPreference(): WidthPreference {
  const preference = localStorage.getItem(FULL_WIDTH_KEY)
  return preference === 'true' || preference === 'false' ? preference : null
}

async function connect(launchMode: LaunchMode = 'auto', widthOptions: WidthLaunchOptions = {}) {
  if (unmounted || !props.active || props.ended) return
  if (props.authExpired) {
    if (!connection) status.value = 'authExpired'
    return
  }
  disposeConnection()
  status.value = gen === 1 ? 'connecting' : 'reconnecting'
  fatalError.value = ''
  supportsFullWidth.value = null
  fullWidthActive.value = false

  const attempt = gen
  const latestScrollback = await props.loadScrollback()
  if (unmounted || attempt !== gen) return
  if (props.authExpired) {
    status.value = 'authExpired'
    return
  }
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
  const startedAt = Date.now()
  let socket: WebSocket
  try {
    socket = new WebSocket(`${proto}//${location.host}/api/ws/term/${encodeURIComponent(props.sessionId)}`)
  } catch (error) {
    void finishConnection({ error })
    return
  }
  const current: Connection = {
    generation: gen, socket, queue: [], draining: false, resizing: false, fit: new FitAddon(), fitFrame: 0,
    fitQueued: false, pendingFit: false, reportedSize: null, startedAt, lastMsgAt: startedAt, ready: false,
    launchMode, widthOptions, preferenceSnapshot: widthPreference(), fullWidthProtocol: false,
    mountedLocked: false, serverLocked: false, widthBaseline: 0, immediateSent: false,
    writingBytes: 0, scrollback: latestScrollback,
    live: false, receivedClipboardEpoch: 0, parsedClipboardEpoch: 0,
    webglRecovery: new WebglRecovery(),
  }
  connection = current
  socket.binaryType = 'arraybuffer'
  socket.onopen = () => {
    if (connection !== current) return
    if (current.launchMode === 'locked') {
      socket.send(current.widthOptions.legacyRestore ? RESTORE_WIDTH : LOCK_WIDTH)
    }
  }
  socket.onmessage = (e) => {
    if (connection !== current) return
    current.lastMsgAt = Date.now()
    if (typeof e.data !== 'string') {
      syncClipboardEpoch(current)
      deliver(current, new Uint8Array(e.data as ArrayBuffer))
      return
    }
    let ctl: { type: string; fullWidth?: boolean; status?: WidthStatus } & Dimensions
    try {
      ctl = JSON.parse(e.data)
    } catch {
      return
    }
    if (ctl?.type === 'ready' && !current.ready) {
      if (checkLiveness()) return
      current.ready = true
      current.remoteSize = parseDimensions(ctl)
      current.fullWidthProtocol = ctl.fullWidth === true
      openTerminal(current, current.remoteSize)
    } else if (ctl?.type === 'live' && current.ready && !current.live) {
      current.live = true
      syncClipboardEpoch(current)
    } else if (ctl?.type === 'size') {
      const size = parseDimensions(ctl)
      if (size) {
        current.remoteSize = size
        if (current.mountedLocked) deliver(current, size)
      }
    } else if (ctl?.type === 'fullWidth' &&
        (ctl.status === 'enabled' || ctl.status === 'already_widest' || ctl.status === 'exited')) {
      settleWidth(current, ctl.status)
    } else if (ctl?.type === 'ping' && socket.readyState === WebSocket.OPEN) {
      socket.send('{"type":"pong"}')
    }
  }
  socket.onclose = (e) => {
    if (connection === current) void finishConnection({ code: e.code })
  }
}

// 断线分流：1000 是会话结束；其余（1006 网络断开或握手失败、1011 worker 连接异常、
// 4001 慢连接被丢弃、4002 心跳超时）先核对会话是否还在，再决定重连还是进入终态。
async function finishConnection(outcome: { code: number } | { error: unknown }) {
  if (unmounted) return
  invalidateClipboard()
  const ended = 'code' in outcome && outcome.code === 1000
  if (!props.active) {
    evictConnection()
    if (ended) emit('refreshSessions', { silent: true })
    return
  }
  if ('error' in outcome) {
    disposeConnection()
    fatalError.value = outcome.error instanceof Error ? outcome.error.message : String(outcome.error)
    status.value = 'error'
    return
  }
  if (connection) closeTerminalSocket(connection)
  endPinch(false)
  connection?.touch?.cancel()
  connection?.canvas?.clear()
  resetRealtimeInput()
  if (ended) {
    status.value = 'ended'
    emit('refreshSessions', { silent: true })
    return
  }
  status.value = 'reconnecting'
  waitingToReconnect = true
  const my = gen
  const check = sessionCheck = new AbortController()
  const verdict = await checkSession(check.signal)
  if (unmounted || !props.active || my !== gen) return
  sessionCheck = undefined
  if (verdict === 'gone' || props.ended || verdict === 'auth' || props.authExpired) {
    waitingToReconnect = false
    status.value = verdict === 'gone' || props.ended ? 'ended' : 'authExpired'
    if (status.value === 'authExpired') emit('sessionAuthExpired')
    else emit('refreshSessions', { silent: true })
    return
  }
  scheduleReconnect()
}

function evictConnection() {
  sessionCheck?.abort()
  disposeConnection()
  emit('evict')
}

// 核对会话是否还在。redirect: 'manual' 是为了认出 Access 登录态失效——
// 那时请求被重定向到登录页，跟过去只会得到一个跨域错误，分不清原因。
async function checkSession(signal: AbortSignal): Promise<'alive' | 'gone' | 'auth' | 'unknown'> {
  try {
    const res = await fetch('/api/term', {
      redirect: 'manual', cache: 'no-store', signal: AbortSignal.any([signal, AbortSignal.timeout(8000)]),
    })
    if (res.type === 'opaqueredirect') return 'auth'
    if (!res.ok) return 'unknown'
    const list: { id: string }[] = await res.json()
    return list.some((s) => s.id === props.sessionId) ? 'alive' : 'gone'
  } catch {
    return 'unknown'
  }
}

// 首次立即，之后 1s、2s、4s… 封顶 30s；收到 ready 复位。
function scheduleReconnect() {
  const delay = reconnectDelay
  reconnectDelay = delay === 0 ? BACKOFF_START_MS : Math.min(delay * 2, BACKOFF_MAX_MS)
  if (delay === 0) {
    void connect()
    return
  }
  const attempt = gen
  reconnectTimer = window.setTimeout(() => {
    reconnectTimer = 0
    if (attempt === gen && props.active && !props.authExpired) void connect()
  }, delay)
}

// 网络恢复或页面回到前台时，可以跳过尚未完成的核对或退避。
function reconnectNow() {
  if (unmounted || !props.active || props.ended || props.authExpired ||
      document.visibilityState === 'hidden' || !waitingToReconnect) return
  reconnectDelay = Math.max(reconnectDelay, BACKOFF_START_MS)
  void connect()
}

watch([() => props.ended, () => props.authExpired], ([ended, expired]) => {
  if (ended || expired) {
    invalidateClipboard()
    invalidatePaste()
  }
  if (!reconnectTimer || (!ended && !expired)) return
  clearTimeout(reconnectTimer)
  reconnectTimer = 0
  waitingToReconnect = false
  status.value = ended ? 'ended' : 'authExpired'
}, { flush: 'sync' })

watch([() => props.ended, () => props.authExpired, status], ([ended, expired, next]) => {
  const current = connection
  if (!current) return
  if (ended || expired || next === 'ended' || next === 'authExpired' || next === 'error') {
    clearWebglTimers(current)
    current.webglRecovery.cancel()
  } else if (next === 'reconnecting') {
    clearWebglTimers(current)
  }
}, { flush: 'sync' })

// 握手总时限与 ready 后的无声时限共用断线出口。
function checkLiveness() {
  const current = connection
  if (!current || current.socket.readyState >= WebSocket.CLOSING ||
      (props.active && props.authExpired) || !isConnectionTimedOut(status.value, current, Date.now())) return false
  void finishConnection({ code: 4002 })
  return true
}

function parseDimensions(ctl: Dimensions): Dimensions | undefined {
  const { cols, rows } = ctl
  if (Number.isInteger(cols) && cols >= 2 && cols <= 500 && Number.isInteger(rows) && rows >= 2 && rows <= 200) {
    return { cols, rows }
  }
}

function deliver(current: Connection, event: Delivery) {
  current.queue.push(event)
  drain(current)
}

function clipboardEligible(current: Connection, epoch: number) {
  return connection === current && current.live && epoch === clipboardEpoch && !unmounted &&
    props.active && !props.authExpired && !props.ended && status.value === 'connected'
}

function syncClipboardEpoch(current: Connection) {
  markClipboardEpoch(current, clipboardEligible(current, clipboardEpoch) ? clipboardEpoch : 0)
}

function markClipboardEpoch(current: Connection, epoch: number) {
  if (epoch === current.receivedClipboardEpoch) return
  current.receivedClipboardEpoch = epoch
  deliver(current, { clipboardEpoch: epoch })
}

function drain(current: Connection) {
  const terminal = term.value
  if (!terminal || connection !== current || current.draining || current.resizing) return

  current.draining = true
  let consumed = 0
  try {
    while (consumed < current.queue.length && !current.resizing && current.writingBytes < WRITE_HIGH_WATERMARK) {
      const event = current.queue[consumed++]!
      if (event instanceof Uint8Array) {
        const bytes = event.byteLength
        current.writingBytes += bytes
        terminal.write(event, () => {
          if (current.generation !== gen || term.value !== terminal) return
          current.writingBytes -= bytes
          drain(current)
        })
        continue
      }

      // write 的回调可能同步执行。先占住屏障，后续帧始终留在 FIFO 中。
      current.resizing = true
      terminal.write('', () => {
        if (current.generation !== gen || term.value !== terminal) return
        try {
          if (event === 'fit') {
            current.fitQueued = false
            if (fitPaused()) current.pendingFit = true
            else {
              if (fitLayout(current, terminal)) {
                current.pendingFit = false
                reportResize(current, terminal)
              }
              current.followOuter?.(false)
            }
          } else if ('clipboardEpoch' in event) {
            current.parsedClipboardEpoch = event.clipboardEpoch
          } else {
            terminal.resize(event.cols, event.rows)
            current.syncLockedLayout?.()
          }
        } catch (error) {
          void finishConnection({ error })
          return
        }
        current.resizing = false
        drain(current)
      })
    }
  } catch (error) {
    void finishConnection({ error })
  } finally {
    current.queue.splice(0, consumed)
    current.draining = false
  }
}

function frameContentHeight(frame: HTMLElement) {
  const style = getComputedStyle(frame)
  return frame.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom)
}

function measureTerminalViewport(current: Connection, terminal: Terminal) {
  const frame = terminalFrame.value!
  const style = getComputedStyle(frame)
  const screen = current.screen!.getBoundingClientRect()
  const scrollbar = terminal.element?.querySelector('.xterm-scrollable-element > .scrollbar.vertical')
  const netWidth = frame.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) -
    (scrollbar?.getBoundingClientRect().width ?? 0)
  return terminalViewport(netWidth, frameContentHeight(frame), screen.width / terminal.cols, screen.height / terminal.rows)
}

function requestFullWidth(current: Connection, size: Dimensions, kind: 'open' | 'enable') {
  current.widthRequest = { kind, ui: props.active }
  current.socket.send(JSON.stringify({
    type: 'resize', cols: 0, rows: 0, fullWidth: true, fitCols: size.cols, fitRows: size.rows,
  }))
}

function settleWidth(current: Connection, status: WidthStatus) {
  const request = current.widthRequest
  if (!request) return
  current.widthRequest = undefined
  current.serverLocked = status === 'enabled'
  if (request.kind === 'expand' && status === 'enabled') {
    current.widthBaseline = request.borderWidth
  }
  if (!props.active) return
  if (request.ui) {
    if (request.kind === 'enable') {
      if (status === 'enabled') void connect('locked', { persistOnConfirm: true })
      else showFeedback(WIDEST_FEEDBACK, 1500)
      return
    }
    if (status === 'already_widest' || status === 'exited') {
      void connect('adaptive')
      return
    }
  }
  void reconcileActive()
}

function checkFullWidthExpansion(current: Connection, terminal: Terminal) {
  if (!current.mountedLocked || !current.serverLocked || current.widthRequest || fitPaused() ||
      current.socket.readyState !== WebSocket.OPEN) return
  const borderWidth = terminalFrame.value!.getBoundingClientRect().width
  const fit = measureTerminalViewport(current, terminal)
  if (!fit || !canExpandWidth(borderWidth, current.widthBaseline, fit.cols, terminal.cols)) return
  if (current.fullWidthProtocol) {
    current.widthRequest = { kind: 'expand', ui: true, borderWidth }
    current.socket.send(JSON.stringify({ type: 'resize', ...fit, expandOnly: true }))
  } else {
    void connect('adaptive')
  }
}

function fitLayout(current: Connection, terminal: Terminal, initial = false) {
  if (!coarsePointer.matches) return fitTerminal(terminal, current.fit)

  const cellHeight = current.screen!.getBoundingClientRect().height / terminal.rows
  if (!cellHeight) return false
  const availableRows = Math.floor(frameContentHeight(terminalFrame.value!) / cellHeight)
  const baseline = { width: terminalHost.value!.clientWidth, fontSize: fontSize.value }
  if (!initial && !needsMobileFit(current.mobileFit, baseline, availableRows, terminal.rows)) return true
  const size = current.fit.proposeDimensions()
  if (!size || !Number.isFinite(size.cols)) return false
  current.mobileFit = baseline
  return fitTerminal(terminal, current.fit, { cols: size.cols, rows: availableRows })
}

function fitTerminal(terminal: Terminal, fit: FitAddon, mobileSize?: Dimensions) {
  const size = mobileSize ?? fit.proposeDimensions()
  if (!size || !Number.isFinite(size.cols) || !Number.isFinite(size.rows)) return false
  // FitAddon 允许一行，超大浏览器也能测出超过 worker 协议上限的尺寸。
  const cols = Math.min(500, size.cols)
  const rows = Math.min(200, Math.max(2, size.rows))
  if (cols !== terminal.cols || rows !== terminal.rows) {
    if (!mobileSize && parseDimensions(size)) fit.fit()
    else terminal.resize(cols, rows)
  }
  return true
}

function reportResize(current: Connection, { cols, rows }: Dimensions) {
  if (connection === current && !fitPaused() && !current.mountedLocked && current.socket.readyState === WebSocket.OPEN) {
    const immediate = current.launchMode === 'adaptiveImmediate' && current.fullWidthProtocol && !current.immediateSent
    if (!immediate && current.reportedSize?.cols === cols && current.reportedSize.rows === rows) return
    current.socket.send(JSON.stringify(immediate ? { type: 'resize', cols, rows, immediate } : { type: 'resize', cols, rows }))
    if (immediate) current.immediateSent = true
    current.reportedSize = { cols, rows }
  }
}

function isWebglLost(renderer: WebglRenderer | undefined) {
  return renderer !== undefined && (renderer.contextLost || renderer.gl.isContextLost())
}

function canRecoverWebgl(current: Connection) {
  return !unmounted && props.active && !props.ended && !props.authExpired && connection === current &&
    current.generation === gen && status.value === 'connected' && term.value !== undefined
}

function clearWebglTimers(current: Connection) {
  clearTimeout(current.webglRecoveryTimer)
  clearTimeout(current.webglStableTimer)
  current.webglRecoveryTimer = current.webglStableTimer = undefined
}

function startWebglStableTimer(current: Connection, renderer: WebglRenderer) {
  clearTimeout(current.webglStableTimer)
  current.webglStableTimer = window.setTimeout(() => {
    current.webglStableTimer = undefined
    if (canRecoverWebgl(current) && current.webgl === renderer && !isWebglLost(renderer)) current.webglRecovery.onStable()
  }, WEBGL_STABLE_WINDOW_MS)
}

function scheduleWebglRecovery(current: Connection) {
  if (!canRecoverWebgl(current) || document.visibilityState !== 'visible' || current.webgl ||
      current.webglRecoveryTimer !== undefined) return
  const delay = current.webglRecovery.nextDelay()
  if (delay === null) return
  current.webglRecoveryTimer = window.setTimeout(() => {
    current.webglRecoveryTimer = undefined
    const terminal = term.value
    if (!terminal || !canRecoverWebgl(current) || document.visibilityState !== 'visible' || current.webgl ||
        current.webglRecovery.nextDelay() === null) return
    current.webglRecovery.consumeAttempt()
    if (attachWebgl(current, terminal)) current.webglRecovery.onAttached()
    else if (current.webglRecovery.onFailedAttempt() !== null) scheduleWebglRecovery(current)
  }, delay)
}

function reconcileWebgl(current: Connection, terminal: Terminal) {
  if (!canRecoverWebgl(current) || term.value !== terminal || document.visibilityState !== 'visible' ||
      current.webgl || current.webglRecovery.stopped) return
  if (current.webglRecovery.pending) scheduleWebglRecovery(current)
  else attachWebgl(current, terminal)
}

function resumeWebglRecovery() {
  const current = connection
  const terminal = term.value
  if (current && terminal) reconcileWebgl(current, terminal)
}

function handleWebglContextLoss(current: Connection, addon: WebglAddon) {
  if (current.webgl?.addon !== addon) return
  webglReprobeNeeded = true
  releaseWebgl(current, addon)
  if (canRecoverWebgl(current) && current.webglRecovery.onLoss() !== null) scheduleWebglRecovery(current)
}

function releaseWebgl(current: Connection, addon?: WebglAddon) {
  const renderer = current.webgl
  if (!renderer || renderer.addon !== addon) return
  clearWebglTimers(current)
  renderer.listeners.abort()
  current.webgl = undefined
  try {
    renderer.addon.dispose()
  } finally {
    loseWebglContext(renderer.gl)
  }
}

function attachWebgl(current: Connection, terminal: Terminal): boolean {
  const probe = webglReprobeNeeded ? probeRenderer() : (rendererProbe ??= probeRenderer())
  if (probe !== 'webgl') return false
  const screen = current.screen!
  const before = new Set(screen.querySelectorAll('canvas'))
  const created = new Map<HTMLCanvasElement, WebGL2RenderingContext>()
  const prototype = HTMLCanvasElement.prototype
  const getContext = prototype.getContext
  let addon: WebglAddon | undefined
  try {
    // xterm does not expose its context. Capture only actual WebGL2 requests during synchronous activation.
    prototype.getContext = function (this: HTMLCanvasElement, type: string, ...options: unknown[]) {
      const context = Reflect.apply(getContext, this, [type, ...options])
      if (type === 'webgl2' && context instanceof WebGL2RenderingContext) created.set(this, context)
      return context
    }
    try {
      addon = new WebglAddon()
      terminal.loadAddon(addon)
    } finally {
      prototype.getContext = getContext
    }
    for (const canvas of screen.querySelectorAll('canvas')) {
      const gl = created.get(canvas)
      if (before.has(canvas) || !gl || gl.isContextLost()) continue
      const renderer: WebglRenderer = { addon, gl, listeners: new AbortController(), contextLost: false }
      const { signal } = renderer.listeners
      canvas.addEventListener('webglcontextlost', () => {
        if (current.webgl !== renderer) return
        renderer.contextLost = true
        clearTimeout(current.webglStableTimer)
        current.webglStableTimer = undefined
      }, { signal })
      canvas.addEventListener('webglcontextrestored', () => {
        if (current.webgl !== renderer) return
        renderer.contextLost = false
        if (canRecoverWebgl(current) && !gl.isContextLost() && current.webglRecovery.hasAttempts) {
          startWebglStableTimer(current, renderer)
        }
      }, { signal })
      addon.onContextLoss(() => handleWebglContextLoss(current, renderer.addon))
      current.webgl = renderer
      rendererProbe = 'webgl'
      webglReprobeNeeded = false
      created.delete(canvas)
      if (current.webglRecovery.hasAttempts) startWebglStableTimer(current, renderer)
      return true
    }
    addon.dispose()
  } catch {
    addon?.dispose()
    for (const canvas of screen.querySelectorAll('canvas')) {
      if (!before.has(canvas)) canvas.remove()
    }
  } finally {
    for (const gl of created.values()) loseWebglContext(gl)
  }
  return false
}

function openTerminal(current: Connection, remoteSize?: Dimensions) {
  const host = terminalHost.value!
  reconnectDelay = 0
  supportsFullWidth.value = remoteSize !== undefined
  const terminal = new Terminal({
    ...remoteSize,
    allowProposedApi: true,
    scrollback: current.scrollback === 0 ? MAX_SCROLLBACK : current.scrollback,
    fontFamily: getComputedStyle(host).getPropertyValue('--limpet-mono').trim(),
    fontSize: fontSize.value,
    theme: terminalTheme(resolvedTheme.value),
    linkHandler: {
      allowNonHttpProtocols: true,
      hover(_event, uri, range) {
        const parsed = parseProjectOscURI(uri)
        current.hoveredOsc = parsed && props.active && connection === current ? { parsed, range } : undefined
      },
      leave() {
        current.hoveredOsc = undefined
      },
      activate(event, uri, range) {
        if (!props.active || connection !== current || event.button !== 0 || terminal.hasSelection()) return
        const parsed = parseProjectOscURI(uri)
        if (coarsePointer.matches) {
          const tap = current.cleanTap
          const screen = current.screen
          if (!tap || !screen || current.canvas?.active || pinching || performance.now() - tap.time > OSC_TAP_WINDOW_MS ||
              Math.hypot(event.clientX - tap.x, event.clientY - tap.y) >= TOUCH_DEAD_ZONE) return
          const cell = projectCellAtPoint(terminal.buffer.active, terminal.cols, terminal.rows, screen.getBoundingClientRect(), tap.x, tap.y)
          if (!cell || !projectRangeContains(range, cell)) return
          clearProjectOffer()
          if (parsed?.kind === 'file') void resolveProjectPath(current, parsed.target, true)
        } else if (parsed && terminal.modes.mouseTrackingMode === 'none') {
          activateProjectLink(current, parsed)
        }
      },
    },
  })
  term.value = terminal
  try {
    // 拦截老 worker 快照里的 OSC 4 调色板覆写，守住前端深/浅色 ANSI 16 色主题；
    // 返回 true 吞掉调色板写入，含 ? 的查询放行给 xterm 默认处理。
    terminal.parser.registerOscHandler(4, (data) => !data.includes('?'))
    registerClipboardOsc(terminal, () => current.parsedClipboardEpoch, (data, epoch) => {
      if (!clipboardEligible(current, epoch)) return
      const text = parseOsc52(data)
      if (text !== undefined) offerClipboardWrite(current, epoch, text)
    })
    terminal.loadAddon(current.fit)
    terminal.loadAddon(new Unicode11Addon())
    terminal.unicode.activeVersion = '11'
    terminal.loadAddon(new WebLinksAddon())
    terminal.open(host)
    terminal.registerLinkProvider({
      provideLinks(row, callback) {
        const links = coarsePointer.matches ? [] : projectTerminalLinks(terminal.buffer.active, terminal.cols, row)
        callback(links.map((link) => ({
          text: link.text,
          range: link.range,
          activate(event) {
            if (!coarsePointer.matches && event.button === 0 && !terminal.hasSelection() && terminal.modes.mouseTrackingMode === 'none') {
              void resolveProjectPath(current, link, false)
            }
          },
        })))
      },
    })
    current.screen = host.querySelector<HTMLElement>('.xterm-screen')!
    const fit = measureTerminalViewport(current, terminal)
    const width = widthLaunch(current.launchMode, current.fullWidthProtocol, current.preferenceSnapshot,
      fit?.cols ?? 500, remoteSize?.cols, current.widthOptions.legacyRestore)
    if (props.active && (width === 'fallback' || width === 'legacyLock')) {
      if (width === 'legacyLock') void connect('locked')
      else void connect('adaptive', { notifyWidest: current.widthOptions.persistOnConfirm })
      return
    }
    current.mountedLocked = width === 'locked' || width === 'request'
    fullWidthActive.value = current.mountedLocked
    if (current.mountedLocked) current.widthBaseline = terminalFrame.value!.getBoundingClientRect().width
    current.serverLocked = current.launchMode === 'locked' && remoteSize !== undefined
    if (width === 'locked' && props.active && current.widthOptions.persistOnConfirm) {
      localStorage.setItem(FULL_WIDTH_KEY, 'true')
      current.preferenceSnapshot = 'true'
    }
    if (width === 'request' && fit) requestFullWidth(current, fit, 'open')
    const textarea = terminal.textarea!
    const input = terminalIme(host, textarea, {
      coarsePointer,
      sendControl: (bytes) => {
        if (connection === current) sendUserInput(encoder.encode(bytes))
      },
      commitText: (text) => terminal.input(text),
    })
    current.stopInput = input.dispose
    terminal.onData((chunk) => {
      if (connection === current) onData(chunk)
    })
    terminal.onBinary((chunk) => {
      if (connection !== current || !props.active) return
      const bytes = new Uint8Array(chunk.length)
      for (let i = 0; i < chunk.length; i++) bytes[i] = chunk.charCodeAt(i) & 0xff
      sendInput(bytes)
    })
    terminal.attachCustomKeyEventHandler((event) => {
      if (!props.active || !input.handle(event, props.activeHarness)) return false
      if (event.type !== 'keydown' || event.altKey || event.isComposing || event.ctrlKey === event.metaKey) return true
      const key = event.key.toLowerCase()
      // 拦截 xterm 的按键编码，保留浏览器 paste 事件的默认动作。
      if (key === 'v') return false
      if (key !== 'c' || !terminal.hasSelection()) return true
      const text = terminal.getSelection()
      if (navigator.clipboard) {
        event.preventDefault()
        void navigator.clipboard.writeText(text).catch(() => {
          if (props.active && term.value === terminal && terminal.getSelection() === text) document.execCommand('copy')
        })
      }
      // Clipboard API 不可用时，让浏览器的 copy 事件交给 xterm 处理。
      return false
    })
    if (!current.mountedLocked) {
      // Older workers omit the grid size. Initialize the local grid before replay.
      if (!remoteSize) fitLayout(current, terminal, true)
      current.pendingFit = true
    }
    observeLayout(current, terminal, host, textarea)
    status.value = 'connected'
    if (props.active && current.widthOptions.notifyWidest) showFeedback(WIDEST_FEEDBACK, 1500)
    drain(current)
  } catch (error) {
    void finishConnection({ error })
    return
  }
  if (connection !== current) return
  emit('refreshSessions', { silent: true })
  void reconcileActive()
}

async function refreshTerminalTools(event: ToggleEvent) {
  if (event.newState !== 'open') return
  if (!scrollbackDirty.value) scrollbackDraft.value = String(props.scrollback)
  const lines = await props.loadScrollback()
  if (!scrollbackDirty.value) scrollbackDraft.value = String(lines)
}

function editScrollback() {
  const input = scrollbackInput.value!
  scrollbackDraft.value = input.value
  scrollbackDirty.value = true
  scrollbackInvalid.value = false
  scrollbackError.value = ''
  scrollbackFeedback.value = ''
}

async function submitScrollback() {
  if (scrollbackSaving.value) return
  const input = scrollbackInput.value!
  const draft = input.value
  const lines = input.valueAsNumber
  scrollbackFeedback.value = ''
  if (draft === '' || input.validity.badInput || !Number.isInteger(lines) || lines < 0 || lines > MAX_SCROLLBACK) {
    scrollbackInvalid.value = true
    scrollbackError.value = '请输入 0 到 1000000 之间的整数'
    input.focus()
    return
  }
  scrollbackError.value = ''
  scrollbackInvalid.value = false
  scrollbackSaving.value = true
  try {
    const result = await props.saveScrollback(lines)
    if (unmounted) return
    if (scrollbackDraft.value === draft) {
      scrollbackDraft.value = String(result.scrollback)
      scrollbackDirty.value = false
    }
    const details: string[] = []
    if (result.unsupported > 0) details.push(`${result.unsupported} 个旧版会话需新建后生效`)
    if (result.failed > 0) details.push(`${result.failed} 个会话未同步`)
    scrollbackFeedback.value = details.length ? `已保存（${details.join('、')}）` : '已保存'
    connection?.canvas?.clear()
  } catch (error) {
    scrollbackError.value = error instanceof Error ? error.message : String(error)
  } finally {
    scrollbackSaving.value = false
  }
}

// 输入闸门：WS 打开 + 已收到 ready。接入中与重连中的按键直接丢弃，不缓冲。
function sendInput(bytes: Uint8Array): boolean {
  const sock = connection?.socket
  if (sock?.readyState !== WebSocket.OPEN || status.value !== 'connected') return false
  const CHUNK = 64 * 1024
  try {
    for (let i = 0; i < bytes.length; i += CHUNK) {
      if (sock.readyState !== WebSocket.OPEN) return false
      sock.send(bytes.slice(i, i + CHUNK))
    }
    return sock.readyState === WebSocket.OPEN
  } catch {
    return false
  }
}

function sendUserInput(bytes: Uint8Array): boolean {
  if (!props.active) return false
  clearProjectOffer()
  const sent = sendInput(bytes)
  if (sent) {
    connection?.canvas?.clear()
    scrollToBottom()
  }
  return sent
}

const FOCUS_IN = '\x1b[I'
const FOCUS_OUT = '\x1b[O'

function onData(chunk: string) {
  // DECSET 1004 也会立即请求当前焦点。协议回报不能清掉一次正在处理的点击。
  if ((chunk === FOCUS_IN || chunk === FOCUS_OUT) && term.value?.modes.sendFocusMode) {
    sendInput(encoder.encode(chunk))
    return
  }
  if (!props.active && (!chunk.startsWith('\x1b') || chunk.startsWith('\x1b[M') || chunk.startsWith('\x1b[<'))) return
  if (!chunk.startsWith('\x1b[M') && !chunk.startsWith('\x1b[<')) clearProjectOffer()
  if (ctrlSticky.value && chunk.length === 1) {
    let code = chunk.charCodeAt(0)
    if (code >= 97 && code <= 122) code -= 32
    if (code >= 64 && code <= 95) {
      if (sendInput(Uint8Array.of(code & 0x1f))) ctrlSticky.value = false
      return
    }
  }
  // 自动查询回包是多字节序列，直接发送，不消耗下一个字母的 Ctrl。
  sendInput(encoder.encode(chunk))
}

// 移动按键栏：以终端输入形式发送常用按键（charter 验收 3）。
// 用 click 发送：横滑滚动按键栏的触摸手势不会误发按键；
// Ctrl 为粘性修饰键（spec 001）：
// 点亮后下一个字母输入组合成控制字符，组合完成自动熄灭。
const KEY_DEFS: { label: string; bytes: string }[] = [
  { label: '↑', bytes: '\x1b[A' },
  { label: '↓', bytes: '\x1b[B' },
  { label: '←', bytes: '\x1b[D' },
  { label: '→', bytes: '\x1b[C' },
  { label: 'Esc', bytes: '\x1b' },
]

const ctrlSticky = ref(false)

function sendKey(bytes: string) {
  if (!sendRealtimeControl(bytes)) return
  if (!coarsePointer.matches) term.value?.focus()
}

function focusRealtime() {
  if (!realtimeActive()) return
  const input = realtimeInput.value
  if (input) input.disabled = false
  term.value?.focus()
}

function toggleCtrl() {
  ctrlSticky.value = !ctrlSticky.value
  if (ctrlSticky.value && !composerOpen.value) {
    focusRealtime()
  }
}

function keepRealtimeFocus(event: PointerEvent) {
  if (event.isPrimary && event.button === 0 && document.activeElement === term.value?.textarea) event.preventDefault()
}

function keepInputFocus(event: PointerEvent) {
  if (event.isPrimary && event.button === 0 &&
      document.activeElement === (composerOpen.value ? composerInput.value : term.value?.textarea)) event.preventDefault()
}

function syncViewport() {
  if (!props.active) return
  const viewport = window.visualViewport
  const visualOnlyResize = viewport && Math.abs(viewport.scale - 1) < 0.01 && viewport.height < window.innerHeight - 1
  viewportHeight.value = visualOnlyResize ? viewport.height : undefined
  viewportTop.value = visualOnlyResize ? viewport.offsetTop : 0
  const current = connection
  void nextTick(() => {
    if (props.active && connection === current) current?.canvas?.refresh()
  })
}

function deactivate() {
  closeEditor()
  clearProjectOffer()
  invalidateClipboard()
  invalidatePaste()
  const root = terminalPage.value
  for (const popover of root?.querySelectorAll<HTMLElement>('.terminal-popover:popover-open') ?? []) {
    popover.hidePopover()
  }
  const focus = document.activeElement
  if (focus instanceof HTMLElement && root?.contains(focus)) focus.blur()
  endPinch(false)
  ctrlSticky.value = false
  resetRealtimeInput()
  const current = connection
  if (current) current.hoveredOsc = undefined
  if (current?.widthRequest) current.widthRequest.ui = false
  current?.touch?.cancel()
  current?.canvas?.clear()
  term.value?.clearSelection()
  if (props.ended || status.value === 'ended' || status.value === 'error' ||
      status.value === 'authExpired' || status.value === 'reconnecting') {
    evictConnection()
    return
  }
  if (!current) return
  current.cancelFollow?.()
  if (current.fitFrame || current.fitTimer !== undefined) current.pendingFit = true
  cancelAnimationFrame(current.fitFrame)
  clearTimeout(current.fitTimer)
  current.fitFrame = 0
  current.fitTimer = undefined
  clearWebglTimers(current)
  if (isWebglLost(current.webgl)) {
    webglReprobeNeeded = true
    current.webglRecovery.onLoss()
  }
  releaseWebgl(current, current.webgl?.addon)
}

async function reconcileActive() {
  if (!props.active || props.ended || props.authExpired ||
      status.value === 'ended' || status.value === 'authExpired' || status.value === 'error') return
  if (checkLiveness()) return
  const targetScrollback = props.scrollback
  const preference = widthPreference()
  const savedFontSize = localStorage.getItem(fontSizeKey)
  fontSizeOverridden.value = savedFontSize !== null
  const targetFontSize = readStoredFontSize(savedFontSize, defaultFontSize())
  const current = connection
  const terminal = term.value
  if (fontSize.value !== targetFontSize) {
    applyFontSize(targetFontSize)
    if (current) current.pendingFit = true
  }
  syncViewport()
  if (!current || !terminal || status.value !== 'connected') return
  await nextTick()
  if (!props.active || props.ended || props.authExpired || connection !== current || status.value !== 'connected') return
  if (current.widthRequest) return
  if (supportsFullWidth.value) {
    const fit = measureTerminalViewport(current, terminal)
    if (fit) {
      const mode = reconcileWidth(current.mountedLocked, current.serverLocked, current.preferenceSnapshot, preference, fit.cols)
      if (mode) {
        void connect(mode)
        return
      }
      if (!current.fullWidthProtocol && current.launchMode === 'auto' && !current.mountedLocked &&
          widthLaunch('auto', false, preference, fit.cols, current.remoteSize?.cols) === 'legacyLock') {
        void connect('locked')
        return
      }
      current.preferenceSnapshot = preference
    }
  }
  if (current.scrollback !== targetScrollback) {
    void connect(current.mountedLocked ? 'locked' : 'adaptive')
    return
  }
  reconcileWebgl(current, terminal)
  if (current.mountedLocked) {
    current.syncLockedLayout?.()
    checkFullWidthExpansion(current, terminal)
    if (connection !== current) return
  } else if (!fitPaused() && (current.pendingFit || current.reportedSize === null)) {
    scheduleFit(current, true)
  } else {
    current.followOuter?.(false)
  }
  const focus = document.activeElement
  if (!coarsePointer.matches && !fullscreen.value && focus !== realtimeInput.value && focus !== composerInput.value &&
      focus !== terminalFrame.value &&
      !focus?.closest('button[popovertarget], .sidebar-resizer, .project-resizer, .project-dock') && !document.querySelector(OPEN_OVERLAY)) {
    terminal.focus()
  }
}

watch(() => props.active, (active) => {
  if (!active) deactivate()
}, { flush: 'sync' })
watch([() => props.active, () => props.scrollback], () => void reconcileActive(), { flush: 'post' })

function fitPaused() {
  return Boolean(pinching) || props.sidebarResizing || !props.active
}

function flushPendingFit(immediate: boolean) {
  const current = connection
  const terminal = term.value
  if (fitPaused() || !current || !terminal) return
  if (current.mountedLocked) checkFullWidthExpansion(current, terminal)
  else if (current.pendingFit) scheduleFit(current, immediate)
}

watch(() => props.sidebarResizing, () => flushPendingFit(true), { flush: 'post' })

function scheduleFit(current: Connection, immediate = false) {
  if (current.mountedLocked || !term.value) return
  if (fitPaused()) {
    current.pendingFit = true
    return
  }
  if (current.fitQueued) return
  const run = () => {
    if (connection !== current) return
    if (fitPaused()) current.pendingFit = true
    else {
      current.fitQueued = true
      deliver(current, 'fit')
    }
  }
  if (coarsePointer.matches) {
    clearTimeout(current.fitTimer)
    current.fitTimer = undefined
    if (!immediate) {
      current.fitTimer = window.setTimeout(() => {
        current.fitTimer = undefined
        run()
      }, 175)
      return
    }
  }
  if (current.fitFrame) return
  current.fitFrame = requestAnimationFrame(() => {
    current.fitFrame = 0
    run()
  })
}

function clearProjectOffer() {
  if (connection) connection.cleanTap = undefined
  projectResolve?.abort()
  projectResolve = undefined
  clearTimeout(projectOfferTimer)
  projectOffer.value = undefined
}

function activateProjectLink(current: Connection, link: ProjectOscLink) {
  if (link.kind === 'file') void resolveProjectPath(current, link.target, false)
  else window.open(link.href, '_blank', 'noopener,noreferrer')
}

function sameProjectLink(start: ProjectOscLink, end: ProjectOscLink | undefined) {
  if (start.kind === 'external') return end?.kind === 'external' && start.href === end.href
  return end?.kind === 'file' && start.target.path === end.target.path &&
    start.target.line === end.target.line && start.target.column === end.target.column
}

async function resolveProjectPath(current: Connection, target: ProjectPathTarget, mobile: boolean) {
  if (!props.active || props.authExpired || connection !== current) return
  clearProjectOffer()
  const controller = new AbortController()
  projectResolve = controller
  const { signal } = controller
  try {
    const result = await requestProject<ProjectResolution>(props.projectRequest,
      projectURL(props.sessionId, 'resolve', { target: target.path }), signal)
    if (!result || signal.aborted || !props.active || connection !== current) return
    if (!result.exists) {
      if (!mobile) showFeedback('项目内未找到：' + target.path, 2400)
      return
    }
    const location: ProjectLocation = {
      sessionId: props.sessionId, projectKey: result.projectKey, kind: result.kind, path: result.path, line: target.line,
    }
    if (!mobile) emit('openProject', location)
    else if (!clipboardOffer.value && !copyFeedback.value && !current.canvas?.active && !props.projectPanelOpen) {
      const parts = result.path.split('/')
      const caption = parts.slice(-2).join('/') + (target.line === undefined ? '' : ':' + target.line)
      projectOffer.value = { location, caption }
      projectOfferTimer = window.setTimeout(clearProjectOffer, 6000)
    }
  } catch (error) {
    if (!mobile && !signal.aborted) showFeedback(error instanceof Error ? error.message : String(error), 3200)
  } finally {
    if (projectResolve === controller) projectResolve = undefined
  }
}

function openProjectOffer() {
  const offer = projectOffer.value
  clearProjectOffer()
  if (offer) emit('openProject', offer.location)
}

function observeLayout(current: Connection, terminal: Terminal, host: HTMLElement, textarea: HTMLTextAreaElement) {
  const frame = terminalFrame.value!
  const locked = current.mountedLocked
  const screen = current.screen!
  const listeners = new AbortController()
  let following = true
  let followedTop = 0
  let followFrame = 0
  let lastHeight = -1
  let lastWidth = -1
  const selection = current.canvas = terminalCanvasSelection(terminal, frame, screen, showCanvasOverlay)
  const touch = current.touch = terminalTouchGesture(terminal, frame, screen, canvasOverlay.value!, selection, {
    coarse: coarsePointer,
    ready: () => props.active && connection === current && !fatalError.value &&
      status.value !== 'connecting' && status.value !== 'reconnecting',
    beginPinch(distance) {
      pinching = { distance, size: fontSize.value, pastDeadZone: false }
      clearTimeout(pinchLabelTimer)
      pinchLabel.value = true
    },
    movePinch(distance) {
      const pinch = pinching!
      pinch.pastDeadZone ||= Math.abs(distance - pinch.distance) >= 8
      applyFontSize(pinchFontSize(pinch.size, pinch.distance, distance, pinch.pastDeadZone))
    },
    endPinch,
    tap({ x, y }) {
      clearProjectOffer()
      if (selection.active || pinching) return
      const target = hitPath(x, y)
      if (target && !hitHoveredOsc(x, y)) void resolveProjectPath(current, target, true)
      current.cleanTap = { x, y, time: performance.now(), path: !!target }
    },
    interruptTap: clearProjectOffer,
  })
  const { signal } = listeners
  const apple = /Mac/.test(navigator.platform)
  // xterm 的链接在 mouseup 激活。
  // 只让手势层确认过、且未被链接消费的单击接管输入焦点。
  frame.addEventListener('click', (event) => {
    const tap = current.cleanTap
    current.cleanTap = undefined
    if (!tap || tap.path || !coarsePointer.matches || !realtimeActive() || connection !== current ||
        event.button !== 0 || event.defaultPrevented || performance.now() - tap.time > OSC_TAP_WINDOW_MS ||
        Math.hypot(event.clientX - tap.x, event.clientY - tap.y) >= TOUCH_DEAD_ZONE ||
        selection.active || terminal.hasSelection() || screen.classList.contains('xterm-cursor-pointer') ||
        document.querySelector(OPEN_OVERLAY)) return
    focusRealtime()
  }, { signal })

  function hitPath(x: number, y: number) {
    return projectPathAtPoint(terminal.buffer.active, terminal.cols, terminal.rows, screen.getBoundingClientRect(), x, y)
  }
  function hitHoveredOsc(x: number, y: number) {
    const hovered = current.hoveredOsc
    if (!hovered) return
    const cell = projectCellAtPoint(terminal.buffer.active, terminal.cols, terminal.rows, screen.getBoundingClientRect(), x, y)
    if (cell && projectRangeContains(hovered.range, cell)) return hovered.parsed
  }
  function hitTrackedLink(x: number, y: number): ProjectOscLink | undefined {
    const osc = hitHoveredOsc(x, y)
    if (osc) return osc
    const path = hitPath(x, y)
    if (path) return { kind: 'file', target: path }
  }
  let pendingLink: { target: ProjectOscLink; x: number; y: number } | undefined
  host.addEventListener('mousedown', (e) => {
    if (e.button !== 0 || !(apple ? e.metaKey : e.ctrlKey) || coarsePointer.matches || !props.active ||
        terminal.modes.mouseTrackingMode === 'none') return
    const target = hitTrackedLink(e.clientX, e.clientY)
    if (!target) return
    pendingLink = { target, x: e.clientX, y: e.clientY }
    e.preventDefault()
    e.stopImmediatePropagation()
  }, { capture: true, signal })
  document.addEventListener('mouseup', (e) => {
    if (e.button !== 0 || !pendingLink) return
    const { target, x, y } = pendingLink
    pendingLink = undefined
    e.preventDefault()
    e.stopImmediatePropagation()
    if (!props.active || Math.hypot(e.clientX - x, e.clientY - y) >= 5) return
    const end = hitTrackedLink(e.clientX, e.clientY)
    if (sameProjectLink(target, end)) activateProjectLink(current, target)
  }, { capture: true, signal })
  window.addEventListener('blur', () => { pendingLink = undefined }, { signal })
  function clearScrolledLink() {
    current.hoveredOsc = undefined
    clearProjectOffer()
  }
  terminal.onRender(positionPreedit)
  terminal.onScroll(clearScrolledLink)
  terminal.onResize(() => {
    touch.cancel()
    clearScrolledLink()
  })
  frame.addEventListener('wheel', () => {
    touch.cancel()
    clearScrolledLink()
  }, { capture: true, passive: true, signal })

  function cancelFollow() {
    cancelAnimationFrame(followFrame)
    followFrame = 0
  }
  function followOuter(force = false) {
    if (!props.active || touch.dragging) return
    if (force) {
      cancelFollow()
      following = true
    }
    if (!locked && !coarsePointer.matches) return
    const max = frame.scrollHeight - frame.clientHeight
    const buffer = terminal.buffer.active
    const direct = coarsePointer.matches && document.activeElement === realtimeInput.value
    if (max <= 1) {
      following = true
      followedTop = 0
    }
    if (!following) return
    if (locked && !direct) {
      followedTop = max
      frame.scrollTop = max
      return
    }
    if (!force && buffer.viewportY !== buffer.baseY) return
    if (locked) {
      const { x, width } = cursorInFrame(terminal, screen, frame)
      const dx = x < 0 ? x : Math.max(0, x + width - frame.clientWidth)
      if (dx) frame.scrollLeft += dx
    }
    if (max <= 1) return
    const cellHeight = screen.getBoundingClientRect().height / terminal.rows
    followedTop = activeContentScrollTop(buffer, terminal.rows, cellHeight, frameContentHeight(frame), max, direct)
    frame.scrollTop = followedTop
  }
  current.followOuter = followOuter
  current.cancelFollow = cancelFollow
  const parsed = terminal.onWriteParsed(() => {
    if (locked && document.activeElement !== realtimeInput.value) return
    if (!props.active || !coarsePointer.matches || !following || followFrame) return
    followFrame = requestAnimationFrame(() => {
      followFrame = 0
      followOuter()
    })
  })

  const verticalBar = host.querySelector<HTMLElement>('.xterm-scrollable-element > .scrollbar.vertical')!
  // 光标和焦点上报都由 xterm 的原生 textarea 驱动。触屏只在确认轻点后允许聚焦，
  // 避免 xterm 的 mousedown 在链接、选择或草稿操作时抢先打开输入法。
  const originalLabel = textarea.getAttribute('aria-label')!
  function syncTextarea() {
    const coarse = coarsePointer.matches
    if (document.activeElement === textarea) textarea.blur()
    if (realtimeInput.value) resetRealtimeInput()
    realtimeInput.value = coarse ? textarea : undefined
    textarea.disabled = coarse
    textarea.tabIndex = coarse ? -1 : 0
    textarea.setAttribute('aria-label', coarse ? '终端实时输入' : originalLabel)
    if (coarse) textarea.enterKeyHint = 'send'
    else textarea.removeAttribute('enterkeyhint')
  }
  syncTextarea()
  coarsePointer.addEventListener('change', syncTextarea, { signal })
  textarea.addEventListener('focus', () => {
    if (coarsePointer.matches) realtimeFocus()
  }, { signal })
  // 必须先提交已选中的候选词，xterm 会在 blur 监听器里清空 textarea。
  textarea.addEventListener('blur', () => {
    if (composition?.input === textarea && composition.ended) flushComposition(composition)
  }, { capture: true, signal })
  textarea.addEventListener('blur', () => {
    if (!coarsePointer.matches) return
    if (document.activeElement !== textarea) textarea.disabled = true
    realtimeBlur()
  }, { signal })

  // 移动端只走一套编辑逻辑，先于 xterm 的按键、组词与粘贴监听器接收事件。
  function capture<K extends keyof HTMLElementEventMap>(type: K, handle?: (event: HTMLElementEventMap[K]) => void) {
    host.addEventListener(type, (event) => {
      if (!coarsePointer.matches || event.target !== textarea) return
      event.stopPropagation()
      handle?.(event)
    }, { capture: true, signal })
  }
  capture('keydown', realtimeKey)
  capture('keypress')
  capture('keyup')
  capture('beforeinput', realtimeBeforeInput)
  capture('input', (event) => realtimeEdit(event as InputEvent))
  capture('compositionstart', startComposition)
  capture('compositionupdate', updateComposition)
  capture('compositionend', endComposition)
  capture('paste', realtimePaste)

  let gesture: ContextGesture | undefined
  host.addEventListener('pointerdown', (event) => {
    gesture = event.pointerType ? { source: event.pointerType, time: performance.now() } : undefined
  }, { capture: true, signal })
  host.addEventListener('keydown', () => {
    gesture = { source: 'keyboard', time: performance.now() }
  }, { capture: true, signal })
  host.addEventListener('contextmenu', (event) => {
    if (!isTouchContextMenu(event, gesture, performance.now(), coarsePointer.matches, finePointerAvailable.matches)) return
    event.preventDefault()
    event.stopPropagation()
  }, { capture: true, signal })

  function syncLockedLayout() {
    const width = screen.getBoundingClientRect().width + verticalBar.getBoundingClientRect().width
    if (width !== lastWidth) {
      lastWidth = width
      host.style.width = width + 'px'
    }
    const clientHeight = frame.clientHeight
    if (clientHeight !== lastHeight || following) {
      lastHeight = clientHeight
      followOuter()
    }
  }
  if (locked) current.syncLockedLayout = syncLockedLayout
  const observer = new ResizeObserver((entries) => {
    if (connection !== current) return
    if (!props.active) {
      if (!locked) current.pendingFit = true
      return
    }
    touch.layoutChanged()
    selection.refresh()
    if (locked) {
      syncLockedLayout()
      checkFullWidthExpansion(current, terminal)
    } else if (coarsePointer.matches) {
      lastHeight = frame.clientHeight
      followOuter()
      scheduleFit(current)
    } else if (entries.some((entry) => entry.target === frame)) {
      scheduleFit(current)
    }
  })
  observer.observe(frame)
  observer.observe(screen)
  frame.addEventListener('scroll', () => {
    if (!props.active) return
    clearScrolledLink()
    if (frame.clientHeight === lastHeight) {
      const atBottom = frame.scrollHeight - frame.clientHeight - frame.scrollTop <= 1
      following = atBottom || (locked ? Math.abs(frame.scrollTop - followedTop) <= 1 : frame.scrollTop >= followedTop - 1)
    }
    selection.refresh()
    positionPreedit()
  }, { passive: true, signal })

  function preventGesture(event: Event) {
    if (event.cancelable) event.preventDefault()
  }
  frame.addEventListener('gesturestart', preventGesture, { passive: false, signal })
  frame.addEventListener('gesturechange', preventGesture, { passive: false, signal })

  current.stopLayout = () => {
    clearTimeout(compositionTimer)
    composition = undefined
    realtimeInput.value = undefined
    cancelFollow()
    parsed.dispose()
    touch.dispose()
    selection.dispose()
    observer.disconnect()
    listeners.abort()
  }
}

function scrollToBottom() {
  connection?.touch?.stopMotion()
  term.value?.scrollToBottom()
  connection?.followOuter?.(true)
}

function toggleFullWidth() {
  const current = connection
  const terminal = term.value
  if (!props.active || !supportsFullWidth.value || status.value !== 'connected' ||
      !current || !terminal || current.widthRequest || current.socket.readyState !== WebSocket.OPEN) return
  if (current.mountedLocked) {
    localStorage.setItem(FULL_WIDTH_KEY, 'false')
    void connect(current.fullWidthProtocol ? 'adaptiveImmediate' : 'adaptive')
    return
  }
  const fit = measureTerminalViewport(current, terminal)
  if (!fit) return
  if (current.fullWidthProtocol) {
    requestFullWidth(current, fit, 'enable')
  } else if (legacyWidthIsWidest(fit.cols, current.remoteSize!.cols)) {
    showFeedback(WIDEST_FEEDBACK, 1500)
  } else {
    current.socket.send(RESTORE_WIDTH)
    localStorage.setItem(FULL_WIDTH_KEY, 'true')
    void connect('locked', { legacyRestore: true })
  }
}

function applyFontSize(size: number) {
  if (fontSize.value === size) return
  connection?.touch?.stopMotion()
  fontSize.value = size
  if (term.value) term.value.options.fontSize = size
}

function setFontSize(size?: number) {
  applyFontSize(size === undefined ? defaultFontSize() : clampFontSize(size))
  if (size === undefined) localStorage.removeItem(fontSizeKey)
  else localStorage.setItem(fontSizeKey, String(fontSize.value))
  fontSizeOverridden.value = size !== undefined
  if (connection) scheduleFit(connection, true)
}

function endPinch(settle = true) {
  const gesture = pinching
  pinching = undefined
  clearTimeout(pinchLabelTimer)
  const changed = gesture !== undefined && fontSize.value !== gesture.size
  if (changed) {
    localStorage.setItem(fontSizeKey, String(fontSize.value))
    fontSizeOverridden.value = true
  }
  if (settle && gesture) {
    if (changed && connection) connection.pendingFit = true
    flushPendingFit(false)
    pinchLabelTimer = window.setTimeout(() => { pinchLabel.value = false }, 500)
  } else {
    pinchLabel.value = false
  }
}

const composerOpen = ref(false)
const keysVisible = computed(() => keysOpen.value && !composerOpen.value && !desktopInputActive.value)
watch(keysVisible, (visible) => {
  if (!visible) ctrlSticky.value = false
})

function syncKeyEdges() {
  const row = keyRow.value
  if (!row) return
  const end = row.scrollWidth - row.clientWidth
  row.toggleAttribute('data-left', end > 0 && row.scrollLeft > 1)
  row.toggleAttribute('data-right', end > 0 && end - row.scrollLeft > 1)
}

watch(keyRow, (row, _, onCleanup) => {
  if (!row) return
  const observer = new ResizeObserver(syncKeyEdges)
  observer.observe(row)
  for (const key of row.children) observer.observe(key)
  onCleanup(() => observer.disconnect())
}, { flush: 'post' })

function inputActionDown(event: PointerEvent) {
  if (!event.isPrimary || event.button !== 0) return
  keepInputFocus(event)
  const button = event.currentTarget
  if (button instanceof HTMLButtonElement) button.toggleAttribute('data-down', true)
}

function inputActionUp(event: PointerEvent) {
  const button = event.currentTarget
  if (event.isPrimary && button instanceof HTMLButtonElement) button.removeAttribute('data-down')
}

const actionEvents = {
  pointerdown: inputActionDown, pointerup: inputActionUp, pointercancel: inputActionUp,
  pointerleave: inputActionUp, lostpointercapture: inputActionUp,
}

const draft = ref('')
const composerComposing = ref(false)
let pasteSeq = 0
const activePasteId = ref(0)

function pasteTerminalEnded() {
  return props.ended || props.authExpired || status.value === 'ended' ||
    status.value === 'authExpired' || status.value === 'error'
}

function canPaste(intoDraft: boolean) {
  return !unmounted && props.active && !pasteTerminalEnded() && intoDraft === composerOpen.value &&
    (intoDraft || status.value === 'connected')
}

function invalidatePaste() {
  pasteSeq++
  activePasteId.value = 0
}

watch(status, () => {
  if (pasteTerminalEnded() || (!composerOpen.value && status.value !== 'connected')) invalidatePaste()
}, { flush: 'sync' })

async function pasteClipboard(event: MouseEvent) {
  const intoDraft = composerOpen.value
  if (!canPaste(intoDraft) || activePasteId.value) return
  if (intoDraft ? composerComposing.value : composition && !composition.ended) return
  if (!intoDraft && composition?.ended && !flushComposition(composition)) return

  const clipboard = navigator.clipboard
  if (typeof clipboard?.readText !== 'function') {
    showFeedback('无法读取剪贴板', 1500)
    return
  }

  const id = ++pasteSeq
  activePasteId.value = id
  const current = connection
  const sessionId = props.sessionId
  const button = event.currentTarget
  const buttonHadFocus = document.activeElement === button
  const valid = () => id === pasteSeq && props.sessionId === sessionId && canPaste(intoDraft) &&
    (intoDraft || (current !== undefined && connection === current && current.generation === gen))

  try {
    const text = await clipboard.readText()
    if (!valid()) return
    if (!text) {
      showFeedback('剪贴板为空', 1200)
      return
    }

    if (!intoDraft) {
      const input = realtimeInput.value
      if (composition && (!composition.ended || !flushComposition(composition))) return
      ctrlSticky.value = false
      const bracketed = term.value?.modes.bracketedPasteMode ?? false
      finishRealtimePaste(input ? pasteEdit(synced, realtimeSelection(input), text, bracketed) : encodePaste(text, bracketed))
      return
    }

    const input = composerInput.value
    if (!input || composerComposing.value) return
    const normalized = text.replace(/\r\n?/g, '\n')
    const start = input.selectionStart ?? draft.value.length
    const end = input.selectionEnd ?? start
    draft.value = draft.value.slice(0, start) + normalized + draft.value.slice(end)
    await nextTick()
    if (!valid() || composerInput.value !== input || composerComposing.value) return
    const caret = start + normalized.length
    input.setSelectionRange(caret, caret)
    revealDraftCaret(input)
    if ((fullscreen.value || !document.querySelector(OPEN_OVERLAY)) && (document.activeElement === input ||
        document.activeElement === button || (buttonHadFocus && document.activeElement === document.body))) {
      input.focus({ preventScroll: true })
    }
  } catch {
    if (valid()) showFeedback('无法读取剪贴板', 1500)
  } finally {
    if (activePasteId.value === id) activePasteId.value = 0
  }
}

// 程序化粘贴和软键盘缩高不会像原生按键一样自动滚到光标处。
function revealDraftCaret(input: HTMLTextAreaElement) {
  if (input.scrollHeight <= input.clientHeight) return
  const caret = input.selectionDirection === 'backward' ? input.selectionStart : input.selectionEnd
  if (caret === input.value.length) {
    input.scrollTop = input.scrollHeight
    return
  }
  // 用相同排版测量光标前的软换行，只在中段粘贴或改变视口时执行。
  const probe = input.cloneNode(false)
  if (!(probe instanceof HTMLTextAreaElement)) return
  probe.style.cssText = `position:absolute;visibility:hidden;height:0;width:${input.offsetWidth}px`
  probe.value = input.value.slice(0, caret) + '\u200b'
  input.after(probe)
  const bottom = probe.scrollHeight
  probe.remove()
  const top = bottom - parseFloat(getComputedStyle(input).lineHeight)
  input.scrollTop = Math.max(bottom - input.clientHeight, Math.min(input.scrollTop, top))
}

watch(composerInput, (input, _, onCleanup) => {
  if (!input) return
  const observer = new ResizeObserver(() => {
    if (document.activeElement === input && !composerComposing.value) revealDraftCaret(input)
  })
  observer.observe(input)
  onCleanup(() => observer.disconnect())
}, { flush: 'post' })

function toggleComposer() {
  if (composerComposing.value) return
  if (composition && (!composition.ended || !flushComposition(composition))) return
  invalidatePaste()
  connection?.canvas?.clear()
  resetRealtimeInput()
  realtimeInput.value?.blur()
  composerOpen.value = !composerOpen.value
  void nextTick(() => {
    if (!props.active) return
    if (composerOpen.value) composerInput.value?.focus()
    else focusRealtime()
  })
}

function closeEditor() {
  if (!fullscreen.value) return
  fullscreen.value = false
  editorDialog.value?.close()
}

function setEditorFullscreen(open: boolean) {
  const input = composerInput.value
  const dialog = editorDialog.value
  if (!input || !dialog || composerComposing.value) return
  const { selectionStart, selectionEnd, selectionDirection } = input
  if (open) {
    dialog.showModal()
    fullscreen.value = true
  } else {
    closeEditor()
  }
  void nextTick(() => {
    if (!props.active || desktopInput.matches) return
    input.setSelectionRange(selectionStart, selectionEnd, selectionDirection)
    input.focus()
  })
}

const draftReady = computed(() => canPaste(true) && status.value === 'connected' &&
  !composerComposing.value && !activePasteId.value && draft.value.length > 0)

function sendDraft() {
  if (!draftReady.value) return
  const bracketed = term.value?.modes.bracketedPasteMode ?? false
  const body = encodePaste(draft.value, bracketed)
  if (!body) {
    showFeedback('没有可发送的内容', 2000)
    return
  }
  if (!sendUserInput(encoder.encode(bracketed ? body : body + '\r')) ||
      (bracketed && !sendUserInput(encoder.encode('\r')))) {
    showFeedback('发送未完成，请先核对终端', 4000)
    return
  }
  draft.value = ''
  closeEditor()
  void nextTick(() => {
    if (props.active) composerInput.value?.focus({ preventScroll: true })
  })
}

let inputGen = 0
let synced = ''
let sentinel = false
let pendingPaste: (PasteSelection & { gen: number; source: 'paste' | 'edit' }) | undefined
type RealtimeComposition = {
  gen: number; input: HTMLTextAreaElement; selection: PasteSelection; ended: boolean; data?: string; tailSeen?: boolean
}
let composition: RealtimeComposition | undefined
let committedComposition: { input: HTMLTextAreaElement; raw: string; text: string; inserted: string } | undefined
let compositionTimer = 0

function realtimeActive() {
  return props.active && status.value === 'connected' && !composerOpen.value
}

function writeRealtimeMirror() {
  const input = realtimeInput.value
  if (!input) return
  sentinel = !synced && document.activeElement === input && realtimeActive()
  const value = sentinel ? INPUT_SENTINEL : synced
  if (input.value !== value) input.value = value
  if (sentinel && (input.selectionStart !== 1 || input.selectionEnd !== 1)) input.setSelectionRange(1, 1)
}

function restoreSentinelCaret() {
  const input = realtimeInput.value
  if (sentinel && input && document.activeElement === input && input.value === INPUT_SENTINEL &&
      input.selectionStart === 0 && input.selectionEnd === 0) {
    input.setSelectionRange(1, 1)
  }
}

function realtimeFocus() {
  writeRealtimeMirror()
  connection?.followOuter?.()
  queueMicrotask(restoreSentinelCaret)
}

function resetRealtimeInput(keepCompositionTail = false) {
  if (preedit.value) preedit.value.textContent = ''
  inputGen++
  pendingPaste = undefined
  if (!keepCompositionTail) committedComposition = undefined
  synced = ''
  sentinel = false
  const input = realtimeInput.value
  if (input && composition?.input === input) input.value = ''
  else writeRealtimeMirror()
}

function syncRealtime(input: HTMLTextAreaElement, allowSticky = true): boolean {
  const text = inputText(input.value, sentinel, input.selectionEnd)
  const active = realtimeActive()
  const control = allowSticky && active && ctrlSticky.value && !synced && stickyControl(text)
  if (control) return sendStickyControl(control)
  const baseline = syncInput(synced, text, active, (data) => sendUserInput(encoder.encode(data)))
  if (baseline === null) {
    resetRealtimeInput()
    return false
  }
  acceptRealtimeMirror(input, baseline)
  return true
}

function acceptRealtimeMirror(input: HTMLTextAreaElement, text: string) {
  synced = text
  if (text && input.value !== text) {
    const offset = input.value.slice(1) === text ? 1 : 0
    const start = Math.max(0, (input.selectionStart ?? 0) - offset)
    const end = Math.max(0, (input.selectionEnd ?? 0) - offset)
    input.value = text
    input.setSelectionRange(start, end)
    sentinel = false
  } else if (!text) {
    writeRealtimeMirror()
  } else {
    sentinel = false
  }
}

function cursorInFrame(terminal: Terminal, screen: HTMLElement, frame: HTMLElement) {
  const grid = screen.getBoundingClientRect()
  const viewport = frame.getBoundingClientRect()
  const buffer = terminal.buffer.active
  const width = grid.width / terminal.cols
  const height = grid.height / terminal.rows
  const x = grid.left - viewport.left + Math.min(buffer.cursorX, terminal.cols - 1) * width
  const y = grid.top - viewport.top + (buffer.baseY + buffer.cursorY - buffer.viewportY) * height
  return { x, y, width, height }
}

// 只叠加输入法尚未提交的文字。正式内容由 PTY 回显，不能从输入镜像重画。
function positionPreedit() {
  const label = preedit.value
  const terminal = term.value
  const screen = connection?.screen
  const frame = terminalFrame.value
  if (!label?.textContent || !terminal || !screen || !frame) return
  const { x, y } = cursorInFrame(terminal, screen, frame)
  label.style.left = clamp(x, 0, frame.clientWidth - label.offsetWidth) + 'px'
  label.style.top = clamp(y, 0, frame.clientHeight - label.offsetHeight) + 'px'
}

function updateComposition(event: CompositionEvent) {
  if (!composition || composition.ended || composition.gen !== inputGen ||
      composition.input !== event.target || !realtimeActive() || !preedit.value) return
  preedit.value.textContent = event.data
  positionPreedit()
}

function startComposition(event: CompositionEvent) {
  const input = realtimeInput.value
  if (!input || input !== event.target || !realtimeActive()) return
  clearTimeout(compositionTimer)
  pendingPaste = undefined
  committedComposition = undefined
  composition = { gen: inputGen, input, selection: realtimeSelection(input), ended: false }
}

function flushComposition(started: RealtimeComposition, allowSticky = true): boolean {
  if (composition !== started) return false
  clearTimeout(compositionTimer)
  composition = undefined
  const { input } = started
  if (input !== realtimeInput.value) return false
  if (!canCommitComposition(started.gen, inputGen, realtimeActive())) {
    writeRealtimeMirror()
    return false
  }
  if (!term.value?.modes.bracketedPasteMode) return syncRealtime(input, allowSticky)

  const raw = input.value
  const text = inputText(raw, sentinel, input.selectionEnd)
  const edit = inputEdit(synced, text, started.data ?? null, realtimeSelection(input).end, started.selection)
  if (!edit || !isBurstPaste(edit.inserted)) return syncRealtime(input, allowSticky)

  ctrlSticky.value = false
  const payload = pasteEdit(synced, edit, edit.inserted, true)
  if (payload && !sendUserInput(encoder.encode(payload))) {
    resetRealtimeInput()
    return false
  }
  // Normalized paste bytes can differ from the text the input can mirror.
  if (/[\r\n]|\x1b\[20[01]~/.test(edit.inserted)) resetRealtimeInput()
  else acceptRealtimeMirror(input, text)
  if (!started.tailSeen) committedComposition = { input, raw, text, inserted: edit.inserted }
  return true
}

function endComposition(event: CompositionEvent) {
  if (preedit.value) preedit.value.textContent = ''
  const started = composition
  if (!started || started.input !== event.target) {
    if (event.target === realtimeInput.value) writeRealtimeMirror()
    return
  }
  started.ended = true
  started.data = event.data
  clearTimeout(compositionTimer)
  // 最后一次 input 可能紧跟在 compositionend 之后，合并到同一次提交。
  compositionTimer = window.setTimeout(() => flushComposition(started), 0)
}

function realtimeBlur() {
  if (preedit.value) preedit.value.textContent = ''
  committedComposition = undefined
  // xterm 在 blur 时清空 textarea，保留已同步的内容供按钮粘贴和回车使用。
  if (composition?.input !== realtimeInput.value) writeRealtimeMirror()
}

function isBurstInputType(type: string) {
  return type === 'insertText' || type === 'insertReplacementText' || type === ''
}

function realtimeBeforeInput(event: InputEvent) {
  const input = realtimeInput.value
  pendingPaste = undefined
  if (!input || event.defaultPrevented || !realtimeActive()) return
  if (event.inputType === 'insertFromPaste') {
    prepareRealtimePaste()
    const selection = realtimeSelection(input)
    pendingPaste = { ...selection, gen: inputGen, source: 'paste' }
    const text = event.dataTransfer?.getData('text/plain') || event.data
    if (event.cancelable && text) {
      event.preventDefault()
      finishRealtimePaste(pasteEdit(synced, selection, text, term.value?.modes.bracketedPasteMode ?? false))
    }
    return
  }
  if (composition?.input === input || event.isComposing) return
  const type = event.inputType ?? ''
  if (type === 'insertLineBreak' || type === 'insertParagraph') {
    event.preventDefault()
    submitRealtime()
    return
  }
  if (term.value?.modes.bracketedPasteMode && isBurstInputType(type)) {
    const selection = realtimeSelection(input)
    const data = event.data ?? event.dataTransfer?.getData('text/plain') ?? ''
    // A final IME input can arrive as insertText after a synchronous flush.
    // Wait for its DOM value before deciding whether to send it.
    if (type === 'insertText' && event.cancelable && isBurstPaste(data) && data !== committedComposition?.inserted) {
      event.preventDefault()
      committedComposition = undefined
      ctrlSticky.value = false
      finishRealtimePaste(pasteEdit(synced, selection, data, true))
    } else {
      pendingPaste = { ...selection, gen: inputGen, source: 'edit' }
    }
    return
  }
  if (event.cancelable && event.inputType === 'deleteContentBackward' && sentinel && input.value === INPUT_SENTINEL) {
    event.preventDefault()
    if (!sendUserInput(Uint8Array.of(0x7f))) resetRealtimeInput()
  }
}

function sendStickyControl(bytes: Uint8Array) {
  const sent = sendUserInput(bytes)
  ctrlSticky.value = false
  resetRealtimeInput()
  return sent
}

function realtimeEdit(event: InputEvent) {
  const input = realtimeInput.value
  if (!input || event.target !== input) return
  const pending = pendingPaste?.gen === inputGen ? pendingPaste : undefined
  pendingPaste = undefined
  const committed = committedComposition
  committedComposition = undefined
  const type = event.inputType ?? ''
  if (type === 'insertFromPaste' && realtimeActive()) {
    const selection = pending?.source === 'paste' ? pending : undefined
    ctrlSticky.value = false
    const payload = pasteAfterInput(
      synced, inputText(input.value, sentinel, input.selectionEnd), event.data,
      realtimeSelection(input).end, selection, !!composition, term.value?.modes.bracketedPasteMode ?? false,
    )
    if (!selection && composition) {
      clearTimeout(compositionTimer)
      composition = undefined
    }
    finishRealtimePaste(payload)
    return
  }
  if (composition?.input === input) {
    if (composition.ended) composition.tailSeen = true
    return
  }
  if (committed?.input === input && (!pending || event.data === committed.inserted) &&
      (input.value === committed.raw || input.value === committed.text)) {
    writeRealtimeMirror()
    return
  }
  if (event.isComposing || type === 'insertCompositionText' || type === 'deleteCompositionText') return
  if (!realtimeActive()) {
    resetRealtimeInput()
    return
  }
  if (type === 'deleteContentBackward' && sentinel && !input.value) {
    if (sendUserInput(Uint8Array.of(0x7f))) writeRealtimeMirror()
    else resetRealtimeInput()
    return
  }
  if (term.value?.modes.bracketedPasteMode && isBurstInputType(type)) {
    const text = inputText(input.value, sentinel, input.selectionEnd)
    const edit = inputEdit(synced, text, event.data ?? null, realtimeSelection(input).end,
      pending?.source === 'edit' ? pending : undefined)
    if (edit && isBurstPaste(edit.inserted)) {
      ctrlSticky.value = false
      finishRealtimePaste(pasteEdit(synced, edit, edit.inserted, true))
      return
    }
  }
  syncRealtime(input)
}

function realtimeSelection(input: HTMLTextAreaElement): PasteSelection {
  const start = input.selectionStart ?? input.value.length
  return inputSelection(input.value, sentinel, start, input.selectionEnd ?? start)
}

function prepareRealtimePaste() {
  ctrlSticky.value = false
  if (composition?.ended) flushComposition(composition)
  else if (composition) {
    clearTimeout(compositionTimer)
    composition = undefined
  }
}

function finishRealtimePaste(payload: string) {
  if (payload) sendUserInput(encoder.encode(payload))
  resetRealtimeInput(true)
}

function realtimePaste(event: ClipboardEvent) {
  const input = realtimeInput.value
  if (!input || event.defaultPrevented || !realtimeActive()) return
  const text = event.clipboardData?.getData('text/plain')
  if (!text) return
  event.preventDefault()
  prepareRealtimePaste()
  finishRealtimePaste(pasteEdit(synced, realtimeSelection(input), text, term.value?.modes.bracketedPasteMode ?? false))
}

function sendRealtimeControl(bytes: string, syncTail = false): boolean {
  const shiftEnter = syncTail && bytes === SHIFT_ENTER
  const input = realtimeInput.value
  const pending = composition?.input === input ? composition : undefined
  if (pending) {
    if (!pending.ended) {
      if (!shiftEnter) resetRealtimeInput()
      return false
    }
    if (!flushComposition(pending, !shiftEnter)) return false
  } else if (syncTail && input && !syncRealtime(input, !shiftEnter)) {
    return false
  }
  const sent = sendUserInput(encoder.encode(bytes))
  if (sent && bytes === '\r' && coarsePointer.matches) input?.blur()
  resetRealtimeInput(true)
  return sent
}

function submitRealtime() {
  if (realtimeActive()) sendRealtimeControl('\r', true)
}

function realtimeKey(event: KeyboardEvent) {
  if (event.isComposing || event.keyCode === 229) return
  committedComposition = undefined
  if (event.ctrlKey || event.altKey || event.metaKey) return
  if (event.key === 'Enter') {
    if (!event.shiftKey) {
      event.preventDefault()
      submitRealtime()
    } else if (props.activeHarness === 'agy' || props.activeHarness === 'codex') {
      event.preventDefault()
      sendRealtimeControl(SHIFT_ENTER)
    } else {
      // 不向实时输入镜像插入换行。
      event.preventDefault()
    }
    return
  }
  if (clearOnEscape(event)) return
  const navigation = navigationInput(event)
  if (navigation) {
    event.preventDefault()
    sendRealtimeControl(navigation)
    return
  }
  if (composition?.input === event.target && !composition.ended) return
  const control = ctrlSticky.value && stickyControl(event.key)
  if (control) {
    event.preventDefault()
    sendStickyControl(control)
  }
}

function showCanvasOverlay(overlay?: SelectionOverlay) {
  const layer = canvasOverlay.value
  if (!layer) return
  layer.hidden = !overlay
  if (!overlay) return
  clearProjectOffer()
  const { clip, toolbar, start, end, dragging } = overlay
  const width = clip.right - clip.left
  layer.style.left = clip.left + 'px'
  layer.style.top = clip.top + 'px'
  layer.style.width = width + 'px'
  layer.style.height = clip.bottom - clip.top + 'px'

  const actions = canvasToolbar.value!
  actions.hidden = dragging
  if (!dragging) {
    const half = Math.min(actions.offsetWidth / 2 + 4, width / 2)
    const x = clamp(toolbar.x - clip.left, half, width - half)
    actions.style.translate = `${x}px ${toolbar.y - clip.top}px`
  }

  const handles = [
    { el: startHandle.value!, point: start, isStart: true },
    { el: endHandle.value!, point: end, isStart: false },
  ]
  for (const { el, point, isStart } of handles) {
    el.hidden = !point
    if (!point) continue
    const x = point.x - clip.left
    const left = clamp(x - (isStart ? 44 : 0), 0, Math.max(0, width - 44))
    el.style.translate = `${left}px ${point.y - clip.top}px`
    el.style.setProperty('--handle-tip', `${x - left}px`)
    el.toggleAttribute('data-mirror', isStart ? x >= 13 : x > width - 13)
  }
}

function clearOnEscape(event: KeyboardEvent) {
  const canvas = connection?.canvas
  if (event.key !== 'Escape' || event.defaultPrevented || !canvas?.active ||
      document.querySelector(OPEN_OVERLAY)) return false
  event.preventDefault()
  canvas.clear()
  return true
}

function selectionEscape(event: KeyboardEvent) {
  if (props.active && event.target !== realtimeInput.value && clearOnEscape(event)) event.stopPropagation()
}

function selectWholeLines() {
  connection?.canvas?.wholeLines()
}

function copyWithTextarea(text: string) {
  const textarea = document.createElement('textarea')
  textarea.className = 'terminal-copy-fallback'
  textarea.value = text
  textarea.readOnly = true
  textarea.tabIndex = -1
  textarea.inputMode = 'none'
  document.body.append(textarea)
  try {
    textarea.select()
    if (!document.execCommand('copy')) throw new Error('document.execCommand("copy") returned false')
  } finally {
    textarea.remove()
  }
}

function clearCopyFeedback() {
  clearTimeout(copyFeedbackTimer)
  copyFeedback.value = ''
}

function showFeedback(message: string, duration: number) {
  clearProjectOffer()
  clearTimeout(copyFeedbackTimer)
  copyFeedback.value = message
  copyFeedbackTimer = window.setTimeout(() => { copyFeedback.value = '' }, duration)
}

function clearClipboardOffer() {
  clearTimeout(clipboardTimer)
  clipboardVisibleSince = undefined
  clipboardOffer.value = undefined
}

function invalidateClipboard() {
  clipboardEpoch++
  cancelClipboardCandidate(clipboardOwner)
  clearClipboardOffer()
  clearCopyFeedback()
  if (connection) markClipboardEpoch(connection, 0)
}

function syncClipboardTimer() {
  clearTimeout(clipboardTimer)
  const offer = clipboardOffer.value
  if (!offer || !clipboardEligible(offer.current, offer.epoch)) return
  const now = performance.now()
  if (clipboardVisibleSince !== undefined) clipboardRemaining -= now - clipboardVisibleSince
  clipboardVisibleSince = undefined
  if (clipboardRemaining <= 0) clearClipboardOffer()
  else if (document.visibilityState === 'visible') {
    clipboardVisibleSince = now
    clipboardTimer = window.setTimeout(() => {
      if (clipboardOffer.value?.id === offer.id) syncClipboardTimer()
    }, clipboardRemaining)
  }
}

function offerClipboardWrite(current: Connection, epoch: number, text: string) {
  const id = clipboardRequest = nextClipboardEntryId()
  const valid = () => clipboardRequest === id && clipboardEligible(current, epoch)
  const canWrite = () => document.visibilityState === 'visible' && document.hasFocus() &&
    typeof navigator.clipboard?.writeText === 'function'
  const showOffer = () => {
    clearProjectOffer()
    clearClipboardOffer()
    clearCopyFeedback()
    clipboardOffer.value = { id, text, current, epoch }
    clipboardRemaining = 15_000
    syncClipboardTimer()
  }
  if (!canWrite()) {
    cancelClipboardCandidate(clipboardOwner)
    showOffer()
    return
  }
  queueClipboardCandidate(clipboardOwner, () => {
    if (!valid()) return
    if (!canWrite()) {
      showOffer()
      return
    }
    writeClipboard(text, copied => {
      if (!valid()) return
      if (copied) {
        clearClipboardOffer()
        showFeedback('已复制', 1200)
      } else showOffer()
    })
  })
}

function dismissClipboardOffer(event: MouseEvent) {
  const id = Number((event.currentTarget as HTMLButtonElement).value)
  const offer = clipboardOffer.value
  if (offer?.id === id && clipboardEligible(offer.current, offer.epoch)) clearClipboardOffer()
}

function copyClipboardOffer(event: MouseEvent) {
  const id = Number((event.currentTarget as HTMLButtonElement).value)
  const offer = clipboardOffer.value
  if (offer?.id !== id || !clipboardEligible(offer.current, offer.epoch) || clipboardBusy()) return
  const request = clipboardRequest
  const bar = clipboardBar.value
  const previousFocus = document.activeElement
  const hadFocus = bar?.contains(previousFocus)
  const finish = (copied: boolean, fallback = false) => {
    if (clipboardOffer.value?.id !== id || clipboardRequest !== request ||
        !clipboardEligible(offer.current, offer.epoch)) return
    const ownedFocus = bar?.contains(document.activeElement) ||
      (fallback && hadFocus && document.activeElement === document.body)
    clearClipboardOffer()
    showFeedback(copied ? '已复制' : '复制失败', 1200)
    if (!copied || !ownedFocus || coarsePointer.matches) return
    void nextTick(() => {
      if (clipboardRequest === request && clipboardEligible(offer.current, offer.epoch) &&
          !document.querySelector(OPEN_OVERLAY) &&
          (document.activeElement === document.body || bar?.contains(document.activeElement))) term.value?.focus()
    })
  }
  if (typeof navigator.clipboard?.writeText === 'function') {
    writeClipboard(offer.text, finish)
  } else {
    let copied = false
    try {
      copyWithTextarea(offer.text)
      copied = true
    } catch {
      // A failed legacy copy still uses the same feedback and focus checks.
    } finally {
      if (!hadFocus && document.activeElement === document.body && previousFocus instanceof HTMLElement &&
          previousFocus !== document.body && previousFocus.isConnected) previousFocus.focus({ preventScroll: true })
    }
    finish(copied, true)
  }
}

async function copyCanvasSelection() {
  const current = connection
  const canvas = current?.canvas
  const terminal = term.value
  if (!canvas?.active || !terminal) return
  const text = terminal.getSelection()
  clearCopyFeedback()
  if (text === '') {
    canvas.clear()
    return
  }

  const epoch = canvas.epoch
  let failed = false
  try {
    if (navigator.clipboard) await navigator.clipboard.writeText(text)
    else copyWithTextarea(text)
  } catch (error) {
    if (connection !== current || canvas.epoch !== epoch) return
    if (navigator.clipboard) {
      try {
        copyWithTextarea(text)
      } catch (fallbackError) {
        console.warn('复制终端选区失败', error, fallbackError)
        failed = true
      }
    } else {
      console.warn('复制终端选区失败', error)
      failed = true
    }
  }
  if (connection !== current || canvas.epoch !== epoch) return
  if (!failed) {
    canvas.clear()
    clearClipboardOffer()
  }
  showFeedback(failed ? '复制失败' : '已复制', 1000)
}

function refreshQuickSwitch(e: ToggleEvent) {
  if (props.active && e.newState === 'open') emit('refreshSessions', { silent: true })
}

function closeDesktopQuickSwitch(event: MediaQueryListEvent) {
  if (event.matches && quickSwitch.value?.matches(':popover-open')) quickSwitch.value.hidePopover()
}

const statusText = {
  connecting: '接入中',
  reconnecting: '重连中',
  connected: '已连接',
  ended: '会话已结束',
  authExpired: '登录已失效',
  error: '错误',
} as const

function reloadPage() {
  location.reload()
}
</script>

<template>
  <main ref="terminalPage" class="terminal-page flex min-h-0 min-w-0 flex-col bg-[var(--limpet-canvas)]"
    :data-terminal-active="String(active)" :data-session-id="sessionId"
    :inert="!active" :aria-hidden="!active || undefined"
    :style="{ height: viewportHeight === undefined ? '100%' : viewportHeight + 'px', marginTop: viewportTop + 'px' }">
    <header class="terminal-header flex shrink-0 items-center gap-1 border-b border-[var(--limpet-line)] bg-[var(--limpet-surface)]">
      <button class="icon-btn lg:hidden" aria-label="返回会话列表" title="返回会话列表" @click="emit('back')">
        <AppIcon name="back" />
      </button>
      <div class="terminal-breadcrumb me-auto hidden min-w-0 items-center gap-2 px-2 lg:flex">
        <template v-if="workspaceTitle">
          <bdi class="min-w-0 truncate text-[var(--limpet-muted)]" :title="workspaceTitle" dir="ltr">{{ workspaceTitle }}</bdi>
          <span class="shrink-0 text-[var(--limpet-subtle)]" aria-hidden="true">/</span>
        </template>
        <bdi class="terminal-title min-w-0 truncate font-semibold" :title="sessionName">{{ sessionName }}</bdi>
      </div>
      <button class="icon-btn me-auto min-w-0 flex-[0_1_auto] justify-start text-left lg:hidden" :popovertarget="switchId"
        aria-label="切换会话" :title="sessionName">
        <span class="terminal-title min-w-0 truncate font-semibold">{{ sessionName }}</span><AppIcon name="down" class="shrink-0" />
      </button>
      <span class="terminal-status inline-flex shrink-0 items-center gap-1.5" :data-status="status" role="status">{{ statusText[status] }}</span>
      <button v-if="status === 'error'" class="control shrink-0 text-xs" @click="connect()">重新连接</button>
      <button v-else-if="status === 'authExpired'" class="control shrink-0 text-xs" @click="reloadPage">刷新页面</button>
      <span class="terminal-header-divider" aria-hidden="true"></span>
      <button class="icon-btn" aria-label="滚到底部" title="滚到底部" :disabled="!term" @click="scrollToBottom">
        <AppIcon name="bottom" />
      </button>
      <button class="icon-btn" :aria-pressed="fullWidthActive" aria-label="全宽显示"
        :title="supportsFullWidth === false ? '旧版 worker 不支持全宽显示' : fullWidthActive ? '退出全宽显示' : '全宽显示'"
        :disabled="status !== 'connected' || !supportsFullWidth" @click="toggleFullWidth">
        <AppIcon name="fullWidth" />
      </button>
      <button class="icon-btn" aria-label="项目文件" title="项目文件" :aria-pressed="projectPanelOpen"
        :disabled="authExpired" @click="emit('toggleProject')">
        <AppIcon name="folder" />
      </button>
      <button class="icon-btn" aria-label="终端工具" title="终端工具" :popovertarget="toolsId">
        <AppIcon name="more" />
      </button>
    </header>

    <nav :id="switchId" ref="quickSwitch" class="terminal-popover terminal-switcher" aria-label="快速切换会话" popover
      @toggle="refreshQuickSwitch">
      <p v-if="authExpired" role="status" class="text-sm text-[var(--limpet-danger)]">登录已失效</p>
      <template v-else>
        <p v-if="sessionsError" role="alert" class="text-sm text-[var(--limpet-danger)]">
          {{ sessionsError }} <button class="control" :disabled="sessionsRefreshing" @click="emit('refreshSessions')">
            <AppIcon v-if="sessionsRefreshing" name="refresh" class="motion-safe:animate-spin" /> 重试
          </button>
        </p>
        <p v-else-if="sessionsLoading && !sessions.length" class="text-sm text-[var(--limpet-muted)]">加载中…</p>
        <section v-for="group in workspaces" :key="group.key" class="mb-2 min-w-0">
          <h2 class="terminal-setting-hint truncate px-2 py-1 text-[var(--limpet-muted)]">{{ group.title }}</h2>
          <ul class="grid gap-1">
            <li v-for="session in group.items" :key="session.id" class="min-w-0">
              <button class="terminal-menu-row terminal-switch-item w-full min-w-0" :aria-current="session.id === sessionId ? 'true' : undefined"
                :data-session-status="switchStatus(session)"
                :disabled="session.id === sessionId" @click="emit('openSession', session.id, session.name)">
                <span class="size-1.5 shrink-0 rounded-full" aria-hidden="true"
                  :class="switchStatus(session) ? 'bg-[var(--limpet-status-color)]' :
                    session.attached ? 'bg-[var(--limpet-accent)]' : 'bg-[var(--limpet-muted)]'"></span>
                <span class="min-w-0 flex-1 truncate">{{ session.name }}</span>
                <SessionStatus v-if="session.status && switchStatus(session)" :status="session.status" compact />
              </button>
            </li>
          </ul>
        </section>
      </template>
      <div class="terminal-popover-section">
        <button class="terminal-menu-row w-full" @click="emit('back')">
          <AppIcon name="back" :size="14" /> 返回会话列表
        </button>
      </div>
    </nav>

    <div :id="toolsId" class="terminal-popover terminal-tools" aria-label="终端工具" popover
      @toggle="refreshTerminalTools">
      <div class="terminal-setting">
        <span>字号</span>
        <div class="flex items-center gap-2">
          <div class="segmented" role="group" aria-label="字号">
            <button aria-label="减小字号" :disabled="fontSize <= MIN_FONT_SIZE" @click="setFontSize(fontSize - 1)">
              <AppIcon name="minus" :size="14" />
            </button>
            <output aria-label="终端字号" class="min-w-8 text-center tabular-nums">{{ fontSize }}px</output>
            <button aria-label="增大字号" :disabled="fontSize >= MAX_FONT_SIZE" @click="setFontSize(fontSize + 1)">
              <AppIcon name="add" :size="14" />
            </button>
          </div>
          <button class="terminal-font-reset" :disabled="!fontSizeOverridden" @click="setFontSize()">重置</button>
        </div>
      </div>
      <div class="terminal-setting mt-2">
        <span>主题</span>
        <div class="segmented" role="group" aria-label="界面主题">
          <button v-for="m in THEME_MODES" :key="m.id" :aria-pressed="themeMode === m.id"
            @click="setThemeMode(m.id)">{{ m.label }}</button>
        </div>
      </div>
      <form class="terminal-scrollback terminal-popover-section grid gap-1" novalidate @submit.prevent="submitScrollback">
        <div class="terminal-setting">
          <label :for="scrollbackId">回滚行数</label>
          <div class="flex min-w-0 gap-1.5">
            <input :id="scrollbackId" ref="scrollbackInput" type="number" inputmode="numeric" min="0"
              :max="MAX_SCROLLBACK" step="1" required
              class="rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-2 tabular-nums"
              :value="scrollbackDraft" :aria-invalid="scrollbackInvalid"
              :aria-describedby="scrollbackInvalid ? scrollbackHintId + ' ' + scrollbackErrorId : scrollbackHintId"
              @input="editScrollback" />
            <button class="terminal-scroll-apply" type="submit" :disabled="scrollbackSaving || authExpired">应用</button>
          </div>
        </div>
        <p :id="scrollbackHintId" class="terminal-setting-hint min-w-0 wrap-anywhere"
          :class="scrollback === 0 || (scrollbackDraft !== '' && Number(scrollbackDraft) === 0)
            ? 'text-[var(--limpet-warn)]' : 'text-[var(--limpet-subtle)]'">
          0 表示不限（上限 100 万行）；历史过大可能影响内存与重连速度
        </p>
        <p v-if="scrollbackError" :id="scrollbackErrorId" role="alert" class="wrap-anywhere text-[var(--limpet-danger)]">
          {{ scrollbackError }}
        </p>
        <p v-if="scrollbackFeedback" role="status" class="wrap-anywhere text-[var(--limpet-muted)]">
          {{ scrollbackFeedback }}
        </p>
      </form>
      <div class="terminal-popover-section">
        <button class="terminal-menu-row w-full" @click="reloadPage">
          <AppIcon name="refresh" :size="14" /> 重载页面
        </button>
      </div>
      <p v-if="supportsFullWidth === false" role="status" class="terminal-setting-hint mt-2 text-[var(--limpet-subtle)]">
        旧版 worker 不支持全宽显示
      </p>
    </div>

    <div class="terminal-body relative flex min-h-0 min-w-0 flex-1 flex-col">
      <div v-if="fatalError" class="min-h-0 flex-1 overflow-auto p-4 text-sm text-[var(--limpet-danger)]">
        {{ fatalError }}
      </div>
      <div v-else class="terminal-viewport relative isolate flex min-h-0 min-w-0 flex-1 flex-col"
        :class="{ 'terminal-locked': fullWidthActive }">
        <div class="flex min-h-0 min-w-0 flex-1 flex-col" :inert="status === 'connecting' || status === 'reconnecting'">
          <div ref="terminalFrame" class="terminal-frame min-h-0 min-w-0 flex-1"
            :tabindex="fullWidthActive ? 0 : undefined" :role="fullWidthActive ? 'region' : undefined"
            :aria-label="fullWidthActive ? '横向滚动终端' : undefined">
            <div ref="terminalHost" class="terminal-host"></div>
          </div>
          <output v-if="pinchLabel" class="terminal-pinch-size">{{ fontSize }} px</output>
          <output v-if="copyFeedback && !fullscreen" class="terminal-copy-feedback text-sm" role="status">{{ copyFeedback }}</output>
          <div v-else-if="clipboardOffer" :key="clipboardOffer.id" ref="clipboardBar" class="terminal-osc52-offer text-sm">
            <button type="button" class="control" :value="clipboardOffer.id" @click="copyClipboardOffer">点击复制</button>
            <button type="button" class="control" :value="clipboardOffer.id" aria-label="关闭复制提示" @click="dismissClipboardOffer">×</button>
          </div>
          <div v-else-if="projectOffer" class="terminal-project-offer terminal-osc52-offer text-sm">
            <button type="button" class="control truncate" @click="openProjectOffer">打开 {{ projectOffer.caption }}</button>
            <button type="button" class="control shrink-0" aria-label="关闭路径提示" @click="clearProjectOffer">×</button>
          </div>
        </div>
        <span ref="preedit" class="terminal-preedit" :style="{ fontSize: fontSize + 'px' }" aria-hidden="true"></span>
      </div>

      <div class="terminal-keys">
        <dialog ref="editorDialog" :id="editorId" class="terminal-editor" aria-label="编辑指令"
          :style="{ height: viewportHeight === undefined ? '100dvh' : viewportHeight + 'px', top: viewportTop + 'px' }"
          @cancel.prevent="setEditorFullscreen(false)">
          <output v-if="fullscreen && copyFeedback" class="terminal-copy-feedback" role="status">{{ copyFeedback }}</output>
        </dialog>
        <Teleport defer :to="'#' + editorId" :disabled="!fullscreen">
          <div class="terminal-input" :class="{ 'is-draft': composerOpen }">
            <template v-if="fullscreen">
              <button type="button" aria-label="收起全屏" @pointerdown="keepInputFocus" @click="setEditorFullscreen(false)">
                <AppIcon name="down" :size="20" />
              </button>
              <div class="editor-title">编辑指令 <span class="truncate">{{ sessionName }}</span></div>
            </template>
            <button v-else type="button" class="input-mode" :aria-label="composerOpen ? '收起草稿' : '草稿'"
              @pointerdown="keepInputFocus" @click="toggleComposer">
              <AppIcon v-if="composerOpen" name="down" :size="20" />
              <template v-else><AppIcon name="edit" :size="15" /> 草稿</template>
            </button>
            <textarea v-show="composerOpen" ref="composerInput" v-model="draft" rows="3"
              class="terminal-draft" aria-label="终端输入" placeholder="输入草稿" enterkeyhint="enter"
              autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false"
              @compositionstart="composerComposing = true" @compositionend="composerComposing = false"></textarea>
            <button type="button" class="input-paste" :class="{ 'input-action': !fullscreen }" aria-label="粘贴" title="粘贴"
              :disabled="!canPaste(composerOpen) || activePasteId !== 0" v-on="actionEvents" @click="pasteClipboard">
              <AppIcon name="paste" :size="18" /><span v-if="fullscreen">粘贴</span>
            </button>
            <button v-if="!composerOpen" type="button" class="input-action" aria-label="快捷键" title="快捷键"
              :aria-expanded="keysOpen" v-on="actionEvents" @click="keysOpen = !keysOpen">
              <AppIcon name="keyboard" :size="18" />
            </button>
            <button v-if="composerOpen && !fullscreen" type="button" class="input-action" aria-label="全屏编辑"
              title="全屏编辑" v-on="actionEvents" @click="setEditorFullscreen(true)">
              <AppIcon name="expand" :size="18" />
            </button>
            <button v-if="composerOpen" type="button" class="input-primary" aria-label="发送" title="发送"
              :disabled="!draftReady" @pointerdown="keepInputFocus" @click="sendDraft">
              <template v-if="fullscreen">发送</template>
              <AppIcon v-else name="send" :size="20" />
            </button>
            <button v-else type="button" class="input-primary" aria-label="发送回车" title="发送回车"
              :disabled="status !== 'connected'" @pointerdown="keepRealtimeFocus" @click="submitRealtime">
              <AppIcon name="enter" :size="20" />
            </button>
          </div>
        </Teleport>
        <div v-if="keysVisible" ref="keyRow" class="terminal-key-row" role="group" aria-label="终端快捷键"
          @scroll.passive="syncKeyEdges">
          <button type="button" class="control shrink-0 text-sm" aria-label="Shift+Enter" title="换行（Shift+Enter）"
            @pointerdown="keepInputFocus" @click="sendRealtimeControl(SHIFT_ENTER, true)">⇧↵</button>
          <button type="button" class="control shrink-0 text-sm" @pointerdown="keepRealtimeFocus" @click="sendKey('\t')">Tab</button>
          <button type="button" class="control shrink-0 text-sm" @pointerdown="keepRealtimeFocus" @click="sendKey('\x03')">Ctrl+C</button>
          <button type="button" class="control shrink-0 text-sm" title="粘性 Ctrl：点亮后下一个字母以 Ctrl 组合发送"
            :aria-pressed="ctrlSticky" @pointerdown="keepRealtimeFocus" @click="toggleCtrl">Ctrl</button>
          <button v-for="k in KEY_DEFS" :key="k.label" type="button" class="control shrink-0 text-sm"
            @pointerdown="keepRealtimeFocus" @click="sendKey(k.bytes)">{{ k.label }}</button>
        </div>
      </div>

      <div v-if="!fatalError" ref="canvasOverlay" class="terminal-canvas-overlay"
        :inert="status === 'connecting' || status === 'reconnecting'" hidden>
        <div ref="startHandle" class="terminal-canvas-handle" data-terminal-handle="start" aria-hidden="true" hidden></div>
        <div ref="endHandle" class="terminal-canvas-handle" data-terminal-handle="end" aria-hidden="true" hidden></div>
        <div ref="canvasToolbar" class="terminal-canvas-toolbar text-sm" role="group" aria-label="终端文本选择" hidden>
          <button class="control" @click="copyCanvasSelection">复制</button>
          <button class="control" @click="selectWholeLines">选整行</button>
        </div>
      </div>
    </div>
  </main>
</template>

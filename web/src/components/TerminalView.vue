<script lang="ts">
// 模块级：WebGL2 探测结果按浏览器会话缓存一次。
let rendererProbe: 'dom' | 'webgl' | null = null

// 挂载 WebGL addon 前探测硬件加速：
// 需要 OffscreenCanvas（含 transferToImageBitmap）与可用的 webgl2 上下文；
// 软件渲染器（RDP/虚拟机里的 SwiftShader、llvmpipe 等）跑 webgl 反而更慢，
// 必须回退 dom。任何异常一律静默回退 dom。
const SOFTWARE_RENDERER_PATTERNS = ['swiftshader', 'llvmpipe', 'softpipe', 'software', 'microsoft basic render']

function detectRenderer(): 'dom' | 'webgl' {
  if (rendererProbe) return rendererProbe
  rendererProbe = 'dom'
  try {
    if (typeof OffscreenCanvas === 'undefined' || !OffscreenCanvas.prototype.transferToImageBitmap) return 'dom'
    // failIfMajorPerformanceCaveat 让软件实现（SwiftShader/llvmpipe）直接创建失败：
    // 隐私策略可能屏蔽 WEBGL_debug_renderer_info，仅靠字符串会漏判。
    const gl = new OffscreenCanvas(1, 1).getContext('webgl2', { failIfMajorPerformanceCaveat: true })
    if (!gl) return 'dom'
    let names = String(gl.getParameter(gl.RENDERER) ?? '')
    const debug = gl.getExtension('WEBGL_debug_renderer_info')
    if (debug) names += ' ' + String(gl.getParameter(debug.UNMASKED_RENDERER_WEBGL) ?? '')
    // 立即释放探测用的 WebGL 上下文，不占用浏览器配额。
    gl.getExtension('WEBGL_lose_context')?.loseContext()
    const lowered = names.toLowerCase()
    if (!SOFTWARE_RENDERER_PATTERNS.some((p) => lowered.includes(p))) rendererProbe = 'webgl'
  } catch { /* 探测失败一律回退 dom */ }
  return rendererProbe
}
</script>

<script setup lang="ts">
// 终端视图：xterm.js ↔ WebSocket ↔ Go(worker PTY)。
// 帧约定：二进制帧 = 终端 I/O；文本帧 = 控制 JSON（后端→ready/size/ping，前端→resize/pong）。
// 接入由调用方给定的会话 ID 直接进行（会话已在列表中创建）。
// 断线自动重连（spec 005）：网络抖动、切网、锁屏恢复、server 重启之后自动接回原会话。
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, useTemplateRef, watch } from 'vue'
import { FitAddon } from '@xterm/addon-fit'
import { Unicode11Addon } from '@xterm/addon-unicode11'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { WebglAddon } from '@xterm/addon-webgl'
import { Terminal, type ITheme } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { groupSessions, MAX_SCROLLBACK, type ScrollbackResult, type SessionItem, type SessionOrder } from '../sessions'
import { visibleStatus, type SessionStatus as SessionStatusFields } from '../attention'
import { terminalIme } from '../terminal-ime'
import {
  INPUT_SENTINEL, MAX_FONT_SIZE, MIN_FONT_SIZE, canCommitComposition, canStartPinch, clampFontSize, inputText,
  multilinePaste, navigationInput, pinchFontSize, readStoredFontSize, stickyControl, syncInput,
} from '../mobile-input'
import {
  clippedSelectionText, expandSelectionWindow, initialSelectionWindow, isTouchContextMenu, remainingSelectionRows,
  selectionWindowText, snapshotSelection,
  type ContextGesture, type SelectionSnapshot, type SelectionWindow,
} from '../terminal-selection'
import { terminalTouchGesture } from '../terminal-touch-gesture'
import { activeContentScrollTop, needsMobileFit, type MobileFitBaseline } from '../terminal-viewport'
import { resolvedTheme, setThemeMode, themeMode, type ResolvedTheme, type ThemeMode } from '../theme'
import AppIcon from './AppIcon.vue'
import SessionStatus from './SessionStatus.vue'

const props = defineProps<{
  sessionId: string; sessionName: string; sessions: SessionItem[]
  activeHarness?: SessionStatusFields['harness']
  unread: ReadonlySet<string>
  sessionsLoading: boolean; sessionsRefreshing: boolean; sessionsError: string; authExpired: boolean
  scrollback: number
  order: SessionOrder
  loadScrollback: () => Promise<number>
  saveScrollback: (lines: number) => Promise<ScrollbackResult>
}>()
const emit = defineEmits<{
  back: []; openSession: [id: string, name: string]
  refreshSessions: [options?: { silent: boolean }]; sessionAuthExpired: []
}>()
// 快速切换弹窗与侧边栏共用一套分组排序：「临时工作区」有会话时才出现且排最底
// （不传 includeEmptyTemp，空分组不占位）。
const workspaces = computed(() => groupSessions(props.sessions, props.order))

function switchStatus(session: SessionItem) {
  return visibleStatus(session.status, props.unread.has(session.id))
}

// server 每 20s 发一帧 ping；超过这个时限没收到任何消息即判定连接已死（与服务端的 60s 判定对称）。
const PING_TIMEOUT_MS = 60_000
const BACKOFF_START_MS = 1000
const BACKOFF_MAX_MS = 30_000
const WRITE_HIGH_WATERMARK = 16 * 1024 * 1024

const terminalFrame = useTemplateRef('terminalFrame')
const terminalHost = useTemplateRef('terminalHost')
const rail = useTemplateRef('rail')
const horizontalRange = ref(0)
const composerInput = useTemplateRef('composerInput')
const realtimeInput = useTemplateRef('realtimeInput')
const selectionScroll = useTemplateRef('selectionScroll')
const selectionPre = useTemplateRef<HTMLPreElement>('selectionPre')
const viewportAnchor = useTemplateRef<HTMLSpanElement>('viewportAnchor')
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
type Status = 'connecting' | 'reconnecting' | 'connected' | 'ended' | 'authExpired' | 'error'
const status = ref<Status>('connecting')
type Dimensions = { cols: number; rows: number }
type Delivery = Uint8Array | Dimensions | 'fit'
type Connection = {
  generation: number
  socket: WebSocket
  queue: Delivery[]
  writingBytes: number
  scrollback: number
  draining: boolean
  resizing: boolean
  fit: FitAddon
  fitFrame: number
  fitTimer?: number
  mobileFit?: MobileFitBaseline
  screen?: HTMLElement
  stopTouchScroll?: () => void
  followOuter?: (force?: boolean) => void
  stopLayout?: () => void
  stopInput?: () => void
}
const encoder = new TextEncoder()
let connection: Connection | undefined
const lockPreference = ref(localStorage.getItem('limpet.lock-width') === 'true')
const supportsLockWidth = ref<boolean | null>(null)
const lockedWidth = ref(false)
const coarsePointer = matchMedia('(pointer: coarse)')
const finePointerAvailable = matchMedia('(any-pointer: fine)')
const defaultFontSize = matchMedia('(min-width: 768px)').matches ? 13 : 11
const fontSize = ref(readStoredFontSize(localStorage.getItem('limpet.font-size'), defaultFontSize))
const pinchLabel = ref(false)
let pinching: { ids: [number, number]; distance: number; size: number; pastDeadZone: boolean } | undefined
let pendingFitAfterPinch = false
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
  { id: 'dark', label: '深色' },
  { id: 'light', label: '浅色' },
  { id: 'system', label: '跟随系统' },
]

// 重连状态。gen 是接入代数：旧连接的异步核对与交付回调不得触及新实例。
let gen = 0
let waitingToReconnect = false
let reconnectDelay = 0
let reconnectTimer = 0
let watchdog = 0
let lastMsgAt = 0
let unmounted = false
let selectionOverlappedReconnect = false

onMounted(() => {
  window.addEventListener('online', reconnectNow)
  document.addEventListener('keydown', selectionEscape)
  document.addEventListener('visibilitychange', reconnectNow)
  window.visualViewport?.addEventListener('resize', syncViewport)
  window.visualViewport?.addEventListener('scroll', syncViewport)
  syncViewport()
  watchdog = window.setInterval(checkLiveness, 1000)
  void connect()
})

onBeforeUnmount(() => {
  unmounted = true
  window.removeEventListener('online', reconnectNow)
  document.removeEventListener('keydown', selectionEscape)
  document.removeEventListener('visibilitychange', reconnectNow)
  window.visualViewport?.removeEventListener('resize', syncViewport)
  window.visualViewport?.removeEventListener('scroll', syncViewport)
  clearTimeout(reconnectTimer)
  clearInterval(watchdog)
  clearTimeout(compositionTimer)
  closeSelection()
  disposeConnection()
})

function disposeConnection() {
  gen++
  const previous = connection
  connection = undefined
  endPinch(false)
  resetRealtimeInput()
  if (previous) {
    previous.queue.length = 0
    cancelAnimationFrame(previous.fitFrame)
    clearTimeout(previous.fitTimer)
    previous.stopLayout?.()
    previous.stopInput?.()
    const { socket } = previous
    socket.onopen = socket.onmessage = socket.onclose = null
    socket.close()
  }
  term.value?.dispose()
  term.value = undefined
  horizontalRange.value = 0
  if (terminalHost.value) {
    terminalHost.value.replaceChildren()
    terminalHost.value.style.removeProperty('width')
  }
}

async function connect(confirmedScrollback?: number) {
  clearTimeout(reconnectTimer)
  reconnectTimer = 0
  waitingToReconnect = false
  selectionOverlappedReconnect = selectionOpen.value ||
    (status.value === 'reconnecting' && selectionOverlappedReconnect)
  disposeConnection()
  status.value = gen === 1 ? 'connecting' : 'reconnecting'
  fatalError.value = ''
  supportsLockWidth.value = null
  lockedWidth.value = false
  lastMsgAt = 0

  const attempt = gen
  const latestScrollback = await props.loadScrollback()
  if (unmounted || attempt !== gen) return
  if (props.authExpired) {
    status.value = 'authExpired'
    return
  }
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
  const socket = new WebSocket(`${proto}//${location.host}/api/ws/term/${encodeURIComponent(props.sessionId)}`)
  const current: Connection = {
    generation: gen, socket, queue: [], draining: false, resizing: false, fit: new FitAddon(), fitFrame: 0,
    writingBytes: 0, scrollback: confirmedScrollback ?? latestScrollback,
  }
  connection = current
  socket.binaryType = 'arraybuffer'
  socket.onopen = () => {
    if (connection !== current) return
    lastMsgAt = Date.now()
    if (lockPreference.value) socket.send('{"type":"resize","cols":0,"rows":0}')
  }
  socket.onmessage = (e) => {
    if (connection !== current) return
    lastMsgAt = Date.now()
    if (typeof e.data !== 'string') {
      deliver(current, new Uint8Array(e.data as ArrayBuffer))
      return
    }
    let ctl: { type: string } & Dimensions
    try {
      ctl = JSON.parse(e.data)
    } catch {
      return
    }
    if (ctl?.type === 'ready' && !term.value) {
      openTerminal(current, parseDimensions(ctl))
    } else if (ctl?.type === 'size' && lockedWidth.value) {
      const size = parseDimensions(ctl)
      if (size) deliver(current, size)
    } else if (ctl?.type === 'ping' && socket.readyState === WebSocket.OPEN) {
      socket.send('{"type":"pong"}')
    }
  }
  socket.onclose = (e) => {
    if (connection === current) void onDisconnected(e.code)
  }
}

// 断线分流：1000 是会话结束；其余（1006 网络断开或握手失败、1011 worker 连接异常、
// 4001 慢连接被丢弃、4002 心跳超时）先核对会话是否还在，再决定重连还是进入终态。
async function onDisconnected(code: number) {
  if (unmounted) return
  endPinch(false)
  resetRealtimeInput()
  if (code === 1000) {
    status.value = 'ended'
    emit('refreshSessions', { silent: true })
    return
  }
  selectionOverlappedReconnect = selectionOpen.value
  status.value = 'reconnecting'
  waitingToReconnect = true
  const my = gen
  const verdict = await checkSession()
  if (unmounted || my !== gen) return
  if (verdict === 'gone' || verdict === 'auth') {
    waitingToReconnect = false
    status.value = verdict === 'gone' ? 'ended' : 'authExpired'
    if (verdict === 'auth') emit('sessionAuthExpired')
    else emit('refreshSessions', { silent: true })
    return
  }
  scheduleReconnect()
}

// 核对会话是否还在。redirect: 'manual' 是为了认出 Access 登录态失效——
// 那时请求被重定向到登录页，跟过去只会得到一个跨域错误，分不清原因。
async function checkSession(): Promise<'alive' | 'gone' | 'auth' | 'unknown'> {
  try {
    const res = await fetch('/api/term', { redirect: 'manual', cache: 'no-store', signal: AbortSignal.timeout(8000) })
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
  reconnectTimer = window.setTimeout(() => {
    reconnectTimer = 0
    void connect()
  }, delay)
}

// 网络恢复或页面回到前台时，可以跳过尚未完成的核对或退避。
function reconnectNow() {
  if (unmounted || document.visibilityState === 'hidden' || !waitingToReconnect) return
  reconnectDelay = Math.max(reconnectDelay, BACKOFF_START_MS)
  void connect()
}

// 连接无声死亡时浏览器不会触发 close（手机切网的常态）。server 每 20s 发 ping，
// 60s 没收到任何消息就当作已死：主动关闭并重连。
function checkLiveness() {
  if (!connection || status.value !== 'connected') return
  if (Date.now() - lastMsgAt <= PING_TIMEOUT_MS) return
  scheduleReconnect()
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
        if (event === 'fit' && pinching) {
          pendingFitAfterPinch = true
          current.resizing = false
          drain(current)
          return
        }
        try {
          if (event === 'fit') fitLayout(current, terminal)
          else terminal.resize(event.cols, event.rows)
        } catch (error) {
          failTerminal(error)
          return
        }
        current.resizing = false
        drain(current)
      })
    }
  } catch (error) {
    failTerminal(error)
  } finally {
    current.queue.splice(0, consumed)
    current.draining = false
  }
}

function frameContentHeight(frame: HTMLElement) {
  const style = getComputedStyle(frame)
  return frame.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom)
}

function fitLayout(current: Connection, terminal: Terminal, initial = false) {
  if (!coarsePointer.matches) {
    fitTerminal(terminal, current.fit)
    return
  }
  const cellHeight = current.screen!.getBoundingClientRect().height / terminal.rows
  if (!cellHeight) return
  const availableRows = Math.floor(frameContentHeight(terminalFrame.value!) / cellHeight)
  const baseline = { width: terminalHost.value!.clientWidth, fontSize: fontSize.value }
  if (!initial && !needsMobileFit(current.mobileFit, baseline, availableRows, terminal.rows)) return
  const size = current.fit.proposeDimensions()
  if (!size || !Number.isFinite(size.cols)) return
  current.mobileFit = baseline
  fitTerminal(terminal, current.fit, { cols: size.cols, rows: availableRows })
}

function fitTerminal(terminal: Terminal, fit: FitAddon, mobileSize?: Dimensions) {
  const size = mobileSize ?? fit.proposeDimensions()
  if (!size || !Number.isFinite(size.cols) || !Number.isFinite(size.rows)) return
  // FitAddon 允许一行，超大浏览器也能测出超过 worker 协议上限的尺寸。
  const cols = Math.min(500, size.cols)
  const rows = Math.min(200, Math.max(2, size.rows))
  if (cols === terminal.cols && rows === terminal.rows) return
  if (!mobileSize && parseDimensions(size)) fit.fit()
  else terminal.resize(cols, rows)
}

function reportResize(current: Connection, { cols, rows }: Dimensions) {
  if (connection === current && !lockedWidth.value && current.socket.readyState === WebSocket.OPEN) {
    current.socket.send(JSON.stringify({ type: 'resize', cols, rows }))
  }
}

function openTerminal(current: Connection, remoteSize?: Dimensions) {
  const host = terminalHost.value!
  reconnectDelay = 0
  supportsLockWidth.value = remoteSize !== undefined
  lockedWidth.value = lockPreference.value && remoteSize !== undefined
  const terminal = new Terminal({
    ...(lockedWidth.value ? remoteSize : undefined),
    allowProposedApi: true,
    scrollback: current.scrollback === 0 ? MAX_SCROLLBACK : current.scrollback,
    fontFamily: getComputedStyle(host).getPropertyValue('--limpet-mono').trim(),
    fontSize: fontSize.value,
    theme: terminalTheme(resolvedTheme.value),
  })
  term.value = terminal
  try {
    // 拦截老 worker 快照里的 OSC 4 调色板覆写，守住前端深/浅色 ANSI 16 色主题；
    // 返回 true 吞掉调色板写入，含 ? 的查询放行给 xterm 默认处理。
    terminal.parser.registerOscHandler(4, (data) => !data.includes('?'))
    terminal.loadAddon(current.fit)
    terminal.loadAddon(new Unicode11Addon())
    terminal.unicode.activeVersion = '11'
    terminal.loadAddon(new WebLinksAddon())
    terminal.open(host)
    current.screen = host.querySelector<HTMLElement>('.xterm-screen')!
    const textarea = host.querySelector<HTMLTextAreaElement>('.xterm-helper-textarea')!
    const input = terminalIme(host, textarea, {
      coarsePointer,
      sendControl: (bytes) => {
        if (connection === current) sendUserInput(encoder.encode(bytes))
      },
      commitText: (text) => terminal.input(text),
    })
    current.stopInput = input.dispose
    if (detectRenderer() === 'webgl') {
      let addon: WebglAddon | undefined
      try {
        const webgl = addon = new WebglAddon()
        terminal.loadAddon(webgl)
        webgl.onContextLoss(() => webgl.dispose())
      } catch {
        addon?.dispose()
      }
    }
    terminal.onData((chunk) => {
      if (connection === current) onData(chunk)
    })
    terminal.onBinary((chunk) => {
      if (connection !== current) return
      const bytes = new Uint8Array(chunk.length)
      for (let i = 0; i < chunk.length; i++) bytes[i] = chunk.charCodeAt(i) & 0xff
      sendInput(bytes)
    })
    terminal.attachCustomKeyEventHandler((event) => {
      if (!input.handle(event, props.activeHarness)) return false
      if (event.type !== 'keydown' || event.altKey || event.isComposing || event.ctrlKey === event.metaKey) return true
      const key = event.key.toLowerCase()
      // 拦截 xterm 的按键编码，保留浏览器 paste 事件的默认动作。
      if (key === 'v') return false
      if (key !== 'c' || !terminal.hasSelection()) return true
      const text = terminal.getSelection()
      if (navigator.clipboard) {
        event.preventDefault()
        void navigator.clipboard.writeText(text).catch(() => {
          if (term.value === terminal && terminal.getSelection() === text) document.execCommand('copy')
        })
      }
      // Clipboard API 不可用时，让浏览器的 copy 事件交给 xterm 处理。
      return false
    })
    if (!lockedWidth.value) {
      fitLayout(current, terminal, true)
      reportResize(current, terminal)
      terminal.onResize((size) => reportResize(current, size))
    }
    observeLayout(current, terminal, host, textarea)
    status.value = 'connected'
    drain(current)
  } catch (error) {
    failTerminal(error)
    return
  }
  if (connection !== current) return
  emit('refreshSessions', { silent: true })
  void nextTick(() => {
    const focus = document.activeElement
    if (connection === current && status.value === 'connected' && !coarsePointer.matches &&
        !selectionOpen.value && !selectionOverlappedReconnect &&
        focus !== realtimeInput.value && focus !== composerInput.value &&
        !focus?.closest('dialog[open], .terminal-popover, button[popovertarget]') &&
        !document.querySelector('.terminal-popover:popover-open')) {
      terminal.focus()
    }
  })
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
    if (connection && connection.scrollback !== result.scrollback && status.value !== 'ended') {
      closeSelection()
      void connect(result.scrollback)
    }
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
  const sent = sendInput(bytes)
  if (sent && !selectionOpen.value) scrollToBottom()
  return sent
}

function onData(chunk: string) {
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

function failTerminal(error: unknown) {
  waitingToReconnect = false
  clearTimeout(reconnectTimer)
  reconnectTimer = 0
  closeSelection()
  disposeConnection()
  fatalError.value = error instanceof Error ? error.message : String(error)
  status.value = 'error'
}

// 移动按键栏：以终端输入形式发送常用按键（charter 验收 3）。
// 用 click 发送：横滑滚动按键栏的触摸手势不会误发按键；
// Ctrl 为粘性修饰键（spec 001）：
// 点亮后下一个字母输入组合成控制字符，组合完成自动熄灭。
const KEY_DEFS: { label: string; bytes: string }[] = [
  { label: 'Esc', bytes: '\x1b' },
  { label: 'Ctrl+C', bytes: '\x03' },
  { label: 'Tab', bytes: '\t' },
  { label: '↑', bytes: '\x1b[A' },
  { label: '↓', bytes: '\x1b[B' },
  { label: '←', bytes: '\x1b[D' },
  { label: '→', bytes: '\x1b[C' },
  { label: 'Enter', bytes: '\r' },
]

const ctrlSticky = ref(false)

function sendKey(bytes: string) {
  if (!sendRealtimeControl(bytes)) return
  if (!coarsePointer.matches && document.activeElement !== realtimeInput.value) term.value?.focus()
}

function toggleCtrl() {
  ctrlSticky.value = !ctrlSticky.value
  if (ctrlSticky.value && !composerOpen.value && !selectionOpen.value) {
    realtimeInput.value?.focus({ preventScroll: true })
  }
}

function keepRealtimeFocus(event: PointerEvent) {
  if (event.isPrimary && event.button === 0 && document.activeElement === realtimeInput.value) event.preventDefault()
}

function keepDesktopRealtimeFocus(event: PointerEvent) {
  if (!coarsePointer.matches) keepRealtimeFocus(event)
}

function syncViewport() {
  const viewport = window.visualViewport
  const visualOnlyResize = viewport && Math.abs(viewport.scale - 1) < 0.01 && viewport.height < window.innerHeight - 1
  viewportHeight.value = visualOnlyResize ? viewport.height : undefined
  viewportTop.value = visualOnlyResize ? viewport.offsetTop : 0
  // Android 的 layout viewport 也会随键盘缩小，移动端以 frame 的实际尺寸为准。
  if (connection && !coarsePointer.matches) scheduleFit(connection)
}

function scheduleFit(current: Connection, immediate = false) {
  if (lockedWidth.value || !term.value) return
  if (pinching) {
    pendingFitAfterPinch = true
    return
  }
  if (coarsePointer.matches) {
    clearTimeout(current.fitTimer)
    current.fitTimer = undefined
    if (!immediate) {
      current.fitTimer = window.setTimeout(() => {
        current.fitTimer = undefined
        if (connection !== current) return
        if (pinching) pendingFitAfterPinch = true
        else deliver(current, 'fit')
      }, 175)
      return
    }
  }
  if (current.fitFrame) return
  current.fitFrame = requestAnimationFrame(() => {
    current.fitFrame = 0
    if (connection !== current) return
    if (pinching) pendingFitAfterPinch = true
    else deliver(current, 'fit')
  })
}

function observeLayout(current: Connection, terminal: Terminal, host: HTMLElement, textarea: HTMLTextAreaElement) {
  const frame = terminalFrame.value!
  const locked = lockedWidth.value
  const screen = current.screen!
  const listeners = new AbortController()
  let following = true
  let followedTop = 0
  let followFrame = 0
  let lastHeight = -1
  let lastWidth = -1
  const touchScroll = terminalTouchGesture(terminal, frame, screen)
  current.stopTouchScroll = touchScroll.stop
  terminal.onResize(touchScroll.stop)
  frame.addEventListener('wheel', touchScroll.stop, { capture: true, passive: true, signal: listeners.signal })

  function followOuter(force = false) {
    if (force) {
      cancelAnimationFrame(followFrame)
      followFrame = 0
      following = true
    }
    if (!locked && !coarsePointer.matches) return
    const max = frame.scrollHeight - frame.clientHeight
    if (max <= 1) {
      following = true
      followedTop = 0
      return
    }
    if (!following) return
    if (locked) {
      frame.scrollTop = max
      return
    }
    const buffer = terminal.buffer.active
    if (!force && buffer.viewportY !== buffer.baseY) return
    const cellHeight = screen.getBoundingClientRect().height / terminal.rows
    followedTop = activeContentScrollTop(buffer, terminal.rows, cellHeight, frameContentHeight(frame), max)
    frame.scrollTop = followedTop
  }
  current.followOuter = followOuter
  const parsed = !locked ? terminal.onWriteParsed(() => {
    if (!coarsePointer.matches || !following || followFrame) return
    followFrame = requestAnimationFrame(() => {
      followFrame = 0
      followOuter()
    })
  }) : undefined

  const verticalBar = host.querySelector<HTMLElement>('.xterm-scrollable-element > .scrollbar.vertical')!
  const { signal } = listeners
  function syncTextarea() {
    const coarse = coarsePointer.matches
    textarea.readOnly = coarse
    textarea.tabIndex = coarse ? -1 : 0
    if (coarse) textarea.inputMode = 'none'
    else textarea.removeAttribute('inputmode')
  }
  syncTextarea()
  coarsePointer.addEventListener('change', syncTextarea, { signal })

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

  const observer = new ResizeObserver((entries) => {
    if (connection !== current) return
    touchScroll.stop()
    if (!locked) {
      if (coarsePointer.matches) {
        lastHeight = frame.clientHeight
        followOuter()
        scheduleFit(current)
      } else if (entries.some((entry) => entry.target === frame)) {
        scheduleFit(current)
      }
      return
    }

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
    const overflow = frame.scrollWidth - frame.clientWidth
    const range = overflow > 1 ? overflow : 0
    if (horizontalRange.value !== range) {
      horizontalRange.value = range
      void nextTick(() => {
        if (connection === current) syncRail()
      })
    }
  })
  observer.observe(frame)
  observer.observe(screen)
  frame.addEventListener('scroll', () => {
    if (frame.clientHeight === lastHeight) {
      const atBottom = frame.scrollHeight - frame.clientHeight - frame.scrollTop <= 1
      following = atBottom || (!locked && frame.scrollTop >= followedTop - 1)
    }
    if (locked) syncRail()
  }, { passive: true, signal })

  let pinchLocked = false
  function frameTouches(event: TouchEvent) {
    // targetTouches 以派发目标为界。两指可能落在 frame 内的不同 xterm 子元素上。
    if (event.targetTouches.length === event.touches.length) return Array.from(event.targetTouches)
    return Array.from(event.touches).filter((point) => frame.contains(point.target as Node))
  }
  const distance = (a: Touch, b: Touch) => Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)
  frame.addEventListener('touchstart', (event) => {
    const local = frameTouches(event)
    if (local.length === 1) pinchLocked = false
    const point = local.length === 1 && event.touches.length === 1 ? local[0] : undefined
    touchScroll.start(point, event.timeStamp)
    if (!event.cancelable || event.touches.length !== 2 || local.length !== 2) return
    const first = local[0]!
    const second = local[1]!
    const startDist = distance(first, second)
    if (!canStartPinch(startDist)) return
    pinchLocked = true
    pinching = { ids: [first.identifier, second.identifier], distance: startDist, size: fontSize.value, pastDeadZone: false }
    clearTimeout(pinchLabelTimer)
    pinchLabel.value = true
  }, { passive: true, signal })
  document.addEventListener('touchstart', (event) => {
    if (pinching && event.touches.length > 2) endPinch()
  }, { passive: true, signal })
  frame.addEventListener('touchmove', (event) => {
    const pinch = pinching
    if (pinch) {
      if (!event.cancelable) {
        endPinch()
        return
      }
      const local = frameTouches(event)
      const first = local.find((point) => point.identifier === pinch.ids[0])
      const second = local.find((point) => point.identifier === pinch.ids[1])
      if (!first || !second || event.touches.length !== 2) {
        endPinch()
        return
      }
      event.preventDefault()
      const currentDist = distance(first, second)
      pinch.pastDeadZone ||= Math.abs(currentDist - pinch.distance) >= 8
      applyFontSize(pinchFontSize(pinch.size, pinch.distance, currentDist, pinch.pastDeadZone))
      return
    }
    const point = !pinchLocked && event.touches.length === 1 ? event.touches[0] : undefined
    if (point) touchScroll.move(point, event)
  }, { passive: false, signal })
  function endTouch(event: TouchEvent) {
    touchScroll.end(event.timeStamp, event.type === 'touchcancel')
    const local = frameTouches(event)
    if (pinching && (event.type === 'touchcancel' ||
        !pinching.ids.every((id) => local.some((point) => point.identifier === id)))) endPinch()
    if (!local.length) pinchLocked = false
  }
  frame.addEventListener('touchend', endTouch, { passive: true, signal })
  frame.addEventListener('touchcancel', endTouch, { passive: true, signal })
  function preventGesture(event: Event) {
    if (event.cancelable) event.preventDefault()
  }
  frame.addEventListener('gesturestart', preventGesture, { passive: false, signal })
  frame.addEventListener('gesturechange', preventGesture, { passive: false, signal })

  current.stopLayout = () => {
    cancelAnimationFrame(followFrame)
    parsed?.dispose()
    touchScroll.dispose()
    observer.disconnect()
    listeners.abort()
  }
}

function syncRail() {
  const frame = terminalFrame.value
  const bar = rail.value
  if (frame && bar && bar.scrollLeft !== frame.scrollLeft) bar.scrollLeft = frame.scrollLeft
}

function panTerminal() {
  const frame = terminalFrame.value
  const bar = rail.value
  if (frame && bar && frame.scrollLeft !== bar.scrollLeft) frame.scrollLeft = bar.scrollLeft
}

function scrollToBottom() {
  connection?.stopTouchScroll?.()
  if (selectionOpen.value && selectionScroll.value) {
    selectionScroll.value.scrollTop = selectionScroll.value.scrollHeight
    return
  }
  term.value?.scrollToBottom()
  connection?.followOuter?.(true)
}

function toggleLockWidth() {
  if (!supportsLockWidth.value || status.value !== 'connected') return
  lockPreference.value = !lockedWidth.value
  localStorage.setItem('limpet.lock-width', String(lockPreference.value))
  closeSelection()
  void connect()
}

function applyFontSize(size: number) {
  if (fontSize.value === size) return
  connection?.stopTouchScroll?.()
  fontSize.value = size
  if (term.value) term.value.options.fontSize = size
}

function setFontSize(size?: number) {
  applyFontSize(size === undefined ? defaultFontSize : clampFontSize(size))
  if (size === undefined) localStorage.removeItem('limpet.font-size')
  else localStorage.setItem('limpet.font-size', String(fontSize.value))
  if (connection) scheduleFit(connection, true)
}

function endPinch(settle = true) {
  const gesture = pinching
  pinching = undefined
  clearTimeout(pinchLabelTimer)
  const changed = gesture !== undefined && fontSize.value !== gesture.size
  if (changed) localStorage.setItem('limpet.font-size', String(fontSize.value))
  const needsFit = changed || pendingFitAfterPinch
  pendingFitAfterPinch = false
  if (settle && gesture) {
    if (needsFit && connection) scheduleFit(connection)
    pinchLabelTimer = window.setTimeout(() => { pinchLabel.value = false }, 500)
  } else {
    pinchLabel.value = false
  }
}

const composerOpen = ref(false)
const draft = ref('')
function toggleComposer() {
  closeSelection()
  resetRealtimeInput()
  composerOpen.value = !composerOpen.value
  void nextTick(() => {
    if (composerOpen.value) composerInput.value?.focus({ preventScroll: true })
    else if (!coarsePointer.matches && !selectionOpen.value) term.value?.focus()
  })
}

function sendDraft(enter: boolean) {
  if (sendUserInput(encoder.encode(draft.value + (enter ? '\r' : '')))) {
    draft.value = ''
    composerInput.value?.focus({ preventScroll: true })
  }
}

function composerEnter(e: KeyboardEvent) {
  if (e.isComposing || e.keyCode === 229) {
    e.preventDefault()
    return
  }
  if (e.shiftKey) return
  e.preventDefault()
  composerInput.value?.form?.requestSubmit()
}

let inputGen = 0
let synced = ''
let sentinel = false
type RealtimeComposition = { gen: number; input: HTMLInputElement; ended: boolean }
let composition: RealtimeComposition | undefined
let compositionTimer = 0

function realtimeActive() {
  return status.value === 'connected' && !composerOpen.value && !selectionOpen.value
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
  queueMicrotask(restoreSentinelCaret)
}

function resetRealtimeInput() {
  inputGen++
  synced = ''
  sentinel = false
  const input = realtimeInput.value
  if (input && composition?.input === input) input.value = ''
  else writeRealtimeMirror()
}

function syncRealtime(input: HTMLInputElement): boolean {
  const text = inputText(input.value, sentinel, input.selectionEnd)
  const active = realtimeActive()
  const control = active && ctrlSticky.value && !synced && stickyControl(text)
  if (control) return sendStickyControl(control)
  const baseline = syncInput(synced, text, active, (data) => sendUserInput(encoder.encode(data)))
  if (baseline === null) {
    resetRealtimeInput()
    return false
  }
  synced = baseline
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
  return true
}

function startComposition(event: CompositionEvent) {
  const input = realtimeInput.value
  if (!input || input !== event.currentTarget || !realtimeActive()) return
  clearTimeout(compositionTimer)
  composition = { gen: inputGen, input, ended: false }
}

function flushComposition(started: RealtimeComposition): boolean {
  if (composition !== started) return false
  clearTimeout(compositionTimer)
  composition = undefined
  if (started.input !== realtimeInput.value) return false
  if (canCommitComposition(started.gen, inputGen, realtimeActive())) return syncRealtime(started.input)
  writeRealtimeMirror()
  return false
}

function endComposition(event: CompositionEvent) {
  const started = composition
  if (!started || started.input !== event.currentTarget) {
    if (event.currentTarget === realtimeInput.value) writeRealtimeMirror()
    return
  }
  started.ended = true
  clearTimeout(compositionTimer)
  // 最后一次 input 可能紧跟在 compositionend 之后，合并到同一次提交。
  compositionTimer = window.setTimeout(() => flushComposition(started), 0)
}

function realtimeBlur() {
  if (composition?.input !== realtimeInput.value && !synced) writeRealtimeMirror()
}

function realtimeBeforeInput(event: InputEvent) {
  const input = realtimeInput.value
  if (!input || composition?.input === input || event.isComposing || !realtimeActive()) return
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
  if (!input || event.currentTarget !== input || composition?.input === input) return
  const type = event.inputType ?? ''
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
  syncRealtime(input)
}

function realtimePaste(event: ClipboardEvent) {
  ctrlSticky.value = false
  const text = event.clipboardData?.getData('text/plain')
  if (text === undefined) return
  const payload = multilinePaste(text, term.value?.modes.bracketedPasteMode ?? false)
  if (payload === undefined) return
  event.preventDefault()
  sendUserInput(encoder.encode(payload))
  resetRealtimeInput()
}

function sendRealtimeControl(bytes: string, syncTail = false): boolean {
  const input = realtimeInput.value
  const pending = composition?.input === input ? composition : undefined
  if (pending) {
    if (!pending.ended) {
      resetRealtimeInput()
      return false
    }
    if (!flushComposition(pending)) return false
  } else if (syncTail && input && !syncRealtime(input)) {
    return false
  }
  const sent = sendUserInput(encoder.encode(bytes))
  if (sent && bytes === '\r' && coarsePointer.matches) input?.blur()
  resetRealtimeInput()
  return sent
}

function submitRealtime() {
  if (realtimeInput.value && realtimeActive()) sendRealtimeControl('\r', true)
}

function realtimeKey(event: KeyboardEvent) {
  if (event.isComposing || event.keyCode === 229) return
  if (event.ctrlKey || event.altKey || event.metaKey) return
  if (event.key === 'Enter') {
    if (!event.shiftKey) {
      event.preventDefault()
      submitRealtime()
    } else if (props.activeHarness === 'agy' || props.activeHarness === 'codex') {
      event.preventDefault()
      sendRealtimeControl('\x1b[13;2u')
    } else {
      // 单行框的隐式表单提交不应把 Shift+Enter 变成普通回车。
      event.preventDefault()
    }
    return
  }
  const navigation = navigationInput(event)
  if (navigation) {
    event.preventDefault()
    sendRealtimeControl(navigation)
    return
  }
  if (composition?.input === event.currentTarget && !composition.ended) return
  const control = ctrlSticky.value && stickyControl(event.key)
  if (control) {
    event.preventDefault()
    sendStickyControl(control)
  }
}

const selection = shallowRef<{ snapshot: SelectionSnapshot; window: SelectionWindow }>()
const selectionOpen = computed(() => selection.value !== undefined)
watch(selectionOpen, (open, _, onCleanup) => {
  if (!open) return
  document.addEventListener('copy', copySelection)
  onCleanup(() => document.removeEventListener('copy', copySelection))
})
const selectionText = computed(() => {
  const view = selection.value
  return view ? selectionWindowText(view.snapshot, view.window) : { before: '', fromAnchor: '' }
})
const selectionRemaining = computed(() => {
  const view = selection.value
  return view ? remainingSelectionRows(view.snapshot, view.window) : { before: 0, after: 0 }
})

function copySelection(event: ClipboardEvent) {
  const pre = selectionPre.value
  if (!pre || !event.clipboardData) return
  const selected = document.getSelection()
  if (!selected?.rangeCount) return
  const text = clippedSelectionText(pre, selected.getRangeAt(0))
  if (text === undefined) return
  event.clipboardData.setData('text/plain', text)
  event.preventDefault()
}

function closeSelection() {
  selection.value = undefined
}

async function toggleSelection() {
  connection?.stopTouchScroll?.()
  if (selectionOpen.value) {
    closeSelection()
    return
  }
  const terminal = term.value
  if (!terminal || fatalError.value) return
  const snapshot = snapshotSelection(terminal.buffer.active, terminal.rows)
  terminal.blur()
  realtimeInput.value?.blur()
  composerInput.value?.blur()
  resetRealtimeInput()
  if (status.value === 'reconnecting') selectionOverlappedReconnect = true
  const view = { snapshot, window: initialSelectionWindow(snapshot) }
  selection.value = view
  await nextTick()
  const scroller = selectionScroll.value
  if (selection.value !== view || !scroller || !snapshot.lines.length) return
  if (snapshot.atBottom) scroller.scrollTop = scroller.scrollHeight
  else {
    const anchor = viewportAnchor.value
    if (anchor) scroller.scrollTop += anchor.getBoundingClientRect().top - scroller.getBoundingClientRect().top
  }
}

async function loadSelection(direction: 'before' | 'after') {
  const view = selection.value
  const scroller = selectionScroll.value
  if (!view || !scroller) return
  const height = scroller.scrollHeight
  const top = scroller.scrollTop
  const next = { snapshot: view.snapshot, window: expandSelectionWindow(view.snapshot, view.window, direction) }
  selection.value = next
  if (direction === 'before') {
    await nextTick()
    if (selection.value === next) scroller.scrollTop = top + scroller.scrollHeight - height
  }
}

function selectionEscape(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented || !selectionOpen.value ||
      document.querySelector('dialog[open], .terminal-popover:popover-open')) return
  event.preventDefault()
  closeSelection()
}

function refreshQuickSwitch(e: ToggleEvent) {
  if (e.newState === 'open') emit('refreshSessions', { silent: true })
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
  <main class="terminal-page flex min-h-0 min-w-0 flex-col bg-[var(--limpet-canvas)]"
    :style="{ height: viewportHeight === undefined ? '100%' : viewportHeight + 'px', marginTop: viewportTop + 'px' }">
    <header class="terminal-header flex shrink-0 items-center gap-1 border-b border-[var(--limpet-line)] bg-[var(--limpet-surface)] text-sm">
      <button class="control shrink-0" aria-label="返回会话列表" title="返回会话列表" @click="emit('back')">
        <AppIcon name="back" />
      </button>
      <button class="control min-w-0 me-auto justify-start bg-transparent text-left hover:bg-[var(--limpet-pressed)] active:bg-[var(--limpet-pressed)]" popovertarget="quick-switch"
        aria-label="切换会话" :title="sessionName">
        <span class="min-w-0 truncate font-semibold">{{ sessionName }}</span><AppIcon name="down" class="shrink-0" />
      </button>
      <span class="terminal-status shrink-0 text-xs" :data-status="status" role="status">{{ statusText[status] }}</span>
      <button v-if="status === 'error'" class="control shrink-0 text-xs" @click="connect()">重新连接</button>
      <button v-else-if="status === 'authExpired'" class="control shrink-0 text-xs" @click="reloadPage">刷新页面</button>
      <button class="control shrink-0" aria-label="滚到底部" title="滚到底部" :disabled="!selectionOpen && !term" @click="scrollToBottom">
        <AppIcon name="bottom" />
      </button>
      <button class="control terminal-lock shrink-0" :aria-pressed="lockedWidth" aria-label="锁定原宽"
        :title="supportsLockWidth === false ? '旧版 worker 不支持锁定原宽' : '锁定原宽'"
        :disabled="status !== 'connected' || !supportsLockWidth" @click="toggleLockWidth">
        <AppIcon name="lock" />
      </button>
      <button class="control shrink-0" aria-label="终端工具" title="终端工具" popovertarget="terminal-tools">
        <AppIcon name="more" />
      </button>
    </header>

    <nav id="quick-switch" class="terminal-popover terminal-switcher" aria-label="快速切换会话" popover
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
          <h2 class="truncate px-2 py-1 text-xs text-[var(--limpet-muted)]">{{ group.title }}</h2>
          <ul class="grid gap-1">
            <li v-for="session in group.items" :key="session.id" class="min-w-0">
              <button class="control w-full min-w-0 justify-start text-left" :aria-current="session.id === sessionId ? 'true' : undefined"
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
      <button class="control mt-2 w-full justify-start" @click="emit('back')">
        <AppIcon name="back" /> 返回会话列表
      </button>
    </nav>

    <div id="terminal-tools" class="terminal-popover terminal-tools" aria-label="终端工具" popover
      @toggle="refreshTerminalTools">
      <div class="flex items-center gap-1 text-sm">
        <button class="control" aria-label="减小字号" title="减小字号" :disabled="fontSize <= MIN_FONT_SIZE" @click="setFontSize(fontSize - 1)">
          <AppIcon name="minus" />
        </button>
        <output aria-label="终端字号" class="min-w-6 text-center tabular-nums">{{ fontSize }}</output>
        <button class="control" aria-label="增大字号" title="增大字号" :disabled="fontSize >= MAX_FONT_SIZE" @click="setFontSize(fontSize + 1)">
          <AppIcon name="add" />
        </button>
        <button class="control" @click="setFontSize()">重置字号</button>
        <button class="control" aria-label="重载页面" title="重载页面" @click="reloadPage">
          <AppIcon name="refresh" />
        </button>
      </div>
      <div class="mt-2 flex min-w-0 items-center gap-1 border-t border-[var(--limpet-line)] pt-2" role="group"
        aria-label="界面主题">
        <span class="shrink-0 text-sm text-[var(--limpet-muted)]">主题</span>
        <div class="ml-auto flex min-w-0 gap-1">
          <button v-for="m in THEME_MODES" :key="m.id" class="control text-xs"
            :class="themeMode === m.id ? 'text-[var(--limpet-accent)]' : ''"
            :aria-pressed="themeMode === m.id" @click="setThemeMode(m.id)">{{ m.label }}</button>
        </div>
      </div>
      <form class="terminal-scrollback mt-2 grid gap-1 border-t border-[var(--limpet-line)] pt-2" novalidate
        @submit.prevent="submitScrollback">
        <label for="terminal-scrollback" class="text-sm">回滚行数</label>
        <div class="flex min-w-0 gap-2">
          <input id="terminal-scrollback" ref="scrollbackInput" type="number" inputmode="numeric" min="0"
            :max="MAX_SCROLLBACK" step="1" required
            class="min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-canvas)] px-2 text-base tabular-nums"
            :value="scrollbackDraft" :aria-invalid="scrollbackInvalid"
            :aria-describedby="scrollbackInvalid ? 'scrollback-hint scrollback-error' : 'scrollback-hint'"
            @input="editScrollback" />
          <button class="control shrink-0" type="submit" :disabled="scrollbackSaving || authExpired">应用</button>
        </div>
        <p id="scrollback-hint" class="min-w-0 text-xs wrap-anywhere"
          :class="scrollback === 0 || (scrollbackDraft !== '' && Number(scrollbackDraft) === 0)
            ? 'text-[var(--limpet-warn)]' : 'text-[var(--limpet-muted)]'">
          0 表示近似无限（浏览器上限 100 万行）；设为无限且历史过多时，可能导致内存升高、重连变慢或页面卡顿
        </p>
        <p v-if="scrollbackError" id="scrollback-error" role="alert" class="text-xs wrap-anywhere text-[var(--limpet-danger)]">
          {{ scrollbackError }}
        </p>
        <p v-if="scrollbackFeedback" role="status" class="text-xs wrap-anywhere text-[var(--limpet-muted)]">
          {{ scrollbackFeedback }}
        </p>
      </form>
      <p v-if="supportsLockWidth === false" role="status" class="mt-2 text-xs text-[var(--limpet-muted)]">
        旧版 worker 不支持锁定原宽
      </p>
    </div>

    <!-- 选择层覆盖当前输入栏并保留其占位，避免切换时改变终端尺寸。 -->
    <div class="terminal-body relative flex min-h-0 min-w-0 flex-1 flex-col">
      <div v-if="fatalError" class="min-h-0 flex-1 overflow-auto p-4 text-sm text-[var(--limpet-danger)]">
        {{ fatalError }}
      </div>
      <div v-else class="terminal-viewport relative isolate flex min-h-0 min-w-0 flex-1 flex-col"
        :class="{ 'terminal-locked': lockedWidth, 'terminal-selecting': selectionOpen }">
        <div class="flex min-h-0 min-w-0 flex-1 flex-col" :inert="selectionOpen || status === 'connecting' || status === 'reconnecting'"
          :aria-hidden="selectionOpen ? 'true' : undefined">
          <div ref="terminalFrame" class="terminal-frame min-h-0 min-w-0 flex-1">
            <div ref="terminalHost" class="terminal-host"></div>
          </div>
          <div v-show="lockedWidth && horizontalRange" ref="rail" class="terminal-pan shrink-0"
            role="region" tabindex="0" aria-label="横向滚动终端" @scroll.passive="panTerminal">
            <div :style="{ width: 'calc(100% + ' + horizontalRange + 'px)' }"></div>
          </div>
          <output v-if="pinchLabel" class="terminal-pinch-size">{{ fontSize }} px</output>
        </div>
      </div>

      <section v-if="selection" class="terminal-selection flex min-h-0 flex-col" aria-label="终端文本选择">
        <div class="terminal-selection-chrome flex shrink-0 items-center justify-between border-b border-[var(--limpet-line)] px-2 text-sm">
          <span>选择文本</span>
          <button class="control" @click="closeSelection">完成</button>
        </div>
        <div ref="selectionScroll" class="terminal-selection-scroll min-h-0 flex-1 px-2" tabindex="0"
          role="region" aria-label="终端文本">
          <template v-if="selection.snapshot.lines.length">
            <div class="terminal-selection-chrome py-1 text-xs text-[var(--limpet-muted)]">
              <button v-if="selectionRemaining.before" class="control" @click="loadSelection('before')">
                加载更早（{{ selectionRemaining.before }} 行）
              </button>
              <span v-else class="block py-1">{{ selection.snapshot.truncatedBefore ? '已到本次快照边界' : '已到最早保留行' }}</span>
            </div>
            <pre ref="selectionPre" class="terminal-selection-text" :style="{ fontSize: fontSize + 'px' }">{{ selectionText.before }}<span ref="viewportAnchor"></span>{{ selectionText.fromAnchor }}</pre>
            <div v-if="selectionRemaining.after" class="terminal-selection-chrome py-1 text-xs">
              <button class="control" @click="loadSelection('after')">加载更新（{{ selectionRemaining.after }} 行）</button>
            </div>
          </template>
          <p v-else class="py-2 text-sm text-[var(--limpet-muted)]">暂无终端文本</p>
        </div>
      </section>

      <form v-if="composerOpen" autocomplete="off"
        class="terminal-footer flex shrink-0 items-end gap-1 border-t border-[var(--limpet-line)] bg-[var(--limpet-surface)] py-1"
        :class="{ invisible: selectionOpen }" :inert="selectionOpen"
        :aria-hidden="selectionOpen ? 'true' : undefined" @submit.prevent="sendDraft(true)">
        <label for="terminal-draft" class="sr-only">终端输入</label>
        <textarea id="terminal-draft" ref="composerInput" v-model="draft" rows="2"
          class="terminal-draft min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-control)] px-2 py-1.5"
          autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false" @keydown.enter="composerEnter"></textarea>
        <button type="button" class="control shrink-0 text-sm" :disabled="status !== 'connected' || !draft" @click="sendDraft(false)">仅发字</button>
        <button type="submit" class="control control-primary shrink-0 text-sm" :disabled="status !== 'connected'">发送</button>
      </form>

      <div class="terminal-footer terminal-keys min-w-0 shrink-0 flex-col gap-1 border-t border-[var(--limpet-line)] bg-[var(--limpet-surface)] pt-1"
        :class="{ invisible: selectionOpen }" :inert="selectionOpen" :aria-hidden="selectionOpen ? 'true' : undefined">
        <div class="terminal-key-row flex min-w-0 items-stretch gap-1">
          <div class="flex min-w-0 flex-1 items-start gap-1 overflow-x-auto overscroll-x-contain"
            aria-label="终端快捷键">
            <button v-for="k in KEY_DEFS" :key="k.label" class="control shrink-0 text-sm" :disabled="selectionOpen"
              @pointerdown="k.bytes === '\r' ? keepDesktopRealtimeFocus($event) : keepRealtimeFocus($event)"
              @click="sendKey(k.bytes)">{{ k.label }}</button>
            <button class="control shrink-0 text-sm" title="粘性 Ctrl：点亮后下一个字母以 Ctrl 组合发送"
              :aria-pressed="ctrlSticky" :disabled="selectionOpen" @pointerdown="keepRealtimeFocus" @click="toggleCtrl">Ctrl</button>
          </div>
          <div class="flex shrink-0 items-start gap-1 border-l border-[var(--limpet-line)] pl-1">
            <button class="control" aria-label="选择文本" title="选择文本" :aria-pressed="selectionOpen"
              :disabled="!selectionOpen && (!term || !!fatalError)" @click="toggleSelection">
              <AppIcon name="selection" />
            </button>
            <button class="control" aria-label="输入条" title="输入条" :aria-expanded="composerOpen" @click="toggleComposer">
              <AppIcon name="composer" />
            </button>
          </div>
        </div>
        <form v-if="!composerOpen" class="flex min-w-0 gap-1" autocomplete="off" @submit.prevent="submitRealtime">
          <input ref="realtimeInput" type="search" name="limpet-terminal-input" aria-label="实时输入" placeholder="实时输入"
            class="terminal-realtime min-w-0 flex-1 rounded-md border border-[var(--limpet-line)] bg-[var(--limpet-control)] px-2"
            autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false" enterkeyhint="send" :disabled="status !== 'connected'"
            @focus="realtimeFocus" @click="restoreSentinelCaret" @blur="realtimeBlur"
            @keydown="realtimeKey" @beforeinput="realtimeBeforeInput"
            @input="realtimeEdit" @compositionstart="startComposition" @compositionend="endComposition" @paste="realtimePaste" />
          <button type="submit" class="control shrink-0" aria-label="发送回车" title="发送回车"
            :disabled="status !== 'connected'" @pointerdown="keepDesktopRealtimeFocus">
            <AppIcon name="enter" />
          </button>
        </form>
      </div>
    </div>
  </main>
</template>

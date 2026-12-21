import type { Terminal } from '@xterm/xterm'
import type { CanvasSelection } from './terminal-canvas-selection'
import { edgeScrollDistance, type ScreenPoint, type SelectionSide } from './terminal-selection'
import {
  decayVelocity, releaseVelocity, sampleMotion, stepVerticalScroll, type MotionSample,
} from './terminal-touch-scroll'
import { canStartPinch } from './mobile-input'

export const TOUCH_DEAD_ZONE = 8
const LONG_PRESS_MS = 420

type ScrollGeometry = { cellHeight: number; outerTop: number; outerMax: number }
type ScrollGesture = ScrollGeometry & { y: number; samples: MotionSample[] }
type HandleGesture = { kind: 'handle'; id: number; side: SelectionSide; point: ScreenPoint; scroll: ScrollGeometry; last?: number }
type Gesture =
  | { kind: 'pending'; id: number; origin: ScreenPoint; time: number; exit: boolean; timer: number }
  | { kind: 'consumed'; id: number }
  | { kind: 'scroll'; id: number; scroll: ScrollGesture }
  | HandleGesture
  | { kind: 'pinch'; ids: [number, number] }
  | { kind: 'blocked' }

function coordinates(point: Touch): ScreenPoint {
  return { x: point.clientX, y: point.clientY }
}

export function terminalTouchGesture(
  terminal: Terminal, frame: HTMLElement, screen: HTMLElement, overlay: HTMLElement, selection: CanvasSelection,
  options: {
    coarse: MediaQueryList
    ready: () => boolean
    beginPinch: (distance: number) => void
    movePinch: (distance: number) => void
    endPinch: () => void
    tap: (point: ScreenPoint) => void
    interruptTap: () => void
  },
) {
  const scrollArea = screen.parentElement!
  const listeners = new AbortController()
  const { signal } = listeners
  let gesture: Gesture | undefined
  let remaining = 0
  let shownOffset = 0
  let renderPending = false
  let animation = 0
  let suppressUntil = 0

  function showOffset(offset: number) {
    if (shownOffset === offset) return
    shownOffset = offset
    scrollArea.classList.toggle('terminal-touch-offset', offset !== 0)
    if (offset) screen.style.transform = `translateY(${-offset}px)`
    else screen.style.removeProperty('transform')
    selection.refresh()
  }

  const render = terminal.onRender(() => {
    if (!renderPending) return
    renderPending = false
    showOffset(remaining)
    if (gesture?.kind === 'handle') projectHandle(gesture)
  })

  function projectHandle(handle: HandleGesture, clip = selection.clip()) {
    // Wait for xterm's whole-row scroll and the pixel remainder to line up.
    if (!renderPending) handle.side = selection.move(handle.side, handle.point, clip)
  }

  function stopMotion() {
    cancelAnimationFrame(animation)
    animation = 0
    remaining = 0
    renderPending = false
    showOffset(0)
  }

  function resetGesture(next?: Gesture) {
    const previous = gesture
    gesture = next
    if (previous?.kind === 'consumed') suppressUntil = performance.now() + 700
    if (previous?.kind === 'pending') clearTimeout(previous.timer)
    if (previous?.kind === 'pinch') options.endPinch()
    if (previous?.kind === 'handle') {
      stopMotion()
      selection.drag(false)
    }
  }

  function cancel() {
    resetGesture()
    stopMotion()
  }

  function scrollGeometry(): ScrollGeometry {
    const overflow = frame.scrollHeight - frame.clientHeight
    return {
      cellHeight: screen.getBoundingClientRect().height / terminal.rows,
      outerTop: overflow > 1 ? frame.scrollTop : 0,
      outerMax: overflow > 1 ? overflow : 0,
    }
  }

  function stepVertical(scroll: ScrollGeometry, delta: number) {
    const { outerTop, outerMax, cellHeight } = scroll
    const { viewportY, baseY } = terminal.buffer.active
    const history = scrollHistory()
    const step = stepVerticalScroll({
      outerTop, outerMax, cellHeight,
      viewportY: history ? viewportY : 0,
      baseY: history ? baseY : 0,
      offset: history ? remaining : 0,
    }, delta)
    scroll.outerTop = step.outerTop
    if (delta < 0 && step.outerTop !== outerTop) frame.scrollTop = step.outerTop
    const offsetChanged = remaining !== step.offset
    remaining = step.offset
    if (step.lines) {
      // Apply the whole history rows and their pixel remainder in the same render.
      renderPending = true
      terminal.scrollLines(step.lines)
    }
    if (delta > 0 && step.outerTop !== outerTop) frame.scrollTop = step.outerTop
    if (offsetChanged && (!renderPending || step.atBoundary)) showOffset(remaining)
    return step
  }

  function scrollHistory() {
    return selection.active || terminal.modes.mouseTrackingMode === 'none'
  }

  function canScroll({ outerMax }: ScrollGeometry) {
    return outerMax > 0 || (scrollHistory() && terminal.buffer.active.baseY > 0)
  }

  function moveScroll(scroll: ScrollGesture, y: number, event: TouchEvent) {
    event.preventDefault()
    const delta = scroll.y - y
    scroll.y = y
    const step = stepVertical(scroll, delta)
    if (step.atBoundary) scroll.samples = [{ time: event.timeStamp, position: 0 }]
    else if (step.moved) sampleMotion(scroll.samples, event.timeStamp, delta)
  }

  function releaseScroll(scroll: ScrollGesture, time: number) {
    let speed = releaseVelocity(scroll.samples, time)
    let last = time
    let settleAt = time
    let settleOffset = remaining

    const animate = (now: number) => {
      if (!canScroll(scroll)) {
        stopMotion()
        return
      }
      if (speed) {
        const step = decayVelocity(speed, Math.max(0, now - last))
        last = now
        if (stepVertical(scroll, step.delta).atBoundary) {
          stopMotion()
          return
        }
        speed = step.speed
        settleAt = now
        settleOffset = remaining
      } else {
        const progress = Math.max(0, Math.min(1, (now - settleAt) / 100))
        remaining = settleOffset * (1 - progress) ** 2
        if (!renderPending) showOffset(remaining)
        if (progress === 1) {
          stopMotion()
          return
        }
      }
      animation = requestAnimationFrame(animate)
    }
    if (speed || remaining) animation = requestAnimationFrame(animate)
  }

  function edgeFrame(now: number) {
    animation = 0
    const handle = gesture
    if (handle?.kind !== 'handle' || !selection.active) return
    const clip = selection.clip()
    const previous = handle.last
    handle.last = now
    // The first rAF timestamp can predate the touch handler. Measure between frames.
    if (previous === undefined) {
      animation = requestAnimationFrame(edgeFrame)
      return
    }
    const delta = edgeScrollDistance(handle.point.y, clip, handle.scroll.cellHeight, now - previous)
    if (!delta) return
    const step = stepVertical(handle.scroll, delta)
    projectHandle(handle, clip)
    if (!step.atBoundary) animation = requestAnimationFrame(edgeFrame)
  }

  function touch(id: number, points: TouchList) {
    return Array.from(points).find((point) => point.identifier === id)
  }

  function distance(a: Touch, b: Touch) {
    return Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)
  }

  function consume(event: Event) {
    event.preventDefault()
    suppressUntil = performance.now() + 700
  }

  function start(event: TouchEvent) {
    if (event.touches.length === 1) suppressUntil = 0
    if (!options.ready()) return
    const target = event.target
    if (!(target instanceof Element)) return
    const onFrame = frame.contains(target)
    if (event.touches.length > 1) {
      if (!gesture && !onFrame) return
      options.interruptTap()
      if (gesture?.kind === 'handle') {
        event.preventDefault()
        return
      }
      if (gesture?.kind !== 'consumed') resetGesture({ kind: 'blocked' })
      stopMotion()
      if (!event.cancelable || event.touches.length !== 2) return
      const [a, b] = Array.from(event.touches) as [Touch, Touch]
      if (!frame.contains(a.target as Node) || !frame.contains(b.target as Node)) return
      const initial = distance(a, b)
      if (!canStartPinch(initial)) return
      resetGesture({ kind: 'pinch', ids: [a.identifier, b.identifier] })
      selection.clear()
      options.beginPinch(initial)
      event.preventDefault()
      return
    }
    const handle = target.closest<HTMLElement>('[data-terminal-handle]')
    const side = handle && overlay.contains(handle) ? handle.dataset.terminalHandle as SelectionSide : undefined
    if (!onFrame && !side) return
    cancel()
    const point = event.touches[0]!
    const id = point.identifier
    if (side && selection.active) {
      event.preventDefault()
      options.interruptTap()
      gesture = { kind: 'handle', id, side, point: coordinates(point), scroll: scrollGeometry() }
      selection.drag(true)
      return
    }
    const origin = coordinates(point)
    const exit = selection.active
    const timer = options.coarse.matches ? window.setTimeout(() => {
      if (gesture?.kind !== 'pending' || gesture.id !== id || !options.ready()) return
      if (selection.start(origin)) {
        options.interruptTap()
        resetGesture({ kind: 'consumed', id })
        suppressUntil = Infinity
      }
    }, LONG_PRESS_MS) : 0
    gesture = { kind: 'pending', id, origin, time: event.timeStamp, exit, timer }
  }

  function move(event: TouchEvent) {
    if (!gesture) return
    if (gesture.kind === 'pinch') {
      const [a, b] = gesture.ids.map((id) => touch(id, event.touches))
      if (!a || !b || !event.cancelable) resetGesture({ kind: 'blocked' })
      else {
        event.preventDefault()
        options.movePinch(distance(a, b))
      }
      return
    }
    if (gesture.kind === 'blocked') return
    const point = touch(gesture.id, event.touches)
    if (!point) return
    if (gesture.kind === 'consumed') {
      consume(event)
      return
    }
    if (gesture.kind === 'handle') {
      event.preventDefault()
      if (!selection.active) {
        resetGesture({ kind: 'consumed', id: gesture.id })
        return
      }
      gesture.point = coordinates(point)
      const clip = selection.clip()
      const atEdge = edgeScrollDistance(gesture.point.y, clip, gesture.scroll.cellHeight, 16) !== 0
      // The edge loop uses the latest finger position once per scroll frame.
      if (atEdge && animation) return
      projectHandle(gesture, clip)
      if (atEdge) {
        gesture.last = undefined
        animation = requestAnimationFrame(edgeFrame)
      } else {
        cancelAnimationFrame(animation)
        animation = 0
      }
      return
    }
    if (gesture.kind === 'pending') {
      const { id, origin, time } = gesture
      const dx = point.clientX - origin.x
      const dy = point.clientY - origin.y
      if (Math.hypot(dx, dy) < TOUCH_DEAD_ZONE) return
      options.interruptTap()
      resetGesture({ kind: 'blocked' })
      if (!event.cancelable || Math.abs(dy) <= Math.abs(dx)) return
      const geometry = scrollGeometry()
      if (!geometry.cellHeight || !canScroll(geometry)) return
      gesture = { kind: 'scroll', id, scroll: { ...geometry, y: origin.y, samples: [{ time, position: 0 }] } }
    }
    if (gesture.kind === 'scroll') {
      if (event.cancelable && canScroll(gesture.scroll)) moveScroll(gesture.scroll, point.clientY, event)
      else {
        resetGesture({ kind: 'blocked' })
        stopMotion()
      }
    }
  }

  function end(event: TouchEvent) {
    const ended = gesture
    if (!ended) return
    const cancelled = event.type === 'touchcancel'
    if (ended.kind === 'pinch') {
      if (cancelled || ended.ids.some((id) => !touch(id, event.touches))) {
        if (!cancelled && !event.touches.length) suppressUntil = performance.now() + 700
        resetGesture(event.touches.length ? { kind: 'blocked' } : undefined)
      }
      return
    }
    if (ended.kind === 'blocked') {
      if (!event.touches.length) {
        if (!cancelled) suppressUntil = performance.now() + 700
        resetGesture()
      }
      return
    }
    const point = touch(ended.id, event.changedTouches)
    if (!point) return
    resetGesture(event.touches.length ? { kind: 'blocked' } : undefined)
    if (cancelled) {
      suppressUntil = 0
      stopMotion()
      return
    }
    if (ended.kind === 'consumed' || ended.kind === 'handle') consume(event)
    if (ended.kind === 'pending') {
      if (Math.hypot(point.clientX - ended.origin.x, point.clientY - ended.origin.y) < TOUCH_DEAD_ZONE) {
        if (ended.exit) {
          consume(event)
          selection.clear()
        } else if (options.coarse.matches && !event.touches.length && event.timeStamp - ended.time < LONG_PRESS_MS && options.ready()) {
          options.tap(coordinates(point))
        } else if (options.coarse.matches && !event.touches.length) {
          options.interruptTap()
          consume(event)
        }
      } else {
        options.interruptTap()
        consume(event)
      }
    }
    if (ended.kind === 'scroll') {
      consume(event)
      releaseScroll(ended.scroll, event.timeStamp)
    }
  }

  // Touches keep their original dispatch target, even after a handle is clipped.
  const capture = { capture: true, passive: false, signal }
  document.addEventListener('touchstart', start, capture)
  document.addEventListener('touchmove', move, capture)
  document.addEventListener('touchend', end, capture)
  document.addEventListener('touchcancel', end, capture)
  function realMouse(event: PointerEvent) {
    if (event.pointerType === 'mouse') suppressUntil = 0
  }
  document.addEventListener('pointerdown', realMouse, { capture: true, signal })
  document.addEventListener('pointermove', realMouse, { capture: true, signal })
  function suppressCompatibilityMouse(event: MouseEvent) {
    const capabilities = (event as MouseEvent & { sourceCapabilities?: { firesTouchEvents: boolean } }).sourceCapabilities
    if (capabilities?.firesTouchEvents === false || (event as PointerEvent).pointerType === 'mouse') return
    if (performance.now() >= suppressUntil) return
    event.preventDefault()
    event.stopPropagation()
  }
  for (const name of ['mousemove', 'mousedown', 'mouseup', 'click'] as const) {
    frame.addEventListener(name, suppressCompatibilityMouse, { capture: true, signal })
  }

  return {
    get dragging() { return gesture?.kind === 'handle' && selection.active },
    stopMotion,
    layoutChanged() {
      if (gesture?.kind === 'handle') gesture.scroll = scrollGeometry()
      else stopMotion()
    },
    cancel,
    dispose() {
      listeners.abort()
      cancel()
      render.dispose()
    },
  }
}

import type { Terminal } from '@xterm/xterm'
import {
  decayVelocity, releaseVelocity, sampleMotion, stepVerticalScroll, type MotionSample,
} from './terminal-touch-scroll'

type ScrollGeometry = { cellHeight: number; outerTop: number; outerMax: number }

export function terminalTouchGesture(terminal: Terminal, frame: HTMLElement, screen: HTMLElement) {
  const scrollArea = screen.parentElement!
  let drag: (ScrollGeometry & { x: number; y: number; vertical?: boolean; samples: MotionSample[] }) | undefined
  let remaining = 0
  let renderPending = false
  let animation = 0

  function showOffset(offset: number) {
    scrollArea.classList.toggle('terminal-touch-offset', offset !== 0)
    if (offset) screen.style.transform = `translateY(${-offset}px)`
    else screen.style.removeProperty('transform')
  }

  const render = terminal.onRender(() => {
    if (!renderPending) return
    renderPending = false
    showOffset(remaining)
  })

  function stop() {
    cancelAnimationFrame(animation)
    animation = 0
    drag = undefined
    remaining = 0
    renderPending = false
    showOffset(0)
  }

  function start(point: Touch | undefined, time: number) {
    stop()
    if (!point || terminal.modes.mouseTrackingMode !== 'none') return
    const cellHeight = screen.getBoundingClientRect().height / terminal.rows
    if (!cellHeight) return
    const overflow = frame.scrollHeight - frame.clientHeight
    drag = {
      x: point.clientX, y: point.clientY, cellHeight,
      outerTop: overflow > 1 ? frame.scrollTop : 0, outerMax: overflow > 1 ? overflow : 0,
      samples: [{ time, position: 0 }],
    }
  }

  function stepVertical(scroll: ScrollGeometry, delta: number) {
    const { outerTop, outerMax, cellHeight } = scroll
    const { viewportY, baseY } = terminal.buffer.active
    const step = stepVerticalScroll({ outerTop, outerMax, viewportY, baseY, cellHeight, offset: remaining }, delta)
    if (step.outerTop !== outerTop) {
      scroll.outerTop = step.outerTop
      frame.scrollTop = step.outerTop
    }
    const offsetChanged = remaining !== step.offset
    remaining = step.offset
    if (step.lines) {
      // 整行滚动由 xterm 在渲染帧提交，同时更新像素余量，避免闪跳一整行。
      renderPending = true
      terminal.scrollLines(step.lines)
    }
    if (offsetChanged && (!renderPending || step.atBoundary)) showOffset(remaining)
    return step
  }

  function move(point: Touch, event: TouchEvent) {
    if (!drag) return
    if (!event.cancelable || terminal.modes.mouseTrackingMode !== 'none') {
      stop()
      return
    }
    const dy = drag.y - point.clientY
    if (drag.vertical === undefined) {
      const dx = Math.abs(point.clientX - drag.x)
      if (!dy && !dx) return
      drag.vertical = Math.abs(dy) > dx && (drag.outerMax > 0 || terminal.buffer.active.baseY > 0)
    }
    if (!drag.vertical) return
    // 原生滚动一旦接管便不会交回 touchmove，外层和历史需要共享同一段手势。
    event.preventDefault()
    drag.y = point.clientY
    const step = stepVertical(drag, dy)
    if (step.atBoundary) drag.samples = [{ time: event.timeStamp, position: 0 }]
    else if (step.moved) sampleMotion(drag.samples, event.timeStamp, dy)
  }

  function end(time: number, cancelled: boolean) {
    if (cancelled) {
      stop()
      return
    }
    const ended = drag
    drag = undefined
    if (!ended?.vertical) return
    let speed = releaseVelocity(ended.samples, time)
    let last = time
    let settleAt = time
    let settleOffset = remaining

    const animate = (now: number) => {
      if (terminal.modes.mouseTrackingMode !== 'none') {
        stop()
        return
      }
      if (speed) {
        const step = decayVelocity(speed, Math.max(0, now - last))
        last = now
        if (stepVertical(ended, step.delta).atBoundary) {
          stop()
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
          stop()
          return
        }
      }
      animation = requestAnimationFrame(animate)
    }

    if (speed || remaining) animation = requestAnimationFrame(animate)
  }

  return { start, move, end, stop, dispose: () => { stop(); render.dispose() } }
}

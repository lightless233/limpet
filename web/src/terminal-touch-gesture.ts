import type { Terminal } from '@xterm/xterm'
import {
  decayVelocity, moveHistory, moveOuterScroll, releaseVelocity, sampleMotion, type MotionSample,
} from './terminal-touch-scroll'

export function terminalTouchGesture(terminal: Terminal, frame: HTMLElement, screen: HTMLElement) {
  const scrollArea = screen.parentElement!
  let drag: {
    x: number; y: number; cellHeight: number; outerTop: number; outerMax: number
    vertical?: boolean; samples: MotionSample[]
  } | undefined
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
    drag = {
      x: point.clientX, y: point.clientY, cellHeight,
      outerTop: frame.scrollTop, outerMax: frame.scrollHeight - frame.clientHeight,
      samples: [{ time, position: 0 }],
    }
  }

  function history(delta: number, cellHeight: number) {
    const { viewportY, baseY } = terminal.buffer.active
    const step = moveHistory(remaining, delta, cellHeight, viewportY, baseY)
    remaining = step.offset
    if (step.lines) {
      // 整行滚动由 xterm 在渲染帧提交，同时更新像素余量，避免闪跳一整行。
      renderPending = true
      terminal.scrollLines(step.lines)
    }
    if (!renderPending || step.atBoundary) showOffset(remaining)
    return step.atBoundary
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
      drag.vertical = Math.abs(dy) > dx && (drag.outerMax > 1 || terminal.buffer.active.baseY > 0)
    }
    if (!drag.vertical) return
    // 原生滚动一旦接管便不会交回 touchmove，外层和历史需要共享同一段手势。
    event.preventDefault()
    drag.y = point.clientY
    const outer = moveOuterScroll(drag.outerTop, drag.outerMax > 1 ? drag.outerMax : 0, dy)
    if (outer.top !== drag.outerTop) {
      drag.outerTop = outer.top
      frame.scrollTop = outer.top
      remaining = 0
      if (!renderPending) showOffset(0)
    }
    if (outer.remaining) {
      const atBoundary = history(outer.remaining, drag.cellHeight)
      if (!atBoundary) {
        sampleMotion(drag.samples, event.timeStamp, outer.remaining)
        return
      }
    } else if (!dy) {
      return
    }
    drag.samples = [{ time: event.timeStamp, position: 0 }]
  }

  function end(time: number, cancelled: boolean) {
    if (cancelled) {
      stop()
      return
    }
    const ended = drag
    drag = undefined
    if (!ended?.vertical) return
    const cellHeight = ended.cellHeight
    let speed = releaseVelocity(ended.samples, time)
    let last = time
    let settleAt = time
    let settleOffset = remaining

    function animate(now: number) {
      if (terminal.modes.mouseTrackingMode !== 'none') {
        stop()
        return
      }
      if (speed) {
        const step = decayVelocity(speed, Math.max(0, now - last))
        last = now
        if (history(step.delta, cellHeight)) {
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

import type { IMarker, Terminal } from '@xterm/xterm'
import {
  dragSelection, projectCell, selectionLength, selectionOverlay, selectLogicalLines, selectWord, visibleGrid,
  type GridSelection, type Rect, type ScreenPoint, type SelectionSide,
} from './terminal-selection'

type Overlay = ReturnType<typeof selectionOverlay>
export type SelectionOverlay = Overlay & { clip: Rect; dragging: boolean }

export function terminalCanvasSelection(
  terminal: Terminal, frame: HTMLElement, screen: HTMLElement,
  show: (overlay?: SelectionOverlay) => void,
) {
  let marker: IMarker | undefined
  let markerListener: ReturnType<IMarker['onDispose']> | undefined
  let dragging = false
  let writing = false
  let epoch = 0

  function unmark() {
    markerListener?.dispose()
    marker?.dispose()
    marker = undefined
    markerListener = undefined
  }

  function clear() {
    if (!marker) return
    unmark()
    epoch++
    show()
    terminal.clearSelection()
  }

  function position() {
    if (!marker) return
    const range = terminal.getSelectionPosition()
    if (range?.start.y === marker.line) return range
    clear()
  }

  function clip(): Rect {
    const { left, top } = frame.getBoundingClientRect()
    const x = left + frame.clientLeft
    const y = top + frame.clientTop
    return { left: x, top: y, right: x + frame.clientWidth, bottom: y + frame.clientHeight }
  }

  function grid(visible: Rect) {
    return visibleGrid(screen.getBoundingClientRect(), visible, terminal.cols, terminal.rows, terminal.buffer.active)
  }

  function refresh() {
    if (writing) return
    const range = position()
    if (!range) return
    const visible = clip()
    show({ ...selectionOverlay(grid(visible), visible, range), clip: visible, dragging })
  }

  function select(range: GridSelection) {
    const current = position()
    if (current?.start.x === range.start.x && current.start.y === range.start.y &&
        current.end.x === range.end.x && current.end.y === range.end.y) return
    if (marker?.line !== range.start.y) {
      unmark()
      const { baseY, cursorY } = terminal.buffer.active
      marker = terminal.registerMarker(range.start.y - baseY - cursorY)
      markerListener = marker.onDispose(clear)
    }
    writing = true
    try {
      terminal.select(range.start.x, range.start.y, selectionLength(range, terminal.cols))
    } finally {
      writing = false
    }
    // xterm can omit onSelectionChange when the reopened range matches its last notification.
    refresh()
  }

  function start({ x, y }: ScreenPoint) {
    const visible = grid(clip())
    if (!visible) return false
    epoch++
    select(selectWord(terminal.buffer.active, projectCell(visible, x, y), terminal.cols))
    return true
  }

  function move(side: SelectionSide, point: ScreenPoint, visibleRect: Rect, direction = 0) {
    const range = position()
    const visible = grid(visibleRect)
    if (!range || !visible) return side
    const fixed = side === 'start' ? range.end : range.start
    const y = direction < 0 ? visible.top : direction > 0 ? visible.bottom
      : point.y - visible.cellHeight * 0.75
    const cell = projectCell(visible, point.x, y)
    const next = dragSelection(terminal.buffer.active, fixed, cell, terminal.cols)
    select(next.range)
    return next.side
  }

  function drag(active: boolean) {
    dragging = active
    refresh()
  }

  function wholeLines() {
    const range = position()
    if (range) select(selectLogicalLines(terminal.buffer.active, range, terminal.cols))
  }

  const subscriptions = [
    terminal.onSelectionChange(refresh), terminal.onScroll(refresh), terminal.onRender(refresh),
    terminal.onResize(clear), terminal.buffer.onBufferChange(clear),
  ]
  return {
    get active() { return marker !== undefined },
    get epoch() { return epoch },
    clip, clear, start, move, drag, refresh, wholeLines,
    dispose() {
      clear()
      for (const subscription of subscriptions) subscription.dispose()
    },
  }
}

export type CanvasSelection = ReturnType<typeof terminalCanvasSelection>

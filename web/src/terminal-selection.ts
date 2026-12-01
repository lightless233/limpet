export type ContextGesture = { source: string; time: number }

export function isTouchContextMenu(
  event: { pointerType?: string; pointerId?: number },
  prior: ContextGesture | undefined,
  now: number,
  pointerCoarse: boolean,
  anyPointerFine: boolean,
): boolean {
  if (event.pointerType) return event.pointerType === 'touch' || event.pointerType === 'pen'
  if (event.pointerId === -1 && event.pointerType === '') return false
  if (prior && now - prior.time <= 1500) return prior.source === 'touch' || prior.source === 'pen'
  return pointerCoarse && !anyPointerFine
}

export type GridPoint = { x: number; y: number }
export type GridSelection = { start: GridPoint; end: GridPoint }
export type SelectionSide = keyof GridSelection
export type ScreenPoint = { x: number; y: number }
export type Rect = { left: number; top: number; right: number; bottom: number }

type Cell = { getWidth(): number; getChars(): string }
type GridBuffer = {
  readonly length: number
  readonly viewportY: number
  getNullCell(): Cell
  getLine(row: number): { readonly isWrapped: boolean; getCell(col: number, cell?: Cell): Cell | undefined } | undefined
}

export function clamp(value: number, min: number, max: number) {
  return Math.max(min, Math.min(value, max))
}

export function visibleGrid(screen: Rect, clip: Rect, cols: number, rows: number, buffer: GridBuffer) {
  const { viewportY, length } = buffer
  const cellWidth = (screen.right - screen.left) / cols
  const cellHeight = (screen.bottom - screen.top) / rows
  const left = Math.max(screen.left, clip.left)
  const right = Math.min(screen.right, clip.right)
  const top = Math.max(screen.top, clip.top)
  const bottom = Math.min(screen.bottom, clip.bottom)
  if (left >= right || top >= bottom || viewportY >= length) return
  return {
    screen, cellWidth, cellHeight, viewportY, left, right, top, bottom,
    firstCol: Math.floor((left - screen.left) / cellWidth),
    lastCol: Math.min(cols - 1, Math.ceil((right - screen.left) / cellWidth) - 1),
    firstRow: viewportY + Math.floor((top - screen.top) / cellHeight),
    lastRow: Math.min(length - 1, viewportY + Math.ceil((bottom - screen.top) / cellHeight) - 1),
  }
}

type VisibleGrid = NonNullable<ReturnType<typeof visibleGrid>>

export function projectCell(grid: VisibleGrid, x: number, y: number): GridPoint {
  return {
    x: clamp(Math.floor((x - grid.screen.left) / grid.cellWidth), grid.firstCol, grid.lastCol),
    y: clamp(grid.viewportY + Math.floor((y - grid.screen.top) / grid.cellHeight), grid.firstRow, grid.lastRow),
  }
}

function cellRange(buffer: GridBuffer, { x, y }: GridPoint, scratch: Cell): GridSelection {
  const line = buffer.getLine(y)
  if (x > 0 && line?.getCell(x, scratch)?.getWidth() === 0) x--
  const width = line?.getCell(x, scratch)?.getWidth() || 1
  return { start: { x, y }, end: { x: x + width, y } }
}

function wordClass(chars: string) {
  if (/^\p{Script=Han}/u.test(chars)) return 'han'
  if (/^[\p{L}\p{N}_./~%@+\-]/u.test(chars)) return 'word'
}

export function selectWord(buffer: GridBuffer, point: GridPoint, cols: number): GridSelection {
  const scratch = buffer.getNullCell()
  const range = cellRange(buffer, point, scratch)
  const kindAt = ({ x, y }: GridPoint) => wordClass(buffer.getLine(y)?.getCell(x, scratch)?.getChars() ?? '')
  const kind = kindAt(range.start)
  if (!kind) return range

  // Bound scanning a single token even when output wraps across thousands of rows.
  for (let cells = 0; cells < 1024; cells++) {
    const { x, y } = range.start
    if (x === 0 && !(y > 0 && buffer.getLine(y)?.isWrapped)) break
    const candidate = cellRange(buffer, x ? { x: x - 1, y } : { x: cols - 1, y: y - 1 }, scratch)
    if (kindAt(candidate.start) !== kind) break
    range.start = candidate.start
  }
  for (let cells = 0; cells < 1024; cells++) {
    const { x, y } = range.end
    if (x === cols && !(y + 1 < buffer.length && buffer.getLine(y + 1)?.isWrapped)) break
    const candidate = cellRange(buffer, x < cols ? { x, y } : { x: 0, y: y + 1 }, scratch)
    if (kindAt(candidate.start) !== kind) break
    range.end = candidate.end
  }
  return range
}

export function selectionLength({ start, end }: GridSelection, cols: number) {
  return (end.y - start.y) * cols + end.x - start.x
}

export function dragSelection(buffer: GridBuffer, anchor: GridPoint, point: GridPoint, cols: number) {
  const cell = cellRange(buffer, point, buffer.getNullCell())
  // The projected cell belongs to one side of the fixed boundary, including at equality.
  const side: SelectionSide = selectionLength({ start: cell.start, end: anchor }, cols) > 0 ? 'start' : 'end'
  const range = side === 'start' ? { start: cell.start, end: anchor } : { start: anchor, end: cell.end }
  // The old end can be expressed as (cols, row). A reversed start must be a real cell.
  if (range.start.x === cols) range.start = { x: 0, y: range.start.y + 1 }
  return { side, range }
}

export function selectLogicalLines(buffer: GridBuffer, { start, end }: GridSelection, cols: number): GridSelection {
  let first = start.y
  let last = end.y
  while (first > 0 && buffer.getLine(first)?.isWrapped) first--
  while (last + 1 < buffer.length && buffer.getLine(last + 1)?.isWrapped) last++
  return { start: { x: 0, y: first }, end: { x: cols, y: last } }
}

export const SELECTION_TOOLBAR_WIDTH = 124
const TOOLBAR_HEIGHT = 44
const HANDLE_HEIGHT = 44
const GAP = 4

export function selectionOverlay(grid: VisibleGrid | undefined, clip: Rect, { start, end }: GridSelection) {
  let x = (clip.left + clip.right) / 2
  let y = clip.top + GAP
  if (!grid) return { toolbar: { x, y }, start: undefined, end: undefined }

  const screenX = (col: number) => grid.screen.left + col * grid.cellWidth
  const rowTop = (row: number) => grid.screen.top + (row - grid.viewportY) * grid.cellHeight
  const handle = (point: GridPoint) => {
    const x = screenX(point.x)
    const y = rowTop(point.y + 1)
    if (x < grid.left || x > grid.right || y <= grid.top || y > grid.bottom) return
    return { x, y }
  }

  if (start.y <= grid.lastRow && end.y >= grid.firstRow &&
      !(start.y < grid.firstRow && end.y > grid.lastRow)) {
    const top = rowTop(start.y)
    const bottom = rowTop(end.y + 1)
    const visibleStart = start.y >= grid.firstRow && start.x <= grid.lastCol
    const visibleEnd = end.y <= grid.lastRow && end.x > grid.firstCol
    if (start.y !== end.y || (visibleStart && visibleEnd)) {
      x = (clamp(visibleStart ? screenX(start.x) : grid.left, grid.left, grid.right) +
        clamp(visibleEnd ? screenX(end.x) : grid.right, grid.left, grid.right)) / 2
      if (top - TOOLBAR_HEIGHT - GAP >= y) y = top - TOOLBAR_HEIGHT - GAP
      else if (bottom + HANDLE_HEIGHT + GAP + TOOLBAR_HEIGHT <= clip.bottom) y = bottom + HANDLE_HEIGHT + GAP
    }
  }

  const half = Math.min(SELECTION_TOOLBAR_WIDTH / 2 + GAP, (clip.right - clip.left) / 2)
  return { toolbar: { x: clamp(x, clip.left + half, clip.right - half), y }, start: handle(start), end: handle(end) }
}

export function edgeScrollDistance(y: number, clip: Rect, cellHeight: number, elapsed: number) {
  const zone = 40
  const direction = y < (clip.top + clip.bottom) / 2 ? -1 : 1
  const distance = direction < 0 ? y - clip.top : clip.bottom - y
  if (distance > zone) return 0
  const depth = clamp(1 - distance / zone, 0, 1)
  return direction * (4 + 20 * depth) * cellHeight * clamp(elapsed, 0, 32) / 1000
}

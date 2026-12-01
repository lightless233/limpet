type BufferLine = {
  readonly isWrapped: boolean
  translateToString(trimRight?: boolean): string
}

type TerminalBuffer = {
  readonly viewportY: number
  readonly baseY: number
  readonly length: number
  getLine(row: number): BufferLine | undefined
}

export type SelectionLine = {
  readonly start: number
  readonly end: number
  readonly text: string
}

export type SelectionSnapshot = {
  readonly lines: readonly SelectionLine[]
  readonly freezeStart: number
  readonly freezeEnd: number
  readonly truncatedBefore: boolean
  readonly anchorRow: number
  readonly anchorIndex: number
  readonly atBottom: boolean
}

export type SelectionWindow = { start: number; end: number }

export function snapshotSelection(buffer: TerminalBuffer, rows: number): SelectionSnapshot {
  const anchorRow = buffer.viewportY
  const viewportEnd = Math.min(buffer.length, anchorRow + rows)
  let freezeStart = Math.max(0, anchorRow - 10_000)
  let freezeEnd = Math.min(buffer.length, viewportEnd + 2_000)
  const startLimit = Math.max(0, freezeStart - 200)
  const endLimit = Math.min(buffer.length, freezeEnd + 200)
  while (freezeStart > startLimit && buffer.getLine(freezeStart)?.isWrapped) freezeStart--
  while (freezeEnd < endLimit && buffer.getLine(freezeEnd)?.isWrapped) freezeEnd++

  const lines: SelectionLine[] = []
  let start = freezeStart
  let parts: string[] = []
  for (let row = freezeStart; row < freezeEnd; row++) {
    const line = buffer.getLine(row)
    if (row > freezeStart && !line?.isWrapped) {
      lines.push({ start, end: row, text: parts.join('') })
      start = row
      parts = []
    }
    parts.push(line?.translateToString(true).replaceAll('\u00a0', ' ') ?? '')
  }
  if (parts.length) lines.push({ start, end: freezeEnd, text: parts.join('') })
  while (lines.length && !lines[lines.length - 1]!.text.trimEnd()) lines.pop()

  const index = lines.findIndex((line) => line.end > anchorRow)
  return {
    lines, freezeStart, freezeEnd, anchorRow, truncatedBefore: freezeStart > 0,
    anchorIndex: index < 0 ? lines.length - 1 : index,
    atBottom: anchorRow >= buffer.baseY || index < 0,
  }
}

function extendBefore(lines: readonly SelectionLine[], start: number, target: number): number {
  while (start > 0 && lines[start - 1]!.end > target) start--
  return start
}

function extendAfter(lines: readonly SelectionLine[], end: number, target: number): number {
  while (end < lines.length && lines[end]!.start < target) end++
  return end
}

export function initialSelectionWindow(snapshot: SelectionSnapshot): SelectionWindow {
  const { lines, anchorIndex, anchorRow } = snapshot
  if (anchorIndex < 0) return { start: 0, end: 0 }
  const anchor = lines[anchorIndex]!
  return {
    start: extendBefore(lines, anchorIndex, Math.min(anchorRow, anchor.end - 1) - 1500),
    end: extendAfter(lines, anchorIndex + 1, anchorRow + 500),
  }
}

export function expandSelectionWindow(
  snapshot: SelectionSnapshot, window: SelectionWindow, direction: 'before' | 'after',
): SelectionWindow {
  const { lines } = snapshot
  const first = lines[window.start]
  const last = lines[window.end - 1]
  if (!first || !last) return window
  return direction === 'before'
    ? { start: extendBefore(lines, window.start, first.start - 2000), end: window.end }
    : { start: window.start, end: extendAfter(lines, window.end, last.end + 2000) }
}

export function remainingSelectionRows(snapshot: SelectionSnapshot, window: SelectionWindow) {
  const { lines, freezeStart } = snapshot
  if (!lines.length) return { before: 0, after: 0 }
  return {
    before: lines[window.start]!.start - freezeStart,
    after: lines[lines.length - 1]!.end - lines[window.end - 1]!.end,
  }
}

export function selectionWindowText({ lines, anchorIndex }: SelectionSnapshot, { start, end }: SelectionWindow) {
  const before = lines.slice(start, anchorIndex).map((line) => line.text)
  return {
    before: before.length ? before.join('\n') + '\n' : '',
    fromAnchor: lines.slice(anchorIndex, end).map((line) => line.text).join('\n'),
  }
}

export function clippedSelectionText(pre: HTMLPreElement, range: Range): string | undefined {
  if (range.collapsed) return
  const startsInside = pre.contains(range.startContainer)
  const endsInside = pre.contains(range.endContainer)
  if ((startsInside && endsInside) || !range.intersectsNode(pre)) return

  const clipped = range.cloneRange()
  if (!startsInside) clipped.setStart(pre, 0)
  if (!endsInside) clipped.setEnd(pre, pre.childNodes.length)
  return clipped.toString() || undefined
}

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

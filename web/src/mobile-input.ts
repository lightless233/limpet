export const INPUT_SENTINEL = '\u200b'
export const MIN_FONT_SIZE = 8
export const MAX_FONT_SIZE = 22

function sentinelIndex(value: string, sentinel: boolean, caret?: number | null): number {
  if (!sentinel) return -1
  const trailing = value.endsWith(INPUT_SENTINEL)
  if (trailing && caret === value.length - 1) return value.length - 1
  if (value.startsWith(INPUT_SENTINEL)) return 0
  return trailing ? value.length - 1 : -1
}

export function inputText(value: string, sentinel: boolean, caret?: number | null): string {
  const index = sentinelIndex(value, sentinel, caret)
  return index < 0 ? value : value.slice(0, index) + value.slice(index + 1)
}

export type PasteSelection = { start: number; end: number }

export function inputSelection(value: string, sentinel: boolean, start: number, end: number): PasteSelection {
  const marker = sentinelIndex(value, sentinel, end)
  const logical = (offset: number) => Array.from(value.slice(0, offset)).length - Number(marker >= 0 && marker < offset)
  return { start: logical(start), end: logical(end) }
}

export function inputDelta(synced: string, text: string): string {
  const before = Array.from(synced)
  const after = Array.from(text)
  let prefix = 0
  while (prefix < before.length && prefix < after.length && before[prefix] === after[prefix]) prefix++
  return '\x7f'.repeat(before.length - prefix) + after.slice(prefix).join('')
}

export function syncInput(
  synced: string, text: string, connected: boolean, send: (data: string) => boolean,
): string | null {
  if (!connected) return null
  const delta = inputDelta(synced, text)
  return !delta || send(delta) ? text : null
}

export function canCommitComposition(
  startedAt: number | undefined, inputGen: number, active: boolean,
): boolean {
  return active && startedAt === inputGen
}

type InputKey = {
  key: string
  ctrlKey: boolean
  altKey: boolean
  metaKey: boolean
  shiftKey: boolean
}

const navigation = new Map([
  ['Escape', '\x1b'], ['Tab', '\t'],
  ['ArrowUp', '\x1b[A'], ['ArrowDown', '\x1b[B'],
  ['ArrowRight', '\x1b[C'], ['ArrowLeft', '\x1b[D'],
  ['Home', '\x1b[H'], ['End', '\x1b[F'],
])

export function navigationInput(key: InputKey): string | undefined {
  if (key.ctrlKey || key.altKey || key.metaKey || key.shiftKey) return
  return navigation.get(key.key)
}

export function encodePaste(text: string, bracketed: boolean): string {
  const normalized = text.replace(/\r?\n/g, '\r')
  if (!bracketed) return normalized
  const body = normalized.replace(/\x1b\[20[01]~/g, '')
  return body ? '\x1b[200~' + body + '\x1b[201~' : ''
}

export function pasteEdit(synced: string, { start, end }: PasteSelection, pasted: string, bracketed: boolean): string {
  const before = Array.from(synced)
  return '\x7f'.repeat(Math.max(0, before.length - start)) + encodePaste(pasted, bracketed) + before.slice(end).join('')
}

export function isBurstPaste(inserted: string): boolean {
  return /[\r\n]/.test(inserted) || Array.from(inserted).length >= 32
}

type InputEdit = PasteSelection & { inserted: string }

function changedInputRange(before: string[], after: string[]): InputEdit | undefined {
  let start = 0
  while (start < before.length && start < after.length && before[start] === after[start]) start++
  if (start === before.length && start === after.length) return
  let end = before.length
  let afterEnd = after.length
  while (end > start && afterEnd > start && before[end - 1] === after[afterEnd - 1]) {
    end--
    afterEnd--
  }
  return { start, end, inserted: after.slice(start, afterEnd).join('') }
}

export function inputEdit(
  synced: string, text: string, data: string | null, caret: number, selection?: PasteSelection,
): InputEdit | undefined {
  const before = Array.from(synced)
  const after = Array.from(text)
  const visibleData = data?.replace(/[\r\n]/g, '')

  function confirmed({ start, end }: PasteSelection): InputEdit | undefined {
    const afterEnd = after.length - (before.length - end)
    if (start < 0 || start > end || end > before.length || afterEnd < start || afterEnd !== caret) return
    if (before.slice(0, start).join('') !== after.slice(0, start).join('') ||
        before.slice(end).join('') !== after.slice(afterEnd).join('')) return
    const inserted = after.slice(start, afterEnd).join('')
    if (data && visibleData !== inserted) return
    return { start, end, inserted: data || inserted }
  }

  const selected = selection && confirmed(selection)
  if (selected) return selected
  if (data && visibleData !== undefined) {
    const located = confirmed({ start: caret - Array.from(visibleData).length, end: before.length - after.length + caret })
    if (located) return located
  }
  return changedInputRange(before, after)
}

export function pasteAfterInput(
  synced: string, text: string, data: string | null, caret: number,
  selection: PasteSelection | undefined, compositionPending: boolean, bracketed: boolean,
): string {
  // Without a pre-edit selection, the new DOM can contain both preedit and paste.
  if (!selection && compositionPending) return ''
  const before = Array.from(synced)
  const after = Array.from(text)
  if (selection) {
    const pasted = data || after.slice(selection.start, after.length - Math.max(0, before.length - selection.end)).join('')
    return pasteEdit(synced, selection, pasted, bracketed)
  }

  if (data) {
    // The post-edit caret resolves same-value replacements and repeated text.
    // A single-line input drops line breaks, while event.data may retain them.
    const visible = data.replace(/[\r\n]/g, '')
    const start = caret - Array.from(visible).length
    const suffix = after.slice(caret)
    const end = before.length - suffix.length
    if (start >= 0 && start <= end && visible === after.slice(start, caret).join('') &&
        synced.startsWith(after.slice(0, start).join('')) && synced.endsWith(suffix.join(''))) {
      return pasteEdit(synced, { start, end }, data, bracketed)
    }
  }

  const edit = changedInputRange(before, after)
  return edit ? pasteEdit(synced, edit, edit.inserted, bracketed) : ''
}

export function stickyControl(key: string): Uint8Array | undefined {
  if (!/^[\x40-\x5f\x61-\x7a]$/.test(key)) return
  return Uint8Array.of(key.toUpperCase().charCodeAt(0) & 0x1f)
}

export function clampFontSize(size: number): number {
  return Math.min(MAX_FONT_SIZE, Math.max(MIN_FONT_SIZE, Math.round(size)))
}

export function readStoredFontSize(value: string | null, fallback: number): number {
  const size = Number(value)
  return Number.isInteger(size) && size === clampFontSize(size) ? size : fallback
}

export function canStartPinch(distance: number): boolean {
  return distance >= 20
}

export function pinchFontSize(startSize: number, startDist: number, currentDist: number, pastDeadZone = false): number {
  if (!canStartPinch(startDist) || (!pastDeadZone && Math.abs(currentDist - startDist) < 8)) return startSize
  return clampFontSize(startSize * currentDist / startDist)
}

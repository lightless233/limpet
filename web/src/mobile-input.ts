export const INPUT_SENTINEL = '\u200b'
export const MIN_FONT_SIZE = 8
export const MAX_FONT_SIZE = 22

export function inputText(value: string, sentinel: boolean, caret?: number | null): string {
  if (!sentinel) return value
  if (value.endsWith(INPUT_SENTINEL) && caret === value.length - 1) return value.slice(0, -1)
  if (value.startsWith(INPUT_SENTINEL)) return value.slice(1)
  if (value.endsWith(INPUT_SENTINEL)) return value.slice(0, -1)
  return value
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

export function multilinePaste(text: string, bracketed: boolean): string | undefined {
  if (!/[\r\n]/.test(text)) return
  const payload = text.replace(/\r\n|\n/g, '\r')
  return bracketed ? '\x1b[200~' + payload + '\x1b[201~' : payload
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

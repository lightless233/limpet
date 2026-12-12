export const INPUT_SENTINEL = '\u200b'
export const MIN_FONT_SIZE = 8
export const MAX_FONT_SIZE = 22

// 聚焦时只放一个哨兵。插入点可能在它前面，用户自己的零宽字符必须保留。
export function inputText(value: string, caret: number): string {
  if (value.endsWith(INPUT_SENTINEL) && caret === value.length - 1) return value.slice(0, -1)
  if (value.startsWith(INPUT_SENTINEL)) return value.slice(1)
  return value.endsWith(INPUT_SENTINEL) ? value.slice(0, -1) : value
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

export function isBurstPaste(text: string): boolean {
  return /[\r\n]/.test(text) || Array.from(text).length >= 32
}

export function realtimeEdit(type: string, text: string, composing: boolean) {
  if (type === 'insertFromPaste') {
    // 仅收到 input 时，未结束的预编辑与粘贴内容已经混在一起。
    return { kind: 'paste', text: composing ? '' : text } as const
  }
  if (composing) return
  if (type === 'insertLineBreak' || type === 'insertParagraph' || text === '\n' || text === '\r') {
    return { kind: 'control', text: '\r' } as const
  }
  if (type === 'deleteContentBackward') return { kind: 'control', text: '\x7f' } as const
  return { kind: isBurstPaste(text) ? 'paste' : 'text', text } as const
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

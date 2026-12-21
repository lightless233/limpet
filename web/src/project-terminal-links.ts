import type { IBuffer, IBufferRange } from '@xterm/xterm'

export interface ProjectPathTarget {
  path: string
  line?: number
  column?: number
}

export type ProjectOscLink =
  | { kind: 'external'; href: string }
  | { kind: 'file'; target: ProjectPathTarget }

export function parseProjectOscURI(uri: string): ProjectOscLink | undefined {
  try {
    const url = new URL(uri)
    if (url.protocol === 'http:' || url.protocol === 'https:') return { kind: 'external', href: url.href }
    if (url.protocol !== 'file:' || (url.hostname && url.hostname !== 'localhost')) return
    const decoded = decodeURIComponent(url.pathname)
    if (!decoded.startsWith('/') || decoded.includes('\0')) return
    const suffix = /:(\d+)(?::(\d+))?$/.exec(decoded)
    const fragment = /^#L(\d+)(?:-L\d+)?$/.exec(url.hash)
    const line = fragment?.[1] ?? suffix?.[1]
    return {
      kind: 'file',
      target: {
        path: suffix ? decoded.slice(0, suffix.index) : decoded,
        line: line === undefined ? undefined : Number(line),
        column: suffix?.[2] === undefined ? undefined : Number(suffix[2]),
      },
    }
  } catch {
    return
  }
}

export function projectCellAtPoint(buffer: IBuffer, cols: number, rows: number, screen: DOMRect, x: number, y: number) {
  if (!screen.width || !screen.height || x < screen.left || x >= screen.right || y < screen.top || y >= screen.bottom) return
  return {
    x: Math.floor((x - screen.left) / screen.width * cols) + 1,
    y: Math.floor((y - screen.top) / screen.height * rows) + buffer.viewportY + 1,
  }
}

export function projectRangeContains(range: IBufferRange, { x, y }: IBufferRange['start']) {
  return y >= range.start.y && y <= range.end.y &&
    (y !== range.start.y || x >= range.start.x) && (y !== range.end.y || x <= range.end.x)
}

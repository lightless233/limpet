import type { IBuffer, IBufferRange } from '@xterm/xterm'

export interface ProjectPathTarget {
  path: string
  line?: number
  column?: number
}

export interface ProjectTerminalLink extends ProjectPathTarget {
  text: string
  range: IBufferRange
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

const tokenPattern = /(?:"[^"\n]+"|'[^'\n]+'|`[^`\n]+`)(?::\d+(?::\d+)?|#L\d+|\(\d+(?:,\d+)?\))?|[^\s<>"'|│]+/g
const positions = /(?::(\d+)(?::(\d+))?|\((\d+)(?:,(\d+))?\)|#L(\d+))$/
const commonFiles = /^(?:Makefile|GNUmakefile|Dockerfile|Containerfile|Gemfile|Rakefile|LICENSE|COPYING)$/i

function hasOuterBrackets(text: string) {
  if (!text.startsWith('[') || !text.endsWith(']')) return false
  let depth = 0
  for (let i = 0; i < text.length; i++) {
    if (text[i] === '[') depth++
    else if (text[i] === ']' && --depth === 0) return i === text.length - 1
  }
  return false
}

export function extractProjectPaths(line: string) {
  const paths: (ProjectPathTarget & { start: number; end: number })[] = []
  for (const match of line.matchAll(tokenPattern)) {
    const token = match[0]
    const opening = /^[({]+/.exec(token)?.[0].length ?? 0
    let start = match.index + opening
    let text = token.slice(opening).replace(/[.,;:!?}]+$/, '')
    while (text.endsWith(')') && !positions.test(text)) text = text.slice(0, -1)
    if (hasOuterBrackets(text)) {
      text = text.slice(1, -1)
      start++
    }
    if (text.startsWith('`') && text.endsWith('`')) {
      text = text.slice(1, -1)
      start++
    }
    const end = start + text.length
    const suffix = positions.exec(text)
    let path = suffix ? text.slice(0, suffix.index) : text
    if (/^["'`]/.test(path) && path.endsWith(path[0]!)) {
      if (path.startsWith('`')) start++
      path = path.slice(1, -1)
    }
    if (path.startsWith('file://')) path = path.slice('file://'.length)
    if (!path || path === '.' || path === '..' || /^(?:\w+:|\/\/)/.test(path) ||
      /^\d+(?:\.\d+)*$/.test(path)) continue
    if (!path.includes('/') && !/(?:^|[^.])\.[\p{L}\d][\p{L}\d_-]*$/u.test(path) && !commonFiles.test(path)) continue
    const number = suffix?.[1] ?? suffix?.[3] ?? suffix?.[5]
    const column = suffix?.[2] ?? suffix?.[4]
    paths.push({
      path, line: number === undefined ? undefined : Number(number),
      column: column === undefined ? undefined : Number(column),
      start, end,
    })
  }
  return paths
}

export function projectTerminalLinks(buffer: IBuffer, cols: number, y: number): ProjectTerminalLink[] {
  let first = y - 1
  let last = first
  if (!buffer.getLine(first)) return []
  // Expand a soft-wrapped line in both directions, with a finite window like WebLinksAddon.
  while (first > 0 && y - first < Math.ceil(4096 / cols) && buffer.getLine(first)?.isWrapped) first--
  while (last - first < Math.ceil(4096 / cols) && buffer.getLine(last + 1)?.isWrapped) last++
  const cell = buffer.getNullCell()
  const positions: { x: number; y: number; width: number }[] = []
  let text = ''
  for (let row = first; row <= last; row++) {
    const line = buffer.getLine(row)
    if (!line) break
    for (let col = 0; col < Math.min(cols, line.length); col++) {
      const current = line.getCell(col, cell)
      if (!current) break
      const width = current.getWidth()
      if (width === 0) continue
      const chars = current.getChars()
      if (!chars && col === cols - 1 && buffer.getLine(row + 1)?.isWrapped &&
          buffer.getLine(row + 1)?.getCell(0, cell)?.getWidth() === 2) continue
      const value = chars || ' '
      const point = { x: col + 1, y: row + 1, width }
      text += value
      for (let n = 0; n < value.length; n++) positions.push(point)
    }
  }
  return extractProjectPaths(text).flatMap(({ start, end, ...target }) => {
    const left = positions[start]
    const right = positions[end - 1]
    if (!left || !right || left.y > y || right.y < y) return []
    const range = { start: { x: left.x, y: left.y }, end: { x: right.x + right.width - 1, y: right.y } }
    return [{ ...target, text: text.slice(start, end), range }]
  })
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

export function projectPathAtPoint(buffer: IBuffer, cols: number, rows: number, screen: DOMRect, x: number, y: number) {
  const cell = projectCellAtPoint(buffer, cols, rows, screen, x, y)
  if (cell) return projectTerminalLinks(buffer, cols, cell.y).find(({ range }) => projectRangeContains(range, cell))
}

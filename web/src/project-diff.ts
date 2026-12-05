type DiffKind = 'context' | 'add' | 'delete' | 'meta'

export interface DiffLine {
  kind: DiffKind
  text: string
  oldLine?: number
  newLine?: number
}

export function parseUnifiedDiff(text: string): DiffLine[] {
  const result: DiffLine[] = []
  let oldLine = 0
  let newLine = 0
  let inHunk = false
  for (const line of text.replace(/\n$/, '').split('\n')) {
    const hunk = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(line)
    if (hunk) {
      oldLine = Number(hunk[1])
      newLine = Number(hunk[2])
      inHunk = true
      result.push({ text: line, kind: 'meta' })
    } else if (inHunk && line.startsWith('+')) {
      result.push({ text: line.slice(1), kind: 'add', newLine: newLine++ })
    } else if (inHunk && line.startsWith('-')) {
      result.push({ text: line.slice(1), kind: 'delete', oldLine: oldLine++ })
    } else if (inHunk && line.startsWith(' ')) {
      result.push({ text: line.slice(1), kind: 'context', oldLine: oldLine++, newLine: newLine++ })
    } else if (inHunk && line.startsWith('\\ ') || /^(rename |copy |similarity |new file |deleted file |old mode |new mode )/.test(line)) {
      result.push({ text: line, kind: 'meta' })
    } else if (line.startsWith('diff --git ')) {
      inHunk = false
    }
  }
  return result
}

export function alignSplitDiff(lines: DiffLine[]) {
  const rows: { left?: DiffLine; right?: DiffLine; meta?: DiffLine }[] = []
  let i = 0
  while (i < lines.length) {
    const line = lines[i]!
    if (line.kind === 'meta') {
      rows.push({ meta: line })
      i++
    } else if (line.kind === 'context') {
      rows.push({ left: line, right: line })
      i++
    } else {
      const left: DiffLine[] = []
      const right: DiffLine[] = []
      while (i < lines.length) {
        const change = lines[i]!
        if (change.kind === 'delete') left.push(change)
        else if (change.kind === 'add') right.push(change)
        else break
        i++
      }
      for (let row = 0; row < Math.max(left.length, right.length); row++) {
        rows.push({ left: left[row], right: right[row] })
      }
    }
  }
  return rows
}

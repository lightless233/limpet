export type MobileFitBaseline = { width: number; fontSize: number }

export function needsMobileFit(
  baseline: MobileFitBaseline | undefined, current: MobileFitBaseline, availableRows: number, rows: number,
) {
  return !baseline || Math.abs(current.width - baseline.width) > 1 ||
    current.fontSize !== baseline.fontSize || availableRows > rows
}

type ActiveBuffer = {
  baseY: number
  cursorY: number
  type: 'normal' | 'alternate'
  getLine(index: number): { translateToString(trimRight: boolean): string } | undefined
}

export function activeContentScrollTop(
  buffer: ActiveBuffer, rows: number, cellHeight: number, visibleHeight: number, maxScrollTop: number,
) {
  let row = rows - 1
  // 全屏应用的底边可能是空白状态栏，仍需露出整个 alternate screen。
  if (buffer.type === 'normal') {
    while (row > buffer.cursorY && !buffer.getLine(buffer.baseY + row)?.translateToString(true).trim()) row--
  }
  return Math.max(0, Math.min(maxScrollTop, Math.ceil((row + 1) * cellHeight - visibleHeight)))
}

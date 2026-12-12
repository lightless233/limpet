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
  keepCursor = false,
) {
  let row = rows - 1
  // 全屏应用的底边可能是空白状态栏，仍需露出整个 alternate screen。
  if (buffer.type === 'normal') {
    while (row > buffer.cursorY && !buffer.getLine(buffer.baseY + row)?.translateToString(true).trim()) row--
  }
  // 输入区下面可能还有状态行。优先显示内容末尾，空间不足时保住光标所在行。
  const limit = keepCursor ? Math.min(maxScrollTop, Math.floor(buffer.cursorY * cellHeight)) : maxScrollTop
  return Math.max(0, Math.min(limit, Math.ceil((row + 1) * cellHeight - visibleHeight)))
}

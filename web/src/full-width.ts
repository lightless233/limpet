export type LaunchMode = 'auto' | 'locked' | 'adaptive' | 'adaptiveImmediate'
export type WidthPreference = 'true' | 'false' | null

export const FULL_WIDTH_KEY = 'limpet.full-width'
const NARROW_THRESHOLD = 80

export function wantsFullWidth(preference: WidthPreference, fitCols: number) {
  return preference === 'true' || (preference === null && fitCols < NARROW_THRESHOLD)
}

export function widthLaunch(
  mode: LaunchMode, capable: boolean, preference: WidthPreference,
  fitCols: number, remoteCols?: number, legacyRestore = false,
) {
  if (mode === 'adaptive' || mode === 'adaptiveImmediate' || remoteCols === undefined) return 'adaptive'
  if (mode === 'locked') return legacyRestore || remoteCols > fitCols ? 'locked' : 'fallback'
  if (!wantsFullWidth(preference, fitCols)) return 'adaptive'
  if (capable) return 'request'
  return remoteCols > fitCols ? 'legacyLock' : 'adaptive'
}

export function reconcileWidth(
  mountedLocked: boolean, serverLocked: boolean, snapshot: WidthPreference,
  preference: WidthPreference, fitCols: number,
): LaunchMode | undefined {
  const wants = wantsFullWidth(preference, fitCols)
  if (preference !== snapshot && wants !== mountedLocked) {
    return wants ? 'auto' : 'adaptive'
  }
  if (serverLocked !== mountedLocked) return serverLocked && wants ? 'locked' : 'adaptive'
}

export function terminalViewport(
  netWidth: number, netHeight: number, cellWidth: number, cellHeight: number,
) {
  if (cellWidth <= 0 || cellHeight <= 0) return undefined
  return {
    cols: Math.min(500, Math.max(2, Math.floor(netWidth / cellWidth))),
    rows: Math.min(200, Math.max(2, Math.floor(netHeight / cellHeight))),
  }
}

export function canExpandWidth(
  borderWidth: number, baseline: number, fitCols: number, terminalCols: number,
) {
  return borderWidth > baseline + 1 && fitCols >= terminalCols
}

export function legacyWidthIsWidest(fitCols: number, remoteCols: number) {
  return fitCols >= NARROW_THRESHOLD && remoteCols <= fitCols
}

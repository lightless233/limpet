export const MIN_PROJECT_WIDTH = 320
export const DEFAULT_PROJECT_WIDTH = 440
export const PROJECT_PANEL_KEY = 'limpet.project-panel'

export function clampProjectWidth(width: number, viewport: number) {
  return Math.min(Math.max(MIN_PROJECT_WIDTH, width), Math.max(MIN_PROJECT_WIDTH, Math.min(720, viewport * 0.55)))
}

export function projectPanelWidths(viewport: number, sidebar: number, right: number, minimumSidebar: number) {
  const terminal = 320
  const preferred = clampProjectWidth(right, viewport)
  const panel = Math.max(MIN_PROJECT_WIDTH, Math.min(preferred, viewport - terminal - sidebar))
  return { sidebar: Math.max(minimumSidebar, Math.min(sidebar, viewport - terminal - panel)), panel }
}

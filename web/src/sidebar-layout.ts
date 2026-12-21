export const DEFAULT_WIDTH = 288
export const MIN_EXPANDED_WIDTH = 220
export const MAX_EXPANDED_WIDTH = 480
export const RAIL_WIDTH = 56
export const SNAP_COLLAPSE_THRESHOLD = 130
export const SNAP_EXPAND_THRESHOLD = 154
export const SIDEBAR_LAYOUT_KEY = 'limpet.sidebar-layout'

export interface SidebarLayout {
  width: number
  collapsed: boolean
}

export function clampSidebarWidth(width: number) {
  return Math.min(MAX_EXPANDED_WIDTH, Math.max(MIN_EXPANDED_WIDTH, width))
}

export function previewSidebarDrag(current: SidebarLayout, rawWidth: number): SidebarLayout {
  const threshold = current.collapsed ? SNAP_EXPAND_THRESHOLD : SNAP_COLLAPSE_THRESHOLD
  return rawWidth < threshold
    ? { width: current.width, collapsed: true }
    : { width: clampSidebarWidth(rawWidth), collapsed: false }
}

export function commitSidebarDrag(committed: SidebarLayout, preview: SidebarLayout): SidebarLayout {
  return preview.collapsed ? { width: committed.width, collapsed: true } : preview
}

export function parseSidebarLayout(value: string | null): SidebarLayout {
  try {
    const layout: { width?: unknown; collapsed?: unknown } | null = JSON.parse(value ?? 'null')
    if (layout && typeof layout.width === 'number' && Number.isFinite(layout.width) &&
        typeof layout.collapsed === 'boolean') {
      return { width: clampSidebarWidth(layout.width), collapsed: layout.collapsed }
    }
  } catch { /* Use the default when the stored value is invalid JSON. */ }
  return { width: DEFAULT_WIDTH, collapsed: false }
}

export function serializeSidebarLayout({ width, collapsed }: SidebarLayout) {
  return JSON.stringify({ width, collapsed })
}

const graphemes = new Intl.Segmenter()

export function sessionMonogram(name: string) {
  const trimmed = name.trim()
  const label = trimmed.replace(/^(?:\s|\p{P}(?!\uFE0F?\u20E3))+/u, '')
  const [first] = graphemes.segment(label || trimmed)
  if (!first) return '?'
  if (!label || /[\uFF00-\uFFEF\u20E3]/u.test(first.segment) ||
      !/^[\p{Script=Latin}0-9]\p{Mark}*$/u.test(first.segment)) return first.segment

  const words = label.split(/[-_/.\s]+/).filter(Boolean)
  if (words[1]) {
    const [initial] = graphemes.segment(words[1])
    return first.segment.toUpperCase() + initial!.segment.toUpperCase()
  }
  const [, second] = graphemes.segment(words[0]!)
  return first.segment.toUpperCase() + (second?.segment.toLowerCase() ?? '')
}

const statusPriority = ['error', 'blocked', 'working', 'done'] as const
type VisibleStatus = typeof statusPriority[number]

export function aggregateSidebarStatus(statuses: (VisibleStatus | undefined)[]) {
  return statusPriority.find((status) => statuses.includes(status))
}

export type HarnessIconId =
  | 'antigravity' | 'claude' | 'codex' | 'omp' | 'pi' | 'gemini' | 'opencode'
  | 'cursor' | 'copilot' | 'amp' | 'kimi' | 'kiro' | 'goose' | 'grok'
  | 'dsh-tui' | 'crush' | 'qoder' | 'ollama' | 'agent' | 'shell' | 'program'

const HARNESS_ALIASES: Record<string, HarnessIconId> = {
  agy: 'antigravity', antigravity: 'antigravity',
  claude: 'claude', 'claude-code': 'claude',
  codex: 'codex',
  omp: 'omp', 'oh-my-pi': 'omp',
  pi: 'pi',
  gemini: 'gemini',
  opencode: 'opencode',
  cursor: 'cursor', 'cursor-agent': 'cursor', agent: 'cursor',
  copilot: 'copilot', 'github-copilot': 'copilot',
  amp: 'amp',
  kimi: 'kimi', 'kimi-code': 'kimi', kimicodecli: 'kimi',
  kiro: 'kiro', 'kiro-cli': 'kiro',
  goose: 'goose',
  grok: 'grok', 'grok-build': 'grok',
  'dsh-tui': 'dsh-tui',
  crush: 'crush',
  qoder: 'qoder', qodercli: 'qoder',
  ollama: 'ollama',
}

const SHELL_COMMANDS = new Set([
  'shell', 'zsh', 'bash', 'fish', 'sh', 'dash', 'ash', 'nu', 'pwsh', 'powershell',
  'cmd', 'elvish', 'xonsh', 'tcsh', 'csh', 'ksh', 'ion',
])

function normalizeCommandName(raw?: string) {
  const trimmed = raw?.trim()
  if (!trimmed) return ''
  const base = trimmed.split(/[\\/]/).pop()!.replace(/^-+/, '').toLowerCase()
  return base.replace(/\.(?:exe|m?js|cjs|ts|py|rb)$/, '')
}

export function harnessIcon(command?: string, app?: string): HarnessIconId {
  const cmd = normalizeCommandName(command)
  if (cmd && HARNESS_ALIASES[cmd]) return HARNESS_ALIASES[cmd]
  const appKey = normalizeCommandName(app)
  if (appKey && HARNESS_ALIASES[appKey]) return HARNESS_ALIASES[appKey]
  if (appKey) return 'agent'
  if (cmd && SHELL_COMMANDS.has(cmd)) return 'shell'
  return 'program'
}

const swatches = ['#0d9488', '#2563eb', '#8b5bb5', '#b77931', '#507b56', '#bc5979']

export function workspaceColor(key: string) {
  if (key === '/tmp') return '#dc2626'
  let hash = 0
  for (const char of key) hash = (Math.imul(hash, 31) + char.charCodeAt(0)) >>> 0
  return swatches[hash % swatches.length]!
}

export function toggleWorkspaces(keys: string[], collapsed: ReadonlySet<string>) {
  const collapse = keys.some(key => !collapsed.has(key))
  const next = new Set(collapsed)
  for (const key of keys) {
    if (collapse) next.add(key)
    else next.delete(key)
  }
  return { collapse, next }
}

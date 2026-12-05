export type ProjectRequest = (url: string, init?: RequestInit) => Promise<Response | undefined>
export type ProjectScope = 'all' | 'staged' | 'unstaged' | 'untracked'

export interface ProjectInfo {
  sessionId: string
  projectKey: string
  isGit: boolean
  rootName: string
  rootDisplay: string
  cwdDisplay: string
  initialDir: string
  branch: string
  head: string
  detached: boolean
  emptyRepo: boolean
}

export interface ProjectEntry {
  name: string
  path: string
  kind: 'dir' | 'file'
  size: number
  mtime: string
  isSymlink: boolean
  outsideRoot: boolean
  dangling: boolean
}

export interface ProjectDirectory {
  path: string
  parent: string
  entries: ProjectEntry[]
}

export interface ProjectFile {
  kind: 'text' | 'image' | 'binary' | 'too_large'
  path: string
  name: string
  size: number
  mtime: string
  mime: string
  language: string
  isMarkdown: boolean
  lineCount: number
  content: string
  limitBytes?: number
  rawUrl: string
}

export interface ProjectChange {
  path: string
  oldPath: string
  additions: number
  deletions: number
  binary: boolean
}

export interface ProjectWorkingChange extends ProjectChange {
  staged: string
  unstaged: string
  untracked: boolean
  conflicted: boolean
  scopes: ProjectScope[]
}

export interface ProjectCommitChange extends ProjectChange {
  status: string
}

export interface ProjectCommit {
  hash: string
  shortHash: string
  subject: string
  author: string
  committedAt: string
}

export interface ProjectCommitDetails extends ProjectCommit {
  body: string
  files: ProjectCommitChange[]
  totalCount: number
  truncated: boolean
}

export interface ProjectChanges {
  changes: ProjectWorkingChange[]
  totalCount: number
  truncated: boolean
}

export interface ProjectDiff {
  path: string
  oldPath: string
  scope: ProjectScope | ''
  commit: string
  binary: boolean
  conflicted: boolean
  tooLarge: boolean
  limitBytes: number
  emptyNetDiff: boolean
  language: string
  fileExists: boolean
  diff: string
}

export type ProjectResolution = { projectKey: string } & (
  { exists: false } | { exists: true; kind: 'file' | 'dir'; path: string }
)

export interface ProjectLocation {
  sessionId: string
  projectKey: string
  kind: 'file' | 'dir'
  path: string
  line?: number
}

export class ProjectChanged extends Error {
  constructor() {
    super('项目目录已切换')
  }
}

export class ProjectAPIError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

export function projectURL(id: string, endpoint: string, params: Record<string, string> = {}) {
  const query = new URLSearchParams(params).toString()
  return '/api/term/' + encodeURIComponent(id) + '/' + endpoint + (query ? '?' + query : '')
}

export async function requestProject<T>(request: ProjectRequest, endpoint: string, signal?: AbortSignal): Promise<T | undefined> {
  const response = await request(endpoint, { signal })
  if (!response || signal?.aborted) return
  if (!response.ok) {
    const details: { code?: string; error?: string } | undefined = await response.json().catch(() => undefined)
    if (response.status === 409 && details?.code === 'project_changed') throw new ProjectChanged()
    throw new ProjectAPIError(response.status, details?.error ?? 'HTTP ' + response.status)
  }
  return await response.json() as T
}

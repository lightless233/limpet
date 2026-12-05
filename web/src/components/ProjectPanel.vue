<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, useTemplateRef, watch } from 'vue'
import DOMPurify from 'dompurify'
import { marked } from 'marked'
import AppIcon from './AppIcon.vue'
import { alignSplitDiff, parseUnifiedDiff } from '../project-diff'
import { highlightCode, highlightFileLines } from '../project-highlight'
import { markdownSlug, projectMarkdownLink } from '../project-markdown'
import {
  ProjectChanged, projectURL, requestProject,
  type ProjectChanges, type ProjectCommit, type ProjectCommitChange, type ProjectCommitDetails,
  type ProjectDiff, type ProjectDirectory, type ProjectFile, type ProjectInfo,
  type ProjectLocation, type ProjectRequest, type ProjectScope, type ProjectWorkingChange,
} from '../project-api'

const props = defineProps<{
  sessionId: string
  request: ProjectRequest
  authExpired: boolean
  location?: ProjectLocation
}>()
const emit = defineEmits<{ close: [] }>()
const project = shallowRef<ProjectInfo>()
const changes = shallowRef<ProjectChanges>()
const commits = shallowRef<ProjectCommit[]>([])
const expanded = shallowRef<ProjectCommitDetails>()
const directory = shallowRef<ProjectDirectory>()
const file = shallowRef<ProjectFile>()
const diff = shallowRef<ProjectDiff>()
const selected = shallowRef<{ change: ProjectWorkingChange | ProjectCommitChange; hash?: string }>()
const tab = ref<'changes' | 'files'>('changes')
const showHidden = ref(false)
const pending = ref(false)
const error = ref('')
const message = ref('')
const markdownPreview = ref(true)
const fragment = ref('')
const line = ref<number>()
const wrap = ref(false)
const scope = ref<ProjectScope>('all')
const mode = ref<'unified' | 'split'>('unified')
const body = useTemplateRef<HTMLElement>('body')
const shell = useTemplateRef<HTMLElement>('shell')
const markdown = useTemplateRef<HTMLElement>('markdown')
const canSplit = ref(false)
let requestController: AbortController | undefined

watch(shell, (element, _, onCleanup) => {
  if (!element) return
  const observer = new ResizeObserver(([entry]) => { canSplit.value = entry!.contentRect.width >= 560 })
  observer.observe(element)
  onCleanup(() => observer.disconnect())
})
watch(canSplit, value => { if (!value) mode.value = 'unified' })

const fileLines = computed(() => file.value?.kind === 'text' && !(file.value.isMarkdown && markdownPreview.value)
  ? highlightFileLines(file.value.content, file.value.language) : [])
const markdownHTML = computed(() => file.value?.isMarkdown && markdownPreview.value
  ? DOMPurify.sanitize(marked.parse(file.value.content, { async: false }), {
      USE_PROFILES: { html: true },
      FORBID_TAGS: ['style', 'form', 'input', 'button'],
      FORBID_ATTR: ['style', 'srcset', 'target'],
    })
  : '')
const diffLines = computed(() => {
  const patch = diff.value
  return parseUnifiedDiff(patch?.diff ?? '').map(row => ({
    ...row, html: row.kind === 'meta' ? '' : highlightCode(row.text, patch?.language),
  }))
})
const splitRows = computed(() => alignSplitDiff(diffLines.value))
const canOpenDiffFile = computed(() => {
  const change = selected.value?.change
  if (change && 'conflicted' in change && change.conflicted) {
    return change.staged !== 'D' || change.unstaged !== 'D'
  }
  return diff.value?.fileExists === true
})
const breadcrumbs = computed(() => (directory.value?.path ?? '').split('/').filter(Boolean).map((name, index, parts) => ({
  name, path: parts.slice(0, index + 1).join('/'),
})))
const scopes = computed<ProjectScope[]>(() => {
  const current = selected.value?.change
  if (!current || !('scopes' in current)) return []
  return current.scopes.length > 1 ? ['all', ...current.scopes] : current.scopes
})
const scopeNames: Record<ProjectScope, string> = { all: '全部', staged: '已暂存', unstaged: '未暂存', untracked: '未跟踪' }

function get<T>(endpoint: string, signal: AbortSignal, params: Record<string, string> = {}, key?: string) {
  return requestProject<T>(props.request, projectURL(props.sessionId, endpoint, key ? { ...params, root: key } : params), signal)
}

async function run(task: (signal: AbortSignal) => Promise<void>) {
  requestController?.abort()
  const control = requestController = new AbortController()
  pending.value = true
  error.value = ''
  message.value = ''
  try {
    await task(control.signal)
  } catch (failure) {
    if (control.signal.aborted) return
    if (failure instanceof ProjectChanged) {
      await load()
      if (project.value && !props.authExpired) message.value = failure.message
    } else {
      error.value = failure instanceof Error ? failure.message : String(failure)
    }
  } finally {
    if (requestController === control) pending.value = false
  }
}

async function readDirectory(path: string, key: string, signal: AbortSignal) {
  const next = await get<ProjectDirectory>('files', signal, { path, hidden: showHidden.value ? '1' : '0' }, key)
  if (!next || signal.aborted) return
  directory.value = next
  file.value = undefined
  tab.value = 'files'
  if (body.value) body.value.scrollTop = 0
}

async function readFile(path: string, key: string, signal: AbortSignal, targetLine?: number, targetFragment = '') {
  const next = await get<ProjectFile>('file', signal, { path }, key)
  if (next && !signal.aborted) showFile(next, targetLine, targetFragment)
}

function readLocation(target: ProjectLocation, signal: AbortSignal) {
  return target.kind === 'dir'
    ? readDirectory(target.path, target.projectKey, signal)
    : readFile(target.path, target.projectKey, signal, target.line)
}

function showFile(next: ProjectFile, targetLine?: number, targetFragment = '') {
  file.value = next
  tab.value = 'files'
  fragment.value = targetFragment
  line.value = targetLine
  markdownPreview.value = !targetLine
  if (body.value) body.value.scrollTop = 0
  void nextTick(() => {
    if (file.value !== next || !targetLine) return
    body.value?.querySelector('[data-line="' + targetLine + '"]')?.scrollIntoView({ block: 'center' })
  })
}

async function load(target?: ProjectLocation) {
  project.value = undefined
  changes.value = undefined
  commits.value = []
  expanded.value = undefined
  directory.value = undefined
  file.value = undefined
  selected.value = undefined
  diff.value = undefined
  await run(async signal => {
    const next = await get<ProjectInfo>('project', signal)
    if (!next || signal.aborted) return
    project.value = next
    tab.value = next.isGit ? 'changes' : 'files'
    const key = next.projectKey
    if (target?.sessionId === props.sessionId && target.projectKey === key) {
      await readLocation(target, signal)
      return
    }
    if (next.isGit) {
      const [status, recent] = await Promise.all([
        get<ProjectChanges>('git/status', signal, {}, key),
        get<{ commits: ProjectCommit[] }>('git/commits', signal, {}, key),
      ])
      if (signal.aborted) return
      changes.value = status
      commits.value = recent?.commits ?? []
    } else {
      await readDirectory(next.initialDir, key, signal)
    }
    if (target && !signal.aborted) message.value = '项目目录已切换'
  })
}

watch(() => [props.sessionId, props.location] as const, ([sessionId, target]) => {
  const loaded = project.value
  if (target && loaded?.sessionId === sessionId && target.sessionId === sessionId && loaded.projectKey === target.projectKey) {
    void run(signal => readLocation(target, signal))
  } else {
    void load(target)
  }
}, { immediate: true })
watch(() => props.authExpired, value => {
  if (value) {
    requestController?.abort()
    pending.value = false
  }
})
onBeforeUnmount(() => requestController?.abort())

function openDirectory(path: string) {
  const key = project.value?.projectKey
  if (key) void run(signal => readDirectory(path, key, signal))
}

function openFile(path: string, targetFragment = '') {
  const key = project.value?.projectKey
  if (key) void run(signal => readFile(path, key, signal, undefined, targetFragment))
}

function chooseTab(next: 'changes' | 'files') {
  if (tab.value === next) return
  tab.value = next
  const info = project.value
  if (!info) return
  if (next === 'files') {
    if (!directory.value && !file.value) openDirectory(info.initialDir)
  } else if (info.isGit && !changes.value) {
    void run(async signal => {
      const [status, recent] = await Promise.all([
        get<ProjectChanges>('git/status', signal, {}, info.projectKey),
        get<{ commits: ProjectCommit[] }>('git/commits', signal, {}, info.projectKey),
      ])
      if (signal.aborted) return
      changes.value = status
      commits.value = recent?.commits ?? []
    })
  }
}

function leaveFile() {
  if (directory.value) file.value = undefined
  else openDirectory(project.value?.initialDir ?? '')
}

function expandCommit(commit: ProjectCommit) {
  const key = project.value?.projectKey
  if (!key) return
  if (expanded.value?.hash === commit.hash) {
    expanded.value = undefined
    return
  }
  void run(async signal => {
    const detail = await get<ProjectCommitDetails>('git/commit/' + commit.hash, signal, {}, key)
    if (!signal.aborted) expanded.value = detail
  })
}

function openDiff(change: ProjectWorkingChange | ProjectCommitChange, hash?: string) {
  selected.value = { change, hash }
  mode.value = 'unified'
  scope.value = 'scopes' in change && change.scopes.length === 1 ? change.scopes[0]! : 'all'
  readDiff()
}

function readDiff() {
  const current = selected.value
  const key = project.value?.projectKey
  if (!current || !key) return
  diff.value = undefined
  const { change, hash } = current
  void run(async signal => {
    if ('conflicted' in change && change.conflicted) return
    const params: Record<string, string> = { path: change.path }
    if (hash) params.commit = hash
    else params.scope = scope.value
    // A porcelain rename belongs to its own scope. Git resolves the net pair for "all".
    const status = 'scopes' in change
      ? (scope.value === 'staged' ? change.staged : scope.value === 'unstaged' ? change.unstaged : '')
      : change.status
    if (change.oldPath && (status === 'R' || status === 'C')) {
      params.oldPath = change.oldPath
    }
    const next = await get<ProjectDiff>('git/diff', signal, params, key)
    if (!signal.aborted) diff.value = next
  })
}

function closeDiff() {
  requestController?.abort()
  selected.value = undefined
  diff.value = undefined
}

function toggleHidden(event: Event) {
  showHidden.value = (event.target as HTMLInputElement).checked
  openDirectory(directory.value?.path ?? project.value?.initialDir ?? '')
}

function checkRaw(path: string, download: boolean) {
  const key = project.value?.projectKey
  if (!key) return
  void run(async signal => {
    const next = await get<ProjectInfo>('project', signal)
    if (!next || signal.aborted) return
    if (next.projectKey !== key) throw new ProjectChanged()
    if (!download) {
      error.value = '图片加载失败'
      return
    }
    const link = document.createElement('a')
    link.href = projectURL(props.sessionId, 'file/raw', { root: key, path, download: '1' })
    link.download = path.split('/').at(-1) ?? path
    link.target = '_blank'
    link.rel = 'noopener'
    link.click()
  })
}

function onMarkdownLink(event: MouseEvent) {
  const link = event.target instanceof Element ? event.target.closest('a') : null
  if (!link || !file.value) return
  event.preventDefault()
  const target = projectMarkdownLink(file.value.path, link.getAttribute('href') ?? '')
  switch (target.kind) {
    case 'anchor':
      scrollMarkdown(target.fragment)
      break
    case 'project':
      openFile(target.path, target.fragment)
      break
    case 'external':
      window.open(target.href, '_blank', 'noopener,noreferrer')
      break
    case 'invalid':
      message.value = '无法打开该链接'
  }
}

function scrollMarkdown(anchor: string) {
  if (!anchor) {
    if (body.value) body.value.scrollTop = 0
    return
  }
  const target = [...(markdown.value?.querySelectorAll<HTMLElement>('h1,h2,h3,h4,h5,h6,[id]') ?? [])]
    .find(element => element.id === anchor || markdownSlug(element.textContent ?? '') === anchor)
  target?.scrollIntoView({ block: 'start', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' })
}

watch([markdownHTML, fragment], () => { if (fragment.value) scrollMarkdown(fragment.value) }, { flush: 'post' })

async function copyFile() {
  if (!file.value) return
  try {
    await navigator.clipboard.writeText(file.value.content)
    message.value = '已复制全文'
  } catch {
    error.value = '复制失败'
  }
}

function formatSize(size: number) {
  if (size < 1024) return size + ' B'
  if (size < 1024 * 1024) return (size / 1024).toFixed(1) + ' KiB'
  return (size / (1024 * 1024)).toFixed(1) + ' MiB'
}

const labels: Record<string, string> = { A: '新增', D: '删除', R: '重命名', C: '复制', M: '修改', T: '类型变更' }

function relativeCommitDate(date: string) {
  const delta = new Date(date).getTime() - Date.now()
  if (!Number.isFinite(delta)) return ''
  const hours = delta / 3_600_000
  const format = new Intl.RelativeTimeFormat('zh-CN', { numeric: 'auto' })
  return Math.abs(hours) < 24 ? format.format(Math.round(hours), 'hour') : format.format(Math.round(hours / 24), 'day')
}
</script>

<template>
  <div ref="shell" class="project-panel" :data-wrap="wrap || undefined">
    <div class="project-titlebar">
      <div class="project-title" :title="project?.rootDisplay">{{ project?.rootName ?? '项目文件' }}</div>
      <span v-if="project?.isGit && (project.branch || project.head)" class="project-branch" :title="project.branch || project.head">
        <AppIcon name="branch" :size="13" /><span>{{ project.branch || project.head }}</span>
      </span>
      <button type="button" class="icon-btn" aria-label="刷新项目" title="刷新项目" :disabled="pending || authExpired" @click="load()">
        <AppIcon name="refresh" />
      </button>
      <button type="button" class="icon-btn" aria-label="关闭项目面板" title="关闭项目面板" @click="emit('close')">
        <AppIcon name="close" />
      </button>
    </div>
    <div class="project-tabs segmented" role="group" aria-label="项目视图">
      <button type="button" :aria-pressed="tab === 'changes'" @click="chooseTab('changes')">变更</button>
      <button type="button" :aria-pressed="tab === 'files'" @click="chooseTab('files')">文件</button>
    </div>
    <output v-if="message" class="project-message" role="status">{{ message }}</output>
    <p v-if="error" class="project-error" role="alert">{{ error }}</p>

    <div v-if="authExpired" class="project-note" role="status">登录已失效，请刷新页面</div>
    <div v-else ref="body" class="project-panel-body" :aria-busy="pending">
      <p v-if="pending && !project" class="project-note">正在加载项目…</p>
      <template v-else-if="project && tab === 'changes'">
        <p v-if="!project.isGit" class="project-note">当前目录不是 Git 仓库</p>
        <template v-else-if="selected">
          <div class="project-toolbar">
            <button type="button" class="icon-btn" aria-label="返回变更列表" @click="closeDiff()"><AppIcon name="back" /></button>
            <strong class="project-ellipsis" :title="selected.change.path">{{ selected.change.path }}</strong>
          </div>
          <div v-if="scopes.length > 1" class="project-tabs segmented" role="group" aria-label="Diff 范围">
            <button v-for="item in scopes" :key="item" type="button" :aria-pressed="scope === item"
              @click="scope = item; readDiff()">{{ scopeNames[item] }}</button>
          </div>
          <div class="project-diff-tools">
            <div v-if="canSplit && diff?.diff" class="segmented" role="group" aria-label="Diff 布局">
              <button type="button" :aria-pressed="mode === 'unified'" @click="mode = 'unified'">Unified</button>
              <button type="button" :aria-pressed="mode === 'split'" @click="mode = 'split'">Split</button>
            </div>
            <button v-if="diff?.diff" type="button" class="control" :aria-pressed="wrap" @click="wrap = !wrap">软换行</button>
            <button v-if="canOpenDiffFile" type="button" class="control" @click="openFile(selected.change.path)">查看完整文件</button>
            <button v-if="canOpenDiffFile && diff && (diff.binary || diff.tooLarge)" type="button" class="control"
              @click="checkRaw(selected.change.path, true)">下载</button>
          </div>
          <p v-if="('conflicted' in selected.change && selected.change.conflicted) || diff?.conflicted" class="project-note">文件存在合并冲突</p>
          <p v-else-if="diff?.tooLarge" class="project-note">Diff 超过 {{ formatSize(diff.limitBytes) }}，无法预览</p>
          <p v-else-if="diff?.binary" class="project-note">二进制文件无法显示文本 Diff</p>
          <p v-else-if="diff?.emptyNetDiff" class="project-note">净差异为空，可切换已暂存或未暂存查看</p>
          <p v-else-if="pending && !diff" class="project-note">正在加载 Diff…</p>
          <div v-else-if="mode === 'split'" class="project-split">
            <template v-for="(row, index) in splitRows" :key="index">
              <div v-if="row.meta" class="project-diff-meta">{{ row.meta.text }}</div>
              <div v-else class="project-split-row">
                <div class="project-diff-line" :data-kind="row.left?.kind">
                  <span>{{ row.left?.oldLine }}</span>
                  <code v-html="row.left?.html ?? ''" />
                </div>
                <div class="project-diff-line" :data-kind="row.right?.kind">
                  <span>{{ row.right?.newLine }}</span>
                  <code v-html="row.right?.html ?? ''" />
                </div>
              </div>
            </template>
          </div>
          <div v-else class="project-unified">
            <template v-for="(row, index) in diffLines" :key="index">
              <div v-if="row.kind === 'meta'" class="project-diff-meta">{{ row.text }}</div>
              <div v-else class="project-diff-line" :data-kind="row.kind">
                <span>{{ row.oldLine }}</span><span>{{ row.newLine }}</span>
                <code v-html="row.html" />
              </div>
            </template>
          </div>
        </template>
        <template v-else>
          <div class="project-section-heading">未提交变更 <span v-if="changes">{{ changes.totalCount }}</span></div>
          <p v-if="pending && !changes" class="project-note">正在加载变更…</p>
          <p v-else-if="changes?.changes.length === 0" class="project-note">工作区无未提交改动</p>
          <ul class="project-rows">
            <li v-for="item in changes?.changes" :key="item.path">
              <button type="button" class="project-row" @click="openDiff(item)">
                <AppIcon name="file" />
                <span class="project-ellipsis" :title="item.oldPath ? item.oldPath + ' → ' + item.path : item.path">{{ item.path }}</span>
                <span class="project-row-status">{{ item.conflicted ? '冲突' : item.untracked && item.staged === '?' ? '未跟踪' : [labels[item.staged], labels[item.unstaged]].filter(Boolean).filter((label, i, list) => list.indexOf(label) === i).join('／') }}</span>
                <span v-if="item.staged !== ' ' && item.staged !== '?' && !item.conflicted" class="project-pill">已暂存</span>
                <span v-if="item.unstaged !== ' ' && item.unstaged !== '?' && !item.conflicted" class="project-pill">未暂存</span>
                <span v-if="item.additions" class="project-plus">+{{ item.additions }}</span>
                <span v-if="item.deletions" class="project-minus">-{{ item.deletions }}</span>
              </button>
            </li>
          </ul>
          <p v-if="changes?.truncated" class="project-note">已显示前 {{ changes.changes.length }} 项</p>
          <div class="project-section-heading">最近提交</div>
          <p v-if="!pending && commits.length === 0" class="project-note">暂无提交</p>
          <ul class="project-rows">
            <li v-for="commit in commits" :key="commit.hash">
              <button type="button" class="project-row" :aria-expanded="expanded?.hash === commit.hash" @click="expandCommit(commit)">
                <AppIcon :name="expanded?.hash === commit.hash ? 'down' : 'right'" />
                <code class="project-hash">{{ commit.shortHash }}</code>
                <span class="project-ellipsis" :title="commit.subject">{{ commit.subject }}</span>
                <time :datetime="commit.committedAt" :title="commit.committedAt">{{ relativeCommitDate(commit.committedAt) }}</time>
              </button>
              <div v-if="expanded?.hash === commit.hash" class="project-commit-files">
                <p v-if="expanded.body" class="project-commit-body">{{ expanded.body }}</p>
                <p v-if="expanded.files.length === 0" class="project-note">此提交没有文件变更</p>
                <ul class="project-rows">
                  <li v-for="item in expanded.files" :key="item.path">
                    <button type="button" class="project-row" @click="openDiff(item, commit.hash)">
                      <AppIcon name="file" />
                      <span class="project-ellipsis" :title="item.path">{{ item.path }}</span>
                      <span class="project-row-status">{{ labels[item.status] ?? item.status }}</span>
                      <span v-if="item.additions" class="project-plus">+{{ item.additions }}</span>
                      <span v-if="item.deletions" class="project-minus">-{{ item.deletions }}</span>
                    </button>
                  </li>
                </ul>
                <p v-if="expanded.truncated" class="project-note">已显示 {{ expanded.files.length }} / {{ expanded.totalCount }} 项</p>
              </div>
            </li>
          </ul>
        </template>
      </template>

      <template v-else-if="project && tab === 'files'">
        <template v-if="file">
          <div class="project-toolbar">
            <button type="button" class="icon-btn" aria-label="返回文件列表" @click="leaveFile"><AppIcon name="back" /></button>
            <strong class="project-ellipsis" :title="file.path">{{ file.path }}</strong>
          </div>
          <div class="project-file-tools">
            <div v-if="file.isMarkdown" class="segmented" role="group" aria-label="Markdown 查看方式">
              <button type="button" :aria-pressed="markdownPreview" @click="markdownPreview = true">预览</button>
              <button type="button" :aria-pressed="!markdownPreview" @click="markdownPreview = false">源码</button>
            </div>
            <template v-if="file.kind === 'text'">
              <button v-if="!file.isMarkdown || !markdownPreview" type="button" class="control" :aria-pressed="wrap" @click="wrap = !wrap">软换行</button>
              <button type="button" class="icon-btn" aria-label="复制全文" title="复制全文" @click="copyFile"><AppIcon name="copy" /></button>
            </template>
            <span v-if="file.kind !== 'text'" class="project-file-size">{{ formatSize(file.size) }}</span>
            <button type="button" class="control" @click="checkRaw(file.path, true)">下载</button>
          </div>
          <template v-if="file.kind === 'text'">
            <article v-if="file.isMarkdown && markdownPreview" ref="markdown" class="project-markdown" v-html="markdownHTML"
              @click="onMarkdownLink" @auxclick.middle="onMarkdownLink" />
            <div v-else class="project-code">
              <div v-for="(html, index) in fileLines" :key="index" class="project-diff-line" :data-line="index + 1"
                :data-highlight-line="line === index + 1 || undefined">
                <span aria-hidden="true">{{ index + 1 }}</span><code v-html="html" />
              </div>
            </div>
          </template>
          <figure v-else-if="file.kind === 'image'" class="project-image">
            <img :key="file.rawUrl" :src="file.rawUrl" :alt="file.name" @error="checkRaw(file.path, false)" />
          </figure>
          <p v-else class="project-note">
            {{ file.kind === 'binary' ? '二进制文件无法预览' : '文件超过 ' + formatSize(file.limitBytes ?? 1048576) + ' 预览上限' }}
            <span>{{ file.mime }}</span>
          </p>
        </template>
        <template v-else>
          <div class="project-toolbar">
            <nav class="project-breadcrumbs" aria-label="目录路径">
              <button type="button" :aria-current="!directory?.path ? 'location' : undefined" @click="openDirectory('')">{{ project.rootName }}</button>
              <template v-for="(crumb, index) in breadcrumbs" :key="crumb.path">
                <span aria-hidden="true">/</span>
                <button type="button" :aria-current="index === breadcrumbs.length - 1 ? 'location' : undefined"
                  :title="crumb.name" @click="openDirectory(crumb.path)">{{ crumb.name }}</button>
              </template>
            </nav>
            <label class="project-hidden"><input type="checkbox" :checked="showHidden" @change="toggleHidden" />显示隐藏</label>
          </div>
          <p v-if="pending && !directory" class="project-note">正在加载目录…</p>
          <p v-else-if="directory?.entries.length === 0" class="project-note">目录为空</p>
          <ul class="project-rows">
            <li v-for="entry in directory?.entries" :key="entry.path">
              <button type="button" class="project-row" :disabled="entry.outsideRoot || entry.dangling"
                @click="entry.kind === 'dir' ? openDirectory(entry.path) : openFile(entry.path)">
                <AppIcon :name="entry.kind === 'dir' ? 'folder' : 'file'" />
                <span class="project-ellipsis" :title="entry.name">{{ entry.name }}</span>
                <span v-if="entry.outsideRoot" class="project-row-status">项目外</span>
                <span v-else-if="entry.dangling" class="project-row-status">链接失效</span>
                <span v-else-if="entry.kind === 'file'" class="project-file-size">{{ formatSize(entry.size) }}</span>
              </button>
            </li>
          </ul>
        </template>
      </template>
    </div>
  </div>
</template>

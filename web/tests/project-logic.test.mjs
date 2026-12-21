import test from 'node:test'
import assert from 'node:assert/strict'
import { parseUnifiedDiff, alignSplitDiff } from '../src/project-diff.ts'
import { parseProjectOscURI, projectCellAtPoint, projectRangeContains } from '../src/project-terminal-links.ts'
import { projectPanelWidths } from '../src/project-panel-layout.ts'
import { projectMarkdownLink } from '../src/project-markdown.ts'

test('unified diff keeps hunk numbers and no-newline markers; split diff aligns replacement rows', () => {
  const lines = parseUnifiedDiff([
    'diff --git a/file b/file', 'similarity index 89%', 'rename from old', 'rename to new',
    '@@ -4,3 +4,2 @@', ' shared', '-old A', '-old B', '+new', '\\ No newline at end of file', '',
  ].join('\n'))
  assert.deepEqual(lines.slice(4), [
    { kind: 'context', text: 'shared', oldLine: 4, newLine: 4 },
    { kind: 'delete', text: 'old A', oldLine: 5 }, { kind: 'delete', text: 'old B', oldLine: 6 },
    { kind: 'add', text: 'new', newLine: 5 }, { kind: 'meta', text: '\\ No newline at end of file' },
  ])
  const split = alignSplitDiff(lines)
  assert.equal(split[5].left.text, 'old A')
  assert.equal(split[5].right.text, 'new')
  assert.equal(split[6].left.text, 'old B')
  assert.equal(split[6].right, undefined)
  assert.deepEqual(parseUnifiedDiff('@@ -0,0 +1 @@\n+first\n').at(-1), { kind: 'add', text: 'first', newLine: 1 })
  assert.deepEqual(parseUnifiedDiff('@@ -1 +0,0 @@\n-last\n').at(-1), { kind: 'delete', text: 'last', oldLine: 1 })
})

test('terminal points include the viewport offset and exclude the screen edges beyond the grid', () => {
  const screen = { left: 10, top: 20, right: 110, bottom: 80, width: 100, height: 60 }
  const cell = (x, y) => projectCellAtPoint({ viewportY: 7 }, 10, 3, screen, x, y)
  assert.deepEqual(cell(10, 20), { x: 1, y: 8 })
  assert.deepEqual(cell(109, 79), { x: 10, y: 10 })
  for (const [x, y] of [[9, 20], [110, 20], [10, 19], [10, 80]]) assert.equal(cell(x, y), undefined)
})

test('multi-row OSC 8 ranges include both endpoints and all intermediate cells', () => {
  const range = { start: { x: 6, y: 8 }, end: { x: 3, y: 10 } }
  const contains = (x, y) => projectRangeContains(range, { x, y })
  assert.equal(contains(5, 8), false)
  assert.equal(contains(6, 8), true)
  assert.equal(contains(1, 9), true)
  assert.equal(contains(10, 9), true)
  assert.equal(contains(3, 10), true)
  assert.equal(contains(4, 10), false)
  assert.equal(contains(6, 7), false)
  assert.equal(contains(3, 11), false)
})

test('OSC 8 local file URIs decode paths and carry an optional line and column', () => {
  for (const [uri, path, line, column] of [
    ['file:///repo/%E4%B8%AD%E6%96%87%20file.go', '/repo/中文 file.go'],
    ['file://localhost/repo/plan.md#L10', '/repo/plan.md', 10],
    ['file:///repo/plan.md#L10-L20', '/repo/plan.md', 10],
    ['file:///repo/demo.go:42', '/repo/demo.go', 42],
    ['file:///repo/demo.go:42:5', '/repo/demo.go', 42, 5],
  ]) {
    assert.deepEqual(parseProjectOscURI(uri), { kind: 'file', target: { path, line, column } }, uri)
  }
})

test('OSC 8 URI whitelist allows only web URLs and well-formed local file URIs', () => {
  for (const href of ['https://example.test/ref', 'http://example.test/ref']) {
    assert.deepEqual(parseProjectOscURI(href), { kind: 'external', href })
  }
  for (const uri of [
    'file://evil.com/repo/demo.go', 'file:///repo/bad%ZZ.go', 'file:///repo/bad%E4.go', 'file:///repo/%00.go',
    'javascript:window.__xss=1', 'data:text/plain,hi', 'vbscript:msgbox(1)', 'blob:https://example.test/id',
    'mailto:dev@example.test', 'ftp://example.test/ref', '/repo/demo.go',
  ]) assert.equal(parseProjectOscURI(uri), undefined, uri)
})

test('three-column layout yields within the desktop breakpoint while retaining usable panes', () => {
  assert.deepEqual(projectPanelWidths(1024, 480, 440, 220), { sidebar: 384, panel: 320 })
  assert.deepEqual(projectPanelWidths(1440, 288, 600, 220), { sidebar: 288, panel: 600 })
})

test('Markdown links resolve from the file directory and reject escape beyond the project root', () => {
  assert.deepEqual(projectMarkdownLink('docs/deep/current.md', '../使用.md#步驟'), {
    kind: 'project', path: 'docs/使用.md', fragment: '步驟',
  })
  assert.deepEqual(projectMarkdownLink('docs/deep/current.md', '#步驟'), { kind: 'anchor', fragment: '步驟' })
  assert.deepEqual(projectMarkdownLink('docs/current.md', '../../secret'), { kind: 'invalid' })
  assert.deepEqual(projectMarkdownLink('docs/current.md', '%2e%2e/%2e%2e/secret'), { kind: 'invalid' })
})

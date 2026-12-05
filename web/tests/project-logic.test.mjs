import test from 'node:test'
import assert from 'node:assert/strict'
import { parseUnifiedDiff, alignSplitDiff } from '../src/project-diff.ts'
import { extractProjectPaths, parseProjectOscURI, projectTerminalLinks } from '../src/project-terminal-links.ts'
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

test('project paths recognize common file references while leaving URLs and host:port alone', () => {
  const hits = extractProjectPaths('http://x/a.ts:1 虚 b/src/a.ts:12:3 ("space name.md":5) ./foo.go(9,2) README.md#L2 localhost:3000')
  assert.deepEqual(hits.map(({ path, line, column }) => [path, line, column]), [
    ['b/src/a.ts', 12, 3], ['space name.md', 5, undefined], ['./foo.go', 9, 2], ['README.md', 2, undefined],
  ])
})

test('terminal path wrappers keep line positions and preserve brackets in filenames', () => {
  const cases = [
    ['`server/handlers.go:42`', 'server/handlers.go', 42, 'server/handlers.go:42'],
    ['`server/handlers.go`:42', 'server/handlers.go', 42, 'server/handlers.go`:42'],
    ['[server/handlers.go:42]', 'server/handlers.go', 42, 'server/handlers.go:42'],
    ['src/[id].vue:10', 'src/[id].vue', 10, 'src/[id].vue:10'],
    ['[src/[id].vue:10]', 'src/[id].vue', 10, 'src/[id].vue:10'],
    ['[dir]/file[name]', '[dir]/file[name]', undefined, '[dir]/file[name]'],
    ['`sub/space name.go`:15', 'sub/space name.go', 15, 'sub/space name.go`:15'],
  ]
  for (const [token, path, line, range] of cases) {
    const source = '中文 ' + token
    const hits = extractProjectPaths(source)
    assert.equal(hits.length, 1, token)
    const [hit] = hits
    assert.deepEqual([hit.path, hit.line, source.slice(hit.start, hit.end)], [path, line, range], token)
  }
})

test('soft-wrapped project paths map logical text back to wide cells including a surrogate pair', () => {
  const lines = [
    { chars: ['中', '', ' ', 's', 'r', 'c', '/', '😀', ''], widths: [2, 0, 1, 1, 1, 1, 1, 2, 0] },
    { chars: ['文', '', '.', 't', 's', ':', '4'], widths: [2, 0, 1, 1, 1, 1, 1] },
  ]
  const buffer = {
    getNullCell: () => ({}),
    getLine(row) {
      const line = lines[row]
      if (!line) return
      return {
        length: line.chars.length,
        isWrapped: row > 0,
        getCell(col) {
          return { getWidth: () => line.widths[col], getChars: () => line.chars[col] }
        },
      }
    },
  }
  const expected = [{
    path: 'src/😀文.ts', line: 4, column: undefined, text: 'src/😀文.ts:4',
    range: { start: { x: 4, y: 1 }, end: { x: 7, y: 2 } },
  }]
  assert.deepEqual(projectTerminalLinks(buffer, 9, 1), expected)
  assert.deepEqual(projectTerminalLinks(buffer, 9, 2), expected)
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

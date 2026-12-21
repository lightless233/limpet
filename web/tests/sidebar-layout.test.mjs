import assert from 'node:assert/strict'
import { test } from 'node:test'
import { visibleStatus } from '../src/attention.ts'
import {
  harnessIcon, workspaceColor, toggleWorkspaces, aggregateSidebarStatus, clampSidebarWidth, commitSidebarDrag, parseSidebarLayout,
  previewSidebarDrag, serializeSidebarLayout, sessionMonogram,
} from '../src/sidebar-layout.ts'

const layout = (width, collapsed = false) => ({ width, collapsed })

test('sidebar clamps expanded widths to 220–480px', () => {
  assert.deepEqual([56, 220, 340, 480, 640].map(clampSidebarWidth), [220, 220, 340, 480, 480])
})

test('drag preview resists, collapses and re-expands with hysteresis across frames', () => {
  const committed = layout(340)
  let preview = committed
  for (const [rawWidth, expected] of [
    [219, layout(220)], [130, layout(220)], [129, layout(220, true)],
    [145, layout(220, true)], [153, layout(220, true)], [154, layout(220)],
    [145, layout(220)], [420, layout(420)], [550, layout(480)],
  ]) {
    preview = previewSidebarDrag(preview, rawWidth)
    assert.deepEqual(preview, expected, `target width ${rawWidth}px`)
  }
  assert.deepEqual(commitSidebarDrag(committed, preview), layout(480))
  assert.deepEqual(commitSidebarDrag(committed, previewSidebarDrag(preview, 129)), layout(340, true))
  assert.deepEqual(committed, layout(340))
})

test('stored sidebar preferences round-trip, clamp and recover from invalid values', () => {
  assert.equal(serializeSidebarLayout(layout(420, true)), '{"width":420,"collapsed":true}')
  assert.deepEqual(parseSidebarLayout(serializeSidebarLayout(layout(420, true))), layout(420, true))
  assert.deepEqual(parseSidebarLayout('{"width":56,"collapsed":true}'), layout(220, true))
  assert.deepEqual(parseSidebarLayout('{"width":900,"collapsed":false}'), layout(480))
  for (const value of [null, '{', 'null', '[]', '{}', '{"width":"340","collapsed":false}',
    '{"width":1e999,"collapsed":true}', '{"width":340,"collapsed":"false"}']) {
    assert.deepEqual(parseSidebarLayout(value), layout(288), String(value))
  }
})

test('session monograms keep display characters and distinguish words and numeric suffixes', () => {
  for (const [name, expected] of [
    ['部署监控', '部'], ['…かな', 'か'], ['한글', '한'], ['ＡＢ', 'Ａ'], ['🚀deploy', '🚀'],
    ['👩‍💻deploy', '👩‍💻'], ['1️⃣deploy', '1️⃣'], ['#️⃣deploy', '#️⃣'],
    [' codex-2 ', 'C2'], ['zsh-1', 'Z1'], ['limpet-dev', 'LD'],
    ['--codex/fix', 'CF'], ['limpet', 'Li'], ['café', 'Ca'], ['é', 'É'], ['a', 'A'], ['?!', '?'],
    ['!!', '!'], ['\t ', '?'],
  ]) {
    assert.equal(sessionMonogram(name), expected, name)
  }
})

test('workspace attention uses visible row states and ignores read completions', () => {
  const rowStatus = (state, showDone = false) => visibleStatus({ state, updatedAt: 1 }, showDone)
  const read = rowStatus('done')
  const done = rowStatus('done', true)
  assert.equal(aggregateSidebarStatus([read, rowStatus('idle')]), undefined)
  assert.equal(aggregateSidebarStatus([read, done]), 'done')
  assert.equal(aggregateSidebarStatus([done, rowStatus('working')]), 'working')
  assert.equal(aggregateSidebarStatus([rowStatus('working'), rowStatus('blocked'), done]), 'blocked')
  assert.equal(aggregateSidebarStatus([rowStatus('blocked'), rowStatus('error'), done]), 'error')
})

test('harness aliases, status.app fallback, and shell commands map to Herdr icons', () => {
  for (const [icon, commands] of Object.entries({
    antigravity: ['Agy', 'Antigravity', '/usr/local/bin/agy'],
    codex: ['CODEX', 'codex.js'],
    claude: ['Claude', 'claude-code'],
    omp: ['OMP', 'oh-my-pi'],
    pi: ['pi', 'pi.mjs'],
    gemini: ['gemini'],
    opencode: ['opencode'],
    cursor: ['cursor', 'cursor-agent', 'agent'],
    copilot: ['copilot', 'github-copilot'],
    amp: ['amp'],
    kimi: ['kimi', 'kimi-code', 'kimicodecli'],
    kiro: ['kiro', 'kiro-cli'],
    goose: ['goose'],
    grok: ['grok', 'grok-build'],
    'dsh-tui': ['dsh-tui'],
    crush: ['crush'],
    qoder: ['qoder', 'qodercli'],
    ollama: ['ollama'],
    shell: ['shell', 'zsh', '-zsh', 'bash', 'sh', 'fish', 'dash', 'ash', 'nu', 'pwsh.exe'],
    program: [undefined, '', 'something'],
  })) for (const cmd of commands) assert.equal(harnessIcon(cmd), icon, String(cmd))
  assert.equal(harnessIcon('2.1.288', 'claude'), 'claude')
  assert.equal(harnessIcon('zsh', 'omp'), 'omp')
  assert.equal(harnessIcon('2.1.288', 'custom-agent'), 'agent')
  assert.equal(harnessIcon('agy', 'custom-agent'), 'antigravity')
})

test('workspace colors use stable keys and reserve red for temporary sessions', () => {
  assert.equal(workspaceColor('/tmp'), '#dc2626')
  const colors = ['/a', '/b', '/c'].map(workspaceColor)
  assert.deepEqual(['/c', '/b', '/a'].map(workspaceColor).reverse(), colors)
  assert.ok(new Set(colors).size > 1 && !colors.includes('#dc2626'))
})

test('bulk collapse toggles only visible workspaces, including the home key', () => {
  const keys = ['', '/tmp', '/project']
  const mixed = new Set(['', '/unloaded'])
  const closed = toggleWorkspaces(keys, mixed)
  assert.equal(closed.collapse, true)
  assert.deepEqual(closed.next, new Set([...keys, '/unloaded']))
  const open = toggleWorkspaces(keys, closed.next)
  assert.equal(open.collapse, false)
  assert.deepEqual(open.next, new Set(['/unloaded']))
})

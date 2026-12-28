// 前端自动重连的浏览器验收（spec 005 验收 4、5、6 与终态分流），运行约 2 分钟。
//
// 前置：本机有可用的 Playwright + Chromium（依次尝试 import 'playwright'、环境变量
// PLAYWRIGHT_MODULE、~/.npm/_npx 里与已缓存 Chromium 版本匹配的一份）；仓库里已有 web/dist。
// 脚本以 SERVER_BIN 指向的二进制启动临时 server（cwd 为仓库根），
// 浏览器经一个可干预的 TCP 中继（PORT+2）访问它，用中继模拟网络闪断、无声失联、登录失效。
// 要求 PORT（默认 4040）与 PORT+2 空闲。
//
//   S1 接入与输入：徽标「已连接」，按键到达 Shell
//   S2 server 重启：停 → 「重连中」→ 起 → 自动接回；重连不重放输入
//   S3 网络闪断：现有连接被切断 → 自动接回
//   S4 登录失效：核对请求被重定向 → 「登录已失效」+「刷新页面」
//   S5 无声失联：server → 浏览器方向停滞（没有任何帧到达）→ 60 秒内自行判定并接回
//   S6 Shell 内 exit → 「会话已结束」，不再重连
//   S7 列表里关闭会话 → 「会话已结束」
//   S8 非 keep 终态和 keep 信号恢复
//   S9 移动视口（375）：接入、终端直接输入、快捷键、全屏草稿、显式发送和重连保稿
//   S10 列表：表单提示与单会话关闭中状态
//   S11 屏幕常亮：终端工具切换、刷新持久化、standalone 默认值
// 设置环境变量 SHOTS=<目录> 时保存截图（接入后的桌面与移动视口各一张）。
import { execFileSync, spawn } from 'node:child_process'
import { existsSync, readFileSync, readdirSync, rmSync, mkdirSync, mkdtempSync, writeFileSync, symlinkSync, lstatSync } from 'node:fs'
import { createServer, connect } from 'node:net'
import { basename, dirname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import assert from 'node:assert/strict'

const PORT = Number(process.env.PORT || 4040)
const BASE = `http://127.0.0.1:${PORT}`
const ORIGIN = `http://127.0.0.1:${PORT + 2}` // 经中继访问
const SERVER_BIN = process.env.SERVER_BIN
if (!SERVER_BIN) throw new Error('请用 SERVER_BIN 指定本轮构建的测试二进制')
const runToken = `${Date.now().toString(36)}-${process.pid}`
const testName = (label) => `${label}-${runToken}`
const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const { homedir } = await import('node:os')
const SHOTS = process.env.SHOTS // 截图目录（可选）
const shot = (pg, name) => (SHOTS ? pg.screenshot({ path: join(SHOTS, name) }) : Promise.resolve())
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
let total = 0
let failed = 0
const has = (n, ok, d) => {
  console.log(`  [${ok ? '通过' : '失败'}] ${n}${ok ? '' : ' —— ' + (d ?? '')}`)
  total++
  if (!ok) failed++
}

async function loadPlaywright() {
  try {
    return await import('playwright')
  } catch {}
  if (process.env.PLAYWRIGHT_MODULE) return import(pathToFileURL(process.env.PLAYWRIGHT_MODULE).href)
  const npx = join(homedir(), '.npm', '_npx')
  const cache = join(homedir(), '.cache', 'ms-playwright')
  const cached = existsSync(cache) ? readdirSync(cache) : []
  for (const d of readdirSync(npx)) {
    const core = join(npx, d, 'node_modules', 'playwright-core')
    const entry = join(npx, d, 'node_modules', 'playwright', 'index.mjs')
    try {
      const revs = JSON.parse(readFileSync(join(core, 'browsers.json'), 'utf8')).browsers
        .filter((b) => b.name.startsWith('chromium'))
        .map((b) => b.revision)
      if (!existsSync(entry) || !revs.some((r) => cached.some((c) => c.endsWith(`-${r}`)))) continue
      return await import(pathToFileURL(entry).href)
    } catch {}
  }
  throw new Error('找不到可用的 Playwright（需要与已缓存 Chromium 匹配的版本）')
}

const LIMPET_HOME = join(homedir(), '.limpet-dev', 'e2e-' + runToken)
const ids = []
let control, root, coreId, env
let homeCreated = false

function invoke(...args) {
  return JSON.parse(execFileSync('hc', ['--json', ...args], {
    env, encoding: 'utf8', timeout: 10000, stdio: ['ignore', 'pipe', 'inherit'],
  }))
}

function verifyCore() {
  const socket = env.LIMPET_HERDR_SOCKET
  assert.ok(coreId && socket.startsWith(root + '/') && lstatSync(socket).isSocket())
  assert.equal(invoke('server', 'status').core.id, coreId, '隔离实例身份变化')
}

function hc(...args) {
  verifyCore()
  return invoke(...args)
}

function remember(id) {
  assert.match(id, /^t[0-9a-z]+$/)
  assert.notEqual(id, control)
  ids.push(id)
  return id
}

function runTerminal(...args) {
  return remember(hc('run', '--bg', ...args).address)
}

function startCore() {
  root = mkdtempSync('/tmp/lt-')
  const session = 'lt' + process.pid
  const socket = join(root, 'herdr-core', session + '.sock')
  assert.ok(Buffer.byteLength(socket) <= 107 && socket !== '/run/user/' + process.getuid() + '/herdr-core/default.sock')
  const cleanEnv = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('HC_')))
  env = { ...cleanEnv, XDG_CACHE_HOME: join(root, 'cache'), HC_SESSION: session, XDG_RUNTIME_DIR: root, XDG_CONFIG_HOME: join(root, 'config'),
    XDG_DATA_HOME: join(root, 'data'), XDG_STATE_HOME: join(root, 'state'), ZDOTDIR: root,
    LIMPET_HERDR_SOCKET: socket, LIMPET_HOME, LIMPET_ANTIGRAVITY_DIR: join(LIMPET_HOME, 'antigravity') }
  mkdirSync(dirname(LIMPET_HOME), { recursive: true })
  mkdirSync(LIMPET_HOME, { mode: 0o700 })
  homeCreated = true
  writeFileSync(join(root, '.zshrc'), '')
  const started = invoke('server', 'start')
  const state = JSON.parse(readFileSync(join(env.XDG_STATE_HOME, 'herdr-core', session, 'core.json'), 'utf8'))
  coreId = state.id
  assert.equal(started.core.id, coreId)
  verifyCore()
  console.log('隔离实例', coreId, socket, LIMPET_HOME)
}

function seedCore() {
  const templates = join(env.XDG_CONFIG_HOME, 'herdr-core', 'templates')
  mkdirSync(templates, { recursive: true })
  writeFileSync(join(templates, 'e2e-shell.md'), '---\ndescription: E2E shell\ncommand: /bin/sh\n---\n')
  control = hc('run', '--bg', '--name', 'control', '/bin/cat').address
  assert.match(control, /^t[0-9a-z]+$/)
}

async function until(check, message, timeout = 10000) {
  const deadline = Date.now() + timeout
  do {
    const value = await check()
    if (value) return value
    await sleep(80)
  } while (Date.now() < deadline)
  throw new Error(message)
}

// ---- server 生命周期 ----
let server = null
async function portFree(port) {
  return new Promise((r) => {
    const s = connect(port, '127.0.0.1')
    s.once('connect', () => { s.destroy(); r(false) })
    s.once('error', () => r(true))
  })
}
async function startServer() {
  verifyCore()
  const child = server = spawn(SERVER_BIN, {
    cwd: repoRoot,
    env: { ...env, LIMPET_ADDR: `127.0.0.1:${PORT}` },
    stdio: ['ignore', 'inherit', 'inherit'],
  })
  let spawnError
  child.once('error', (error) => { spawnError = error })
  let lastError
  const t0 = Date.now()
  while (Date.now() - t0 < 10000) {
    if (spawnError) throw spawnError
    if (child.exitCode !== null || child.signalCode !== null) {
      throw new Error(`server 启动时退出（exit=${child.exitCode}，signal=${child.signalCode}）`)
    }
    try {
      const response = await fetch(`${BASE}/api/term`)
      if (response.ok) return
      lastError = new Error(`检测 server 就绪返回 HTTP ${response.status}`)
    } catch (error) {
      lastError = error
    }
    await sleep(100)
  }
  throw new Error('server 未在 10s 内就绪', { cause: lastError })
}
async function stopServer() {
  const s = server
  server = null
  if (!s?.pid || s.exitCode !== null || s.signalCode !== null) return
  s.kill('SIGTERM')
  await new Promise((r) => s.once('exit', r))
}

// ---- 可干预的 TCP 中继。模式只作用于「当前已建立的连接」，新连接一律正常转发
//      （页面的重连就是新连接）----
//   cut      切断现有连接（网络闪断）
//   stall    现有 WebSocket 连接上 server → 浏览器方向的字节全部丢弃（无声失联）
//   authdown 对终端核对及全局鉴权探测直接回 302（Access 登录态失效）
let mode = 'normal'
let wsOpens = 0 // 经中继建立的终端 WebSocket 连接数
const authRedirects = new Set()
const conns = new Set()
const relay = createServer((client) => {
  const upstream = connect(PORT, '127.0.0.1')
  const c = { client, upstream, stalled: false }
  conns.add(c)
  let head = Buffer.alloc(0)
  let peeked = false
  client.on('data', (d) => {
    if (!peeked) {
      head = Buffer.concat([head, d])
      if (!head.includes('\r\n\r\n')) return
      peeked = true
      const first = head.toString('latin1')
      const authPath = mode === 'authdown' && /^GET (\/api\/(?:term|settings))(?:\?|\s)/.exec(first)?.[1]
      if (authPath) {
        authRedirects.add(authPath)
        const body = 'redirect'
        client.end(
          `HTTP/1.1 302 Found\r\nLocation: https://login.example.invalid/authorize\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n${body}`,
        )
        return
      }
      c.ws = /^GET \/api\/ws\//.test(first)
      if (/^GET \/api\/ws\/term\//.test(first)) {
        c.stream = 'terminal'
        wsOpens++
      } else if (/^GET \/api\/ws\/events\s/.test(first)) {
        c.stream = 'events'
      }
      if (mode === 'authdown' && !c.ws) {
        // 中继只检查每条 TCP 连接的第一个请求，模拟 Access 时避免复用 HTTP 连接。
        const headers = first.replace(/\r\nConnection:[^\r\n]*/i, '')
        head = Buffer.from(headers.replace('\r\n\r\n', '\r\nConnection: close\r\n\r\n'), 'latin1')
      }
      upstream.write(head)
      return
    }
    upstream.write(d)
  })
  upstream.on('data', (d) => {
    if (!c.stalled) client.write(d)
  })
  const drop = () => {
    conns.delete(c)
    client.destroy()
    upstream.destroy()
  }
  client.on('close', drop)
  upstream.on('close', drop)
  client.on('error', drop)
  upstream.on('error', drop)
})
const relayCut = (stream) => {
  for (const c of conns) {
    // The relay inspects the first request per connection. Reset HTTP
    // keep-alives so the next auth probe is visible to authdown.
    if (stream && c.ws && c.stream !== stream) continue
    c.client.destroy()
    c.upstream.destroy()
  }
}
const relayStall = () => {
  for (const c of conns) if (c.ws) c.stalled = true
}

// ---- 浏览器侧小工具 ----
let page
const badgeSel = 'main[data-terminal-active=true] header [data-status]'
const badgeText = async () => (await page.locator(badgeSel).first().textContent())?.trim()
async function waitBadge(text, timeout = 15000) {
  await page.locator(badgeSel, { hasText: text }).first().waitFor({ state: 'visible', timeout })
  return badgeText()
}
async function createSession(name) {
  verifyCore()
  const r = await fetch(`${BASE}/api/term`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: testName(name) }),
  })
  if (!r.ok) throw new Error(`创建测试会话失败 HTTP ${r.status}`)
  const { id } = await r.json()
  return remember(id)
}
async function openInPage(name) {
  await page.goto(`${ORIGIN}/`)
  await page.locator('li button').filter({ hasText: testName(name) }).first().click()
  await waitBadge('已连接')
}
async function typeLine(text) {
  await page.keyboard.type(text)
  await page.keyboard.press('Enter')
}
// 改用独立标记文件探针（tee -a 追加整行），按整行精确计数。
const markFile = join(LIMPET_HOME, `marks-${runToken}.txt`)
const shq = (s) => `'${String(s).replaceAll("'", `'\\''`)}'`
const markLine = (marker) => `echo ${marker} | tee -a ${shq(markFile)}`
async function markCount(marker, want, timeout = 8000) {
  const t0 = Date.now()
  for (;;) {
    let n = 0
    try {
      n = readFileSync(markFile, 'utf8').split('\n').filter((l) => l === marker).length
    } catch {}
    if (n >= want || Date.now() - t0 > timeout) return n
    await sleep(150)
  }
}
const uploadURL = `${ORIGIN}/api/uploads`
const png = {
  name: 'screenshot.png', mimeType: 'image/png',
  buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64'),
}
const gif = {
  name: 'other.gif', mimeType: 'image/gif',
  buffer: Buffer.from('R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==', 'base64'),
}
const uploaded = []
async function recordUpload(route) {
  const request = route.request()
  const response = await route.fetch()
  if (response.ok()) {
    const { path } = await response.json()
    if (dirname(path) !== join(LIMPET_HOME, 'uploads') || !basename(path).startsWith('limpet-')) {
      throw new Error('上传文件不在测试目录中')
    }
    uploaded.push(path)
    if (request.method() !== 'POST' || !readFileSync(path).equals(request.postDataBuffer())) {
      throw new Error('图片请求体与落盘文件不一致')
    }
  }
  await route.fulfill({ response })
}
async function pasteImage(target) {
  return target.evaluate((el, bytes) => {
    const data = new DataTransfer()
    data.setData('text/plain', '伴随文字')
    data.items.add(new File([new Uint8Array(bytes)], 'image.png', { type: 'image/png' }))
    return !el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }))
  }, [...png.buffer])
}
async function seeBadge(text, within = 6000) {
  const t0 = Date.now()
  while (Date.now() - t0 < within) {
    if ((await badgeText()) === text) return true
    await sleep(100)
  }
  return false
}
const listHas = async (id) => ((await (await fetch(`${BASE}/api/term`)).json()).some((s) => s.id === id))

if (!(await portFree(PORT))) { console.error(`端口 ${PORT} 被占用：先停掉正在运行的 server`); process.exit(2) }
if (!(await portFree(PORT + 2))) { console.error(`端口 ${PORT + 2} 被占用`); process.exit(2) }
if (!existsSync(join(repoRoot, 'web', 'dist', 'index.html'))) { console.error('仓库里没有 web/dist：先在 web/ 下执行 pnpm build'); process.exit(2) }

const { chromium } = await loadPlaywright()
let browser
try {
  startCore()
  await startServer()
  relay.listen(PORT + 2, '127.0.0.1')
  try {
    browser = await chromium.launch({ env, headless: true })
  } catch {
    browser = await chromium.launch({ env, headless: true, args: ['--no-sandbox'] })
  }
  await quickCreateScenarios(browser)
  seedCore()
  await workspaceScenarios(browser)
  await sidebarScenarios(browser)
  await forkScenarios(browser)
  const desktop = await (await browser.newContext({ viewport: { width: 1100, height: 700 } })).newPage()
  page = desktop

  // ---- S1 ----
  console.log('S1 接入与输入')
  const s1 = await createSession('重连-S1')
  await openInPage('重连-S1')
  has('打开会话后徽标为「已连接」', (await badgeText()) === '已连接', await badgeText())
  await typeLine(markLine('MARK-1'))
  const mark1 = await markCount('MARK-1', 1)
  has(`按键到达 Shell（MARK-1 计数 ${mark1}）`, mark1 === 1)
  await shot(page, 'browser-connected.png')

  // ---- S2 ----
  console.log('S2 server 重启')
  await stopServer()
  has('server 停止后页面进入「重连中」', await seeBadge('重连中'))
  await sleep(2500)
  has('server 停止期间保持「重连中」', (await badgeText()) === '重连中', await badgeText())
  await startServer()
  await waitBadge('已连接', 20000)
  has('server 回来后自动接回（无需人工干预）', true)
  await sleep(2000)
  has('重连没有向 Shell 重放输入（MARK-1 仍恰好 1 次）', (await markCount('MARK-1', 1)) === 1)
  await typeLine(markLine('MARK-2'))
  has('接回后可以继续输入（MARK-2 到达 Shell）', (await markCount('MARK-2', 1)) === 1)
  has('MARK-2 执行后复核 MARK-1 仍恰好 1 次', (await markCount('MARK-1', 1)) === 1)

  // ---- S3 ----
  console.log('S3 网络闪断与旧核对结果')
  let releaseCheck
  const holdCheck = new Promise((resolve) => { releaseCheck = resolve })
  const checking = Promise.withResolvers()
  const listURL = `${ORIGIN}/api/term`
  await page.route(listURL, async (route) => {
    checking.resolve(route.request())
    await holdCheck
    await route.fulfill({ json: [] })
  }, { times: 1 })
  const checkRequested = page.waitForRequest(listURL, { timeout: 8000 })
  try {
    // Keep the global events connection healthy so its auth probe does
    // not race the terminal's delayed session check on the same URL.
    relayCut('terminal')
    const seenRequest = await checkRequested
    const oldRequest = await checking.promise
    has('拦截的是同一条在途核对请求', seenRequest === oldRequest)
    has('会话核对仍挂起时徽标已显示「重连中」', (await badgeText()) === '重连中')
    await page.evaluate(() => window.dispatchEvent(new Event('online')))
    await waitBadge('已连接')
    has('online 可以在核对返回前接回会话', true)
    const oldResponse = page.waitForResponse((response) => response.request() === oldRequest, { timeout: 5000 })
    releaseCheck()
    await oldResponse
    await sleep(250)
    has('旧核对返回空列表后新连接仍有效', (await badgeText()) === '已连接')
  } finally {
    releaseCheck()
  }

  // ---- S4 ----
  console.log('S4 登录失效')
  mode = 'authdown'
  const sidebarReload = page.getByRole('complementary', { name: '会话列表' }).getByRole('button', { name: '刷新页面' })
  relayCut('events')
  await sidebarReload.waitFor()
  has('全局事件流的 /api/settings 鉴权探测收到 302', authRedirects.has('/api/settings'))
  relayCut('terminal')
  await waitBadge('登录已失效')
  has('核对请求被重定向 → 「登录已失效」', authRedirects.has('/api/term'))
  has('终端区出现「刷新页面」按钮', await page.locator('main').getByRole('button', { name: '刷新页面' }).isVisible())
  has('侧栏同时显示「刷新页面」按钮', await sidebarReload.isVisible())
  await page.locator('main').getByRole('button', { name: '刷新页面' }).click()
  await page.getByRole('heading', { name: 'Limpet' }).waitFor({ state: 'visible' })
  await page.getByText('登录已失效', { exact: true }).waitFor()
  has('列表能识别 Access 重定向并提供刷新按钮', await page.getByRole('button', { name: '刷新页面' }).isVisible())
  mode = 'normal'
  await page.getByRole('button', { name: '刷新页面' }).click()
  await page.locator(`li[data-session-id="${s1}"] .session-entry`).waitFor({ state: 'visible' })
  has('重新登录后刷新能恢复列表', true)

  await coreScenarios(browser)
  page = desktop
  await desktop.bringToFront()

  // ---- S5 ----
  console.log('S5 无声失联（约 1 分钟）')
  await openInPage('重连-S1')
  const opens = wsOpens
  const badgeTransitions = await page.locator(badgeSel).first().evaluateHandle((badge) => {
    const statuses = new Set([badge.getAttribute('data-status')])
    const observer = new MutationObserver((records) => {
      for (const change of records) statuses.add(change.oldValue)
      statuses.add(badge.getAttribute('data-status'))
    })
    observer.observe(badge, { attributeFilter: ['data-status'], attributeOldValue: true })
    return { statuses, observer }
  })
  let decide = 0
  relayStall()
  const t5 = Date.now()
  // 判定时刻以「页面发起了新的接入」为准：浏览器自己不会因为收不到数据而触发 close，
  // 是前端看门狗在 60s 没收到任何消息后主动关闭并重连的。徽标过渡可能短于轮询间隔。
  while (Date.now() - t5 < 85000) {
    if (!decide && wsOpens > opens) decide = (Date.now() - t5) / 1000
    const t = await badgeText()
    if (t === '已连接' && decide) break
    await sleep(50)
  }
  const back = (Date.now() - t5) / 1000
  const sawReconnecting = await badgeTransitions.evaluate(({ statuses, observer }) => {
    observer.disconnect()
    return statuses.has('reconnecting')
  })
  await badgeTransitions.dispose()
  has(`没有任何帧到达时 ${decide.toFixed(1)}s 自行判定断开（≤ 65s）`, decide > 0 && decide <= 65)
  has('判定期间徽标显示「重连中」', sawReconnecting)
  has(`随后自动接回（共 ${back.toFixed(1)}s）`, back <= 80 && (await badgeText()) === '已连接')
  await typeLine(markLine('MARK-5'))
  has('接回后可以继续输入（MARK-5 到达 Shell）', (await markCount('MARK-5', 1)) === 1)

  // ---- S6 ----
  console.log('S6 Shell 内 exit')
  await typeLine('echo MARK-EXIT && exit')
  await waitBadge('会话已结束')
  has('exit → 「会话已结束」', true)
  const endedBanner = page.locator('main[data-terminal-active=true] .terminal-ended-banner')
  has('exit 后展示终态提示条与关闭按钮', await endedBanner.isVisible() &&
    await endedBanner.getByRole('button', { name: '关闭', exact: true }).isVisible())
  await sleep(6000)
  has('6 秒后仍是「会话已结束」（不再重连）', (await badgeText()) === '会话已结束', await badgeText())
  has('列表里已无该会话', !(await listHas(s1)))
  await endedBanner.getByRole('button', { name: '关闭', exact: true }).click()
  await page.getByText('选择一个会话开始').waitFor({ timeout: 3000 })
  has('桌面点终态关闭按钮后卸载死会话并回到空态',
    await page.locator(`main[data-session-id="${s1}"]`).count() === 0 &&
    await page.getByText('选择一个会话开始').isVisible())
  // ---- S7 ----
  console.log('S7 列表里关闭会话')
  const s7 = await createSession('重连-S7')
  await openInPage('重连-S7')
  await page.getByRole('button', { name: '项目文件', exact: true }).click()
  await page.getByRole('complementary', { name: '项目文件' }).waitFor({ timeout: 4000 })
  await fetch(`${BASE}/api/term/${s7}/close`, { method: 'POST' })
  await waitBadge('会话已结束')
  await page.getByRole('complementary', { name: '项目文件' }).waitFor({ state: 'detached', timeout: 4000 })
  has('会话被关闭 → 页面「会话已结束」、自动收起项目面板并禁用入口',
    await page.locator('main[data-terminal-active=true] .terminal-ended-banner').isVisible() &&
    await page.getByRole('button', { name: '项目文件', exact: true }).isDisabled())

  // ---- S8 ----
  console.log('S8 非 keep 终态与 keep 自动恢复')
  for (const keep of [false, true]) {
    const id = runTerminal(...(keep ? ['--keep'] : []), '/bin/sh', '-i')
    await page.goto(ORIGIN)
    await page.locator('li[data-session-id="' + id + '"] .session-entry').click()
    await waitBadge('已连接')
    const before = hc('get', id)
    assert.equal(before.address, id)
    assert.equal(before.keep, keep)
    assert.ok(Number.isInteger(before.pid) && before.pid > 1)
    const previous = wsOpens
    await page.evaluate(() => {
      window.ended = false
      const badge = document.querySelector('main[data-terminal-active=true] [data-status]')
      new MutationObserver(records => {
        if (records.some(record => record.oldValue === 'ended') || badge.dataset.status === 'ended') window.ended = true
      }).observe(badge, { attributes: true, attributeOldValue: true, attributeFilter: ['data-status'] })
    })
    const current = hc('get', id)
    assert.equal(current.pid, before.pid)
    process.kill(current.pid, 'SIGKILL')
    if (!keep) {
      await waitBadge('会话已结束')
      has('非 keep 信号退出后进入终态', hc('get', id).state === 'finished')
    } else {
      await until(() => {
        const after = hc('get', id)
        return after.state === 'live' && after.pid && after.pid !== before.pid && wsOpens > previous
      }, 'keep 终端未恢复并发起重连', 20000)
      await waitBadge('已连接')
      await typeLine(markLine('KEEP'))
      has('keep 更换进程并自动接回，未误报结束且输入到达', await markCount('KEEP', 1) === 1 && !await page.evaluate(() => window.ended))
    }
  }

  // ---- S9 ----
  console.log('S9 移动视口 375')
  const mctx = await browser.newContext({ viewport: { width: 375, height: 812 }, hasTouch: true, isMobile: true })
  // 固定用 DOM 渲染，直接检查画出的光标和 Shell 回显。
  await mctx.addInitScript(() => { window.OffscreenCanvas = undefined })
  const mpage = await mctx.newPage()
  page = mpage
  const inputFrames = []
  let terminalStream
  page.on('websocket', (socket) => {
    if (!new URL(socket.url()).pathname.startsWith('/api/ws/term/')) return
    const stream = terminalStream = { tail: '', bracketed: false }
    socket.on('framereceived', ({ payload }) => {
      if (!Buffer.isBuffer(payload)) return
      const vt = stream.tail + payload.toString('latin1')
      for (const [, mode] of vt.matchAll(/\x1b\[\?2004([hl])/g)) stream.bracketed = mode === 'h'
      stream.tail = vt.slice(-7)
    })
    socket.on('framesent', ({ payload }) => {
      if (Buffer.isBuffer(payload)) inputFrames.push(payload)
    })
  })
  const s9 = await createSession('重连-S9')
  const initialCols = hc('get', s9).cols
  await openInPage('重连-S9')
  has('375px 默认全宽且未缩窄远端', initialCols >= 120 && hc('get', s9).cols === initialCols &&
    await page.getByRole('button', { name: '全宽显示' }).getAttribute('aria-pressed') === 'true')
  has('移动视口下徽标为「已连接」', (await badgeText()) === '已连接', await badgeText())
  const action = (name) => page.getByRole('button', { name, exact: true })
  const active = page.locator('main[data-terminal-active="true"]')
  const realtime = active.getByLabel('终端实时输入', { exact: true })
  const frame = active.locator('.terminal-frame')
  const focused = () => realtime.evaluate((el) => el === document.activeElement)
  has('连接就绪不主动聚焦实时控件', !await focused())
  await frame.tap({ position: { x: 150, y: 200 } })
  has('轻点终端聚焦隐藏控件', await realtime.evaluate((el) =>
    el === document.activeElement && getComputedStyle(el).opacity === '0' && getComputedStyle(el).pointerEvents === 'none'))
  await page.setViewportSize({ width: 375, height: 440 })
  const cdp = await mctx.newCDPSession(page)
  const preview = active.locator('.terminal-preedit')
  const beforeWords = inputFrames.length
  let words = ''
  for (const [text, word] of [['ni', '你'], ['hao', '好'], ['ya', '呀']]) {
    await cdp.send('Input.imeSetComposition', { text, selectionStart: text.length, selectionEnd: text.length })
    await cdp.send('Input.insertText', { text: word })
    words += word
    await page.waitForFunction((expected) => document.querySelector('.xterm-rows').textContent.includes(expected),
      words, { timeout: 3000 })
  }
  has('连续选词按原顺序到达 Shell', Buffer.concat(inputFrames.slice(beforeWords)).toString() === '你好呀')
  for (let i = 0; i < 3; i++) await page.keyboard.press('Backspace')
  await page.waitForFunction(() => !document.querySelector('.xterm-rows').textContent.includes('你'), undefined, { timeout: 3000 })
  has('选词后不按导航键即可逐字删空', Buffer.concat(inputFrames.slice(beforeWords)).toString() === '你好呀\x7f\x7f\x7f')
  const beforeInput = inputFrames.length
  await cdp.send('Input.imeSetComposition', { text: 'zhong', selectionStart: 5, selectionEnd: 5 })
  has('组词只显示在终端上，不写 PTY',
    await preview.isVisible() && await preview.textContent() === 'zhong' && inputFrames.length === beforeInput)
  await cdp.send('Input.insertText', { text: '中' })
  await page.waitForFunction(() => document.querySelector('.terminal-preedit')?.textContent === '')
  await page.keyboard.press('End')
  await page.keyboard.press('Backspace')
  const deadline = Date.now() + 3000
  while (inputFrames.length < beforeInput + 3 && Date.now() < deadline) await sleep(25)
  const typed = inputFrames.slice(beforeInput)
  has('组词只提交一次，导航后退格发送单个 DEL',
    typed.length === 3 && Buffer.concat(typed).toString() === '中\x1b[F\x7f' && !await preview.isVisible(), JSON.stringify(typed))
  await frame.locator('.xterm.focus .xterm-cursor').waitFor({ state: 'visible', timeout: 3000 })
  const cursorVisible = await frame.evaluate((el) => {
    const box = el.getBoundingClientRect()
    const cursor = el.querySelector('.xterm-cursor').getBoundingClientRect()
    return cursor.height > 0 && cursor.top >= box.top - 1 && cursor.bottom <= box.bottom + 1
  })
  has('模拟键盘缩高后终端光标仍在可视范围', cursorVisible)
  await page.setViewportSize({ width: 375, height: 812 })
  const shortcuts = page.getByRole('group', { name: '终端快捷键' })
  has('默认收起快捷键', await action('快捷键').getAttribute('aria-expanded') === 'false' && !await shortcuts.isVisible())
  await action('快捷键').click()
  has('展开九键', (await shortcuts.getByRole('button').allTextContents()).join(' ') === '⇧↵ Tab Ctrl+C Ctrl ↑ ↓ ← → Esc')
  const ctrl = page.getByRole('button', { name: 'Ctrl', exact: true })
  const ctrlC = page.getByRole('button', { name: 'Ctrl+C', exact: true })
  await ctrl.click()
  has('粘性 Ctrl 点亮时 Ctrl+C 保持普通按键语义',
    (await ctrl.getAttribute('aria-pressed')) === 'true' &&
    (await ctrlC.getAttribute('aria-pressed')) === null)
  await ctrl.click()
  await typeLine(markLine('MARK-9'))
  has('移动视口下按键到达 Shell', (await markCount('MARK-9', 1)) === 1)

  has('锁宽输入后远端仍保持原宽', hc('get', s9).cols === initialCols)
  await action('草稿').click()
  const draft = page.getByRole('textbox', { name: '终端输入' })
  const send = action('发送')
  const hasFocus = () => draft.evaluate((el) => document.activeElement === el)
  const draftText = '# 输入条保留草稿'
  has('空草稿禁止发送，并隐藏远端快捷键', await send.isDisabled() && !await shortcuts.isVisible())
  await draft.fill(draftText)
  const beforeIME = inputFrames.length
  await action('收起草稿').click()
  has('收起草稿回到实时栏', await action('草稿').isVisible() && await shortcuts.isVisible())
  await action('草稿').click()
  has('重新打开保稿且未发送', await draft.inputValue() === draftText && inputFrames.length === beforeIME)
  await draft.dispatchEvent('compositionstart')
  for (const ime of [{ isComposing: true }, { keyCode: 229 }]) {
    await draft.dispatchEvent('keydown', { key: 'Enter', ...ime })
  }
  has('IME 确认候选时不提交', await send.isDisabled() &&
    await draft.inputValue() === draftText && inputFrames.length === beforeIME)
  await draft.dispatchEvent('compositionend')
  for (const view of ['普通', '全屏']) {
    if (view === '全屏') await action('全屏编辑').click()
    await draft.press('End')
    await draft.press('Enter')
    await draft.press('Shift+Enter')
    has(view + '草稿回车仅本地换行', await draft.inputValue() === draftText + '\n\n' && inputFrames.length === beforeIME)
    await draft.fill(draftText)
  }
  await draft.evaluate((el) => el.setSelectionRange(2, 5))
  await action('收起全屏').click()
  has('收起后选区不丢失', await draft.evaluate((el) => el.selectionStart === 2 && el.selectionEnd === 5))

  await draft.fill('多行草稿\n'.repeat(60) + '末行')
  await draft.press('Control+End')
  for (const button of ['全屏编辑', '收起全屏']) {
    await action(button).click()
    await page.waitForFunction(() => {
      const el = document.activeElement
      return el instanceof HTMLTextAreaElement && el.selectionEnd === el.value.length &&
        el.scrollHeight > el.clientHeight && el.scrollHeight - el.clientHeight - el.scrollTop <= 1
    }, undefined, { timeout: 3000 })
    has(button + '后长稿末行与光标可见', true)
  }
  await draft.fill(draftText)

  await mctx.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: ORIGIN })
  await page.route(uploadURL, recordUpload)
  const upload = action('上传图片')
  const remove = action('移除图片')
  async function chooseImages(files) {
    const picker = page.waitForEvent('filechooser', { timeout: 3000 })
    await upload.click()
    await (await picker).setFiles(files)
  }
  const waitUpload = () => upload.waitFor({ timeout: 5000 })
  await page.evaluate(() => navigator.clipboard.writeText('本地粘贴'))
  let resumeCheck
  const reconnectCheck = new Promise((resolve) => { resumeCheck = resolve })
  await page.route(listURL, async (route) => {
    await reconnectCheck
    await route.continue()
  }, { times: 1 })
  const checkingComposerSession = page.waitForRequest(listURL, { timeout: 8000 })
  try {
    relayCut('terminal')
    await checkingComposerSession
    await waitBadge('重连中')
    has('重连中禁止提交并保留草稿', await send.isDisabled() &&
      await draft.inputValue() === draftText && inputFrames.length === beforeIME)
    await draft.press('End')
    await page.keyboard.insertText('续')
    await action('粘贴').click()
    await page.waitForFunction(() => document.querySelector('.terminal-draft').value.endsWith('本地粘贴'),
      undefined, { timeout: 3000 })
    has('重连中可本地续写和粘贴草稿', await draft.inputValue() === draftText + '续本地粘贴' &&
      await send.isDisabled() && inputFrames.length === beforeIME)
    await chooseImages([png])
    await remove.waitFor({ timeout: 3000 })
    has('重连中可添加图片但不可提交', await send.isDisabled() && inputFrames.length === beforeIME)
    await draft.fill(draftText)
  } finally {
    resumeCheck()
  }
  await waitBadge('已连接')
  has('接回后附件仍在且可手动移除', await remove.count() === 1 && await send.isEnabled())
  await remove.click()
  has('重连就绪不抢焦点、不重放草稿', await hasFocus() &&
    await draft.inputValue() === draftText && inputFrames.length === beforeIME)

  for (const view of ['普通', '全屏']) {
    if (view === '全屏') await action('全屏编辑').click()
    const text = '# ' + view + '发送'
    await draft.fill(text)
    const expected = terminalStream.bracketed ? ['\x1b[200~' + text + '\x1b[201~', '\r'] : [text + '\r']
    const before = inputFrames.length
    await send.click()
    const deadline = Date.now() + 3000
    while (inputFrames.length < before + expected.length && Date.now() < deadline) await sleep(25)
    const sent = inputFrames.slice(before)
    has(view + '点击发送按终端 2004 状态分帧', sent.length === expected.length &&
      sent.every((frame, i) => frame.equals(Buffer.from(expected[i]))), JSON.stringify(sent))
    has(view + '发送后回到空的普通草稿并保留焦点',
      await action('全屏编辑').isVisible() && await draft.inputValue() === '' && await hasFocus())
  }
  await shot(mpage, 'browser-mobile.png')

  // 单独模拟启用 DECSET 1004 的 TUI，避免把焦点序列写入上面的普通 Shell。
  const reports = []
  const initialReport = Promise.withResolvers()
  let events
  await page.routeWebSocket('**/api/ws/events', (socket) => {
    socket.connectToServer()
    events = socket
  })
  let tui
  let wide = false
  await page.routeWebSocket(`**/api/ws/term/${s9}`, (socket) => {
    tui = socket
    socket.onMessage((message) => {
      if (!Buffer.isBuffer(message)) return
      reports.push(message)
      initialReport.resolve()
    })
    if (wide) {
      socket.send(JSON.stringify({ type: 'ready', cols: 220, rows: 40, fullWidth: true }))
      socket.send(JSON.stringify({ type: 'fullWidth', status: 'enabled' }))
    } else {
      socket.send(JSON.stringify({ type: 'ready' }))
      socket.send(Buffer.from('\x1b[?1004h'))
    }
  })
  await openInPage('重连-S9')
  await Promise.race([initialReport.promise, sleep(3000)])
  has('焦点回归使用触屏输入路径', await page.evaluate(() => matchMedia('(pointer: coarse)').matches && navigator.maxTouchPoints > 0))
  has('启用焦点上报时终端初始未聚焦', Buffer.concat(reports).toString() === '\x1b[O')
  await frame.tap({ position: { x: 150, y: 200 } })
  has('开启焦点上报后首次轻点即聚焦实时控件', await focused())
  await frame.tap({ position: { x: 200, y: 280 } })
  await page.keyboard.type('a')
  await page.keyboard.press('Backspace')
  await action('草稿').click()
  await action('收起草稿').click()
  const reportDeadline = Date.now() + 3000
  while (reports.length < 6 && Date.now() < reportDeadline) await sleep(25)
  has('重复点击不切换焦点，输入退格和草稿切换按顺序上报',
    await focused() && Buffer.concat(reports).toString() === '\x1b[O\x1b[Ia\x7f\x1b[O\x1b[I', JSON.stringify(reports))
  const beforePaste = reports.length
  await realtime.evaluate((el) => {
    const clipboardData = new DataTransfer()
    clipboardData.setData('text/plain', '测试')
    el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
    el.dispatchEvent(new InputEvent('beforeinput', { bubbles: true, cancelable: true, inputType: 'insertLineBreak' }))
  })
  const pasteDeadline = Date.now() + 3000
  while (reports.length < beforePaste + 3 && Date.now() < pasteDeadline) await sleep(25)
  has('实时粘贴和软键盘回车各发送一次，随后失焦',
    !await focused() && Buffer.concat(reports.slice(beforePaste)).toString() === '测试\r\x1b[O', JSON.stringify(reports))
  // 以 xterm 的 DSR 回包分隔检查窗口，确认前面的模式切换已生效，输入帧也已到齐。
  reports.length = 0
  async function readFrames(output = '') {
    tui.send(Buffer.from(output + '\x1b[5n'))
    const deadline = Date.now() + 3000
    while (reports.at(-1)?.toString() !== '\x1b[0n') {
      if (Date.now() >= deadline) throw new Error('未收到终端状态回包')
      await sleep(10)
    }
    reports.pop()
    return reports.splice(0)
  }
  async function expectInput(label, expected) {
    const frames = await readFrames()
    const actual = Buffer.concat(frames).toString('utf8')
    has(label, actual === expected, JSON.stringify(actual.slice(0, 200)))
  }
  // 交替落点，避免 Chromium 把快速重复的轻点识别成 xterm 双击选词。
  let tapX = 80
  async function focusInput() {
    tapX = 320 - tapX
    await frame.tap({ position: { x: tapX, y: 100 } })
    if (!await focused()) throw new Error('轻点后实时输入框没有焦点')
  }
  const sentinelReady = () => realtime.evaluate((el) => el === document.activeElement &&
    el.value === '\u200b' && el.selectionStart === 1 && el.selectionEnd === 1)
  const ime = (text) => cdp.send('Input.imeSetComposition', { text, selectionStart: text.length, selectionEnd: text.length })
  const commit = (text) => cdp.send('Input.insertText', { text })
  const paste = (text) => realtime.evaluate((el, text) => {
    const clipboardData = new DataTransfer()
    clipboardData.setData('text/plain', text)
    el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
  }, text)
  const bracket = (text) => '\x1b[200~' + text + '\x1b[201~'
  // 人工派发没有 compositionend / change 的中断序列，避免 CDP 自动补齐。
  const unfinished = (target, text) => target.evaluate((el, text) => {
    el.focus()
    el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }))
    el.setRangeText(text, el.selectionStart, el.selectionEnd, 'end')
    el.dispatchEvent(new CompositionEvent('compositionupdate', { bubbles: true, data: text }))
    el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertCompositionText', isComposing: true, data: text }))
  }, text)

  await readFrames('\x1b[?1004l\x1b[?2004h')
  await focusInput()
  const phrase = '今天天气真好一起去公园散步看看花草树木听听鸟叫然后回家吃饭读书睡觉'
  for (const word of phrase) {
    await ime('pin')
    await commit(word)
  }
  await expectInput('连续 30+ 汉字选词含重复字，顺序正确且无 DEL 或粘贴包裹', phrase)
  has('每次选词后仅留哨兵，插入点在末尾', await sentinelReady())

  const burst = '词'.repeat(31) + '😀'
  for (const word of ['好', burst]) {
    await ime('ci')
    await commit(word)
    await realtime.evaluate((el, data) => {
      el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data }))
    }, word)
    await expectInput(word === burst ? '32 码点候选尾 input 不双发' : '短候选尾 input 不双发',
      word === burst ? bracket(word) : word)
  }
  const adjacent = await realtime.evaluate((el) => {
    function compose(text) {
      el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }))
      el.value += text
      el.dispatchEvent(new CompositionEvent('compositionupdate', { bubbles: true, data: text }))
    }
    compose('甲'.repeat(16))
    el.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: '甲'.repeat(16) }))
    const reset = el.value === '\u200b'
    compose('乙'.repeat(16))
    return reset
  })
  await expectInput('同一任务相邻组词只提交第一轮', '甲'.repeat(16))
  has('第一轮同步复位，第二轮原生组合与浮层保持完整', adjacent &&
    await realtime.inputValue() === '\u200b' + '乙'.repeat(16) && await preview.textContent() === '乙'.repeat(16))
  await realtime.dispatchEvent('compositionend', { data: '乙'.repeat(16) })
  await expectInput('相邻两轮不合并为突增', '乙'.repeat(16))

  await commit('前')
  await unfinished(realtime, '失效')
  await action('草稿').click()
  await action('粘贴').click()
  has('组词中切草稿或一键粘贴均保留预编辑', await focused() && await preview.textContent() === '失效')
  await realtime.blur()
  has('组词失焦立即清空并禁用', await realtime.isDisabled() && !await preview.isVisible() && await realtime.inputValue() === '')
  await focusInput()
  await realtime.evaluate((el) => {
    el.value += '失效'
    el.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: '失效' }))
  })
  await commit('后')
  await page.keyboard.press('Backspace')
  await paste('粘')
  await commit('贴')
  await page.keyboard.press('ArrowLeft')
  await commit('新')
  await page.keyboard.press('Backspace')
  await expectInput('迟到的 compositionend 不提交，失焦、粘贴和导航后无旧正文重放', '前后\x7f' + bracket('粘') + '贴\x1b[D新\x7f')
  await action('草稿').click()
  has('中断后可立即切草稿', await hasFocus())
  await action('收起草稿').click()
  await unfinished(realtime, '未提交')
  await realtime.evaluate((el) => {
    el.value += '混合'
    el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertFromPaste', data: '混合' }))
  })
  await expectInput('丢弃混合的预编辑与原生粘贴', '')
  has('污染丢弃后恢复哨兵并清除预编辑', await sentinelReady() && !await preview.isVisible())
  await unfinished(realtime, '未提交')
  await realtime.evaluate((el) => {
    const init = { bubbles: true, cancelable: false, inputType: 'insertFromPaste', data: '粘贴' }
    el.dispatchEvent(new InputEvent('beforeinput', init))
    el.value += init.data
    el.dispatchEvent(new InputEvent('input', init))
  })
  has('不可取消的粘贴保留组词保护，丢弃混合内容后复位',
    (await readFrames()).length === 0 && await sentinelReady() && !await preview.isVisible())

  if (!await shortcuts.isVisible()) await action('快捷键').click()
  await commit('x')
  await ctrl.click()
  await commit('c')
  await expectInput('已有输入时粘性 Ctrl 仍处理软键盘 input', 'x\x03')
  has('控制字符发送后 Ctrl 自动熄灭', await ctrl.getAttribute('aria-pressed') === 'false')
  await ctrl.click()
  await realtime.evaluate((el) => { el.value += 'c' })
  await action('Shift+Enter').click()
  await expectInput('快捷键 Shift+Enter 先同步尾差且不消耗 Ctrl', 'c\x1b[13;2u')
  has('Shift+Enter 保持焦点和粘性 Ctrl', await sentinelReady() && await ctrl.getAttribute('aria-pressed') === 'true')
  await ctrl.click()
  await page.keyboard.press('Shift+Enter')
  await expectInput('普通 Shell 的物理 Shift+Enter 不提交', '')

  await page.evaluate(() => navigator.clipboard.writeText('\n'))
  for (const mode of ['h', 'l']) {
    await readFrames('\x1b[?2004' + mode)
    const prefix = '?2004' + mode + ' '
    for (const source of ['Enter', 'insertLineBreak', 'insertParagraph', '不可取消 insertLineBreak', '不可取消 insertParagraph', 'insertText']) {
      if (!await focused()) await focusInput()
      if (source === 'Enter') await page.keyboard.press('Enter')
      else await realtime.evaluate((el, source) => {
        const inputType = source.split(' ').at(-1)
        const init = { bubbles: true, inputType, data: inputType === 'insertText' ? '\n' : null }
        if (el.dispatchEvent(new InputEvent('beforeinput', { ...init, cancelable: !source.includes('不可取消') }))) {
          if (document.activeElement !== el) throw new Error('beforeinput 提前失焦')
          el.value += '\n'
          el.dispatchEvent(new InputEvent('input', init))
        }
      }, source)
      await expectInput(prefix + source + ' 仅发送一次 CR', '\r')
      has(prefix + source + ' 提交后收起焦点', !await focused() && await realtime.isDisabled())
    }
    await focusInput()
    await paste('\n')
    await action('粘贴').click()
    await realtime.evaluate((el) => {
      el.value += '\n'
      el.dispatchEvent(new InputEvent('input', { inputType: 'insertFromPaste', bubbles: true, data: '\n' }))
    })
    await expectInput(prefix + '原生、一键、insertFromPaste 单换行均按粘贴发送', (mode === 'h' ? bracket('\r') : '\r').repeat(3))
    has(prefix + '粘贴换行不失焦', await sentinelReady())
  }
  await readFrames('\x1b[?2004h')
  const large = '汉'.repeat(23000)
  await paste(large)
  const chunks = await readFrames()
  has('跨 64 KiB 中文粘贴先拼字节再解码，整段只包裹一次',
    chunks.length === 2 && chunks[0].length === 65536 && Buffer.concat(chunks).toString('utf8') === bracket(large))

  await commit('a\nb')
  await expectInput('普通多行输入按粘贴归一和包裹', bracket('a\rb'))

  // 在 WebSocket 发送边界模拟失败，前置尾差失败时不能继续发送粘贴正文。
  for (const tail of ['', '余']) {
    const attempts = await realtime.evaluate((el, tail) => {
      el.value += tail
      const original = WebSocket.prototype.send
      let calls = 0
      WebSocket.prototype.send = () => { calls++; throw new Error('模拟发送失败') }
      try {
        const clipboardData = new DataTransfer()
        clipboardData.setData('text/plain', '不可重放')
        el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
      } finally {
        WebSocket.prototype.send = original
      }
      return calls
    }, tail)
    has((tail ? '前置提交' : '实时粘贴') + '失败提示核对终端且未重试', attempts === 1 &&
      await active.getByText('发送未完成，请先核对终端').isVisible() && await sentinelReady())
    await commit('新')
    await expectInput((tail ? '前置提交' : '实时粘贴') + '失败后只发新字', '新')
  }

  await createSession('草稿切换')
  console.log('S9 图片上传与附件发送')
  // 真实接口 + 模拟终端，核对每张图的原始字节及最终 PTY 输入。
  await chooseImages([png, gif])
  await waitUpload()
  const [firstImage, secondImage] = uploaded.slice(-2)
  has('原图按选择顺序串行上传并落盘', readFileSync(firstImage).equals(png.buffer) &&
    readFileSync(secondImage).equals(gif.buffer))
  await expectInput('实时多图各自包裹、块外空格、无回车', bracket(firstImage) + ' ' + bracket(secondImage))
  await readFrames('\x1b[?2004l')
  has('移动端拦截原生图片粘贴', await pasteImage(realtime))
  await waitUpload()
  await expectInput('关闭 2004 时只发路径及尾空格，无伴随文字', uploaded.at(-1) + ' ')
  await readFrames('\x1b[?2004h')

  const strip = active.getByRole('group', { name: '图片附件' })
  async function checkLayout(view) {
    const metrics = await active.locator('.terminal-input').evaluate(el => {
      const controls = [...el.querySelectorAll('button')].filter(b => !b.closest('.draft-images'))
      const image = el.querySelector('.input-image').getBoundingClientRect()
      const boxes = controls.map(b => b.getBoundingClientRect())
      return {
        width: document.documentElement.clientWidth,
        fits: [document.documentElement, el, el.parentElement].every(box => box.scrollWidth <= box.clientWidth),
        aligned: boxes.every(b => b.left >= 0 && b.right <= innerWidth && b.height >= 44 &&
          (el.closest('dialog') ? b.top === boxes[0].top || b.top === image.top : b.top === image.top)),
        imageWidth: image.width,
      }
    })
    has(`${metrics.width}px ${view}外层无溢出、按钮不换行且热区足够`,
      metrics.fits && metrics.aligned && metrics.imageWidth >= (view === '实时' ? 38 : 44), JSON.stringify(metrics))
  }
  for (const [width, height] of [[360, 800], [375, 812]]) {
    await page.setViewportSize({ width, height })
    await checkLayout('实时')
    await action('草稿').click()
    await chooseImages(Array(9).fill(png))
    await waitUpload()
    await checkLayout('普通草稿')
    const urls = await strip.locator('img').evaluateAll(async images => {
      await Promise.all(images.map(img => img.decode()))
      return images.map(img => img.src)
    })
    has(`${width}px 九张本地缩略图可横滑至末尾`, urls.length === 9 && urls.every(url => url.startsWith('blob:')) &&
      await strip.evaluate(el => {
        el.scrollLeft = el.scrollWidth
        return el.scrollLeft > 0 && el.lastElementChild.getBoundingClientRect().right <= el.getBoundingClientRect().right
      }))
    await remove.last().click()
    await action('全屏编辑').click()
    await checkLayout('全屏草稿')
    has(`${width}px 移除末张后全屏保留其余附件`, await remove.count() === 8 &&
      await strip.locator('img').last().getAttribute('src') === urls[7])
    await send.click()
    await expectInput(`${width}px 仅发图不自动提交`, uploaded.slice(-9, -1).map(bracket).join(' '))
    has(`${width}px 退回实时并释放已删除和已发送的预览`, await action('草稿').isVisible() &&
      await page.evaluate(async urls => (await Promise.allSettled(urls.map(url => fetch(url)))).every(r => r.status === 'rejected'), urls))
  }

  await action('草稿').click()
  await draft.fill('说明')
  const sizes = []
  const requestSize = req => { if (req.url() === uploadURL) sizes.push(req.postDataBuffer().length) }
  page.on('request', requestSize)
  await chooseImages([png, { ...png, buffer: Buffer.alloc(10 * 1024 * 1024 + 1) },
    { ...png, buffer: Buffer.from('invalid') }, gif])
  await waitUpload()
  page.off('request', requestSize)
  has('超限前端拦阻，415 跳过并汇总，两张合法图保留',
    sizes.join() === [png.buffer.length, 7, gif.buffer.length].join() && await remove.count() === 2 &&
    await active.getByText(/已添加 2 张.*10 MiB.*仅支持 PNG/).isVisible(), sizes)
  await action('全屏编辑').click()
  has('全屏草稿原生贴图拦截伴随文字', await pasteImage(draft))
  await waitUpload()
  const paths = uploaded.slice(-3)
  await expectInput('编辑草稿和添加图片均不发终端', '')
  // 第一张已送出，后续写入失败。保留整份稿件供核对，不自动补发。
  await send.evaluate(button => {
    const original = WebSocket.prototype.send
    let writes = 0
    WebSocket.prototype.send = function (data) {
      if (++writes === 2) throw new Error('模拟附件发送中断')
      original.call(this, data)
    }
    try { button.click() } finally { WebSocket.prototype.send = original }
  })
  await expectInput('中途写失败后不继续注入', bracket(paths[0]))
  has('发送失败保留全屏、全部附件及原文并提示核对', await action('收起全屏').isVisible() &&
    await remove.count() === 3 && await draft.inputValue() === '说明' &&
    await active.getByText('发送未完成，请先核对终端').isVisible())
  await send.click()
  await expectInput('图文混发按顺序注入并等待手动回车', [...paths, '说明'].map(bracket).join(' '))
  await action('发送回车').click()
  await expectInput('回到实时后手动提交一次', '\r')
  await action('草稿').click()
  has('图文成功发送后重新打开为空稿', await draft.inputValue() === '' && await remove.count() === 0 && await send.isDisabled())
  await action('收起草稿').click()

  // 即使请求忽略 abort 并在返回原会话/模式后才成功，旧路径也不能写入。
  for (const reason of ['主动取消', '切模式', '切会话', '重连']) {
    await page.evaluate(() => {
      const original = window.fetch
      window.fetch = (url, init) => {
        if (url !== '/api/uploads') return original(url, init)
        window.fetch = original
        return new Promise(resolve => {
          window.finishUpload = () => {
            resolve(Response.json({ path: '/late.png' }))
            return init.signal.aborted
          }
        })
      }
    })
    await chooseImages([png])
    await action('取消上传').waitFor()
    if (reason === '主动取消') {
      await pasteImage(realtime)
      await action('取消上传').click()
    } else if (reason === '切模式') {
      await action('草稿').click()
      await action('收起草稿').click()
    } else if (reason === '切会话') {
      for (const label of ['草稿切换', '重连-S9']) {
        await action('切换会话').click()
        await page.locator('.terminal-switcher:popover-open button').filter({ hasText: testName(label) }).click()
        await active.locator('header [data-status="connected"]').waitFor()
        await action('切换会话').filter({ hasText: testName(label) }).waitFor()
      }
    } else {
      const previous = tui
      await tui.close({ code: 4002 })
      const until = Date.now() + 5000
      while (previous === tui && Date.now() < until) await sleep(20)
      if (previous === tui) throw new Error('未重连模拟终端')
      await active.locator('header [data-status="connected"]').waitFor()
      await readFrames('\x1b[?1004l\x1b[?2004h')
    }
    has(reason + '中止上传并解除忙态', await page.evaluate(() => window.finishUpload()) && await upload.isVisible())
    await expectInput(reason + '丢弃迟到结果', '')
  }
  await action('草稿').click()
  for (const reason of ['失焦', '切会话']) {
    await draft.fill('草稿')
    await unfinished(draft, reason)
    await action('收起草稿').click()
    await action('全屏编辑').click()
    await action('粘贴').click()
    has(reason + '前草稿组词中阻止发送、粘贴和全屏切换', await send.isDisabled() &&
      await action('全屏编辑').isVisible() && await draft.inputValue() === '草稿' + reason)
    if (reason === '失焦') await draft.blur()
    else {
      for (const label of ['草稿切换', '重连-S9']) {
        await action('切换会话').click()
        await page.locator('.terminal-switcher:popover-open button').filter({ hasText: testName(label) }).click()
        await active.locator('header [data-status="connected"]').waitFor()
        await action('切换会话').filter({ hasText: testName(label) }).waitFor()
      }
    }
    has(reason + '漏发 compositionend 仍可发送可见草稿', await send.isEnabled() &&
      await draft.inputValue() === '草稿' + reason)
    await draft.press('End')
    await page.keyboard.insertText('续')
    if (reason === '切会话') await action('全屏编辑').click()
    const visible = await draft.inputValue()
    await send.click()
    await expectInput(reason + '后续写并发送与可见稿一致', bracket(visible) + '\r')
    await draft.blur()
    await action('全屏编辑').click()
    has(reason + '发送后再次失焦和打开全屏不复活旧稿', visible === '草稿' + reason + '续' &&
      await draft.inputValue() === '' && await send.isDisabled())
    await action('收起全屏').click()
  }

  await action('收起草稿').click()
  const touchSwipe = async (x1, y1, x2, y2, steps = 2) => {
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: x1, y: y1, id: 1 }] })
    for (let i = 1; i <= steps; i++) {
      await cdp.send('Input.dispatchTouchEvent', {
        type: 'touchMove',
        touchPoints: [{ x: Math.round(x1 + (x2 - x1) * i / steps), y: Math.round(y1 + (y2 - y1) * i / steps), id: 1 }],
      })
    }
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
    await sleep(80)
  }
  const swipeBlurs = async (x1, y1, x2, y2, steps) => {
    await realtime.evaluate((el) => {
      el.__swipeFocuses = 0
      const orig = el.focus.bind(el)
      el.__origFocus = orig
      el.focus = (...args) => {
        el.__swipeFocuses++
        return orig(...args)
      }
    })
    try {
      await touchSwipe(x1, y1, x2, y2, steps)
      return {
        focused: await focused(),
        disabled: await realtime.isDisabled(),
        refocuses: await realtime.evaluate((el) => el.__swipeFocuses),
      }
    } finally {
      await realtime.evaluate((el) => {
        if (el.__origFocus) {
          el.focus = el.__origFocus
          delete el.__origFocus
        }
        delete el.__swipeFocuses
      })
    }
  }
  const probeScreenMousedown = () => active.locator('.xterm-screen').evaluate((screen) => {
    let reached = false
    const onDown = () => { reached = true }
    screen.addEventListener('mousedown', onDown)
    try {
      const event = new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 0 })
      screen.dispatchEvent(event)
      return { reached, prevented: event.defaultPrevented }
    } finally {
      screen.removeEventListener('mousedown', onDown)
    }
  })

  const shortH = await swipeBlurs(180, 140, 190, 140, 2)
  has('收起草稿后短横滑失焦并禁用实时输入，松手不重聚焦', !shortH.focused && shortH.disabled && shortH.refocuses === 0, JSON.stringify(shortH))
  const compatDown = await probeScreenMousedown()
  has('blocked 短横滑后抑制窗口拦截合成 mousedown', !compatDown.reached && compatDown.prevented && await realtime.isDisabled(), JSON.stringify(compatDown))

  const disabledBeforeWindowTap = await realtime.isDisabled()
  await focusInput()
  has('滑动后 700ms 窗口内直接轻点终端可恢复实时输入', disabledBeforeWindowTap && await focused() && !await realtime.isDisabled())

  await readFrames(Array.from({ length: 60 }, (_, i) => `HLINE-${String(i).padStart(2, '0')}`).join('\r\n') + '\r\n')
  // DSR 回包时 xterm 可能还没在下一帧绘制对应的行。
  const lastHistoryRow = active.locator('.xterm-rows > div').filter({ hasText: 'HLINE-59' })
  await lastHistoryRow.waitFor({ state: 'attached', timeout: 3000 })
  const beforeScrollText = await active.locator('.xterm-rows').textContent()
  const shortV = await swipeBlurs(180, 140, 180, 220, 4)
  await lastHistoryRow.waitFor({ state: 'detached', timeout: 3000 })
  const afterScrollText = await active.locator('.xterm-rows').textContent()
  has('轻点终端后有历史纵滑滚回、失焦并禁用实时输入，松手不重聚焦',
    beforeScrollText.includes('HLINE-59') && !afterScrollText.includes('HLINE-59') &&
    !shortV.focused && shortV.disabled && shortV.refocuses === 0, JSON.stringify(shortV))

  await sleep(750)
  const disabledAfterWindow = await realtime.isDisabled()
  await focusInput()
  has('滑动超 700ms 窗口后直接轻点终端仍可恢复实时输入', disabledAfterWindow && await focused() && !await realtime.isDisabled())

  await swipeBlurs(180, 140, 190, 140, 2)
  await page.evaluate(() => document.dispatchEvent(new PointerEvent('pointerdown', { pointerType: 'mouse', bubbles: true })))
  const mouseDown = await probeScreenMousedown()
  has('真实鼠标 pointerdown 后 mousedown 正常放行', mouseDown.reached && await realtime.isDisabled(), JSON.stringify(mouseDown))

  await action('草稿').click()
  await draft.fill('滑动保留')
  await touchSwipe(180, 160, 180, 100, 4)
  has('草稿聚焦时滑动终端失焦草稿、保稿且实时框保持禁用',
    !await hasFocus() && await draft.inputValue() === '滑动保留' && await realtime.isDisabled())
  await draft.fill('')
  await action('收起草稿').click()

  // B1 回归：键盘缩高导致外层 scrollTop > 0 时，轻点 OSC 8 文件链接不得主动 blur 导致视口回落撤销提示。
  const gridRows = await active.locator('.xterm-rows > div').count()
  const fileLink = '\x1b]8;;file:///repo/src/app.ts#L12\x07查看源码\x1b]8;;\x07'
  await readFrames(`\x1b[2J\x1b[3J\x1b[${Math.max(2, gridRows - 1)};1H${fileLink}\r\nsrc/app.ts:12`)
  await page.setViewportSize({ width: 375, height: 440 })
  const scrollTopDeadline = Date.now() + 3000
  while (await frame.evaluate((el) => el.scrollTop <= 0) && Date.now() < scrollTopDeadline) await sleep(20)
  const beforeTapScrollTop = await frame.evaluate((el) => el.scrollTop)
  const resolvePattern = `**/api/term/${s9}/resolve*`
  let releaseResolve
  const holdResolve = new Promise((r) => { releaseResolve = r })
  const targets = []
  await page.route(resolvePattern, async (route) => {
    targets.push(new URL(route.request().url()).searchParams.get('target'))
    await holdResolve
    await route.fulfill({ json: { exists: true, projectKey: 'demo', kind: 'file', path: 'src/app.ts' } })
  })
  try {
    const tapRow = async (text, offset = 24) => {
      const row = active.locator('.xterm-rows > div').filter({ hasText: text })
      const box = await row.boundingBox()
      if (!box) throw new Error('未定位到终端测试行 ' + text)
      await page.touchscreen.tap(Math.round(box.x + offset), Math.round(box.y + box.height / 2))
    }
    await tapRow('查看源码')
    await until(() => targets.length, 'OSC 8 文件链接未请求解析', 3000)
    const stillFocusedOnResolve = await focused()
    const scrollTopOnResolve = await frame.evaluate((el) => el.scrollTop)
    if (!stillFocusedOnResolve) await page.setViewportSize({ width: 375, height: 812 })
    releaseResolve()
    const projectOffer = active.locator('.terminal-project-offer')
    await projectOffer.waitFor({ state: 'visible', timeout: 3000 })
    const offerText = await projectOffer.textContent()
    const scrollTopWithOffer = await frame.evaluate((el) => el.scrollTop)
    has('键盘缩高外层滚动时轻点 OSC 8 文件链接不主动失焦且保留打开提示',
      beforeTapScrollTop > 0 && scrollTopOnResolve > 0 && targets.length === 1 && targets[0] === '/repo/src/app.ts' &&
      stillFocusedOnResolve && await focused() && scrollTopWithOffer > 0 &&
      offerText.includes('打开 src/app.ts:12'),
      JSON.stringify({ beforeTapScrollTop, scrollTopOnResolve, targets, stillFocusedOnResolve, scrollTopWithOffer, offerText }))
    await touchSwipe(180, 120, 180, 200, 4)
    has('文件提示出现后主动滑动仍撤销提示并失焦实时输入',
      !await projectOffer.isVisible() && !await focused() && await realtime.isDisabled())

    await page.setViewportSize({ width: 375, height: 812 })
    // xterm 缓存上次命中的 cell，恢复视口后换同一链接内的另一格触发 hover。
    await tapRow('查看源码', 8)
    await projectOffer.waitFor({ state: 'visible', timeout: 3000 })
    has('禁用实时输入时轻点 OSC 8 文件链接出胶囊且不拉起键盘',
      targets.length === 2 && targets[1] === '/repo/src/app.ts' &&
      (await projectOffer.textContent()).includes('打开 src/app.ts:12') &&
      !await focused() && await realtime.isDisabled())

    await tapRow('src/app.ts:12')
    has('轻点明文路径只聚焦实时输入，不解析也不出胶囊',
      await focused() && !await realtime.isDisabled() && !await projectOffer.isVisible() && targets.length === 2)
  } finally {
    releaseResolve?.()
    await page.unroute(resolvePattern)
    await page.setViewportSize({ width: 375, height: 812 })
  }
  await focusInput()

  await unfinished(realtime, '结束前')
  const composingBeforeEnd = await focused() && await preview.isVisible()
  events.send(JSON.stringify({ type: 'session_ended', id: s9 }))
  await active.locator('.input-paste:disabled').waitFor({ timeout: 3000 })
  has('父级先收到会话结束时立即失焦并禁用实时输入', composingBeforeEnd && await active.locator('[data-status="connected"]').isVisible() &&
    !await focused() && await realtime.isDisabled() && await realtime.inputValue() === '' && !await preview.isVisible())

  // 注入带固定网格的全宽终端，模拟横屏非对称安全区和 Codex 的物理 Shift+Enter。
  wide = true
  await page.setViewportSize({ width: 812, height: 375 })
  await page.evaluate(() => localStorage.setItem('limpet.full-width', 'true'))
  await page.route(listURL, async (route) => {
    const response = await route.fetch()
    const sessions = await response.json()
    await route.fulfill({ response, json: sessions.map((row) => row.id === s9
      ? { ...row, harness: 'codex', statusSeq: 1000 } : row) })
  })
  await openInPage('重连-S9')
  await page.addStyleTag({ content: '.terminal-viewport { padding-inline: 44px 24px }' })
  await readFrames('\x1b[4;20H')
  await focusInput()
  await realtime.evaluate((el) => { el.value += '尾' })
  await page.keyboard.press('Shift+Enter')
  await expectInput('Codex 物理 Shift+Enter 同步尾差且只发一次', '尾\x1b[13;2u')
  has('物理 Shift+Enter 保持焦点', await sentinelReady())
  await ime('heng')
  has('横屏安全区内短预编辑对齐光标', await active.evaluate((root) => {
    const frame = root.querySelector('.terminal-frame').getBoundingClientRect()
    const cursor = root.querySelector('.xterm-cursor').getBoundingClientRect()
    const label = root.querySelector('.terminal-preedit').getBoundingClientRect()
    return frame.left >= 44 && Math.abs(cursor.left - label.left) <= 1 && Math.abs(cursor.top - label.top) <= 1 &&
      label.left >= frame.left && label.right <= frame.right && label.top >= frame.top && label.bottom <= frame.bottom
  }))
  const long = 'womendeshiyan'.repeat(10)
  await ime(long)
  has('长预编辑完整保留且浮层钳制在可视帧内',
    (await realtime.inputValue()).includes(long) && await preview.textContent() === long &&
    await active.evaluate((root) => {
      const frame = root.querySelector('.terminal-frame').getBoundingClientRect()
      const label = root.querySelector('.terminal-preedit').getBoundingClientRect()
      return label.width > 0 && label.left >= frame.left && label.right <= frame.right &&
        label.top >= frame.top && label.bottom <= frame.bottom
    }))
  await expectInput('长预编辑不发送字节', '')
  await commit('横屏')
  await expectInput('长预编辑后只发送确认的候选词', '横屏')
  await readFrames('\x1b[4;200H')
  await page.waitForFunction(() => document.querySelector('.terminal-frame').scrollLeft > 0, undefined, { timeout: 3000 })
  has('全宽自动横移到右侧光标', await frame.evaluate((el) => {
    const box = el.getBoundingClientRect()
    const cursor = el.querySelector('.xterm-cursor').getBoundingClientRect()
    return el.getAttribute('role') === 'region' && el.scrollWidth > el.clientWidth &&
      cursor.right <= box.right + 1 && cursor.left >= box.left
  }))
  await frame.evaluate((el) => { el.scrollLeft = 0 })
  has('可手动横向滚回左侧', await frame.evaluate((el) => el.scrollLeft === 0))
  await ime('you')
  await commit('右')
  await expectInput('横向滚动后组词正常', '右')
  has('继续输入恢复横向跟随', await frame.evaluate((el) => el.scrollLeft > 0) && await sentinelReady())

  await readFrames('\x1b[H' + 'HISTORY\r\n'.repeat(60))
  await unfinished(realtime, '结束前')
  has('远端结束前实时组词仍处于焦点', await focused() && await preview.isVisible())
  await tui.close({ code: 1000 })
  await waitBadge('会话已结束')
  await frame.tap({ position: { x: 160, y: 80 } })
  has('远端 ended 清空预编辑、失焦且无法再次聚焦',
    !await focused() && await realtime.isDisabled() && await realtime.inputValue() === '' && !await preview.isVisible())
  const scrolled = await frame.evaluate((el) => {
    const before = el.scrollTop
    el.scrollTop = 0
    return before > 0 && el.scrollTop === 0 && !el.closest('[inert]')
  })
  has('终态可滚回历史', scrolled)
  const point = await frame.locator('.xterm-rows > div').first().evaluate((row) => {
    const rect = row.getBoundingClientRect()
    return { x: rect.left + 12, y: rect.top + rect.height / 2 }
  })
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [point] })
  await action('复制').waitFor({ timeout: 3000 })
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
  await action('复制').click()
  await active.getByText('已复制', { exact: true }).waitFor({ timeout: 3000 })
  has('终态长按选择并复制终端历史', await page.evaluate(() => navigator.clipboard.readText()) === 'HISTORY')
  const mobileEndedBanner = active.locator('.terminal-ended-banner')
  has('375px 终态提示条可见且无横向溢出', await mobileEndedBanner.isVisible() &&
    await mobileEndedBanner.evaluate(el => el.scrollWidth <= el.clientWidth && document.documentElement.scrollWidth <= document.documentElement.clientWidth))
  await mobileEndedBanner.getByRole('button', { name: '关闭', exact: true }).click()
  await page.getByRole('complementary', { name: '会话列表' }).waitFor({ state: 'visible', timeout: 3000 })
  has('375px 点击终态关闭返回会话列表', await page.getByRole('complementary', { name: '会话列表' }).isVisible())

  // 提前 detach 会让 Chromium 在下次导航时重置触摸模拟。
  await cdp.detach()
  await mctx.close()

  page = desktop
  await page.route(uploadURL, recordUpload)
  await page.routeWebSocket(`**/api/ws/term/${s9}`, socket => {
    tui = socket
    socket.onMessage(message => { if (Buffer.isBuffer(message)) reports.push(message) })
    socket.send(JSON.stringify({ type: 'ready' }))
  })
  await openInPage('重连-S9')
  await readFrames('\x1b[?2004h')
  const desktopInput = page.locator('main[data-terminal-active="true"] .xterm-helper-textarea')
  const uploadedBefore = uploaded.length
  const pasted = page.waitForResponse(uploadURL)
  has('桌面端阻止原生图片粘贴默认动作', await pasteImage(desktopInput))
  await pasted
  await page.locator('main[data-terminal-active="true"] .input-image[aria-label="上传图片"]').waitFor({ state: 'attached' })
  has('桌面端只上传一次', uploaded.length === uploadedBefore + 1)
  await expectInput('桌面端阻止 xterm 双发伴随文字', bracket(uploaded.at(-1)))
  await page.route(uploadURL, route => route.fulfill({
    status: 302, headers: { location: 'https://login.example.invalid/authorize' },
  }), { times: 1 })
  await pasteImage(desktopInput)
  await sidebarReload.waitFor({ timeout: 5000 })
  await expectInput('上传收到 302 触发登录失效且不发终端', '')

  // ---- S10 ----
  console.log('S10 列表表单与关闭中状态')
  const s10 = await createSession('关闭中会话')
  await page.goto(ORIGIN)
  const sidebar = page.getByRole('complementary', { name: '会话列表' })
  const row = sidebar.locator(`li[data-session-id="${s10}"]`)
  const entry = row.locator('.session-entry')
  const menu = sidebar.locator('.action-popover:popover-open')
  const more = (name) => row.getByRole('button', { name: `会话操作：${name}`, exact: true })
  await row.waitFor({ state: 'visible' })
  await sidebar.getByRole('button', { name: '更多新建选项' }).click()
  await menu.getByText('指定目录新建…').click()
  has('精简弹窗保留工作目录并移除会话名', await page.getByLabel('工作目录', { exact: true }).isVisible() &&
    !await page.getByLabel('会话名', { exact: true }).count())
  await page.getByRole('button', { name: '取消' }).click()
  await row.hover()
  await more(testName('关闭中会话')).click()
  await menu.getByRole('button', { name: '重命名', exact: true }).click()
  const rename = page.getByRole('dialog', { name: '重命名会话' })
  const renameInput = rename.getByPlaceholder('输入新的会话名')
  has('重命名输入框提示输入新的会话名', await renameInput.isVisible())
  const renamed = testName('已重命名关闭中会话')
  await renameInput.fill(renamed)
  await rename.getByRole('button', { name: '确定', exact: true }).click()
  await entry.getByText(renamed, { exact: true }).waitFor()
  has('共享菜单重命名同步到会话行', true)

  const closeURL = `${ORIGIN}/api/term/${s10}/close`
  let releaseClose
  const holdClose = new Promise((resolve) => { releaseClose = resolve })
  await page.route(closeURL, async (route) => {
    await holdClose
    await route.continue()
  }, { times: 1 })
  const closing = page.waitForRequest(closeURL, { timeout: 8000 })
  try {
    await row.hover()
    await more(renamed).click()
    await menu.getByRole('button', { name: '关闭会话', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '关闭会话' })
    has('关闭确认初始焦点在取消按钮', await dialog.getByRole('button', { name: '取消' }).evaluate((el) => el === document.activeElement))
    await dialog.getByRole('button', { name: '确认关闭' }).click()
    await closing
    const otherRow = sidebar.locator(`li[data-session-id="${s9}"]`)
    has('关闭期间仅禁用对应会话的打开与操作入口',
      await entry.isDisabled() && await more(renamed).isDisabled() &&
      await otherRow.locator('.session-entry').isEnabled() &&
      await otherRow.getByRole('button', { name: `会话操作：${testName('重连-S9')}`, exact: true }).isEnabled())
  } finally {
    releaseClose()
  }
  await row.waitFor({ state: 'detached' })
  has('关闭完成后会话从列表移除', true)

  // ---- S11 ----
  console.log('S11 屏幕常亮')
  page = await browser.newPage({ viewport: { width: 375, height: 812 }, isMobile: true, hasTouch: true })
  // 记录应用申请，物理防息屏由真机确认。
  await page.addInitScript(() => {
    window.screenRequests = []
    Object.defineProperty(navigator, 'wakeLock', {
      value: {
        async request(type) {
          window.screenRequests.push(type)
          return Object.assign(new EventTarget(), { release: async () => {} })
        },
      },
    })
  })
  const setting = page.locator('.terminal-tools:popover-open').getByRole('group', { name: '屏幕常亮' })
  const off = setting.getByRole('button', { name: '关闭', exact: true })
  const on = setting.getByRole('button', { name: '常亮', exact: true })
  const pressed = async enabled => await off.getAttribute('aria-pressed') === String(!enabled) &&
    await on.getAttribute('aria-pressed') === String(enabled)
  async function openTools() {
    await page.locator(`li[data-session-id="${s9}"] .session-entry`).click()
    await waitBadge('已连接')
    await action('终端工具').click()
    await setting.waitFor()
  }
  await page.goto(ORIGIN)
  await openTools()
  has('普通标签页默认关闭且不写偏好', await pressed(false) &&
    await page.evaluate(() => !window.screenRequests.length && localStorage.getItem('limpet.wakeLock') === null))
  await on.click()
  has('选择常亮后切换选中态并申请一次屏幕锁', await pressed(true) &&
    await page.evaluate(() => window.screenRequests.join() === 'screen'))
  await page.reload()
  has('刷新后会话列表页已按保存的偏好申请屏幕锁', await page.evaluate(() => window.screenRequests.join() === 'screen'))
  await openTools()
  has('重新进入终端仍选中常亮', await pressed(true))
  await off.click()
  has('选择关闭后两态同步切换', await pressed(false))
  await page.addInitScript(() => {
    const original = window.matchMedia.bind(window)
    window.matchMedia = query => original(query === '(display-mode: standalone)' ? 'all' : query)
  })
  await page.reload()
  await openTools()
  has('standalone 优先沿用显式关闭偏好', await pressed(false) && await page.evaluate(() => !window.screenRequests.length))
  await page.evaluate(() => localStorage.removeItem('limpet.wakeLock'))
  await page.reload()
  await openTools()
  has('standalone 无偏好时默认常亮且不写回', await pressed(true) &&
    await page.evaluate(() => window.screenRequests.join() === 'screen' && localStorage.getItem('limpet.wakeLock') === null))
} catch (e) {
  has(`执行中断：${e instanceof Error ? e.message.split('\n')[0] : e}`, false)
  console.error(e)
} finally {
  async function cleanup(label, action) {
    try {
      await action()
    } catch (error) {
      has(label, false, error.message)
      console.error(error)
    }
  }
  await cleanup('关闭测试浏览器', () => browser?.close())
  relayCut()
  if (relay.listening) relay.close()
  await cleanup('停止测试 server', stopServer)
  if (coreId) {
    for (const id of ids.reverse()) {
      await cleanup('关闭测试终端 ' + id, () => {
        if (hc('get', id).state === 'live') hc('kill', id)
      })
    }
    await cleanup('核对清理结果', async () => {
      await until(() => ids.every(id => hc('get', id).state === 'finished'), '有测试终端仍在运行')
      has('按清单清理 ' + ids.length + ' 个测试终端，对照终端仍 live', hc('get', control).state === 'live')
    })
    await cleanup('停止隔离 core', () => {
      assert.equal(hc('server', 'stop').stopped, true)
      coreId = undefined
    })
  }
  if (root && !coreId) await cleanup('清理独立 XDG 目录', () => rmSync(root, { recursive: true }))
  if (homeCreated) await cleanup('清理本轮数据', () => rmSync(LIMPET_HOME, { recursive: true }))
}
console.log('=> 通过 ' + (total - failed) + '/' + total + '，失败 ' + failed + '/' + total)
process.exit(failed ? 1 : 0)

async function coreScenarios(browser) {
  console.log('HC 父子层级、窄屏与项目面板')
  const parent = runTerminal('--name', 'parent', '/bin/sh', '-i')
  const child = runTerminal('--name', 'child', '--parent', parent, '--no-notify', '/bin/sh', '-i')
  const childSelector = '[data-session-id="' + child + '"]'
  async function checkTree(container, label) {
    const childRow = container.locator(childSelector)
    await childRow.waitFor({ state: 'visible', timeout: 6000 })
    const metrics = await childRow.evaluate(el => {
      const row = el.closest('li')
      const previous = row.previousElementSibling
      const parent = previous?.matches('[data-session-id]') ? previous : previous?.querySelector('[data-session-id]')
      const name = el.querySelector('.session-name')
      const lines = [...el.querySelectorAll('.tree-line')]
      const rect = name.getBoundingClientRect()
      const ring = el.querySelector('.status-ring')
      const boxLeft = node => {
        const box = node?.getBoundingClientRect()
        return box && box.width > 0 ? box.left : undefined
      }
      const rightEdge = boxLeft(ring)
        ?? boxLeft(row.querySelector('.drag-handle, .drag-placeholder'))
        ?? boxLeft(row.querySelector('.session-menu-trigger'))
        ?? el.getBoundingClientRect().right
      return {
        parent: parent?.dataset.sessionId, child: el.dataset.child, depth: el.dataset.depth,
        lines: lines.map(line => line.dataset.branch),
        aligned: Math.abs(lines.at(-1).getBoundingClientRect().left + lines.at(-1).clientWidth / 2 -
          (parent.querySelector('.harness-icon').getBoundingClientRect().left + parent.querySelector('.harness-icon').getBoundingClientRect().width / 2)) < 1,
        clear: rect.right <= rightEdge && (!ring || el.dataset.sessionStatus !== undefined),
        indent: rect.left - parent?.querySelector('.session-name').getBoundingClientRect().left,
        text: name.textContent, width: rect.width,
        fits: [el, row, name, row.parentElement, document.documentElement].every(node => node.scrollWidth <= node.clientWidth),
        nowrap: getComputedStyle(name).whiteSpace === 'nowrap',
      }
    })
    has(label + ' 子终端紧随父级、缩进且文字无截断或横溢',
      metrics.parent === parent && metrics.child === 'true' && metrics.depth === '1' && metrics.lines.length === 2 &&
      metrics.lines[1] === 'elbow' && metrics.aligned && metrics.clear &&
      metrics.indent > 0 && metrics.text === 'child' && metrics.width > 30 && metrics.fits && metrics.nowrap,
      JSON.stringify(metrics))
  }
  const narrow = await browser.newPage({ viewport: { width: 1100, height: 720 } })
  await narrow.addInitScript(() => localStorage.setItem('limpet.sidebar-layout', JSON.stringify({ width: 220, collapsed: false })))
  page = narrow
  await page.goto(ORIGIN)
  const aside = page.getByRole('complementary', { name: '会话列表' })
  has('桌面 220px 侧栏与壳层入口', await page.getByRole('heading', { name: 'Limpet', exact: true }).isVisible() &&
    await aside.getByRole('button', { name: '新建会话', exact: true }).isVisible() &&
    await aside.evaluate(el => el.clientWidth <= 220 && el.clientWidth >= 218))
  await checkTree(aside, '桌面')
  const childRow = aside.locator(childSelector)
  const title = childRow.locator('.session-name')
  const before = await title.boundingBox()
  const beforeWeight = await title.evaluate(el => getComputedStyle(el).fontWeight)
  await childRow.hover()
  const rowBox = await childRow.boundingBox()
  const more = await childRow.locator('.session-menu-trigger').boundingBox()
  const after = await title.boundingBox()
  const afterWeight = await title.evaluate(el => getComputedStyle(el).fontWeight)
  const moreBg = await childRow.locator('.session-menu-trigger').evaluate(el => getComputedStyle(el).backgroundColor)
  has('220px 悬停操作按钮居中、透明且不改字重不遮挡标题', before.x === after.x && before.width === after.width &&
    beforeWeight === afterWeight && moreBg === 'rgba(0, 0, 0, 0)' &&
    Math.abs((more.y + more.height / 2) - (rowBox.y + rowBox.height / 2)) <= 1 &&
    after.x + after.width <= more.x && await childRow.locator('.session-menu-trigger').evaluate(el =>
      document.elementFromPoint(el.getBoundingClientRect().left + 5, el.getBoundingClientRect().top + 5)?.closest('button') === el))
  const wsHeading = childRow.locator('xpath=ancestor::section[1]').locator('.workspace-heading')
  await wsHeading.hover()
  const wsMetrics = await wsHeading.evaluate(el => {
    const host = el.getBoundingClientRect()
    const mid = host.top + host.height / 2
    const btns = [...el.querySelectorAll('.workspace-actions > button')]
    return {
      count: btns.length,
      centered: btns.every(b => {
        const r = b.getBoundingClientRect()
        return r.height > 0 && Math.abs((r.top + r.height / 2) - mid) <= 1
      }),
    }
  })
  has('工作区悬停操作按钮垂直居中', wsMetrics.count >= 1 && wsMetrics.centered, JSON.stringify(wsMetrics))
  await aside.locator(childSelector + ' .session-entry').click()
  await waitBadge('已连接')
  await typeLine('cd ' + shq(LIMPET_HOME) + ' && ' + markLine('CHILD-DESKTOP'))
  has('桌面子终端正常输入', await markCount('CHILD-DESKTOP', 1) === 1)
  await until(async () => (await (await fetch(BASE + '/api/term')).json()).some(s => s.id === child && s.cwd.endsWith('/e2e-' + runToken)), '子终端 cd 未刷新')
  await page.getByRole('button', { name: '项目文件', exact: true }).click()
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const file = page.locator('.project-row').filter({ hasText: basename(markFile) })
  await file.click({ timeout: 6000 })
  await page.getByText('CHILD-DESKTOP', { exact: false }).filter({ visible: true }).first().waitFor({ timeout: 6000 })
  has('ProjectPanel 跟随子终端 cd 并打开实际标记文件', await page.locator('.project-panel-body').innerText().then(text => text.includes('CHILD-DESKTOP')))
  await page.getByRole('button', { name: '关闭项目面板' }).click()
  await aside.getByRole('button', { name: '收起侧边栏' }).click()
  has('Icon Rail 展示子项标记', await aside.locator(childSelector + ' .rail-child').isVisible())
  await narrow.close()

  page = await browser.newPage({ viewport: { width: 375, height: 812 }, isMobile: true, hasTouch: true })
  await page.goto(ORIGIN)
  await checkTree(page.locator('aside'), '375px 列表')
  await page.setViewportSize({ width: 360, height: 800 })
  await checkTree(page.locator('aside'), '360px 列表')
  await page.setViewportSize({ width: 375, height: 812 })
  await page.locator('li[data-session-id="' + parent + '"] .session-entry').click()
  await waitBadge('已连接')
  await page.getByRole('button', { name: '切换会话' }).click()
  const menu = page.locator('[id$="-quick-switch"]:popover-open')
  await checkTree(menu, '375px 快速切换')
  await page.setViewportSize({ width: 360, height: 800 })
  await checkTree(menu, '360px 快速切换')
  await page.setViewportSize({ width: 375, height: 812 })
  await menu.locator(childSelector).click()
  await page.locator('main[data-terminal-active=true]' + childSelector + ' [data-status=connected]').waitFor()
  await page.locator('main[data-terminal-active=true] .terminal-frame').tap({ position: { x: 140, y: 160 } })
  await typeLine(markLine('CHILD-MOBILE'))
  has('手机切换至子终端后输入正常', await markCount('CHILD-MOBILE', 1) === 1)
  await page.close()

  console.log('HC 跨端已读')
  const done = name => runTerminal('--name', name, '--parent', parent, '--no-notify', '/bin/sh', '-c',
    String.raw`printf '\033]7501;state=working\033\\'; sleep .3; printf '\033]7501;state=done\033\\'; exec /bin/cat`)
  const opened = done('opened')
  const remote = done('remote')
  const completed = async id => until(() => {
    const term = hc('get', id)
    return term.status?.state === 'done' && term.turn > 0 && term.turn
  }, '缺少真实 done 轮次 ' + id)
  const openedTurn = await completed(opened)
  const remoteTurn = await completed(remote)
  page = await browser.newPage({ viewport: { width: 1100, height: 720 } })
  await page.addInitScript(() => {
    localStorage.setItem('limpet.sidebar-layout', JSON.stringify({ width: 220, collapsed: false }))
    window.sweeps = 0
    document.addEventListener('animationstart', e => {
      if (e.target.matches('.status-ring .new-check')) window.sweeps++
    }, true)
  })
  await page.goto(ORIGIN)
  const unreadRow = id => page.locator('li[data-session-id="' + id + '"][data-unread=true]')
  for (const id of [opened, remote]) await unreadRow(id).waitFor({ timeout: 4000 })
  has('首屏两个历史未读显示绿点、无完成动画',
    await page.locator('.status-ring .new-check').count() === 0 && await page.evaluate(() => !window.sweeps) &&
    (await Promise.all([opened, remote].map(id => unreadRow(id).locator('.dot-unread').evaluate(el => {
      const sample = document.createElement('span')
      sample.style.background = 'var(--limpet-accent)'
      el.after(sample)
      const green = getComputedStyle(el).backgroundColor === getComputedStyle(sample).backgroundColor
      sample.remove()
      return green && el.clientWidth > 0
    })))).every(Boolean))
  has('220px 子终端名称和完成绿点同排且可读', await unreadRow(opened).evaluate(el => {
    const name = el.querySelector('.session-name')
    const badge = el.querySelector('.status-ring')
    const text = name.getBoundingClientRect()
    const ring = badge.getBoundingClientRect()
    return el.dataset.child === 'true' && badge.getAttribute('aria-label') === '已完成' &&
      [el, name, badge].every(node => node.scrollWidth <= node.clientWidth && node.clientWidth > 0) &&
      text.right <= ring.left && Math.abs(text.y + text.height / 2 - ring.y - ring.height / 2) < 1
  }))
  const statusRing = id => page.locator('li[data-session-id="' + id + '"] .status-ring')
  hc('label', remote, 'herdr.seen=' + remoteTurn)
  await unreadRow(remote).waitFor({ state: 'detached', timeout: 3000 })
  has('桌面已读推送后仅对应绿点清除为空白空闲态', await statusRing(remote).count() === 0 && await unreadRow(opened).isVisible())
  await unreadRow(opened).locator('.session-entry').click()
  await waitBadge('已连接')
  await until(() => hc('get', opened).labels['herdr.seen'] === String(openedTurn), '网页未回写实际 turn')
  await page.mouse.move(500, 300)
  const refreshed = page.waitForResponse(ORIGIN + '/api/term')
  await page.getByRole('button', { name: '刷新列表' }).click()
  const rows = await (await refreshed).json()
  has('网页查看后 hc get 确认已读轮次且已附着保持空白无状态环', rows.some(row => row.id === opened && row.attached) &&
    await unreadRow(opened).count() === 0 && await statusRing(opened).count() === 0)
  await page.close()

  console.log('HC 模板')
  runTerminal('--cwd', '/tmp', '/bin/sh', '-i')
  const templates = await (await fetch(BASE + '/api/templates')).json()
  has('API 返回临时模板', templates.some(entry => entry.name === 'e2e-shell' && entry.description === 'E2E shell'))
  page = await browser.newPage()
  await page.goto(ORIGIN)
  await page.getByRole('button', { name: '更多新建选项' }).click()
  await page.locator('.action-popover:popover-open').getByText('e2e-shell').click()
  const dialog = page.getByRole('dialog', { name: '新建会话' })
  await dialog.getByRole('combobox', { name: 'hc 模板' }).selectOption('e2e-shell')
  has('模板支持初始任务', await dialog.getByLabel('初始任务').isVisible())
  const created = page.waitForResponse(r => r.url() === ORIGIN + '/api/term' && r.request().method() === 'POST')
  verifyCore()
  await dialog.getByRole('button', { name: '确定' }).click()
  const response = await created
  const result = await response.json()
  assert.ok(response.ok(), JSON.stringify(result))
  const id = remember(result.id)
  await waitBadge('已连接')
  has('网页创建并打开指定模板终端', hc('get', id).template === 'e2e-shell' &&
    await page.locator('main[data-terminal-active=true]').getAttribute('data-session-id') === id)

  const workspace = page.locator('section[data-workspace-key="/tmp"]')
  await workspace.locator('.workspace-heading').hover()
  const delayed = Promise.withResolvers()
  const started = Promise.withResolvers()
  await page.route(ORIGIN + '/api/term', async route => {
    if (route.request().method() !== 'POST') return route.fallback()
    started.resolve()
    await delayed.promise
    await route.fulfill({ json: result })
  })
  await page.locator('aside .sidebar-create button').first().click()
  await started.promise
  await workspace.locator('.workspace-heading').hover()
  await workspace.getByRole('button', { name: '在此工作区新建：tmp' }).click()
  await page.locator('.action-popover:popover-open').getByRole('button', { name: 'e2e-shell' }).click()
  const task = 'echo manual-task'
  await dialog.getByLabel('初始任务').fill(task)
  has('快捷菜单带入模板与工作目录', await dialog.getByLabel('工作目录').inputValue() === '/tmp' &&
    await dialog.getByRole('combobox').inputValue() === 'e2e-shell')
  // 模拟上游首条任务未送达，仅检查前端，不向 Shell 投递这条任务。
  let posts = 0
  await page.route(ORIGIN + '/api/term', async route => {
    if (route.request().method() !== 'POST') return route.continue()
    posts++
    assert.deepEqual(route.request().postDataJSON(), { cwd: '/tmp', template: 'e2e-shell', task })
    await route.fulfill({ json: { ...result, firstMessage: { sent: false, reason: 'busy' } } })
  })
  await dialog.getByRole('button', { name: '确定' }).click()
  const notice = page.getByRole('dialog', { name: '初始任务未送达' })
  await notice.waitFor({ timeout: 4000 })
  const late = page.waitForResponse(r => r.request().method() === 'POST' && r.url() === ORIGIN + '/api/term')
  delayed.resolve()
  await (await late).finished()
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  has('并发快建返回后未送达弹窗仍打开', await notice.isVisible())
  has('模拟未送达后展示原因并保留原文和复制入口，仅创建一次', posts === 1 &&
    await notice.getByRole('alert').textContent() === 'busy' &&
    await notice.getByRole('textbox').inputValue() === task && await notice.getByRole('button', { name: '复制' }).isVisible())
  await page.close()
}

async function sidebarScenarios(browser) {
  console.log('侧栏树、活动时间、折叠持久化与触控排序')
  const project = join(LIMPET_HOME, 'sidebar')
  const tools = join(LIMPET_HOME, 'tools')
  mkdirSync(project)
  mkdirSync(tools)
  // 只运行隔离 shell，用带命令名的链接提供图标样本，不启动实际 Agent。
  for (const command of ['agy', 'codex', 'claude', 'omp']) symlinkSync('/bin/sh', join(root, command))
  const osc = state => String.raw`printf '\033]7501;state=${state}\033\\'`
  const agent = (cwd, name, command, state, parent) => runTerminal('--cwd', cwd, '--name', name,
    ...(parent ? ['--parent', parent, '--no-notify'] : []), join(root, command), '-c',
    `${osc('working')}; sleep .15; ${osc(state)}; read line; ${osc('working')}; read line; ${osc('done')}; read line`)
  const log = runTerminal('--cwd', project, '--name', 'service-log', '/bin/sh', '-c',
    'while :; do echo log-output; sleep .15; done')
  const desktop = () => browser.newPage({ viewport: { width: 1100, height: 670 }, deviceScaleFactor: 2 })
  page = await desktop()
  const row = id => page.locator(`li[data-session-id="${id}"]`)
  const button = name => page.getByRole('button', { name, exact: true })
  const terms = async () => (await fetch(BASE + '/api/term')).json()
  let live = false
  let frames = 0
  page.on('websocket', socket => {
    if (!socket.url().endsWith('/api/ws/term/' + log)) return
    socket.on('framereceived', ({ payload }) => {
      if (typeof payload === 'string' && JSON.parse(payload).type === 'live') live = true
      if (live && Buffer.isBuffer(payload) && payload.includes('log-output')) frames++
    })
  })
  await page.goto(ORIGIN)
  await row(log).locator('.session-entry').click()
  await waitBadge('已连接')
  await until(() => frames > 0, '旧会话未进入 live 输出')
  const baseline = (await terms()).find(item => item.id === log)
  const newer = runTerminal('--cwd', project, '--name', 'review-api', '/bin/sh', '-i')
  const start = frames
  await until(() => frames >= start + 3, '新会话创建后未收到连续日志')
  const list = await terms()
  const old = list.find(item => item.id === log)
  await button('刷新列表').click()
  await row(newer).waitFor()
  has('持续下行不更新活动时间，默认排序保持新会话在前', old.attached && old.lastActive === baseline.lastActive &&
    Date.parse(old.lastActive) < Date.parse(list.find(item => item.id === newer).lastActive) &&
    await row(newer).evaluate((el, log) => el.nextElementSibling?.dataset.sessionId === log, log))
  await page.close()

  const blocked = agent(tools, 'approval', 'omp', 'blocked')
  agent('/tmp', 'failed-check', 'claude', 'error')
  const parent = agent(project, 'check-current-service-status', 'agy', 'working')
  const done = agent(project, 'review-route2', 'codex', 'done', parent)
  const child = runTerminal('--cwd', project, '--name', 'demo-child', '--parent', parent, '--no-notify', '/bin/sh', '-i')
  await until(() => hc('get', done).turn && hc('get', blocked).status?.state === 'blocked', '未收到完成或阻塞状态')
  const aside = () => page.getByRole('complementary', { name: '会话列表' })
  const group = id => row(id).locator('xpath=ancestor::section[1]')
  const capture = async (name, target = aside()) => {
    if (!SHOTS) return
    await page.evaluate(() => document.fonts.ready)
    await target.screenshot({ path: join(SHOTS, 'actual-' + name + '.png'), animations: 'disabled' })
  }
  page = await desktop()
  await page.addInitScript(() => localStorage.setItem('limpet.sidebar-layout', JSON.stringify({ width: 260, collapsed: false })))
  await page.goto(ORIGIN)
  await row(done).locator('.dot-unread').waitFor({ timeout: 6000 })
  await row(parent).locator('.session-entry').click()
  await waitBadge('已连接')
  await page.mouse.move(600, 400)
  const iconCheck = await page.evaluate(({ parentId, doneId, blockedId, childId }) => {
    const imgOk = id => {
      const el = document.querySelector(`li[data-session-id="${id}"] .harness-icon`)
      return el?.tagName === 'IMG' && el.complete && el.naturalWidth > 0 && el.dataset.icon
    }
    const maskOk = id => {
      const el = document.querySelector(`li[data-session-id="${id}"] .harness-icon`)
      const mask = el ? (getComputedStyle(el).maskImage || getComputedStyle(el).webkitMaskImage) : ''
      return el?.tagName === 'SPAN' && mask.includes('url(') && el.dataset.icon
    }
    return {
      agy: imgOk(parentId),
      codex: imgOk(doneId),
      omp: maskOk(blockedId),
      shell: maskOk(childId),
      idleRings: document.querySelectorAll(`li[data-session-id="${childId}"] .status-ring`).length,
    }
  }, { parentId: parent, doneId: done, blockedId: blocked, childId: child })
  has('Herdr 官方 Harness 图标渲染正常且空闲行无状态环',
    iconCheck.agy === 'antigravity' && iconCheck.codex === 'codex' &&
    iconCheck.omp === 'omp' && iconCheck.shell === 'shell' && iconCheck.idleRings === 0,
    JSON.stringify(iconCheck))
  await capture('desktop-dark-260')
  await button('切换浅色模式').click()
  await capture('desktop-light-260')
  await button('切换深色模式').click()
  await aside().locator('section[data-workspace-key="/tmp"] .workspace-toggle').click()
  await button('收起侧边栏').click()
  has('Rail 保留折叠组色块、子项折线和未读角标', await aside().locator('.rail-folder .ws-swatch').isVisible() &&
    await aside().locator(`[data-session-id="${done}"] .rail-child`).isVisible() &&
    await aside().locator(`[data-session-id="${done}"] .dot-unread`).isVisible())
  await page.mouse.move(600, 400)
  await capture('rail-56')
  await page.close()

  page = await desktop()
  await page.addInitScript(() => localStorage.setItem('limpet.sidebar-layout', JSON.stringify({ width: 220, collapsed: false })))
  await page.goto(ORIGIN)
  await row(parent).locator('.session-entry').click()
  await waitBadge('已连接')
  await page.mouse.move(600, 400)
  await checkWorkspaceGeometry(page, '220px fine')
  await capture('038-desktop-220-dark')
  await button('切换浅色模式').click()
  await capture('038-desktop-220-light')
  await button('切换深色模式').click()
  await button('更多新建选项').click()
  await page.locator('.action-popover:popover-open').getByText('e2e-shell').waitFor()
  await capture('038-header-menu', page)
  await page.keyboard.press('Escape')
  await capture('desktop-narrow-220')
  const key = await group(parent).getAttribute('data-workspace-key')
  assert.ok(key && key !== '/tmp')
  await button('收起全部工作区').click()
  await page.mouse.move(600, 400)
  const allClosed = async () => await button('展开全部工作区').isVisible() &&
    await aside().locator('.workspace-toggle[aria-expanded=true]').count() === 0 &&
    await aside().locator('.session-row:visible').count() === 0
  has('收起全部不反弹，工作区按优先级显示提醒', await allClosed() &&
    await group(parent).locator('.workspace-dot[data-session-status=working]').isVisible() &&
    await group(blocked).locator('.workspace-dot[data-session-status=blocked]').isVisible())
  await capture('desktop-narrow-220-collapsed')
  await page.reload()
  await row(parent).waitFor({ state: 'attached' })
  has('刷新后动态工作区仍保持折叠', await allClosed() &&
    await page.evaluate(key => JSON.parse(localStorage.getItem('limpet.collapsed-workspaces')).includes(key), key))
  await button('展开全部工作区').click()
  has('展开全部恢复会话', await button('收起全部工作区').isVisible() && await row(parent).isVisible() &&
    await aside().locator('.workspace-toggle[aria-expanded=false]').count() === 0)
  await row(parent).locator('.session-entry').click()
  await waitBadge('已连接')
  await button('收起全部工作区').click()
  await page.setViewportSize({ width: 375, height: 812 })
  await button('切换会话').click()
  await page.locator(`.terminal-switcher:popover-open [data-session-id="${blocked}"]`).click()
  await waitBadge('已连接')
  await page.setViewportSize({ width: 1100, height: 670 })
  has('切换会话只自动展开目标工作区', await row(blocked).isVisible() && !await row(parent).isVisible())
  await group(blocked).locator('.workspace-toggle').click()
  await page.locator('main[data-terminal-active=true] .xterm-helper-textarea').focus()
  const previousTurn = hc('get', blocked).turn
  await typeLine('resume')
  await until(() => hc('get', blocked).status?.state === 'working', '未进入新一轮工作')
  await typeLine('finish')
  await row(blocked).locator('.new-check').waitFor({ state: 'attached', timeout: 4000 })
  has('当前会话完成高亮期间折叠组不误报未读', hc('get', blocked).turn > previousTurn &&
    !await group(blocked).locator('.workspace-dot').isVisible() &&
    await row(blocked).getAttribute('data-unread') === null)
  await page.close()

  const mobile = () => browser.newPage({ viewport: { width: 375, height: 812 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 })
  page = await mobile()
  await page.goto(ORIGIN)
  await row(child).waitFor()
  await checkWorkspaceGeometry(page, '375px coarse')
  await capture('038-mobile-375')
  await page.setViewportSize({ width: 360, height: 800 })
  await checkWorkspaceGeometry(page, '360px coarse')
  await page.setViewportSize({ width: 375, height: 812 })
  await capture('mobile-375')
  const handle = row(parent).locator('.drag-handle')
  const grip = await handle.boundingBox()
  const menu = row(parent).locator('.session-menu-trigger')
  const wsGrip = await group(parent).locator('.workspace-heading .drag-handle').boundingBox()
  const ringX = async id => (await row(id).locator('.status-ring').boundingBox()).x
  has('375px 手柄热区和顺序正确，活跃子项状态对齐，空闲子项空白，tmp 工作区可拖', grip.width >= 32 && grip.height >= 40 &&
    wsGrip.width >= 32 && wsGrip.height >= 38 && grip.x + grip.width <= (await menu.boundingBox()).x &&
    await ringX(parent) === await ringX(done) && await row(child).locator('.status-ring').count() === 0 &&
    !await row(child).locator('.drag-handle').count() &&
    await page.locator('section[data-workspace-key="/tmp"] .workspace-heading .drag-handle').isVisible())
  await menu.tap()
  has('触屏菜单不打开会话', await aside().locator('.action-popover:popover-open').isVisible() && await row(child).isVisible())
  await page.keyboard.press('Escape')
  await row(parent).locator('.session-entry').tap()
  await waitBadge('已连接')
  await button('切换会话').tap()
  const switcher = page.locator('.terminal-switcher:popover-open')
  await switcher.waitFor()
  await capture('mobile-375-quick-switch', page)
  await switcher.getByRole('button', { name: '返回会话列表' }).tap()
  await handle.waitFor()
  const cdp = await page.context().newCDPSession(page)
  const from = await handle.boundingBox()
  const to = await row(log).boundingBox()
  const orderSaved = () => page.waitForResponse(response => response.url() === ORIGIN + '/api/order' &&
    response.request().method() === 'PUT', { timeout: 5000 })
  const saved = orderSaved()
  verifyCore()
  const x = from.x + from.width / 2
  for (const [type, y] of [['touchStart', from.y + 15], ['touchMove', from.y + 30], ['touchMove', to.y + to.height - 2], ['touchEnd']]) {
    await cdp.send('Input.dispatchTouchEvent', { type, touchPoints: y ? [{ x, y }] : [] })
  }
  const order = await (await saved).json()
  has('手柄拖父带子，不打开会话和菜单，持久化仅包含根', order.sessions[key].at(-1) === parent &&
    !order.sessions[key].includes(child) && await row(parent).isVisible() &&
    await row(parent).evaluate(el => el.nextElementSibling?.dataset.child === 'true') &&
    !await aside().locator('.action-popover:popover-open').count())
  await page.close()
  // 独立触屏上下文验证服务端持久化，避免沿用旧页面的乐观排序。
  page = await mobile()
  await page.goto(ORIGIN)
  await button('恢复按时间排序').waitFor()
  has('新页面手动根排序与子树仍保留', await row(parent).evaluate((el, log) =>
    el.previousElementSibling?.dataset.sessionId === log && el.nextElementSibling?.dataset.child === 'true', log))
  const restored = orderSaved()
  await button('恢复按时间排序').tap()
  assert.ok((await restored).ok())
  await page.close()
  for (const id of [...ids].reverse()) if (hc('get', id).state === 'live') hc('kill', id)
}

async function checkWorkspaceGeometry(pg, label) {
  const metrics = await pg.locator('aside.session-list').evaluate(async aside => {
    await document.fonts.ready
    const header = aside.querySelector('.sidebar-header')
    const coarse = matchMedia('(pointer: coarse)').matches
    const fits = node => node.scrollWidth <= node.clientWidth
    const aligned = (parent, controls) => {
      const outer = parent.getBoundingClientRect()
      let edge = outer.left
      for (const control of controls) {
        const box = control.getBoundingClientRect()
        if (!box.width) continue
        if (box.left < edge - 0.5 || box.right > outer.right + 0.5 ||
            Math.abs(box.top + box.height / 2 - outer.top - outer.height / 2) > 1) return false
        edge = box.right
      }
      return true
    }
    const buttons = [...header.querySelectorAll('button')].filter(node => node.offsetWidth)
    const rows = [...aside.querySelectorAll('.workspace-heading')]
    return {
      coarse, width: aside.offsetWidth, rows: rows.length,
      fits: [aside, header, header.querySelector('h1'), ...buttons, ...rows].every(fits),
      header: aligned(header, header.querySelectorAll('h1,.session-count,button')),
      targets: !coarse || buttons.every(button => button.offsetWidth >= 32 && button.offsetHeight >= 32),
      groups: rows.every(row => aligned(row, row.querySelectorAll(coarse
        ? 'h2,.workspace-actions > *' : '.workspace-actions > button'))),
    }
  })
  has(label + ' 顶栏和工作区行单行居中、无重叠、无溢出且热区足够',
    metrics.coarse === label.includes('coarse') && metrics.width === parseInt(label) &&
    metrics.rows > 0 && metrics.fits && metrics.header && metrics.targets && metrics.groups, JSON.stringify(metrics))
}

async function quickCreateScenarios(browser) {
  console.log('038 空列表、快建和实时目录迁移')
  page = await browser.newPage({ viewport: { width: 1100, height: 720 } })
  page.setDefaultTimeout(6000)
  const sidebar = page.locator('aside.session-list')
  const button = name => sidebar.getByRole('button', { name, exact: true })
  const more = button('更多新建选项')
  const menu = sidebar.locator('.action-popover:popover-open')
  const listURL = ORIGIN + '/api/term'
  const events = []
  page.on('websocket', socket => {
    if (socket.url().endsWith('/api/ws/events')) socket.on('framereceived', ({ payload }) => {
      const message = JSON.parse(payload)
      if (message.type === 'status') events.push(message)
    })
  })
  await page.goto(ORIGIN)
  await sidebar.getByText('还没有会话').waitFor()
  has('无活终端时无常驻组', !await sidebar.locator('.workspace-group').count())
  for (const failure of [false, true]) {
    if (failure) {
      for (const endpoint of ['templates', 'workspaces']) {
        await page.route(ORIGIN + '/api/' + endpoint, route => route.fulfill({ status: 503 }), { times: 1 })
      }
    }
    const loaded = page.waitForResponse(ORIGIN + '/api/templates')
    await more.press('Enter')
    const response = await loaded
    await menu.getByText('指定目录新建…').waitFor()
    has((failure ? '加载失败' : '无模板') + ' 时顶栏菜单保留预设与指定目录',
      (failure ? response.status() === 503 : (await response.json()).length === 0) &&
      !await menu.getByText('hc 模板').count() &&
      (await menu.locator('.harness-icon').evaluateAll(nodes => nodes.map(node => node.dataset.icon))).join() === 'shell,codex,antigravity')
    await page.keyboard.press('Escape')
    await page.waitForFunction(() => document.activeElement?.getAttribute('aria-label') === '更多新建选项')
    has('Escape 返回顶栏触发器', true)
  }
  const repo = join(root, 'checkout')
  const sub = join(repo, 'src')
  mkdirSync(sub, { recursive: true })
  execFileSync('git', ['init', '-q', repo], { env, stdio: 'ignore' })
  const create = async (trigger, label, cwd = '~') => {
    verifyCore()
    const pending = page.waitForResponse(r => r.url() === listURL && r.request().method() === 'POST')
    await trigger.click()
    const response = await pending
    assert.ok(response.ok())
    const id = remember((await response.json()).id)
    await page.locator(`main[data-session-id="${id}"][data-terminal-active=true] [data-status=connected]`).waitFor()
    has(label + ' 零弹窗直开 Shell 并接入', !await page.locator('dialog[open]').count() &&
      hc('get', id).cwd === (cwd === '~' ? homedir() : cwd) &&
      JSON.stringify(response.request().postDataJSON()) === JSON.stringify({ cwd, preset: 'shell' }))
    return id
  }
  const primary = button('新建会话')
  const first = await create(primary, '顶栏')
  const group = key => sidebar.locator(`section[data-workspace-key="${key}"]`)
  await group('').waitFor()
  const gate = Promise.withResolvers()
  await page.route(listURL, async route => {
    if (route.request().method() === 'GET') await gate.promise
    await route.continue()
  })
  try {
    await page.locator('main[data-terminal-active=true] .xterm-helper-textarea').focus()
    await typeLine('cd ' + shq(sub))
    await group(repo).locator(`li[data-session-id="${first}"]`).waitFor()
    has('暂停列表轮询后 WS 推送 Git 根并迁出主目录',
      events.some(event => event.id === first && event.workspace === repo && event.cwd === sub && event.cmd) &&
      !await group('').count())
  } finally {
    gate.resolve()
    await page.unroute(listURL)
  }
  await typeLine('exit')
  await waitBadge('会话已结束')
  await group(repo).waitFor({ state: 'detached' })
  has('最后一个终端退出后分组消失', true)
  await page.locator('.terminal-ended-banner button').click()
  await create(page.locator('main').getByRole('button', { name: '新建会话', exact: true }), '桌面空态')
  await group('').locator('.workspace-heading').hover()
  const homeCreate = group('').locator('.workspace-menu-trigger')
  let posts = 0
  const hold = Promise.withResolvers()
  const received = page.waitForRequest(r => r.url() === listURL && r.method() === 'POST')
  await page.route(listURL, async route => {
    if (route.request().method() === 'POST') {
      posts++
      await hold.promise
    }
    await route.continue()
  })
  await homeCreate.click()
  const created = create(menu.getByText('Shell', { exact: true }), '主目录行')
  try {
    await received
    await primary.evaluate(button => button.click())
    has('主目录行和顶栏共享在途防重', await primary.isDisabled() && await homeCreate.isDisabled() && posts === 1)
  } finally {
    hold.resolve()
  }
  await created
  assert.equal(posts, 1)
  await page.unroute(listURL)
  await button('收起侧边栏').click()
  await create(primary, 'Rail')
  await button('展开侧边栏').click()
  runTerminal('--cwd', sub, '/bin/sh', '-i')
  await more.click()
  await create(menu.getByText(repo, { exact: true }), '最近目录', repo)
  await group(repo).locator('.workspace-heading').hover()
  await group(repo).locator('.workspace-menu-trigger').click()
  has('工作区预设含图标且不显示冗余表单入口',
    await menu.locator('.harness-icon').count() === 3 && !await menu.getByText('自定义新建…').count())
  await create(menu.getByText('Shell', { exact: true }), '仓库行', repo)
  await page.close()
  for (const id of ids) if (hc('get', id).state === 'live') hc('kill', id)
}

async function workspaceScenarios(browser) {
  console.log('038 跨组目标、确认冻结和 tmp 排序')
  const parent = runTerminal('--cwd', root, '--name', 'external-parent', '/bin/sh', '-i')
  const child = runTerminal('--cwd', '/tmp', '--name', 'linked-child', '--parent', parent, '--no-notify', '/bin/sh', '-i')
  const independent = runTerminal('--cwd', '/tmp', '--name', 'standalone', '/bin/sh', '-i')
  const section = key => page.locator(`section[data-workspace-key="${key}"]`)
  const confirm = () => page.getByRole('dialog', { name: '关闭全部会话' })
  async function closeMenu(group) {
    await group.locator('.workspace-heading').hover()
    await group.locator('.workspace-actions-trigger').click()
    await page.locator('.action-popover:popover-open').getByText('关闭全部会话').click()
    await confirm().waitFor()
  }
  page = await browser.newPage({ viewport: { width: 1100, height: 720 }, hasTouch: true })
  await page.addInitScript(() => localStorage.setItem('limpet.sidebar-layout', JSON.stringify({ width: 220, collapsed: false })))
  await page.goto(ORIGIN)
  await section(root).locator(`li[data-session-id="${child}"]`).waitFor()
  await checkWorkspaceGeometry(page, '220px coarse')
  await closeMenu(section(root))
  has('异组子终端随父展示但确认明确排除', (await confirm().innerText()).includes('不在关闭范围内'))
  await confirm().getByText('取消').click()
  await closeMenu(section('/tmp'))
  has('按自身工作区冻结并列出在别组展示的目标', (await confirm().innerText()).includes('全部 2 个') &&
    (await confirm().innerText()).includes('linked-child'))
  hc('kill', child)
  await confirm().getByText('刷新会话').waitFor()
  const replacement = runTerminal('--cwd', '/tmp', '--name', 'replacement', '/bin/sh', '-i')
  await section('/tmp').locator(`li[data-session-id="${replacement}"]`).waitFor()
  has('同数换人仍禁止确认', await confirm().getByText('确认关闭').isDisabled() &&
    hc('get', independent).state === 'live' && hc('get', replacement).state === 'live')
  await confirm().getByText('刷新会话').click()
  has('刷新目标集后可重新确认', await confirm().getByText('确认关闭').isEnabled())
  hc('kill', replacement)
  hc('kill', independent)
  await confirm().getByText(/工作区已消失/).waitFor()
  has('组消失后仅可取消', await confirm().getByText('确认关闭').isDisabled() &&
    !await confirm().getByText('刷新会话').count())
  await page.close()

  for (const touch of [false, true]) {
    const id = runTerminal('--cwd', '/tmp', '/bin/sh', '-i')
    page = await browser.newPage(touch
      ? { viewport: { width: 375, height: 812 }, isMobile: true, hasTouch: true }
      : { viewport: { width: 1100, height: 720 } })
    page.setDefaultTimeout(6000)
    await page.goto(ORIGIN)
    const group = section('/tmp')
    await group.locator(`li[data-session-id="${id}"]`).waitFor()
    const label = touch ? '触屏' : '桌面'
    has(label + ' tmp 标题和红色色块', await group.locator('h2 bdi').innerText() === 'tmp' &&
      await group.locator('.ws-swatch').evaluate(el => getComputedStyle(el).backgroundColor === 'rgb(220, 38, 38)'))
    const before = await page.locator('section[data-workspace-key]').evaluateAll(nodes => nodes.map(el => el.dataset.workspaceKey))
    const index = before.indexOf('/tmp')
    const from = await group.locator(touch ? '.workspace-heading .drag-handle' : '.workspace-heading').boundingBox()
    const target = await section(before[index === 0 ? 1 : 0]).boundingBox()
    const x = from.x + from.width / 2
    const y = from.y + from.height / 2
    const end = index === 0 ? target.y + target.height - 1 : target.y + 1
    const saved = page.waitForResponse(r => r.url() === ORIGIN + '/api/order' && r.request().method() === 'PUT')
    if (touch) {
      const cdp = await page.context().newCDPSession(page)
      for (const [type, point] of [['touchStart', y], ['touchMove', (y + end) / 2], ['touchMove', end], ['touchEnd']]) {
        await cdp.send('Input.dispatchTouchEvent', { type, touchPoints: point ? [{ x, y: point }] : [] })
      }
    } else {
      await page.mouse.move(x, y)
      await page.mouse.down()
      await page.mouse.move(x, end, { steps: 6 })
      await page.mouse.up()
    }
    const order = await (await saved).json()
    has(label + ' tmp 拖拽写入目标位置', order.workspaces.indexOf('/tmp') === (index === 0 ? 1 : 0))
    await group.locator('.workspace-toggle').click()
    await closeMenu(group)
    const closed = page.waitForResponse(ORIGIN + '/api/workspaces/close')
    await confirm().getByText('确认关闭').click()
    const response = await closed
    const body = await response.json()
    await confirm().waitFor({ state: 'hidden' })
    await group.waitFor({ state: 'detached' })
    const persisted = await (await fetch(BASE + '/api/order')).json()
    has(label + ' 关闭 tmp 后组、排序及折叠记录消失', response.ok() && body.removed &&
      body.closedIds.join() === id && !('workspaces' in body) && !persisted.workspaces.includes('/tmp') &&
      await page.evaluate(() => !JSON.parse(localStorage.getItem('limpet.collapsed-workspaces') || '[]').includes('/tmp')))
    await page.close()
  }
  hc('kill', parent)
  const reset = await fetch(BASE + '/api/order', { method: 'PUT', body: JSON.stringify({ workspaces: [], sessions: {} }) })
  assert.ok(reset.ok)
}

async function forkScenarios(browser) {
  console.log('039 Fork 双轨树、详情、排序与关闭重挂')
  const { DatabaseSync } = await import('node:sqlite')
  const cwd = join(LIMPET_HOME, 'fork-project')
  const conversations = join(env.LIMPET_ANTIGRAVITY_DIR, 'conversations')
  mkdirSync(conversations, { recursive: true })
  mkdirSync(cwd)
  const script = join(root, 'agy.js')
  writeFileSync(script, String.raw`
    // Node 24 names the main thread MainThread. Preserve argv for the node + agy.js probe.
    require("node:fs").writeFileSync("/proc/self/comm", "node")
    if (process.argv.includes('--working')) process.stdout.write('\x1b]7501;state=working\x1b\\')
    process.stdin.resume()
  `)
  const family = []
  function conversation(name, ancestors = [], working = false) {
    const sid = crypto.randomUUID()
    const db = new DatabaseSync(join(conversations, sid + '.db'))
    try {
      db.exec('PRAGMA journal_mode=WAL; CREATE TABLE parent_references(idx INTEGER PRIMARY KEY, data BLOB)')
      const insert = db.prepare('INSERT INTO parent_references VALUES(?, ?)')
      ancestors.forEach((ancestor, index) => insert.run(index, Buffer.from('\x32\x24' + ancestor)))
    } finally {
      db.close()
    }
    const id = runTerminal('--cwd', cwd, '--name', name, '--', process.execPath, script,
      '--conversation', sid, ...(working ? ['--working'] : []))
    family.push({ id, sid, ancestors })
    return sid
  }

  const other = runTerminal('--cwd', cwd, '--name', 'notes', '/bin/cat')
  const rootSid = conversation('review')
  const parent = family[0].id
  const helper = runTerminal('--cwd', cwd, '--name', 'logs', '--parent', parent, '--no-notify', '/bin/cat')
  const firstSid = conversation('api', [rootSid])
  const grandSid = conversation('diff', [rootSid, firstSid])
  conversation('fix', [rootSid, firstSid, grandSid], true)
  conversation('layout', [rootSid])
  const [, first, grand, deep, last] = family
  const renamed = await fetch(BASE + '/api/term/' + last.id + '/rename', {
    method: 'POST', body: JSON.stringify({ name: 'Review the sidebar layout across desktop and mobile displays' }),
  })
  assert.ok(renamed.ok)
  const expected = [parent, helper, first.id, grand.id, deep.id, last.id, other]
  const key = '~/' + cwd.slice(homedir().length + 1)
  const terms = async () => (await fetch(BASE + '/api/term')).json()
  const rows = await until(async () => {
    const list = await terms()
    return family.every(({ id }) => list.some(row => row.id === id && row.harness === 'agy')) &&
      list.some(row => row.id === deep.id && row.status?.state === 'working') && list
  }, '未识别隔离 agy 进程或工作状态')
  for (const { id, sid, ancestors } of family) {
    const item = rows.find(row => row.id === id)
    assert.equal(item.workspace, key)
    assert.equal(item.harness, 'agy')
    assert.equal(item.conversationId, sid)
    assert.deepEqual(item.forkAncestors ?? [], ancestors)
    assert.equal(item.parent, undefined)
  }
  assert.equal(rows.find(row => row.id === helper).parent, parent)
  has('039 真实 core 与隔离 SQLite 投影匹配', true)

  const row = id => page.locator(`aside li[data-session-id="${id}"]`)
  const group = () => page.locator(`aside section[data-workspace-key="${key}"]`)
  const aside = () => page.locator('aside.session-list')
  const desktop = async (width, hasTouch = false) => {
    page = await browser.newPage({ viewport: { width: 1100, height: 680 }, hasTouch, deviceScaleFactor: 2 })
    await page.addInitScript(width => localStorage.setItem('limpet.sidebar-layout', JSON.stringify({ width, collapsed: false })), width)
    await page.goto(ORIGIN)
    await row(deep.id).waitFor()
    assert.equal(await aside().evaluate(el => el.offsetWidth), width)
  }
  async function capture(name) {
    if (SHOTS) await aside().screenshot({ path: join(SHOTS, 'actual-039-' + name + '.png'), animations: 'disabled' })
  }
  async function checkTree(container, label, quick = false) {
    const metrics = await container.evaluate(async (host, { expected, quick }) => {
      await document.fonts.ready
      const rows = expected.map(id => host.querySelector(`[data-session-id="${id}"]`))
      const list = rows[0].closest('ul')
      const order = [...list.querySelectorAll('[data-session-id]')].map(el => el.dataset.sessionId)
      const fits = el => el.scrollWidth <= el.clientWidth
      const center = el => {
        const rect = el.getBoundingClientRect()
        return rect.left + rect.width / 2
      }
      const coarse = matchMedia('(pointer: coarse)').matches
      const narrow = !quick && host.clientWidth <= 236
      const edge = el => [...el.querySelectorAll('.tree-line')].at(-1)
      const helper = getComputedStyle(edge(rows[1]), '::before')
      const fork = getComputedStyle(edge(rows[2]), '::before')
      const elbow = getComputedStyle(edge(rows[5]), '::before')
      const aligned = [[0, 1], [0, 2], [2, 3], [3, 4]].every(([parent, child]) =>
        Math.abs(center(rows[parent].querySelector('.harness-icon,.fork-icon')) - center(edge(rows[child]))) < 1)
      const geometry = rows.map((el, index) => {
        const name = el.querySelector('.session-name')
        const time = el.querySelector('time')
        const controls = el.querySelectorAll('.session-name,time,.status-ring,.drag-placeholder,.drag-handle,.session-menu-trigger')
        const rect = el.getBoundingClientRect()
        let right = rect.left
        const clear = [...controls].every(control => {
          const box = control.getBoundingClientRect()
          if (!box.width || getComputedStyle(control).opacity === '0') return true
          const ok = box.left >= right - 0.5 && box.right <= rect.right + 0.5 &&
            Math.abs(box.top + box.height / 2 - rect.top - rect.height / 2) < 1
          right = box.right
          return ok
        })
        const style = getComputedStyle(name)
        const icon = el.querySelector('.fork-icon')
        return {
          depth: Number(el.dataset.depth), track: edge(el).dataset.track, child: el.dataset.child === 'true',
          fork: el.dataset.fork === 'true', branch: !!icon && icon.getBoundingClientRect().width === 15,
          clear, fits: fits(el) && fits(el.querySelector('.tree-entry') ?? el),
          title: style.whiteSpace === 'nowrap' && name.clientWidth > 0 &&
            (index === 5 ? !fits(name) && style.textOverflow === 'ellipsis' : fits(name)),
          height: rect.height, font: parseFloat(style.fontSize), time: !!time?.offsetWidth,
        }
      })
      return { order, geometry, aligned, coarse, narrow, fits: fits(host) && fits(list),
        tracks: edge(rows[1]).dataset.branch === 'tee' && helper.width === '1px' && fork.width === '1.5px' &&
          helper.backgroundColor !== fork.backgroundColor && elbow.borderLeftColor === fork.backgroundColor &&
          elbow.borderBottomColor === fork.backgroundColor && parseFloat(elbow.borderLeftWidth) * new DOMMatrixReadOnly(elbow.transform).a === 1.5 }
    }, { expected, quick })
    assert.deepEqual(metrics.order, expected)
    assert.deepEqual(metrics.geometry.map(item => item.depth), [0, 1, 1, 2, 3, 1, 0])
    assert.deepEqual(metrics.geometry.map(item => item.track), ['workspace', 'helper', 'fork', 'fork', 'fork', 'fork', 'workspace'])
    assert.ok(metrics.aligned && metrics.tracks && metrics.fits, label + JSON.stringify(metrics))
    for (const item of metrics.geometry) {
      const fork = item.track === 'fork'
      const helper = item.track === 'helper'
      assert.ok(item.clear && item.fits && item.title, label + JSON.stringify(item))
      assert.equal(item.child, item.depth > 0)
      assert.equal(item.fork, fork)
      assert.equal(item.branch, fork)
      assert.equal(item.font, (metrics.coarse ? 13.5 : 13) - (helper ? 0.5 : 0))
      if (!quick) {
        assert.equal(item.height, (metrics.coarse ? 40 : 30) - (helper ? 2 : 0))
        assert.equal(item.time, !helper && !(item.child && metrics.narrow))
      }
    }
    has('039 ' + label + ' 双轨顺序、颜色线宽、图标对齐与单行布局', true)
  }

  await desktop(260)
  await checkTree(aside(), '260px 深色')
  await capture('desktop-260-dark')
  await page.getByRole('button', { name: '切换浅色模式' }).click()
  await checkTree(aside(), '260px 浅色')
  await capture('desktop-260-light')
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin: ORIGIN })
  await row(first.id).hover()
  await row(first.id).locator('.session-menu-trigger').click()
  await page.getByRole('button', { name: '会话详情', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '会话详情' })
  await dialog.getByText(firstSid, { exact: true }).waitFor()
  await dialog.getByRole('button', { name: '复制对话 ID' }).click()
  await dialog.getByText('已复制').waitFor()
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), firstSid)
  has('039 会话详情复制完整对话 ID', true)
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: '收起侧边栏' }).click()
  await page.mouse.move(600, 400)
  const rail = aside().locator(`[data-session-id="${deep.id}"][data-fork=true]`)
  await rail.waitFor()
  assert.ok(await rail.evaluate(el => {
    const icon = el.querySelector('.fork-icon')
    const mark = el.querySelector('.rail-child')
    const sidebar = el.closest('aside')
    return sidebar.offsetWidth === 56 && [sidebar, el, el.parentElement].every(node => node.scrollWidth <= node.clientWidth) &&
      icon.getBoundingClientRect().width === 18 && mark.offsetWidth > 0 &&
      getComputedStyle(mark).borderLeftColor === getComputedStyle(icon).color
  }))
  has('039 Rail 56px 强调色分支与折线', true)
  await capture('rail-56')
  await page.close()

  for (const touch of [false, true]) {
    await desktop(220, touch)
    assert.equal(await page.evaluate(() => matchMedia('(pointer: coarse)').matches), touch)
    await checkTree(aside(), touch ? '220px coarse' : '220px fine')
    if (!touch) await capture('desktop-220-dark')
    await page.close()
  }

  page = await browser.newPage({ viewport: { width: 375, height: 812 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 })
  await page.goto(ORIGIN)
  await row(deep.id).waitFor()
  await checkTree(aside(), '375px 列表')
  await capture('mobile-375')
  await page.setViewportSize({ width: 360, height: 800 })
  await checkTree(aside(), '360px 列表')
  await row(parent).locator('.session-entry').tap()
  await waitBadge('已连接')
  await page.getByRole('button', { name: '切换会话' }).tap()
  const menu = page.locator('[id$="-quick-switch"]:popover-open')
  await menu.waitFor()
  await menu.evaluate(el => Promise.all(el.getAnimations().map(animation => animation.finished)))
  await checkTree(menu, '360px 快速切换', true)
  await page.setViewportSize({ width: 375, height: 812 })
  await checkTree(menu, '375px 快速切换', true)
  await menu.getByText('返回会话列表').tap()
  await row(parent).waitFor()
  assert.equal(await group().locator('[data-child] .drag-handle').count(), 0)
  assert.equal(await group().locator('.drag-placeholder').count(), 5)
  const grip = await row(parent).locator('.drag-handle').boundingBox()
  const target = await row(other).boundingBox()
  const cdp = await page.context().newCDPSession(page)
  const saved = page.waitForResponse(r => r.url() === ORIGIN + '/api/order' && r.request().method() === 'PUT')
  for (const [type, y] of [['touchStart', grip.y + 12], ['touchMove', grip.y + 28], ['touchMove', target.y + target.height - 2], ['touchEnd']]) {
    await cdp.send('Input.dispatchTouchEvent', { type, touchPoints: y ? [{ x: grip.x + 12, y }] : [] })
  }
  assert.deepEqual((await (await saved).json()).sessions[key], [other, parent])
  const order = () => group().locator('li').evaluateAll(nodes => nodes.map(el => el.dataset.sessionId))
  assert.deepEqual(await order(), [other, ...expected.slice(0, -1)])
  has('039 拖家族根带走所有后代且仅持久化根', true)
  hc('kill', first.id)
  await row(first.id).waitFor({ state: 'detached' })
  assert.equal(await row(grand.id).getAttribute('data-depth'), '1')
  assert.equal(await row(deep.id).getAttribute('data-depth'), '2')
  hc('kill', parent)
  await row(parent).waitFor({ state: 'detached' })
  for (const id of [grand.id, last.id]) {
    assert.equal(await row(id).getAttribute('data-depth'), '0')
    assert.equal(await row(id).getAttribute('data-fork'), null)
  }
  assert.equal(await row(deep.id).getAttribute('data-depth'), '1')
  has('039 关闭中间父跳级，关闭顶层父后独立存活', true)
  await page.close()
  const reset = await fetch(BASE + '/api/order', { method: 'PUT', body: JSON.stringify({ workspaces: [], sessions: {} }) })
  assert.ok(reset.ok)
  for (const id of expected) if (hc('get', id).state === 'live') hc('kill', id)
}

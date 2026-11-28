// 服务方式验收（spec 005 验收 8、9）：server 作为 systemd 用户单元运行时，stop / restart / 被 kill -9
// 之后会话都存活并能在服务回来后接回；worker 始终在自己的单元里，Shell 的 PID 不变。
//
//   UNIT=limpet-verify BASE=http://127.0.0.1:13001 LIMPET_HOME=/tmp/limpet-verify-home node tests/limet-service-test.mjs
//
// UNIT 是被测服务的单元名（不带 .service）；BASE 与 LIMPET_HOME 必须与该服务的一致。
// 脚本会停、重启这个服务——不要对着正在使用的正式服务跑。
const { BASE, WS, LIMPET_HOME } = await import('./env.mjs')
const { execFileSync, spawnSync } = await import('node:child_process')
const { readFileSync, existsSync } = await import('node:fs')
const { join } = await import('node:path')
const { gunzipSync } = await import('node:zlib')
const unit = (process.env.UNIT || 'limpet-server').replace(/\.service$/, '')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
let pass = true
const has = (n, ok, d) => {
  console.log(`  [${ok ? '通过' : '失败'}] ${n}${ok ? '' : ' —— ' + (d ?? '')}`)
  if (!ok) pass = false
}
const systemctl = (...a) => execFileSync('systemctl', ['--user', ...a], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim()
const show = (u, prop) => systemctl('show', u, '-p', prop, '--value')
// is-active 在单元不活跃时按约定以非零退出码结束，状态要看 stdout。
const active = (u) => {
  const r = spawnSync('systemctl', ['--user', 'is-active', u], { encoding: 'utf8' })
  return r.stdout.trim() || `exit ${r.status}`
}
// 单元 active（Type=exec：进程已 exec）不等于已在监听——以 API 可达为准。
const waitUp = async () => {
  const t0 = Date.now()
  while (Date.now() - t0 < 15000) {
    try {
      if ((await fetch(`${BASE}/api/term`)).ok) return true
    } catch {}
    await sleep(100)
  }
  return false
}
// 录制已改为稳态快照（spec 011），不再逐批落原始字节。命令是否到达 Shell 改为
// 连接期间有界等待实时输出命中 marker：输入用拆参 printf 构造，完整 marker 只
// 出现在执行结果里，不被命令行回显误判。
const attach = (marker) =>
  new Promise((resolve) => {
    const at = Math.ceil(marker.length / 2)
    const head = marker.slice(0, at)
    const tail = marker.slice(at)
    const ws = new WebSocket(`${WS}/api/ws/term/${id}`)
    ws.binaryType = 'arraybuffer'
    const dec = new TextDecoder()
    let out = ''
    let ready = false
    let sent = false
    let settled = false
    const finish = (ok) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      try {
        ws.close()
      } catch {}
      resolve(ok)
    }
    const timer = setTimeout(() => finish(false), 6000)
    ws.onmessage = (e) => {
      if (typeof e.data === 'string') {
        if (JSON.parse(e.data).type === 'ready') ready = true
        return
      }
      out += dec.decode(e.data)
      if (ready && !sent) {
        sent = true
        ws.send(Buffer.from(`printf '%s%s\\n' '${head}' '${tail}'\r`))
        return
      }
      if (sent && out.includes(marker)) finish(true)
    }
    ws.onclose = () => finish(sent && out.includes(marker))
  })

// server 单元控制组里的 PID（不应出现 worker）
const serverCgroupPids = () => {
  const cg = show(`${unit}.service`, 'ControlGroup')
  const f = `/sys/fs/cgroup${cg}/cgroup.procs`
  return existsSync(f) ? readFileSync(f, 'utf8').trim().split('\n').filter(Boolean) : []
}
const shellPid = (workerPid) => Number(execFileSync('ps', ['-o', 'pid=', '--ppid', String(workerPid)]).toString().trim().split('\n')[0])
let id = 0
const listHas = async () => ((await (await fetch(`${BASE}/api/term`)).json()).some((s) => s.id === id))

console.log(`被测服务：${unit}.service @ ${BASE}（数据目录 ${LIMPET_HOME}）`)
id = (await (await fetch(`${BASE}/api/term`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: '服务验收' }) })).json()).id
await sleep(400)
const wu = `limpet-worker-${id}.service`
has('接入并输入（BEFORE-1 到达 Shell）', await attach('BEFORE-1'))
const shell0 = shellPid(Number(show(wu, 'MainPID')))

console.log('A. systemctl restart')
const restarts0 = Number(show(`${unit}.service`, 'NRestarts'))
systemctl('restart', `${unit}.service`)
has('服务回来（API 可达）', await waitUp())
await sleep(500)
has('worker 单元仍是 active', active(wu) === 'active')
has(`会话 Shell 的 PID 不变（${shell0}）`, shellPid(Number(show(wu, 'MainPID'))) === shell0)
has(`server 单元的控制组里只有 server 自己（${serverCgroupPids().join(',')}）`, serverCgroupPids().length === 1 && serverCgroupPids()[0] === show(`${unit}.service`, 'MainPID'))
has('列表里有该会话（名字保留）', await listHas())
has('接回后可以继续输入（AFTER-RESTART 到达 Shell）', await attach('AFTER-RESTART'))

console.log('B. systemctl stop → start')
systemctl('stop', `${unit}.service`)
has('服务已停止', active(`${unit}.service`) === 'inactive')
await sleep(500)
has('服务停止期间 worker 单元仍是 active', active(wu) === 'active')
has('服务停止期间会话 Shell 的 PID 不变', shellPid(Number(show(wu, 'MainPID'))) === shell0)
// 服务不在，无法经它输入；这里只确认会话进程还在，恢复后再接。
systemctl('start', `${unit}.service`)
has('服务回来（API 可达）', await waitUp())
has('服务回来后列表里有该会话', await listHas())
has('接回后可以继续输入（AFTER-START 到达 Shell）', await attach('AFTER-START'))

console.log('C. server 进程被 kill -9')
const pid = Number(show(`${unit}.service`, 'MainPID'))
const t0 = Date.now()
process.kill(pid, 'SIGKILL')
const up = await waitUp()
has(`≤ 5 秒内自动重启并恢复服务（${((Date.now() - t0) / 1000).toFixed(1)}s）`, up && Date.now() - t0 <= 5000)
has('NRestarts 递增', Number(show(`${unit}.service`, 'NRestarts')) === restarts0 + 1)
has('会话 Shell 的 PID 不变', shellPid(Number(show(wu, 'MainPID'))) === shell0)
has('列表里有该会话', await listHas())
has('接回后可以继续输入（AFTER-KILL9 到达 Shell）', await attach('AFTER-KILL9'))

// 关闭会话：等 worker socket 消失（退出必落盘已完成）后冷读取双格式快照核验。
const closeRes = await fetch(`${BASE}/api/term/${id}/close`, { method: 'POST' })
has('关闭会话返回成功', closeRes.ok)
const sock = join(LIMPET_HOME, 'workers', `${id}.sock`)
let gone = false
for (let t0 = Date.now(); Date.now() - t0 < 15000; ) {
  if (!existsSync(sock)) {
    gone = true
    break
  }
  await sleep(100)
}
has('worker socket 已消失', gone)
const histDir = join(LIMPET_HOME, 'history')
has('.vt.gz 与 .txt.gz 均存在', existsSync(join(histDir, `${id}.vt.gz`)) && existsSync(join(histDir, `${id}.txt.gz`)))
const txt = gunzipSync(readFileSync(join(histDir, `${id}.txt.gz`))).toString('utf8')
has('纯文本快照包含 AFTER-KILL9', txt.includes('AFTER-KILL9'))
has('纯文本快照不含 ANSI 转义序列', !txt.includes('\x1b'))
has(
  '未生成 .log / .meta',
  !existsSync(join(histDir, `${id}.log`)) && !existsSync(join(histDir, `${id}.meta`)),
)
console.log(pass ? '=> 通过' : '=> 失败')
process.exit(pass ? 0 : 1)

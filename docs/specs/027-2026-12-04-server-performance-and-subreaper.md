# Spec 027：服务端性能治理与 Worker 运行期僵尸进程收割

- **日期**：2026-12-04
- **状态**：已实施，待复核与上线观察
- **关联与范围**：
  - **纯后端 `server/` 改动**（`server/session.go`、`server/workerapp.go`、`server/bridge.go`、`server/manager.go`、`server/handlers.go`、`server/events.go` 及对应 Go 测试）；
  - 零前端（`web/`）改动、零私有帧协议/WS 业务消息格式改动、零 SQLite schema 改动、零 `deploy/install.sh` 改动；
  - 完整保留既有 [Spec 003](003-2026-11-23-libghostty-worker-host.md) worker 进程树回收、[Spec 004](004-2026-11-23-multi-view-session.md) 多视图背压、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 心跳重连、[Spec 011](011-2026-11-28-snapshot-history-recording.md) 稳态快照单切点录制、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) 前台 harness 感知、[Spec 026](026-2026-12-04-full-width-display.md) 全宽显示，以及 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部回归契约；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 一、背景与目标

基于 `53857dc` 线上现场排查与 `server/` 代码审计，聚焦解决 3 项真正高收益、零架构副作用的服务端问题：
1. **Worker 运行期不收割 SUBREAPER 过继孤儿（线上实锤泄漏）**：`workerapp.go` 启用 `PR_SET_CHILD_SUBREAPER` 后，仅用 `s.cmd.Wait()` 等主子进程，直到会话结束才执行 `reapTree`；长驻 `agy` 会话 3–21 小时即在单个 worker 下积压数百至上千个 `<defunct>` 僵尸进程（实测 1,658/1,660 全机僵尸均来自 worker），持续膨胀 `/proc` 并连带放大所有扫描 `/proc` 的开销。
2. **终端 WebSocket 未启用 `permessage-deflate` 压缩**：`/api/ws/term/{id}` 以 `nil` 选项接受升级（默认 `CompressionDisabled`），`agy`/`codex` 等高频重绘 TUI 的大量重复 ANSI 字节未经压缩直发公网 Cloudflare Tunnel（双 `agy` 并发 `working` 实测约 116 KB/s、59 帧/秒），公网抖动时易积压触发远端页面卡顿。
3. **会话列表与后台对账串行探测 worker 且缺失取消传播**：`GET /api/term`（含 `scanWorkers` 与活会话对账）及 15 秒后台对账串行探测 worker，且 `GET /api/term` 不向下传播请求 `ctx`，任意卡顿 worker 会累加阻塞列表接口。

> **全局取舍（明确不改的两处）**：
> - **保留 `server/status.go` 既有 PGID 扫描**：同 PGID 兄弟进程（如 `cat | codex`）不在组长子树内，改走 `/proc/<group>/task/*/children` 会漏检或退化成「子树 + 全扫」双份开销；清掉 1,658 个僵尸后全机仅约百余进程，原逻辑开销可忽略且完整守住 Spec 012 语义。
> - **保留 `server/session.go` `captureSnapshot` 与 `rebuildFor` 单次 `gridMu` 临界区**：拆锁会让单次成功检查点的 `.vt.gz` 与 `.txt.gz` 来自不同代数（破坏 Spec 011 同一采集切点）并引入重复写盘，当前 `scrollback = 10000` 下格式化仅数毫秒，不为此破坏原子性。

---

## 二、需求与契约

### 2.1 Worker 运行期过继孤儿进程收割（`server/session.go`、`server/workerapp.go`）
- **作用范围与测试隔离**：
  - 运行期孤儿收割仅在真正启用了 `setSubreaper()` 的独立 worker 进程中开启（由 `runWorker` 显式传入标志开启，不在 server 进程或同进程并发单元测试中全局抢收子进程，避免干扰其他单测的 `cmd.Wait()`）。
- **单一收割者与发信号互斥边界**：
  - 开启运行期孤儿收割时，**禁止**调用 `s.cmd.Wait()`；改由单一 `SIGCHLD` 驱动的 `syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)` 循环统一收割全部已退出子进程；
  - `signal.Notify(sigChld, syscall.SIGCHLD)` 在 `startSessionPTY`（`cmd.Start()`）之前注册，启动失败路径必须 `signal.Stop(sigChld)`；收割循环入口先执行一次非阻塞 `Wait4` 排空（接住瞬时退出与信号合并）；
  - **主进程收割与发信号同步（防无 `pidfd` 路径 PID 复用误杀）**：用专用互斥锁 `procMu` 与 `mainExited` 标记保护非阻塞 `Wait4(-1, &ws, WNOHANG, nil)` 与停止分支对主进程的 `SIGHUP`/`SIGKILL` 发送：
    - 收割循环在 `procMu` 内调用非阻塞 `Wait4(-1, &ws, syscall.WNOHANG, nil)`；若 `pid == base`，在释放 `procMu` 前置 `mainExited = true`，随后提取退出码（正常退出 `ws.ExitStatus()`，信号终止 `128 + int(ws.Signal())`）写入 `mainDone` 并退出收割循环（`defer signal.Stop(sigChld)`），将剩余后代清理无缝交接给既有 `reapTree(base)`；
    - 停止分支（`<-s.stop`）向主进程发 `SIGHUP` 或 `SIGKILL` 前须持 `procMu` 检查 `!mainExited`，已退出则跳过发信号；
    - 若 `pid > 0 && pid != base`：过继孤儿已静默收割，继续排空循环；`EINTR` 重试；若在尚未收到 `base` 前意外返回 `ECHILD`，不死等 `SIGCHLD`，向 `mainDone` 发送 `nil` 并退出（自然退出走 `worker-error`，主动停止保持 `killed`）。
- **句柄释放**：
  - `session.run()` 在 `select` 完成对 `mainDone` 的接收且停止分支不再触碰 `s.cmd.Process` 后，调用 `s.cmd.Process.Release()` 释放 Go `os.Process` 持有的句柄/pidfd。

### 2.2 终端 WebSocket 启用 `permessage-deflate` 压缩（`server/bridge.go`）
- 仅在终端流入口 `handleWS`（`/api/ws/term/{id}`）将 `websocket.Accept` 配置为：
  - `CompressionMode: websocket.CompressionContextTakeover`；
  - 严格保留原有同源校验（`InsecureSkipVerify: false`、`OriginPatterns: nil`）与既有 `wsReadLimit = 1 MiB`（解压后单消息上限）、私有帧 `8 MiB` 上限、viewer `8 MiB` 队列预算、协议级 ping/pong 及 JSON 心跳；
  - **按握手 offer 与收发方向协商**（依赖 `coder/websocket v1.8.15` RFC 7692 行为）：
    - 依据客户端 `Sec-WebSocket-Extensions` offer 中的 `client_no_context_takeover` / `server_no_context_takeover` 分方向协商；无兼容标准 offer（如仅报 `x-webkit-deflate-frame` 的旧客户端或默认 Go 测试拨号）自动保持无压缩；
    - 服务端发送压缩默认阈值：启用发送方向 context takeover 时为 `128 B`，禁用该方向 takeover 时为 `512 B`（因此 `ping` 等小控制帧默认不压缩；入站单键或应用层 `pong` 是否压缩由浏览器端自行决定）；
  - **内存估算**：按依赖文档，启用发送 takeover 的连接首次发送达到阈值消息后分配约 `1.2 MiB` `flate.Writer` 及滑动窗口与读侧缓冲（6 条保活连接全部活跃发送时 writer 合计估算约 `7.2 MiB`，仅握手未发可压缩帧时暂未分配；实际 RSS、CPU 与流量收益在隔离验证或上线观察中评估，不设死门槛）。
- `/api/ws/events`（`server/events.go`）保持不压缩（`nil`）。

### 2.3 有界并发 Worker 探测与全路径取消传播（`server/bridge.go`、`server/manager.go`、`server/handlers.go`、`server/events.go`）
- 在 `server/bridge.go` 新增 `probeWorkerContext(ctx, path, uuid)`（复用既有 `openWorkerContext`，保留单次拨号与握手读预算），保留 `probeWorker` 作为 `context.Background()` 包装以兼容既有调用方。
- 在 `server/manager.go` 将 `ctx` 贯通到 HTTP 列表与后台对账经过的全部探测路径：
  1. `scanWorkersContext(ctx, false)` → `discoverContext(ctx, ...)` 与 `reconcileDrainingContext(ctx, ...)`，以及后台对账循环 `watchWorkers`（`server/events.go`）中的收尾巡检调用 `reconcileDrainingContext(ctx, id, path)`，均使用 `probeWorkerContext(ctx, ...)`；冷启动 `recoverWorkers()` 继续调用 `scanWorkersContext(context.Background(), true)` 保持既有启动恢复规则不变；
  2. `listSessionsContext(ctx)` 与 `reconcileWorkersContext(ctx)` 对活会话列表使用**有界并发探测**（并发上限 `maxConcurrentProbes = 8`）：先按 `(createdAt, uuid)` 排序、并发执行 `reconcileWorkerContext(ctx, h)`、再在单次 `m.mu.Lock()` 下按原有序切片组装返回，保证乱序回包不影响列表顺序；
  3. **取消安全与持锁提交复核**：`discoverContext`、`reconcileDrainingContext` 与 `reconcileWorkerContext` 在 `probeWorkerContext` 返回后 **以及拿到 `m.mu` 锁准备提交任何状态变更（`markEnded`、`dropStale`、`removeDrainingLocked`、`applyStatus`、`registerSessionLocked` 或删失效 socket）之前**，均须复核 `ctx.Err() != nil`；一旦已取消，立即静默返回，不打印失败日志、不改注册表、不删 socket；
  4. `GET /api/term`（`server/handlers.go` `handleList`）调用 `m.listContext(r.Context())`，若 `r.Context().Err() != nil` 则直接返回不写残缺响应；`m.list()` 与 `m.listSessions()` 委托 `context.Background()` 保持兼容。

---

## 三、非目标（Non-goals）

- 不改动 `server/status.go`（保持 Spec 012 完整 PGID 语义）；
- 不拆解 `captureSnapshot` 或 `rebuildFor` 的 `gridMu` 临界区（保持 Spec 011 单切点与重放原子性）；
- 不改动前端代码（`web/`）或新增后台节流协议帧；
- 不改变 SQLite schema、录制磁盘格式或 `deploy/install.sh`。

---

## 四、验收标准

1. **后端全量竞态测试（`go test -race -count=1 ./server`）**：
   - **运行期孤儿收割（独立子进程单测）**：启用 `setSubreaper()` + `reapOrphans: true` 后，子进程派生孙进程并让中间父进程退出，**先验证指定孙进程 PID 已过继给 worker（`/proc/<pid>/stat` PPID 为 worker PID）**，再让其退出，断言**主进程仍存活期间**这些指定 PID 在超时窗口内全部消失（0 僵尸）；同时覆盖主进程正常退出码（如 `7`）、信号终止退出码（`128 + sig`）、`s.stop` 并发停止与 `TestCLIWorkerOutputAndExit` 全绿；
   - **WebSocket 压缩协商**：验证携带 `CompressionContextTakeover` offer 的 WS 客户端接入 `/api/ws/term/{id}` 成功协商 `permessage-deflate` 并正常收发大段重复 VT 输出与控制帧；验证不带压缩 offer 的客户端保持无压缩收发且跨站 Origin 拦截（`TestHandshakeAndCrossOriginGuards`）保持通过；
   - **有界并发探测、排序与取消传播**：
     - 使用受控握手（barrier/channel，不依赖脆弱墙钟阈值）验证并发探测确实重叠执行、单批并发度不超过 `8`、且乱序回包后列表仍严格按 `(createdAt, uuid)` 排序；
     - 通过真实 `GET /api/term` 请求测试（分别覆盖未知 socket `scanWorkers`、收尾 socket `reconcileDraining` 与活会话 `reconcileWorker` 阻塞握手的场景），验证取消请求 `ctx` 能及时中止被卡住的握手，且不会误改注册表或删除 socket。
2. **内嵌构建、Chromium 压缩协商证据与 `S1–S10` 回归**：
   - 确认 `web/dist` 与当前基线同步（缺失或过期则先 `pnpm --dir web build`），复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 构建内嵌测试二进制 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-027" ./server`；
   - 在独立临时 `LIMPET_HOME`、显式传入绝对 `SERVER_BIN`：
     1. 原样执行 `tests/limet-reconnect-browser-test.mjs`（不修改脚本），验证 `S1–S10` 全绿；
     2. 在同一隔离构建上补一次 Chromium 真实终端连接探测，断言 `/api/ws/term/` 升级 `101` 响应头或 `WebSocket.extensions` 包含 `permessage-deflate`（并顺带记录一段代表性重复 TUI 输出的压缩前后字节概况供参考，不设硬性门槛）；
   - 严格清理测试会话、测试 server（普通 `kill` SIGTERM）、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-027`，确认正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰。
3. **上线后生产观察（用户授权部署后）**：
   - 新建 `agy` 会话运行一段时间后核对 `ps` 下新 worker 的 `<defunct>` 僵尸子进程数保持 `0`；远程浏览器访问 `pi.lightless.me` 确认 `/api/ws/term/` 响应头含 `Sec-WebSocket-Extensions: permessage-deflate`。

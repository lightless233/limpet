# Plan 027：服务端性能治理与 Worker 运行期僵尸进程收割

- **对应 Spec**：[Spec 027](../specs/027-2026-12-04-server-performance-and-subreaper.md)
- **日期**：2026-12-04（修订二）
- **范围**：纯后端 `server/` 改动（`server/session.go`、`server/workerapp.go`、`server/bridge.go`、`server/manager.go`、`server/handlers.go`、`server/events.go` 及对应 Go 测试）；不动 `server/status.go`、`captureSnapshot`、`web/`、`tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：先在 worker 侧落地运行期 SUBREAPER 单一 `Wait4(-1)` 收割与发信号互斥边界并跑通独立子进程单测与真实 worker 退出回归（单元 1）；再在 server 侧落地 `/api/ws/term/{id}` `permessage-deflate` 压缩与有界并发 `probeWorkerContext` 全路径取消传播并跑通全量 Go 竞态单测（单元 2）；最后确保 `web/dist` 最新并构建内嵌二进制，在独立临时 `LIMPET_HOME` 完成 Chromium `101` 压缩协商探测、`S1–S10` 全量回归与严格清理（单元 3）。

---

### 单元 1：Worker 运行期过继孤儿收割与发信号同步

- **目标**：
  1. 在 `server/session.go` 与 `server/workerapp.go` 为启用了 `setSubreaper()` 的独立 worker 进程开启运行期孤儿收割（`reapOrphans: true`），以单一 `SIGCHLD` + 非阻塞 `syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)` 循环取代并发 `s.cmd.Wait()`；同进程单元测试默认关闭该标志保持隔离。
  2. 用 `procMu` + `mainExited` 同步非阻塞 `Wait4(-1)` 与 `<-s.stop` 的 `SIGHUP`/`SIGKILL` 发送，消除无 `pidfd` 路径下的 PID 复用误发信号窗口；在 `select` 完成对 `mainDone` 接收且停止分支结束后调用 `s.cmd.Process.Release()` 释放句柄。
  3. 在 `server/session_test.go` 新增独立子进程单测，先确认指定孙进程 PID 已过继给 worker，再验证主进程存活期间这些 PID 在期限内被自动收割，并覆盖正常退出码、信号退出码与主动停止路径。
- **涉及模块**：`server/session.go`、`server/workerapp.go`、`server/session_test.go`。
- **关键边界与防错点**：
  - **单一 Wait 所有者**：`reapOrphans == true` 时绝不调用 `s.cmd.Wait()`；`signal.Notify(sigChld, syscall.SIGCHLD)` 在 `startSessionPTY` 之前注册并在循环入口先排空一次 `Wait4`，`startSessionPTY` 失败时必须 `signal.Stop(sigChld)`；意外 `ECHILD` 向 `mainDone` 发送 `nil` 退出防死等。
  - **非阻塞持锁互斥**：仅将非阻塞 `Wait4(-1, &ws, WNOHANG, nil)` 与 `mainExited = true` 放入 `procMu` 内，停止分支发 `SIGHUP`/`SIGKILL` 前持 `procMu` 检查 `!mainExited`；`Release()` 仅在退出 `select` 后调用。
  - **子进程隔离测试与真实 worker 回归**：单测严格复用 `TestReapTreeReclaimsAdoptedOrphan` 的子进程模式，不在 `server.test` 主进程设 subreaper；定向验证包含 `TestCLIWorkerOutputAndExit`。
- **完成标准**：`go test -race -count=1 ./server -run 'Test.*(Session|Reap|Subreaper|CLIWorkerOutputAndExit)'` 全部通过。

---

### 单元 2：终端 WS `permessage-deflate` 与全路径可取消并发 Worker 探测

- **目标**：
  1. 在 `server/bridge.go` 的 `handleWS`（`/api/ws/term/{id}`）启用 `websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover}`，保留默认同源校验；`/api/ws/events` 保持 `nil`（不压缩）。
  2. 在 `server/bridge.go` 新增 `probeWorkerContext(ctx, path, uuid)`（复用 `openWorkerContext`），在 `server/manager.go` 将 `ctx` 贯通到 `scanWorkersContext`、`discoverContext`、`reconcileDrainingContext`、`reconcileWorkerContext` 与 `listSessionsContext`，并对 `listSessionsContext` 和 `reconcileWorkersContext` 实施有界并发探测（`maxConcurrentProbes = 8`）；在 `server/handlers.go` 的 `handleList` 透传 `r.Context()`，并将 `server/events.go` `watchWorkers` 中的收尾巡检调用改为 `m.reconcileDrainingContext(ctx, id, path)`。
  3. 在 `server/bridge_test.go` 与 `server/manager_test.go` 补齐压缩协商/兼容、受控握手并发重叠/并发上限 8/乱序排序保真，以及真实 `GET /api/term` 请求取消中止各阶段探测且不误提交状态的测试。
- **涉及模块**：`server/bridge.go`、`server/manager.go`、`server/handlers.go`、`server/events.go`、`server/bridge_test.go`、`server/manager_test.go`。
- **关键边界与防错点**：
  - **同源校验与无压缩兼容零退化**：`AcceptOptions` 仅设 `CompressionMode`，确保 `TestHandshakeAndCrossOriginGuards` 与不带压缩 offer 的 Go 拨号均零回归。
  - **全路径取消与持锁复核**：`discoverContext`、`reconcileDrainingContext`、`reconcileWorkerContext` 在 `probeWorkerContext` 返回后与拿到 `m.mu` 锁提交前均复核 `ctx.Err() != nil`，避免等锁窗口内取消后仍提交 `markEnded` / `dropStale` / 删除 socket；`watchWorkers` 的后台收尾巡检改调 `reconcileDrainingContext(ctx, id, path)` 复用同一取消与持锁复核契约；冷启动 `recoverWorkers()` 保持 `context.Background()` 语义不变；`handleList` 在 `r.Context().Err() != nil` 时直接返回。
  - **确定性并发单测**：用同步 barrier/channel 验证重叠执行、并发上限 8、取消与乱序排序，避免依赖易抖动的纯墙钟阈值。
- **完成标准**：`go test -race -count=1 ./server` 全量通过。

---

### 单元 3：内嵌构建、Chromium 压缩协商证据与 `S1–S10` 回归

- **目标**：构建与当前基线一致的内嵌前端二进制，在独立临时 `LIMPET_HOME` 验证 Chromium 真实协商 `permessage-deflate` 及既有 `S1–S10` 全量回归，并严格清理。
- **涉及模块**：无产品代码变更。
- **验收要点**：
  1. **前端基线与内嵌构建**：先确认 `web/dist` 与当前基线同步（缺失或过期先执行 `pnpm --dir web build`），再复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-027" ./server`；
  2. **既有回归**：在独立临时 `LIMPET_HOME` 显式传入绝对 `SERVER_BIN` 原样运行 `tests/limet-reconnect-browser-test.mjs`（不修改脚本），验证 `S1–S10` 全绿；
  3. **Chromium 压缩协商证据**：在同一隔离构建上用 Playwright 发起真实终端连接，验证 `/api/ws/term/` 的 `101` 响应头或 `WebSocket.extensions` 包含 `permessage-deflate`，并记录一段代表性重复 TUI 输出的压缩前后字节概况；
  4. **严格清理**：先经 API 关闭本轮全部测试会话并确认 0 残留 worker → 普通 `kill`（SIGTERM）停测试 server → 删除临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-027`，确认 `~/.limpet` 与 `~/.limpet-dev` 未触碰。

---

## 跨单元关键不变量

1. **进程收割单一所有权与无竞态停机**：开启运行期孤儿收割的 worker 绝不并发调 `s.cmd.Wait()`，非阻塞 `Wait4(-1)` 与停机 `SIGHUP`/`SIGKILL` 经 `procMu` 互斥同步，运行期过继僵尸归零、退出码保真且无 `pidfd` 泄漏。
2. **协议与录制既有不变量零破坏**：`permessage-deflate` 按 RFC 7692 offer 自动降级并保持同源校验与既有消息限额；`status.go` 与 `captureSnapshot`/`rebuildFor` 原逻辑零变动，完整守住 Spec 011 与 Spec 012。
3. **列表探测并发有界且取消洁净**：并发上限 `8`，输出严格按 `(createdAt, uuid)` 排序，HTTP 取消贯通 `scanWorkers`/`reconcileDraining`/`reconcileWorker` 且持锁提交前复核取消，绝不误删健康会话或提交残缺状态。

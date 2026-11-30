# Plan 012：AI Harness（agy / codex）状态识别、侧边栏显眼动效与标签页未读提醒

- 日期：2026-11-30
- 对应 Spec：[Spec 012](../specs/012-2026-11-30-harness-status-and-attention-indicators.md)（已修订，待 GPT 复审）
- 执行方式：DELEGATED（按 `U1 → U2 → U3 → U4` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：Go 单测统一使用 `t.TempDir()`；U4 端到端浏览器回归使用**本轮明确授权的专用隔离目录 `.runtime/dev-home-012`** 与独立空闲端口对，作为对根 `AGENTS.md` 通用 `~/.limpet-dev` 约定的本轮隔离例外；`tests/limet-reconnect-browser-test.mjs` 必须单独分配自身空闲 `PORT` 与 `PORT+2` 并由脚本自行启停管理；**严禁**执行 `deploy/install.sh`、**严禁**触碰 `/opt/limpet`、正式 `~/.limpet` 与 `~/.limpet-dev`；不要加入仅服务于测试的生产后门开关。
  - **工具链环境变量**：编译与运行 Go 测试需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`；若环境路径不同需先通过 `pkg-config --modversion libghostty-vt` 核实）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式采用 `[x]yz` 形式；测试完成后彻底清理 `.runtime/dev-home-012`、`.runtime/limpet-server-012` 以及在 `/tmp` 或仓库内生成的临时脚本、截图或浏览器 profile。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（Worker 侧有序回调队列、OSC 7501 优先回包与窗口去重、双序号状态机、1s 前台兜底 + -race 单测）
  └──▶ U2（Server 侧先就绪 server.sock 后对账、applyStatus 统一合并、op:"ended"、manager.list() 投影、/api/ws/events 原子切点广播 + -race 单测）
         └──▶ U3（Web 侧 /api/ws/events 订阅、HTTP/WS 防回滚合并、唯一快照基线与前台写入 seenSeq、Favicon 竞态防护、四态显眼动效、静默刷新解耦、harness 限定 Shift+Enter + 构建与单测）
                └──▶ U4（隔离环境 Playwright 验收、独立端口对重连回归、未实证联网 agy 闭环补验与彻底清理）
```

## 实施单元

### U1：Worker 侧回调交接、探测应答去重、双序号状态机与进程兜底

- **目标**：让每个 `worker` 进程准确、无阻塞地识别 `agy` / `codex` 状态并维护 `statusSeq` 与 `attentionSeq`，打通 OSC 7501 优先应答与安全去重，并在退出时经 `server.sock` 上报自然结束。
- **涉及文件**：`server/proto.go`、`server/session.go`、`server/workerapp.go`、新增状态机模块（`server/status.go`）及测试（`server/status_test.go`、`server/session_test.go`、`server/workerapp_test.go`）。
- **关键改动与防坑点**：
  1. **协议结构扩展（`server/proto.go`）**：
     - 定义 `harnessStatus`（`State`、`Kind`、`Progress *int`、`Message`、`UpdatedAt`，不带 `Title`）并在 `handshakeAck` 增加可选 `Harness`、`Status`、`StatusSeq`、`AttentionSeq`；保持旧字段向后兼容。
  2. **OSC 7501 优先应答与窗口期有界去重（`server/session.go`、`server/workerapp.go`）**：
     - 仅在主网格 `s.grid` 注册 `libghostty.WithProgramStatus` 与 `libghostty.WithSemanticPrompt`（`s.shadow` 不注册）；
     - `WritePty` 回调中 `\x1b]7501;` 开头的查询应答绕过 `hasLiveViewer()`，走独立于 64 槽 `queryQueue` 的高优非阻塞写通道写入 `s.ptmx`（不碰 `CSI c` DA 应答）；
     - 向 viewer 输出（包含 `rebuildFor` 切点后的实时流）检测到下发过 `\x1b]7501;?` 时，为该 viewer 打开短效能力回包期待窗口；
     - `readViewer` 写入 PTY 前在期待窗口内经 per-viewer 有界（`128B`）候选缓冲剥离 `\x1b]7501;?...`（BEL `\x07` 或 ST `\x1b\\`，含裸 `?` 与跨帧在 `ESC` / `\` 断开的 ST；失配或溢出按原字节释放）；**先剥离，再对剩余字节调用 `isTerminalReportOnly`** 决定是否晋升 `owner` 与触发 `resize`；保留 `\x1b]7501;state=...` 下行输出透传。
  3. **异步状态机、防抖与双序号（`server/status.go`）**：
     - **回调无阻塞边界**：`WithProgramStatus` / `WithSemanticPrompt` 在 `s.gridMu` 内仅向独立锁保护的有界有序队列（容量 `256`，满时丢弃最旧的非致命事件保最新）追加事件并唤醒状态协程，严禁在 `s.gridMu` 内等队列、`inputMu`、`/proc`、I/O 或协程退出；
     - **纯内存状态协程**：维护 `256` 条 LRU 记录表（同 `ID` 整条替换不保留旧字段、聚合时动态继承父级 `App`、`state=clear` 含子前缀清理、`ESC c` 全清）、`antigravity`/`agy`→`agy` 与 `codex`→`codex` 展示提示映射、BiDi/`Cf` 剥离与 120-rune 截断；
     - 按 `blocked > working > error > done > idle` 聚合；维护内部 `turnGen` 与可注入 `200ms` `working` 防抖，使 `<200ms` 同内容快轮次（`done → working → done`）仍递增 `attentionSeq`、终态跳过防抖直接更新发布槽、纯 `progress` 步进做节流且**不**递增 `attentionSeq`、`updatedAt` 在发布生效时赋值且不参与内容等值比较；
     - **独立 `1s` 低频前台检查与 `node` 包装器支持**：当主进程为交互式 Shell 且存在活跃 harness / 非空记录 / 待识别包装器 / 近期输出时，按 `1s` 周期执行 `TIOCGPGRP`，仅在 `pgrp` 变化、追踪 PID 消失（单次 `stat`）或为 `node` 等包装器待确认子进程时读 `/proc`，丢弃过期检查结果；确认回到 Shell（含 `SemanticPromptStart` 复核）时有意清空 `harness`、防抖定时器与全部记录（含 `done`/`error`/`idle`）。
  4. **独立单飞发送协程与 `-race` 单测**：
     - `probe` 无阻塞直读已发布快照；独立单飞发送协程（1 槽唤醒）以 `300ms` 超时向 `server.sock` 推送 `op: "status"` 并合并过时快照；`session.finish` 收尾时先停止状态协程并尽力（`300ms`）发送 `op: "ended"`；
     - 按 Spec §5.1 补齐完整 `-race` 单测。
- **完成证据**：`go test -race -count=1 ./server` 全部通过。

### U2：Server 侧启动对账、统一合并、`manager.list()` 投影与 `/api/ws/events` 广播

- **目标**：消除恢复与创建期的状态空窗，收口已结束会话防复活与自然退出通知，提供原子快照切点的实时事件流。
- **涉及文件**：`server/main.go`、`server/control.go`、`server/manager.go`、`server/handlers.go`、新增事件总线（`server/events.go`）及测试（`server/events_test.go`、`server/control_test.go`、`server/manager_test.go`）。
- **关键改动与防坑点**：
  1. **启动顺序与统一 `applyStatus`（`server/main.go`、`server/manager.go`）**：
     - 先就绪并启动 `listenControl` + `serveControl`，之后再执行 `recoverWorkers`（或在 control 就绪后做一次有序对账），消除恢复空窗漏事件；
     - Web `create` 就绪探测（`spawnWorker` 后 `probeWorker`）、CLI `register`、`recoverWorkers`、`listSessions` 与 `control` `status` 全部经同一 `applyStatus` 入口合并：仅当会话仍存活且 `incoming.statusSeq > cached.statusSeq`（或首次建档）才更新缓存并广播；已结束会话拒绝晚到 `status`；
     - `listedSession` 与 `manager.list()` 投影向 `GET /api/term` 输出可选 `harness`、`status`、`statusSeq`、`attentionSeq`；保持 `limpet ls` 原列输出与旧版 worker 缺字段降级不变，`statusSeq > 0 && status == nil` 视为明确清空。
  2. **控制通道 `op: "status"` 与 `op: "ended"`（`server/control.go`、`server/manager.go`）**：
     - 校验 `UUID` 合法后，分别调用 `applyStatus` 或标记结束并移出活会话、广播 `session_ended`（同时留存 `dropStale` 与 `closeSession` 的结束广播覆盖 `SIGKILL` 场景）。
  3. **全局事件 WebSocket `GET /api/ws/events`（`server/events.go`、`server/main.go`）**：
     - 由 `websocket.Accept(w, r, nil)` 校验同源 `Origin`（不依赖对 `GET` 放行的 `CrossOriginProtection`）；
     - hub 锁内原子捕获活会话快照并登记订阅者；每连接由单写入协程先写完 `snapshot`，再消费 `64` 槽有界队列；队列满立即从 hub 摘除并隔离关闭（尽力发 `4001`，写超时直关传输）；20s `ping` / 60s 超时 `4002`。
- **完成证据**：`go test -race -count=1 ./server` 全部通过。

### U3：前端 WS 订阅、防回滚合并、未读提醒、显眼动效与交互修复

- **目标**：实现毫秒级实时同步、精确不复亮的标签页提醒、双主题显眼四态动效，以及静默刷新解耦与 `harness` 定向 `Shift + Enter` 换行。
- **涉及文件**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、新增前端状态/提醒模块（`web/src/attention.ts`）及逻辑单测。
- **关键改动与防坑点**：
  1. **事件流订阅、无声失联检测与 HTTP/WS 合并（`web/src/sessions.ts`）**：
     - 扩展 `SessionItem` 增加可选 `harness`、`status`、`statusSeq`、`attentionSeq`；
     - 订阅 `/api/ws/events`：维护 `lastMsgAt` 与 `60s` 无声断线 watchdog，后台运行 JS 期间保活，`online` / `visibilitychange` 恢复时重连对账，`4001` 与异常关闭均按上限退避重连；握手/断线探测遇 `opaqueredirect` 置 `authExpired` 并立刻取消在途探测与排队的定时器；
     - HTTP 列表、WS `snapshot` 与 WS `status` 按 `incoming.statusSeq >= local.statusSeq` 合并并配合短 TTL（`15s`）结束墓碑防止旧 HTTP 覆写或复活已结束会话；未知 ID 暂存最新状态并经 `pendingRefetch` 合并触发静默补拉。
  2. **唯一首帧基线、前台已读写入与 Favicon 竞态防护（`web/src/attention.ts`、`web/src/App.vue`）**：
     - 仅以**首个 WS `snapshot`**（空列表也标记已初始化）为新标签页基线；`sessionStorage['limpet.seen-status']` 仅追踪 `attentionSeq`（`{done, blocked, error}`）；
     - 当前台聚焦查看中的 `activeId` 收到新关注态时**立即写入 `seenSeq[id] = attentionSeq`**，避免切走或失焦后复亮；
     - 离线 Canvas 64×64 PNG 缓存与 SVG fallback 严格在回调结束时按最新 `x` 决定是否写入 DOM（防 `0 → 1 → 0` 回写），同步维护 `link[rel="icon"]` 的 `type`（`image/png` vs `image/svg+xml`）与 `document.title`（`(${x}) Limpet` ↔ `Limpet`）。
  3. **侧边栏四态显眼动效与移动切换器（`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）**：
     - 徽标显示 `s.harness || s.cmd`，按 Spec §3.1 实现 `working` / `done`（1.2s 过渡 + 未读保持）/ `blocked` / `error` 双主题显眼样式、`prefers-reduced-motion: reduce` 静态降级及 `#quick-switch` 同步指示。
  4. **静默刷新解耦（`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）**：
     - 分离内部 `inFlight`（防重叠）与外部 `refreshing`（仅手动「刷新列表」与两处错误「重试」按钮）；5s 轮询、恢复同步、事件补拉、`TerminalView` 连接/断线/开切换器、`App.vue` 挂载/返回/`popstate`、`SessionList` 增删改后刷新全部走 `{ silent: true }`；手动刷新通过 `refreshVersion` 覆写前序静默请求并在双方任意完成顺序下正确复位状态。
  5. **`harness` 限定 `Shift + Enter` 换行（`web/src/components/TerminalView.vue`）**：
     - 零前端 Kitty 栈模拟、不答 `CSI ? u`；在 `attachCustomKeyEventHandler` 中**仅当**当前会话 `harness` 为 `'agy' | 'codex'` 且为纯 `Shift + Enter`（非 `ctrl`/`alt`/`meta`、非 `isComposing` / `keyCode === 229`）时，`keydown` 执行 `preventDefault()` + `sendInput('\x1b[13;2u')` 返回 `false`，`keypress` 返回 `false`（不重发），`keyup` 返回 `true` 放行清理；普通 Shell、Vim 与 `composerEnter` 均走原路径。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）通过，Spec §5.2 覆盖的逻辑单测全部通过。

### U4：隔离环境浏览器验收、独立重连回归、未实证 `agy` 补验与收尾

- **目标**：在专用隔离目录与独立空闲端口下完成端到端真实浏览器验证、补验真实联网 `agy` 外部契约，确保原有终端回归全绿并清理全部临时产物。
- **关键步骤与范围**：
  1. 编译内嵌二进制 `.runtime/limpet-server-012`（`-tags limpet_embed`），以 `LIMPET_HOME="$PWD/.runtime/dev-home-012"`、专用空闲端口与 `LIMPET_WORKER_LAUNCH=direct` 启动临时服务；
  2. 通过临时 Playwright 脚本（验证完清理）逐项检查 Spec §5.3：
     - 纯 WS 后台事件链路（含恢复对账、后台 `working → done` / `blocked` / `error`、自然退出 `op: "ended"` 消红点）；
     - HTTP vs WS 逆序防回滚、静默轮询不旋转 vs 手动点击正常旋转、前台看到后切走不复亮、`favicon` 红点与 `(x)` 标题切换；
     - `Shift + Enter` 在 mock 与真实 `codex` 中分别验证发出 `\x1b[13;2u` 字节与真实多行插入，验证普通 Shell 与 Vim 插入模式原行为不被破坏；
     - 暗浅双主题与移动端 `#quick-switch` 布局无溢出；
  3. **独立运行既有重连回归**：分配另一组空闲 `PORT` 与 `PORT+2`，由 `tests/limet-reconnect-browser-test.mjs` 自行启停 `.runtime/limpet-server-012` 完成全部重连/快照回归；
  4. **未实证外部契约现场补验**：在隔离环境中启动已登录的真实联网 `agy`，实测一轮完整对话的 `working → done`、正常退出、`Shift + Enter` 换行及红点/动效消退（如触发 `error` 条件允许一并实测）；若缺少登录态或网络受限，在报告中显式保留为未完成项；
  5. **收尾清理**：普通 `kill` 停临时 server，彻底删除 `.runtime/dev-home-012`、`.runtime/limpet-server-012` 及全部临时脚本/截图/profile，确认 `git status` 干净、未触碰 `~/.limpet` 与 `~/.limpet-dev`。
- **完成证据**：Spec §5 全部可执行验收项通过记录 + 临时产物清零确认。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（Conventional Commits + 实际执行 agent/模型 `Co-authored-by` 尾注，**不主动 push**）；严禁执行 `deploy/install.sh` 或触碰 `~/.limpet` / `~/.limpet-dev`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警/异常/跳过计数时必须带总量分母，区分既有边界与新增异常；先给明确通过/阻塞结论与变更清单，再列验证明细；未实测项必须显式标注，禁止静默缩范围。
3. **测试隔离与清理**：本地运行浏览器端到端验证期间不要后台并行 `go test` / `pnpm build` 争抢资源；测试完毕务必清理 `.runtime/` 与 `/tmp` 下产生的临时产物。

# Plan 012：AI Harness（agy / codex）状态识别、侧边栏显眼动效与标签页未读提醒

- 日期：2026-11-30
- 对应 Spec：[Spec 012](../specs/012-2026-11-30-harness-status-and-attention-indicators.md)（已修订，待 GPT 复审）
- 执行方式：DELEGATED（按 `U1 → U2 → U3 → U4` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：Go 单测统一使用 `t.TempDir()`；U4 端到端测试严格遵循根 `AGENTS.md`，一律显式使用 `LIMPET_HOME=~/.limpet-dev` 与绝对路径 `SERVER_BIN`、独立空闲端口；U4 两段测试服务（本轮功能浏览器验收与 `tests/limet-reconnect-browser-test.mjs`）**必须严格串行启停**（前一段关闭测试会话并停服释放 `server.lock` 后再跑下一段），不与手头既有 `~/.limpet-dev` 服务争锁；**严禁**触碰 `~/.limpet`、`/opt/limpet` 与 `deploy/install.sh`；不要加入仅服务于测试的生产后门开关。
  - **工具链环境变量**：编译与运行 Go 测试需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`；若环境路径不同需先通过 `pkg-config --modversion libghostty-vt` 核实）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式采用 `[x]yz` 形式；测完关闭本轮创建的测试会话，删除 `.runtime/limpet-server-012` 以及在 `/tmp` 或仓库内生成的临时脚本、截图或浏览器 profile（**保留 `~/.limpet-dev` 目录本身**，仅清理本轮建的测试会话）。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（Worker 侧有序回调队列与满载保语义、per-viewer 跨帧开窗与 50ms 释放、每记录 recordRev 与双序号、1s 全会话前台实证 + -race 单测）
  └──▶ U2（Server 侧 control 就绪后 reconcileWorkers、create 登记切点对账、op:"ended" + 15s 后台失效巡检、同序锁 hub 与 manager.list() 投影 + -race 单测）
         └──▶ U3（Web 侧 /api/ws/events 订阅、endedVersion 与 snapshot 缺席清理、唯一基线与统一 markSeen、Favicon 竞态防护、四态显眼动效、静默刷新解耦、前台实证 harness+IME 保护 Shift+Enter + 构建与单测）
                └──▶ U4（LIMPET_HOME=~/.limpet-dev 串行端到端验收、独立空闲端口重连回归、未实证联网 agy 补验与彻底清理）
```

## 实施单元

### U1：Worker 侧有序队列、Per-Viewer 去重、双序号状态机与前台实证

- **目标**：让每个 `worker` 进程准确、无阻塞地实证当前前台 `harness` 并维护 `statusSeq` / `attentionSeq`，打通 OSC 7501 独立高优应答与 per-viewer 安全去重，并在退出时上报自然结束。
- **涉及文件**：`server/proto.go`、`server/session.go`、`server/workerapp.go`、新增状态机模块（`server/status.go`）及测试（`server/status_test.go`、`server/session_test.go`、`server/workerapp_test.go`）。
- **关键改动与防坑点**：
  1. **协议结构扩展（`server/proto.go`）**：
     - 定义 `harnessStatus`（`State`、`Kind`、`Progress *int`、`Message`、`UpdatedAt`，不带 `Title`）并在 `handshakeAck` 增加可选 `Harness`、`Status`、`StatusSeq`、`AttentionSeq`；保持旧字段向后兼容。
  2. **OSC 7501 独立高优应答与 Per-Viewer 跨帧/超时去重（`server/session.go`、`server/workerapp.go`）**：
     - 仅在主网格 `s.grid` 注册 `libghostty.WithProgramStatus` 与 `libghostty.WithSemanticPrompt`（`s.shadow` 不注册）；
     - `WritePty` 回调中 `\x1b]7501;` 开头的查询应答绕过 `hasLiveViewer()`，走独立 `16` 槽有界高优队列写回 `s.ptmx`（满时丢旧保新，绝不阻塞 `gridMu`，不碰 `CSI c` DA 应答）；
     - **Per-Viewer 下行开窗**：针对每个 viewer 实际下发字节流（含 `rebuildFor` 重建、`continuation` 与实时流）跨帧尾缀识别 `\x1b]7501;?`（BEL/ST），在回复可到达前为该 viewer 打开 `2s` 期待窗口；
     - `readViewer` 写入 PTY 前在期待窗口内经 per-viewer 有界（`128B`）候选缓冲剥离 `\x1b]7501;?...`（BEL `\x07` 或 ST `\x1b\\`，含裸 `?` 与在 `ESC` / `\` 断开的跨帧 ST；失配或溢出按原字节释放）；一旦暂存前缀残片（如单按 `Esc` `\x1b`）超过 **`50ms`** 未续接匹配，立即按原序释放给 PTY 并按常规流程走 `isTerminalReportOnly` / `owner` 判定；**先剥离，再对剩余字节判 `owner` / `resize`**；保留 `\x1b]7501;state=...` 透传。
  3. **有序回调队列、每记录 `recordRev` 与双序号状态机（`server/status.go`）**：
     - **回调无阻塞与满载语义**：`WithProgramStatus` / `WithSemanticPrompt` 在 `s.gridMu` 内仅向独立锁保护的 `256` 槽有序队列追加事件并唤醒状态协程，严禁在 `s.gridMu` 内等队列、`inputMu`、`/proc`、I/O 或协程退出；超载满队时优先合并丢弃可覆盖的同 `ID` 冗余瞬态 `working`（同时保留该 `ID` 经历过 `working` 的标记），绝不丢弃 `clear` 或全复位，若仍满则置保护性重置/最新状态标记；
     - **纯内存状态协程**：维护 `256` 条 LRU 记录表（同 `ID` 整条替换不保留旧字段、聚合时动态继承父级 `App`、`state=clear` 含子前缀清理、`ESC c` 全清）；每条记录自带单调 `recordRev` 与 `sawWorkingSinceDone` 标记——多 `ID` 遮挡后 `clear` 露出旧根记录因其 `(ID, recordRev)` 未变**不**重报 `attentionSeq`，而同 `ID` `<200ms` 快轮次 `done → working → done` 推进新 `recordRev` 并递增 `attentionSeq`；
     - 按 `blocked > working > error > done > idle` 聚合；`200ms`（可注入）`working` 启动防抖 + 终态跳过防抖直接提交；`progress *int` 区分 `0%` 与缺省、步进节流且不推高 `attentionSeq`；BiDi/`Cf` 剥离与 120-rune 截断；`updatedAt` 生效时赋值且不参与内容等值比较；
     - **前台实证门控与 `1s` 低频检查**：`harness`（`"agy"` / `"codex"` / `""`）严格以 `TIOCGPGRP` + `/proc` 前台进程组实证为准（OSC `app` 仅作展示提示，不单独作为开关）；覆盖交互式 Shell 与直接启动交出前台（如拉起 Vim）两类会话，仅在存在活跃活动/状态/待确认包装器时 `1s` 周期做 `TIOCGPGRP`，仅在 `pgrp` 变化、追踪 PID 消失（单次 `stat`）或为 `node` 包装器待确认时查 `/proc`，丢弃过期检查结果；确认回到 Shell（含 `SemanticPromptStart` 复核）时有意清空 `harness`、防抖定时器与全部记录。
  4. **独立单飞发送协程与 `-race` 单测**：
     - `probe` 无阻塞直读已发布快照；独立单飞发送协程（1 槽唤醒）以 `300ms` 超时向 `server.sock` 推送 `op: "status"` 合并过时快照；`session.finish` 收尾时先停状态协程并尽力（`300ms`）发送 `op: "ended"`；
     - 补齐 Spec §5.1 全部 `-race` 单测。
- **完成证据**：`go test -race -count=1 ./server` 全部通过。

### U2：Server 侧启动对账、登记切点、`op: "ended"` 与同序原子广播

- **目标**：消除启动与创建登记窗口的状态遗漏，提供后台独立失效兜底与同序原子事件广播。
- **涉及文件**：`server/main.go`、`server/control.go`、`server/manager.go`、`server/handlers.go`、新增事件总线（`server/events.go`）及测试（`server/events_test.go`、`server/control_test.go`、`server/manager_test.go`）。
- **关键改动与防坑点**：
  1. **启动序与登记切点对账（`server/main.go`、`server/manager.go`）**：
     - 保持 `newManager()`（内含单线程 `recoverWorkers()`）先行完成，随后启动 `listenControl` + `serveControl`，就绪后立即执行一次有序 `reconcileWorkers()`，避免并发读写 `m.registry`；
     - Web `create` 在 `m.sessions[id] = h; delete(m.pendingIDs, id)` 解锁后补一次有界 `probeWorker` 对账（合并最新状态或对刚结束会话直接 `dropStale` + 广播 `session_ended`）；CLI `register`、`reconcileWorkers`、`listSessions` 与 `control` `status` 统一经 `applyStatus` 合并：已结束/移除的 `uuid` 拒绝晚到 `status` 不复活，存活会话仅当 `incoming.statusSeq > cached.statusSeq`（或首次登记）才提交并广播；
     - `listedSession` 与 `manager.list()` 投影向 `GET /api/term` 输出可选 `harness`、`status`、`statusSeq`、`attentionSeq`；原样保留 `limpet ls` 列输出与旧版 worker 缺字段降级，`statusSeq > 0 && status == nil` 视为明确清空。
  2. **控制通道 `op: "status"` / `op: "ended"` 与后台 `15s` 失效巡检（`server/control.go`、`server/manager.go`）**：
     - 校验 `UUID` 后分别走 `applyStatus` 或标记结束并广播 `session_ended`；
     - 当存在在线 `/api/ws/events` 订阅者或未清关注态活会话时，运行 `15s` 低频失效 socket 巡检兜底 `SIGKILL` / `op: "ended"` 超时。
  3. **同序锁切点与 `/api/ws/events`（`server/events.go`、`server/main.go`）**：
     - 由 `websocket.Accept(w, r, nil)` 校验同源 `Origin`（不依赖放行 `GET` 的 `CrossOriginProtection`）；
     - 将「活会话状态写入 / 标记结束」「hub 订阅快照截取」「向订阅者有界队列（容量 `64`）入队」纳入同一串行序锁保护（网络写入始终在锁外由每连接单写入协程执行：先发 `snapshot`，再排空增量，队列满立即从 hub 摘除并隔离关闭，尽力发 `4001`，20s `ping` / 60s 超时 `4002`）。
- **完成证据**：`go test -race -count=1 ./server` 全部通过。

### U3：前端 WS 订阅、`endedVersion` 合并、统一 `markSeen`、动效与交互修复

- **目标**：实现毫秒级实时同步、断线/切回不复亮的标签页提醒、显眼四态动效，以及静默刷新解耦与前台实证 `harness` + IME 保护的 `Shift + Enter` 换行。
- **涉及文件**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、新增前端状态/提醒模块（`web/src/attention.ts`）及逻辑单测。
- **关键改动与防坑点**：
  1. **事件流订阅与 `endedVersion` 合并（`web/src/sessions.ts`）**：
     - 扩展 `SessionItem` 增加可选 `harness`、`status`、`statusSeq`、`attentionSeq`；
     - 订阅 `/api/ws/events`：维护 `lastMsgAt` 与 `60s` 无声断线 watchdog，后台运行 JS 保活，`online` / `visibilitychange` 恢复重连对账，`4001` 与异常关闭按上限退避重连；握手/断线探测遇 `opaqueredirect` 置 `authExpired` 并取消在途探测与定时器；
     - 以单调 `refreshVersion` 维护 `endedVersion: Map<string, number>`，确保任何在途旧 HTTP 响应不复活 `session_ended` / `snapshot` 缺席 / 手动关闭的会话；存活会话统一按 `incoming.statusSeq >= local.statusSeq` 合并；WS `snapshot` 缺席的旧 ID 立即移出清理；未知 ID 暂存并用 `pendingRefetch` 合并触发静默补拉。
  2. **唯一首帧基线、统一 `markSeen(id)` 与 Favicon 竞态防护（`web/src/attention.ts`、`web/src/App.vue`）**：
     - 仅以**首个 WS `snapshot`**（空列表也标记已初始化）为新标签页基线；`sessionStorage['limpet.seen-status']` 仅追踪 `attentionSeq`；
     - 将「点击打开已有未读会话」「`focus`/`visibilitychange` 恢复聚焦 `activeId`（即使无新消息）」「聚焦中收到新关注态」统一接入单调持久化 `markSeen(id)`；
     - 离线 Canvas 64×64 PNG 缓存与 SVG fallback 回调结束时按最新 `x` 决定是否写入 DOM（防 `0 → 1 → 0` 回写），同步维护 `link[rel="icon"]` 的 `type`（`image/png` vs `image/svg+xml`）与 `document.title`（`(${x}) Limpet` ↔ `Limpet`）。
  3. **侧边栏四态显眼动效与移动切换器（`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）**：
     - 徽标显示 `s.harness || s.cmd`，按 Spec §3.1 实现 `working` / `done`（1.2s 过渡 + 未读保持）/ `blocked` / `error` 双主题显眼样式、`prefers-reduced-motion: reduce` 静态降级及 `#quick-switch` 同步指示。
  4. **静默刷新解耦（`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）**：
     - 分离内部 `inFlight` 与外部 `refreshing`（仅手动「刷新列表」与两处错误「重试」按钮置 `refreshing`）；其余后台轮询、恢复同步、事件补拉、`TerminalView` 连接/断线/开切换器、`App.vue` 挂载/返回/`popstate`、`SessionList` 增删改后刷新全部走 `{ silent: true }`；手动刷新凭 `refreshVersion` 覆写前序静默请求并在双方任意完成顺序下正确复位。
  5. **前台实证 `harness` 门控 + IME 保护 `Shift + Enter`（`web/src/components/TerminalView.vue`）**：
     - 零前端 Kitty 栈模拟、不答 `CSI ? u`；
     - 在 `.xterm-helper-textarea` 监听 `compositionstart` / `compositionend`（`compositionend` 后延迟一帧微任务/rAF 才清组合态），结合 `isComposing` / `keyCode === 229` 彻底保护 IME 提交与待发送文本；
     - 仅当经 worker 前台实证的 `harness` 为 `'agy' | 'codex'` 且非 IME 阶段时，拦截纯 `Shift + Enter`：`keydown` 执行 `preventDefault()` + `sendInput('\x1b[13;2u')` 返回 `false`，`keypress` 返回 `false`，`keyup` 返回 `true`。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）通过，Spec §5.2 覆盖的逻辑单测全部通过。

### U4：`LIMPET_HOME=~/.limpet-dev` 串行浏览器验收、独立重连回归、联网 `agy` 补验与清理

- **目标**：严格按 `AGENTS.md` 在 `LIMPET_HOME=~/.limpet-dev` 下完成端到端真实浏览器验证（串行启停避免 `server.lock` 冲突）、补验真实联网 `agy` 外部契约，确保原有终端回归全绿并清理临时产物。
- **关键步骤与范围**：
  1. 编译内嵌二进制 `.runtime/limpet-server-012`（`-tags limpet_embed`），确认此时 `~/.limpet-dev` 无其他 server 占锁后，以 `LIMPET_HOME="$HOME/.limpet-dev"`、独立空闲端口与 `LIMPET_WORKER_LAUNCH=direct` 启动临时服务；
  2. 通过临时 Playwright 脚本（验证完清理）逐项检查 Spec §5.3：
     - 纯 WS 后台事件链路（含恢复对账、后台 `working → done` / `blocked` / `error`、自然退出 `op: "ended"` 与强杀兜底消红点）；
     - 后台收到 `done` → 聚焦切回（无新消息）→ 再失焦不复亮；
     - 超过 15 秒慢 HTTP 响应不回滚较新 WS `clear` / `session_ended`；静默轮询不旋转 vs 手动点击正常旋转；`favicon` 红点与 `(x)` 标题切换；
     - `Shift + Enter` 在 mock 与真实 `codex` 中分别验证发出 `\x1b[13;2u` 字节与真实多行插入，**在已开启 Harness 改写的会话中验证 IME 组合/选词提交**，验证普通 Shell 与 Vim（含直接启动 `codex` 拉起 Vim 交出前台后）保持原行为；
     - 暗浅双主题与移动端 `#quick-switch` 布局无溢出；
  3. **串行运行既有重连回归**：关闭上一步全部测试会话并普通 `kill` 停服、确认释放 `server.lock` 后，显式传递 `LIMPET_HOME="$HOME/.limpet-dev"`、`SERVER_BIN="$PWD/.runtime/limpet-server-012"` 与独立空闲 `PORT` / `PORT+2` 运行 `tests/limet-reconnect-browser-test.mjs` 全量通过；
  4. **未实证外部契约现场补验**：在 `~/.limpet-dev` 环境中启动已登录的真实联网 `agy`，实测一轮完整对话的 `working → done`、正常退出、`Shift + Enter` 换行及红点/动效消退（条件允许一并测试 `error`）；若缺少登录态或网络受限，在报告中显式保留为未完成项；
  5. **收尾清理**：关闭本轮创建的测试会话，普通 `kill` 停临时 server，彻底删除 `.runtime/limpet-server-012` 及全部临时脚本/截图/profile（保留 `~/.limpet-dev` 目录本身），确认 `git status` 干净、未触碰 `~/.limpet` 与 `deploy/install.sh`。
- **完成证据**：Spec §5 全部可执行验收项通过记录 + 临时产物清零确认。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（Conventional Commits + 实际执行 agent/模型 `Co-authored-by` 尾注，**不主动 push**）；一律使用 `LIMPET_HOME=~/.limpet-dev`（严禁擅自改用新隔离目录），严禁执行 `deploy/install.sh` 或触碰 `~/.limpet`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警/异常/跳过计数时必须带总量分母，区分既有边界与新增异常；先给明确通过/阻塞结论与变更清单，再列验证明细；未实测项必须显式标注，禁止静默缩范围。
3. **测试隔离与清理**：本地运行浏览器端到端验证期间不要后台并行 `go test` / `pnpm build` 争抢资源；测试完毕务必清理 `.runtime/` 与 `/tmp` 下产生的临时产物。

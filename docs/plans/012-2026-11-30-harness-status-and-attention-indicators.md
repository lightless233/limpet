# Plan 012：AI Harness（agy / codex）状态识别、侧边栏显眼动效与标签页未读提醒

- 日期：2026-11-30
- 对应 Spec：[Spec 012](../specs/012-2026-11-30-harness-status-and-attention-indicators.md)（草稿，待 GPT 审阅）
- 执行方式：DELEGATED（按 `U1 → U2 → U3 → U4` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：Go 单测统一使用 `t.TempDir()`；U4 端到端浏览器回归使用专用隔离目录 `.runtime/dev-home-012` 与独立空闲端口对（不触碰正式 `~/.limpet`、`~/.limpet-dev` 与 `/opt/limpet`）；**严禁**执行 `deploy/install.sh`；**严禁**加入仅服务于测试的生产后门开关。
  - **工具链环境变量**：编译与运行 Go 测试需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`；若环境路径不同需先通过 `pkg-config --modversion libghostty-vt` 核实）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式必须采用 `[x]yz` 形式；测试完成后彻底清理 `.runtime/dev-home-012`、`.runtime/limpet-server-012` 以及在 `/tmp` 或仓库内生成的临时脚本、截图或浏览器 profile。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（Worker 侧 OSC 7501 状态机、查询放行/去重、TIOCGPGRP 前台进程兜底 + -race 单测）
  └──▶ U2（Server 侧状态缓存、server.sock status 入口、/api/term 扩展、/api/ws/events 广播 hub + -race 单测）
         └──▶ U3（Web 侧 /api/ws/events 订阅、未读状态机与 Title (x)/Favicon 红点、侧边栏显眼四态动效 + 构建与逻辑测试）
                └──▶ U4（隔离环境端到端浏览器验收、未实证 agy 在线轮次补验与临时产物清理）
```

## 实施单元

### U1：Worker 侧状态机、探测应答与进程组兜底

- **目标**：让每个 `worker` 进程能准确聚合自身运行的 `agy` / `codex` 状态并生成单调 `statusSeq`，同时打通 OSC 7501 能力探测应答与 Shell 内手动启停兜底，不阻塞 PTY 热路径。
- **涉及文件**：`server/proto.go`、`server/session.go`、`server/workerapp.go`、新增状态机模块（如 `server/status.go`）及对应测试（`server/status_test.go`、`server/session_test.go`、`server/workerapp_test.go`）。
- **关键改动与防坑点**：
  1. **协议结构扩展（`server/proto.go`）**：
     - 定义共享 `harnessStatus` 结构（`state`、`kind`、`progress`、`message`、`updatedAt`）并在 `handshakeAck` 增加 `harness`、`status`、`statusSeq` 可选字段；保持旧版序列化字段兼容。
  2. **OSC 7501 能力应答放行与输入去重（`server/session.go`、`server/workerapp.go`）**：
     - 仅在主网格 `s.grid` 注册 `libghostty.WithProgramStatus` 与 `libghostty.WithSemanticPrompt`（`s.shadow` 不注册）；
     - `onQueryReply(data)` 判断 `\x1b]7501;` 开头的查询回复时绕过 `hasLiveViewer()` 直接入队写回 PTY，避免浏览器 viewer 在场时把 `agy` 的探测应答静默吞掉；
     - 在 `consumeOSCReport` 与 `readViewer` 写入 PTY 前的路径中，识别 `\x1b]7501;` 自动应答为终端报告（不晋升 `owner`、不触发 resize），并剥离来自本地 CLI 终端的 `\x1b]7501;?:...`（BEL/ST）探测应答片段，防止重复应答。
  3. **异步状态聚合器（`server/status.go`）**：
     - 严格遵守锁边界：`WithProgramStatus` / `WithSemanticPrompt` 回调在 `s.gridMu` 内执行，只做轻内存入队/唤醒，严禁再获取 `s.gridMu`、访问 `/proc` 或执行 socket I/O；
     - 独立状态协程维护 256 条 LRU 记录表（父子 `App` 继承、`state=clear` 含子前缀清理、`ESC c` 全清）、`antigravity`/`agy`→`agy` 与 `codex`→`codex` 归一化、非 `agy`/`codex` 未知 `app` 不写 `harness`、不可信 `Title`/`Message` BiDi/控制字符剥离与 120-rune 截断；
     - 按 `blocked > working > error > done > idle` 聚合，实现 `200ms`（可注入）`working` 启动防抖与终态（`done`/`blocked`/`error`）零延迟直通，以及同一 `working` 内高频 `progress` 节流（避免刷爆控制通道）；
     - 结合 PTY `TIOCGPGRP` 前台进程组变化缓存 + `/proc/<pgrp>/comm`（兼容如 `node` 包装短暂过渡）与 `SemanticPromptStart` 复核，覆盖普通 Shell 内手动启动 `agy`/`codex` 及退出无 `clear`（`agy` 发 `idle` 或 `SIGKILL` 强杀）时的自动清空。
  4. **集成收尾与 `-race` 单测**：
     - `probe` 握手直接读取 worker 内存中的当前 `(harness, status, statusSeq)`；`session.finish` 退出前关闭状态协程，并在状态有效变更时单飞异步上报 `server.sock`（`300ms` 超时，失败静默容忍）。
     - 编写完整并发与边界单测，覆盖防抖、抖动消除、多 ID 清理、BiDi 净化、`onQueryReply` 放行、`readViewer` 去重、Shell 前台切换及 `TIOCGPGRP` 清理。
- **完成证据**：`go test -race -count=1 ./server` 全部通过。

### U2：Server 侧状态缓存、控制通道上报与 `/api/ws/events` 广播

- **目标**：打通 Worker → Server 即时上报、`GET /api/term` 状态吐出与 Server → Web 全局实时事件流，消除 5 秒轮询延迟与后台标签页暂停导致的漏报。
- **涉及文件**：`server/control.go`、`server/manager.go`、`server/handlers.go`、`server/main.go`、新增事件总线/WS 处理器（如 `server/events.go`）及测试（`server/events_test.go`、`server/control_test.go`、`server/manager_test.go`）。
- **关键改动与防坑点**：
  1. **内存状态缓存与乱序防护（`server/manager.go`）**：
     - 在 `workerHandle` 或独立状态缓存中维护最近接收的 `harness`、`status`、`statusSeq`；
     - 统一经同一方法合并来自 `control` 上报与 `probeWorker` 的状态，严格执行 `incoming.statusSeq > cached.statusSeq`（或新发现会话首次写入）才更新与触发广播，杜绝慢 `probe` 覆写新状态；
     - `listedSession` / `GET /api/term` 输出新增可选 `harness`、`status`、`statusSeq`，保持 `cmd`、`sessions.json` 与 `limpet ls` 原语义不受影响；旧版 worker 不回传这些字段时零报错降级。
  2. **控制通道 `op: "status"`（`server/control.go`）**：
     - 扩展 `controlRequest` 接收 `op: "status"` 的状态载荷，校验 `UUID` 合法后交由 `manager` 合并并异步通知事件 hub；不阻塞 `server.sock` 短连接返回。
  3. **全局事件 WebSocket `GET /api/ws/events`（`server/events.go`、`server/main.go`）**：
     - 注册在现有 `mux`（受 `http.NewCrossOriginProtection()` 保护）；
     - 复用 `coder/websocket` 与 20s `ping` / 60s `pong` 超时心跳；建连即下发 `{"type":"snapshot","items":[...]}`；
     - 运行期非阻塞向各订阅者有界队列（容量 64）推送 `status` 与 `session_ended`（在 `closeSession`、`dropStale` 及状态更新时触发），慢消费者写超时 `5s` 后以 `4001` 断开，不牵连主流程。
- **完成证据**：`go test -race -count=1 ./server`（含 `/api/ws/events` 快照、并发广播、慢消费者淘汰、乱序忽略、会话结束清理、旧 worker 降级测试）全部通过。

### U3：前端实时订阅、侧边栏显眼动效与 Title `(x)` / Favicon 红点

- **目标**：实现毫秒级前端状态同步、暗浅双主题一致的显眼四态动效（含完成过渡动画）、移动切换器联动与标签页未读提醒（含点进即消与首次基线保护）。
- **涉及文件**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、新增前端状态/提醒模块（如 `web/src/attention.ts`）及逻辑单测。
- **关键改动与防坑点**：
  1. **事件流订阅与会话列表同步（`web/src/sessions.ts`）**：
     - 扩展 `SessionItem` 增加可选 `harness`、`status`、`statusSeq`；
     - 实现 `/api/ws/events` 订阅管理：收到 `snapshot` 合并已有列表并触发列表同步（若出现本地尚未知晓的新会话 ID 则顺便触发一次轻量 `refresh`）、收到 `status` 原地响应式更新对应会话字段、收到 `session_ended` 清理状态并同步刷新列表；
     - 后台标签页期间**保持 WS 连接不断开**，断开后按有上限指数退避重连，若遇到 `authExpired`（含前置 `HEAD`/`GET` 探测出现 `opaqueredirect`）立即停止重连；保留 5s 可见期轮询作为结构增删（如新建/改名/排序）兜底。
  2. **未读状态机与动态 Title / Favicon 渲染（`web/src/attention.ts`、`web/src/App.vue`）**：
     - 纯逻辑与 DOM 渲染解耦，便于直接跑单元测试；
     - 实现 `sessionStorage`（`limpet.seen-status`）基线机制：全新标签页首个快照记为基线不误报，同页刷新保留未读；
     - 未读集合仅计入 `{done, blocked, error}` 且 `statusSeq > seenSeq[id]` 且当前非前台聚焦查看该会话的条目；会话自行恢复 `working`/`idle` 或退出时自动移出；
     - 触发消退：点击打开会话、`activeId` 所在页面由后台切回可见+获焦时立即标为已读并更新 `seenSeq`；
     - `x > 0` 时更新 `document.title` 为 `(${x}) Limpet` 并通过离线 Canvas 合成带右上角高对比度红点的 64×64 PNG data URL（不可用时降级内联 SVG）替换 `<link rel="icon">`；`x === 0` 时恢复 `Limpet` 与 `/limpet.svg`（含 `type="image/svg+xml"`）。
  3. **侧边栏显眼四态动效与移动切换器（`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）**：
     - 徽标显示 `s.harness || s.cmd`，保留并复用 `codex` / `agy` 明暗主题色；
     - 按 Spec §3.1 实现 `working`（左色条 + 流光扫描 + 旋转图标 + `工作中`）、`done`（完成瞬间 1.2s 高亮脉冲与勾选弹出 + 未读保持绿色高亮直至查看）、`blocked`（琥珀色左色条 + 柔和呼吸高亮 + `待审批`/`待回复`/`待登录` + `message` 悬浮提示）、`error`（红色左色条 + 底色 + `出错`）及 `prefers-reduced-motion: reduce` 静态高对比降级；
     - 同步更新 `TerminalView.vue` 的 `#quick-switch` 列表状态指示。
  4. **静默刷新解耦（`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）**：
     - 将内部防并发标志 `inFlight` 与手动刷新按钮旋转态 `refreshing` 分离，仅显式非静默刷新（如点击刷新按钮或重试按钮）置 `refreshing = true`；
     - 梳理 `App.vue` 生命周期/返回/终端 `refresh-sessions` 回调及后台轮询、事件流补拉、切会话等自动刷新入口统一走 `{ silent: true }`，确保静默刷新在途期间不触发按钮旋转或禁用，且手动点击可凭递增版本号覆盖前序静默请求并在完成时正确复位 `refreshing` 与 `inFlight`。
  5. **网页端 `Shift + Enter` 换行（`web/src/components/TerminalView.vue`）**：
     - 在 `TerminalView.vue` 通过 `terminal.parser.registerCsiHandler` 被动追踪 Kitty keyboard 栈（`CSI > / = / < u`、区分主/备用屏或随 `ESC c` / `CSI ! p` / `disposeConnection` 复位，**不**主动回复 `CSI ? u`）；
     - 在 `attachCustomKeyEventHandler` 中拦截纯 `Shift + Enter`：`keydown` 调用 `event.preventDefault()` 并发送 `kittyFlags > 0 ? '\x1b[13;2u' : '\x1b\r'` 返回 `false`，`keypress`/`keyup` 同样返回 `false` 防止 xterm.js 额外输出 `\r` 误提交；保留 `composerEnter` 原 `Shift + Enter` 换行行为；补充 Kitty keyboard 栈追踪纯逻辑单测。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）通过，前端状态机、未读提醒与 Kitty keyboard 栈追踪单元测试全部通过。

### U4：隔离环境真实浏览器验收、未实证契约补验与收尾清理

- **目标**：在完全隔离的沙盒/本地开发实例中完成端到端真实浏览器验证、补验 `agy` 在线轮次外部契约，确认既有回归不被破坏并清理所有临时产物。
- **关键步骤与范围**：
  1. 在仓库根目录构建内嵌二进制 `.runtime/limpet-server-012`（`-tags limpet_embed`），以 `LIMPET_HOME="$PWD/.runtime/dev-home-012"`、空闲端口与 `LIMPET_WORKER_LAUNCH=direct` 启动临时服务；
  2. 编写并在验证后移除的临时 Playwright 脚本（或复用现有测试夹具风格在 `.runtime/` 运行），逐条验证 Spec §5.3 的全部浏览器场景：
     - 后台会话运行 mock `codex` 完成 `working → done`、`blocked`（审批）、`error` 时侧边栏实时切换显眼动效与徽标，无需等 5s 轮询；
     - 验证 `document.title` 切换为 `(1) Limpet` / `(2) Limpet` 与 `<link rel="icon">` 动态红点替换，点击进入会话后数字减 1 至恢复 `Limpet` 与 `/limpet.svg`；
     - 验证普通 Shell 内手启与退出 `codex` / `agy` 后徽标切换与清零；
     - 验证后台 5s 定时静默刷新与切会话期间刷新按钮不旋转/不禁用，手动点击刷新按钮正常旋转并在完成后停止；
     - 验证网页端终端按下 `Shift + Enter` 在 mock `codex` 与开启 Kitty keyboard 模式下均插入换行而不提交，在 Shell 中不产生 `;2u` 乱码，重连已开启 Kitty 的会话后仍生效；
     - 验证暗色/浅色主题及移动端窄屏 `#quick-switch` 展示正常；
     - 运行现有核心端到端回归（如 `tests/limet-reconnect-browser-test.mjs`），确认原有终端链路与快照录制无回归；
  3. **现场补验未实证外部契约**：在隔离测试环境中拉起已登录的真实 `agy`，完成一轮简短对话并正常退出，核实其真实 `working → done`（及正常退出序列）能准确驱动侧边栏完成动画与标签页红点消退（记录实际观测到的 OSC 7501 序列或行为；若因外部登录态缺失阻塞则明确向用户报告未验证项）；
  4. **收尾清理**：使用普通 `kill` 停止 `.runtime/limpet-server-012`，删净 `.runtime/dev-home-012`、`.runtime/limpet-server-012` 及临时脚本/截图，确认 `git status` 仅含本任务预期代码提交、未触碰 `~/.limpet` 与 `~/.limpet-dev`。
- **完成证据**：全部验收项通过记录（含实机/mock 观测数据与异常分母核对）+ 临时产物清理确认。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（Conventional Commits + 实际执行 agent/模型 `Co-authored-by` 尾注，**不主动 push**）；严禁执行 `deploy/install.sh` 或触碰 `~/.limpet` / `~/.limpet-dev`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警/异常/跳过计数时必须带总量分母，区分既有边界与新增异常；先给明确通过/阻塞结论与变更清单，再列验证明细；若存在未能实测的外部契约（如无在线环境时的真实 `agy` 对话），须显式标为未核实并说明原因。
3. **测试隔离与清理**：本地运行压测或浏览器端到端验证期间不要后台并行 `go test` / `pnpm build` 争抢资源；测试完毕务必清理 `.runtime/` 与 `/tmp` 下产生的临时产物。

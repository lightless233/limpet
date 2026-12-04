# Plan 026：全宽显示（替代锁定原宽）

- **对应 Spec**：[Spec 026](../specs/026-2026-12-04-full-width-display.md)
- **日期**：2026-12-04（修订二）
- **范围**：跨层改动 `server/`（协议帧、Bridge 透传、Worker 尺寸决策与事件泵）与 `web/`（全宽状态决策、顶栏按钮、轻提示、单连接预检 + 一次性 `launchMode` 干净重连、窗口物理拉宽自动收敛与旧版 Worker 降级）；不修改 SQLite schema、`tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：先在后端落地新控制帧、`decodeResize` 统一判定表、Worker 原子全宽决策 / `immediate` / `expandOnly` 与事件泵扩展并跑通并发竞态单测（单元 1）；再在前端落地纯状态决策模块、顶栏「全宽显示」UI、`launchMode` 状态机、三态失活槽对账、侧栏/窗口物理拉宽自动收敛与旧版 Worker 降级并跑通单测与构建（单元 2）；最后构建内嵌二进制，在独立临时 `LIMPET_HOME` 完成全套 Playwright 专项（含静止备用屏右侧标记与独立 PTY `SIGWINCH` 探针）与 `S1–S10` 回归并严格清理（单元 3）。

---

### 单元 1：后端协议扩展、Bridge 透传与 Worker 全宽决策

- **目标**：
  1. 在 `server/proto.go` 与 `server/bridge.go` 落地 Spec 026 §4 协议：`ftReady` / WS `ready` 携带能力位 `fullWidth: true`；拆分出站 `ftReady`/`ftSize` 尺寸读取与入站 `decodeResize` 命令解析，入站严格实现 §4.2 统一判定表（显式 `false` 等同省略、冲突组合整帧丢弃、保留旧 `restore:false` 纯锁定与非零带 `restore` 剥离兼容）；新增出站控制帧 `ftFullWidth`（`0x09`）透传为 WS `{"type":"fullWidth","status":"enabled"|"already_widest"|"exited"}`（不携带冗余尺寸字段）。
  2. 在 `server/session.go` 与 `server/workerapp.go` 扩展 `viewerEvent` 支持 `ftOutput`、`ftSize`、`ftFullWidth` 三类事件经 `v.queue` FIFO 投递；实现原子全宽目标判定（含在线宽端与 `cur` 取较宽者、离线 `wideDims` 160 上限、单端 120 兜底与在线 `< 80` 窄端边界、`ioctl` 失败后按实际 `curCols` 复核）、`immediate:true` 立刻解锁调宽（含新接入未锁定 viewer）与 `expandOnly:true` 自动退出实时校验。
  3. 迁移所有依赖旧 `decodeResize` 签名与真实新 Worker `ready` 期望的调用点与测试（如 `server/bridge_test.go:98`），保留旧 Worker `ready` 与 `restore` 断言，并在 `server/bridge_test.go` 与 `server/workerapp_test.go` 补齐 Spec 026 §6.1 全部单测。
- **涉及模块**：`server/proto.go`、`server/bridge.go`、`server/session.go`、`server/workerapp.go`、`server/bridge_test.go`、`server/workerapp_test.go`。
- **关键边界与防错点**：
  - **Bridge 与 Worker 共用单一入站判定表**：`decodeResize` 严格实现 Spec 026 §4.2 互斥规则与显式 `false` 语义；出站 `ftReady` / `ftSize` 独立解码，避免与入站控制标志耦合。
  - **锁序与防自锁（复用 `restoreWidth()` 模式）**：全宽判定与 `expandOnly` 校验全程持 `inputMu → gridMu`；采样 `s.viewers` 时短暂持 `s.viewersMu`，**在调用 `resizeLocked()` 之前必须先释放 `s.viewersMu`**；`resizeLocked()` 返回后再单独取 `s.viewersMu` 检查 `s.end.Reason != ""` 与 `v.closed.Load()` 并将 `ftFullWidth` 入队（队满走 `v.closeWith(4001, "too slow")`），严禁绕过队列直写 `fc`。
  - **实际尺寸复核与单一尺寸源**：`ftSize` 为唯一实时改尺帧；全宽请求若 `resizeLocked()` 因 `ioctl` 失败或 `gridFrozen` 未变宽，须以实际 `s.curCols > fitCols` 决定是否锁定并回报 `enabled`；`expandOnly` 仅对 `v.locked == true` 生效，拒绝时原样保留 `locked`/`dims`/`owner` 并回 `enabled`，允许退出时解锁、保留 `s.owner`、按需尝试 `resizeLocked` 并回 `exited`。
  - **事件泵三处循环统一处理控制帧**：`workerapp.go` 输出泵外层读取、`drain` 批聚与 `batchWait` 计时三处循环改为按显式事件类型区分输出帧与控制帧（`ftSize` / `ftFullWidth`），任何控制帧均先刷出已累积输出缓冲再顺序写出，且控制帧打断 `drain` 后不得进入 `batchWait`。
  - **单发 `immediate:true` 与被动申报隔离**：`immediate:true` 允许作用于尚未锁定的新连接 viewer，立刻更新 `v.dims`、在 `s.cli` 下设 `s.owner = v` 并调用 `s.resize`；普通无标志申报保持 Spec 006 被动语义（`TestCLIWorkerActiveSize` 零回归）。
- **完成标准**：`go test -race -count=1 ./server` 全量通过。

---

### 单元 2：前端全宽状态机、顶栏 UI 与兼容降级

- **目标**：
  1. 提取纯逻辑决策模块 `web/src/full-width.ts`（并配 `web/tests/full-width.test.mjs` 确定性单测），覆盖 `limpet.full-width` 默认与偏好判定（旧键 `'true'`/`'false'` 均不继承）、`launchMode` 启动决策与回退防循环、三态失活槽对账、基于 `.terminal-frame` 边框盒宽（含拒绝时按请求宽更新基线）与净宽的物理拉宽/列数测算，以及旧版无 `ready.fullWidth` Worker 四路径降级判定。
  2. 在 `web/src/components/AppIcon.vue` 与 `web/src/components/TerminalView.vue` 将顶栏「锁定原宽」替换为「全宽显示」（横向展开语义图标、`aria-label="全宽显示"`、`:aria-pressed="fullWidthActive"`、动态 `title`、工具弹层旧 Worker 提示文案），复用既有浮动 `role="status"` 轻提示展示「当前已是最宽终端」。
  3. 在 `TerminalView.vue` 落地 `launchMode`（`'auto' | 'locked' | 'adaptive' | 'adaptiveImmediate'`）状态机：
     - 保持 `observeLayout` 单连接不可变模式与 `ftSize` 经 `deliver()` 屏障的唯一实时改尺路径（`ftFullWidth` 永不直接调 `terminal.resize()`）；
     - 持续用 `ready` 与所有合法 `size` 帧维护 `current.remoteSize`（仅 `mountedLocked === true` 时将 `size` 经 FIFO 应用到 xterm）；
     - 完整处理被动首连/重连、主动开关、窗口物理拉宽自动收敛（含侧栏松手复核）、保活槽失活三态对账，以及 Spec 007–018 旧版 Worker 降级。
- **涉及模块**：`web/src/full-width.ts`、`web/tests/full-width.test.mjs`、`web/src/components/AppIcon.vue`、`web/src/components/TerminalView.vue`（及按需微调 `web/src/style.css`）。
- **关键边界与防错点**：
  - **已是最宽零闪烁 + 换连后 `ready` 复核防缩窄**：主动点击开启收到 `already_widest` 时原 WS 不断开、不重建终端、不写偏好，弹「当前已是最宽终端」；收到 `enabled` 后触发 `connect('locked', { persistOnConfirm: true })`，在新连接 `ready` 复核 `ready.cols > fitCols` 成立后才确认并写入 `limpet.full-width = 'true'`，否则静默回退 `connect('adaptive')` 并弹轻提示（杜绝换连期间 CLI 缩窄导致的错锁与重连循环）。
  - **一次性 `launchMode` 彻底防循环**：被动 `'auto'` 收到 `already_widest` 或自动退出收到 `exited` 后均切入 `connect('adaptive')`，记录当前偏好快照并在本连接周期内压住偏好回弹（直至用户主动点击、偏好被显式改写或断线重连），绝不与 `reconcileActive()` 形成应用内重连环。
  - **主动取消全宽仅在新连接单发 `immediate:true`**：写入 `limpet.full-width = 'false'` 后直接 `connect('adaptiveImmediate')`，旧连接静默关闭绝不发 `immediate:true`，新连接首次 `fitLayout()` 单发一次 `immediate:true`，彻底消除双连接 `owner` 竞态。
  - **失活槽三态对账**：每条连接至多一个在途请求；`deactivate()` 仅撤销 UI/重连副作用，后台仍消费 `ftFullWidth` 更新 `current.serverLocked`；`reconcileActive()` 等在途结算后同时检查 `serverLocked !== mountedLocked` 与偏好变化，任意失配均通过干净重建收敛。
  - **自动收敛基线与侧栏松手复核**：进入全宽时记录 `.terminal-frame` 边框盒宽 `getBoundingClientRect().width`；`watch(() => props.sidebarResizing)` 松手与 `reconcileActive()` 均复核自动收敛；发 `expandOnly:true` 时捕获 `reqBorderWidth`，收到 `enabled` 时用 `reqBorderWidth`（非收包时宽度）更新基线并在当前边框盒宽已进一步增大时复核一次；单纯调小字号绝不触发退出或 `resize`。
  - **旧版 Worker 降级与壳层断言**：严格按 Spec 026 §4.4 处理无尺寸与 Spec 007–018 旧 Worker；保留 `tests/limet-reconnect-browser-test.mjs` 全部锚点（`heading "Limpet"`、`"新建会话"`、`<aside aria-label="会话列表">`、`"刷新页面"`）。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全部通过。

---

### 单元 3：内嵌构建、隔离环境真实浏览器 E2E 验收与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端二进制，在独立临时 `LIMPET_HOME` 完成 Spec 026 §六.3 全部端到端场景验证、`S1–S10` 全量回归与严格清理。
- **涉及模块**：无产品代码变更（验收后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离预检**：复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-026" ./server`；使用独立绝对路径临时 `LIMPET_HOME`、`127.0.0.1` loopback 与预留空闲端口（`PORT` / `PORT+2`）。
  2. **Playwright 专项验证**：
     - **桌面最宽端点击**：160 列单开点击「全宽显示」，断言「当前已是最宽终端」提示可见、**原 WebSocket 未关闭且零新增 WS 连接**、按钮 `aria-pressed="false"`；
     - **桌面窄分屏 + 字号隔离 + 侧栏/窗口拉宽自动收敛**：100 列单开点击「全宽显示」展开至 120 列出现横向滚动；100 列内调小字号不退出且不发 `resize`；拖动侧栏或拉宽窗口至 150 列自动退出填满视口无黑边、不覆写 `limpet.full-width`，同连接内再缩回 100 列不抖动回环；
     - **手机首次默认开启 + 120 列兜底**：移动端（`< 80` 列）清库首次进入新建会话，默认激活 120 列全宽横滑；
     - **静止备用屏 TUI 右侧列恢复**：200 列 PTY 静止备用屏 TUI 在第 150 列输出标记，手机 42 列自适应进入后点击「全宽显示」，不触发任何新输出即横向滚动至第 150 列验证标记立即可见；
     - **离线 160 上限 vs 在线 200 恢复**：独立 PTY 探针验证离线 240 列压窄后点全宽恢复为 160 列；在线 200 列 CLI 保持申报、先经另一端压窄 PTY 后，手机点全宽恢复至 200 列且续验 CLI 原 `owner` 语义；
     - **取消全宽立刻 `resize`**：手机从全宽点取消，独立 PTY 探针确认未敲任何键即收到 `SIGWINCH` 并收缩至手机窄列数；再点全宽恢复宽屏。
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（显式传入绝对 `SERVER_BIN` 与隔离 `LIMPET_HOME`，不修改脚本），验证 `S1–S10` 全绿。
  4. **严格清理**：先经 `POST /api/term/:id/close` 关闭本轮全部测试会话并确认 0 残留 worker → 普通 `kill`（SIGTERM）停测试 server → 清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-026`，确认 `~/.limpet` 与 `~/.limpet-dev` 未触碰。

---

## 跨单元关键不变量

1. **后端锁序与唯一实时尺寸源**：`inputMu → gridMu → viewersMu` 锁序不变（采样后释放 `viewersMu` 再调 `resizeLocked()`）；`ftSize` 为唯一实时改尺入口，`ftFullWidth` 仅结算模式状态，全部经 `v.queue` 由输出泵单写者保序发送，关停期受 `s.end.Reason` 保护零 channel panic。
2. **最宽零闪烁、零重连环、零双连接 `owner` 竞态**：`already_widest` 不断连不重建；`launchMode` 压住单连接回弹与换连缩窄错锁；`immediate:true` 仅在新连接单发；`expandOnly:true` 经 Worker 实时校验绝不缩窄 PTY 或夺取 CLI `owner`；全宽态调字号不触发自动退出与 `resize`。
3. **保活槽三态对账与跨版本兼容**：后台槽不丢弃在途应答且切回时按 `mountedLocked` / `serverLocked` / 偏好三态对账；Spec 007–018 与无尺寸旧 Worker 均尽力降级；Spec 006/008/014/015/016/025 契约与 `S1–S10` 全部零回归。

# Plan 016：前端 6 会话 LRU 保活池（Session Keepalive Pool）

- 对应 Spec：[Spec 016](../specs/016-2026-12-01-session-keepalive-pool.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与共享 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：单元 1 建立无 DOM/Vue 依赖的纯 TypeScript 槽位池模型与自动终端查询报告白名单模块并完成单测；单元 2 打通全局会话结束联动、壳层稳定舞台挂载与单 WebGL 五路释放、`TerminalView` 的统一活性截止/后台输入封锁/单一激活对账流水线；单元 3 串行完成内嵌构建、Playwright 专项验收与原样 `S1–S10` 回归。

---

### 单元 1：LRU 槽位池与自动查询报告纯逻辑模块

- **目标**：建立纯 TypeScript 槽位状态模块与终端自动查询报告白名单模块，并以既有 Node 测试入口验证。
- **涉及模块**：新建 `web/src/terminal-pool.ts`、`web/src/terminal-report.ts`、`web/tests/terminal-pool.test.mjs`、`web/tests/terminal-report.test.mjs`。
- **核心边界与要求**：
  - `terminal-pool.ts`：导出 `TERMINAL_POOL_CAPACITY = 6`；分离稳定顺序 `mounted` 与 LRU 活跃序及槽位元信息（`initialName`、`ended`）；覆盖命中激活（不重排 `mounted`）、满容量淘汰 LRU 队尾、按 `id` 与实例代次幂等移除、标注活跃槽位 `ended` 并在离场时立即清退，以及 `authExpired` 批量清退非活跃槽位；
  - `terminal-report.ts`：对齐 `server/workerapp.go` 的 `isTerminalReportOnly` 判定规则，仅对整段均为自动终端查询/焦点报告的 `onData` 载荷返回 `true`，明确拒绝普通文本、IME 提交与 SGR/X10 鼠标报告；
  - 仅使用 Node 原生类型擦除兼容的 TypeScript 语法。
- **完成标准**：`npm --prefix web test`（含上述两份新增测试）全绿。

---

### 单元 2：壳层舞台挂载、生命周期收口、输入封锁与单一激活对账

- **目标**：在 `sessions.ts`、`App.vue`、`style.css` 与 `TerminalView.vue` 中落地稳定 6 槽舞台、统一两级终态与握手截止、后台输入封锁、五路 WebGL 释放以及单一激活/偏好对账流水线。
- **涉及模块**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/style.css`、`web/src/components/TerminalView.vue`。
- **核心边界与要求**：
  - **结束事件联动（`sessions.ts`）**：`useSessions` 支持注册会话结束回调，使 `endSession(id)` 无论来自 `session_ended`、`snapshot` 缺席、`/api/term` 差集还是侧栏关闭，都能保留既有 HTTP 代次保护并同步通知壳层；
  - **壳层舞台与分层布局（`App.vue` + `style.css`）**：
    - `App.vue` 共用导航激活/离场逻辑服务 `open()` 与 `onPopState()`（历史栈写入仍归 `open()`），按规则处理后台结束即刻清退、活跃结束仅置 `slot.ended` 待离场清退、`authExpired` 清退非活跃槽位且后续历史切换不留后台槽，以及非可保活态离场即刻清退（不误清 LRU 淘汰项的未读）；
    - `.terminal-stage` 作为 `.limpet-layout` 右栏/覆盖舞台，以稳定 `v-for`（`:key="slot.id"`）挂载 `<TerminalView>`；不向 `SessionList` 施加无层 `display`，确保 `< 64rem` 列表态舞台退居列表层下且保留内部尺寸、`>= 64rem` 占右栏并支持空态 `<main>`；`<main class="terminal-page">` 使用 `inset-inline: 0; top: 0`（无冲突 `bottom: 0`）配合 `visibility: hidden` + `pointer-events: none` + `inert` + `aria-hidden` + `data-terminal-active` + `data-session-id`，保留移动端 `visualViewport` 与桌面锁宽 `.terminal-pan`；
  - **`TerminalView.vue` 全局契约落地**：
    - 静态 `id` / `for` / `popovertarget` / `aria-describedby` 全部迁为每实例 `useId()` 派生；
    - **输入与监听隔离**：用户 `sendUserInput()`、`onBinary` 与非 `isTerminalReportOnly` 的 `onData` 在 `!active` 时一律拦截；全局 `keydown`/`visualViewport`/`online`/`visibilitychange` 与自动聚焦守卫 `props.active`；失活收起 popover、失焦、清选区（含 `terminal.clearSelection()`）、清实时输入/粘性 Ctrl/手势/缩放、取消 `followFrame` 并保留 `pendingFit = true` 取消待执行 `fitFrame`/`fitTimer`；
    - **单一生死出口与 60s 握手总截止**：记录拨号 `startedAt`，未 `ready` 前 `ping` 不续期握手截止；后台断线/超时/错误一律直接清理连接并发出 `evict`，不发起 `checkSession()` 或退避重连；离场处于非可保活态时递增 `gen` 撤销在途核对与 timer 并 `evict`；`props.authExpired` 为真时禁止抢跑拨号；
    - **五路 WebGL 统一释放**：精确记录 `WebglAddon` 所属 `{ addon, gl }`，统一覆盖失活、`disposeConnection()`、`onBeforeUnmount()`、加载异常与 `onContextLoss`，按身份匹配先 `dispose()` 再在未 lost 时调用 `loseContext()`；
    - **单一激活与偏好对账**：后台 `submitScrollback()` 不触发 `connect()`，`connect()` 一律取 `store` 最新 `loadScrollback()`；单一对账入口合并处理激活（`flush: 'post'`）与活跃期 `scrollback` 变化，先 `checkLiveness()`、一次性合并 `scrollback`/`lockWidth`/`fontSize` 重建判定（最多 1 次 `connect()`；未 `ready` 时待 `openTerminal()` 复核）、再于 `nextTick` 视口样式落盘后完成 WebGL 重挂、去重 `fit`（守卫 `pendingFit || reportedSize === null` 与旧 worker 缺 `remoteSize` 初 fit）、`followOuter(false)`（或锁宽宽度与 `syncRail()`）及桌面聚焦。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build`（`vue-tsc -b` + `vite build`）全绿。

---

### 单元 3：内嵌构建、Playwright 专项验收与 `S1–S10` 串行回归

- **目标**：以固定输出路径编译内嵌测试二进制，在 `LIMPET_HOME=~/.limpet-dev`（共享 settings 走浏览器路由隔离；若验证真实 `PUT` 广播则用独立临时 home）串行完成 Spec 016 §6.3 Playwright 专项验收与既有 `S1–S10` 回归。
- **验收要点**：
  - 确认 `server/`、`go.mod`、`go.sum`、`tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json` 零修改；
  - `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-016" ./server` 全部通过；
  - 专项 Playwright 使用 `$PWD/.runtime/limpet-server-016`，以 `main[data-terminal-active="true"][data-session-id="..."]` 定位并按 UUID 独立统计 WS 建连/升级/关闭与 `/api/term` 请求，逐项验证 Spec 016 §6.3（含秒切与后台输出、舞台 `getBoundingClientRect`/`elementFromPoint`/Tab 与 `visualViewport` 模拟、`popstate`/未读/重命名/主题、LRU=6 淘汰与改序、桌面 DOM/WebGL 与移动/锁宽的 `viewportY`/可见行/外层滚保持、鼠标拖动/桌面 IME 提交下后台输入封锁、WS 升级与 `ready` 卡住 60s 淘汰、延后前台核对与双顺序终态竞态、活跃 A + 后台 B 复测 `S4`、后台拖侧栏 `0` 帧与延后首报 `1` 帧、hook `getContext` 实证 `isContextLost()` 与 `<= 1` 活跃 WebGL2 上下文及回退 DOM、延迟 `PUT /api/settings` 并发切换与单次重建）；
  - 清理专项测试会话并普通 `kill` 停服后，传入 `SERVER_BIN="$PWD/.runtime/limpet-server-016"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全绿；
  - 普通 `kill` 收尾并清理临时脚本、隔离临时 home（如有）与 `.runtime/limpet-server-016`（不动正式 `~/.limpet` 与历史 handoff 文件），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **槽位生命周期统一收口**：稳定 DOM 序与 LRU 活跃序分离；`slot.ended` 分离活跃尾输出与后台即刻清理；连接期 60s 握手总截止与后台 `evict` 单一生死出口杜绝死槽与后台重连风暴。
2. **输入闸门与后台静默隔离**：后台实例封锁所有用户鼠标/按键/延迟 IME 输入（仅放行标准自动查询报告），清零原生/画布选区与弹窗污染，并发 `0` 帧非零 PTY `resize`。
3. **单一激活对账与 FIFO Fit 流水线**：后台偏好变更不抢跑重连，激活与保存完成共用同一对账入口合并 `connect()` 并经 `nextTick → scheduleFit → FIFO` 守卫延后首报与最终几何。
4. **单 WebGL 精确持有与五路释放**：同页至多 `1` 个活跃终端 WebGL renderer，精确捕获其 `{ addon, gl }` 并经由统一身份匹配释放路径覆盖五种退出场景，释放后 `loseContext()` 使旧上下文进入 `lost` 状态。

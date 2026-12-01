# Plan 016：前端 6 会话 LRU 保活池（Session Keepalive Pool）

- 对应 Spec：[Spec 016](../specs/016-2026-12-01-session-keepalive-pool.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与共享 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：单元 1 建立无 DOM/Vue 依赖的纯 TypeScript 槽位池与超时判定模块并完成单测；单元 2 打通全局会话结束联动、壳层稳定舞台挂载、单 WebGL 统一释放、`TerminalView` 的统一活性截止/后台输入闸门/单一激活对账流水线；单元 3 串行完成内嵌构建、Playwright 专项验收与原样 `S1–S10` 回归。

---

### 单元 1：LRU 槽位池与连接超时纯逻辑模块与单测

- **目标**：建立纯 TypeScript 槽位状态与连接超时判定模块，并以既有 Node 测试入口确定性验证。
- **涉及模块**：新建 `web/src/terminal-pool.ts`、`web/tests/terminal-pool.test.mjs`。
- **核心边界与要求**：
  - 导出 `TERMINAL_POOL_CAPACITY = 6`；
  - 分离稳定顺序 `mounted` 与 LRU 活跃序及槽位元信息（`initialName`、`ended`）：命中激活不重排 `mounted`、满容量淘汰 LRU 队尾、按 `id` 幂等移除、标注活跃槽位 `ended` 并在离场时立即清退，以及 `authExpired` 批量清退非活跃槽位；
  - 提供纯连接超时判定函数：`connecting` 阶段按 `startedAt` 判 60s 握手总截止（期间 `ping` 刷新 `lastMsgAt` 不续期）；`connected` 阶段按 `lastMsgAt` 判 60s 心跳超时；终态永不超时；
  - 仅使用 Node 原生类型擦除兼容的 TypeScript 语法。
- **完成标准**：`npm --prefix web test`（含 `terminal-pool.test.mjs`）全绿。

---

### 单元 2：壳层舞台挂载、生命周期收口、输入闸门与单一激活对账

- **目标**：在 `sessions.ts`、`App.vue`、`style.css` 与 `TerminalView.vue` 中落地稳定 6 槽舞台、统一两级终态与握手截止、后台输入封锁、单 WebGL 统一释放以及单一激活/偏好对账流水线。
- **涉及模块**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/style.css`、`web/src/components/TerminalView.vue`。
- **核心边界与要求**：
  - **结束事件联动（`sessions.ts`）**：`useSessions` 支持注册会话结束回调，使 `endSession(id)` 无论来自 `session_ended`、`snapshot` 缺席、`/api/term` 差集还是侧栏关闭，都能保留既有 HTTP 代次保护并同步通知壳层；
  - **壳层舞台与分层布局（`App.vue` + `style.css`）**：
    - `App.vue` 共用导航激活/离场逻辑服务 `open()` 与 `onPopState()`（历史栈写入仍归 `open()`），按规则处理后台结束即刻清退、活跃结束仅置 `slot.ended`（透传 `:ended="slot.ended"`）待离场清退、`authExpired` 清退非活跃槽位且后续历史切换不留后台槽，以及非可保活态离场即刻清退（不误清 LRU 淘汰项的未读）；
    - `.terminal-stage` 作为 `.limpet-layout` 右栏/覆盖舞台，以稳定 `v-for`（`:key="slot.id"`）挂载 `<TerminalView>`；不向 `SessionList` 施加无层 `display`，确保 `< 64rem` 列表态舞台退居列表层下且保留内部尺寸、`>= 64rem` 占右栏并支持空态 `<main>`；`<main class="terminal-page">` 使用 `inset-inline: 0; top: 0`（无冲突 `bottom: 0`）配合 `visibility: hidden` + `pointer-events: none` + `inert` + `aria-hidden` + `data-terminal-active` + `data-session-id`，保留移动端 `visualViewport` 与桌面锁宽 `.terminal-pan`；
  - **`TerminalView.vue` 全局契约落地**：
    - 静态 `id` / `for` / `popovertarget` / `aria-describedby` 全部迁为每实例 `useId()` 派生；
    - **输入与监听隔离**：后台 `!props.active` 时拦截 `sendUserInput()` 与 `terminal.onBinary`，`terminal.onData` 仅放行以 `\x1b` 开头且非鼠标跟踪报告（`\x1b[M` / `\x1b[<`）的自动查询回复；全局 `keydown`/`visualViewport`/`online`/`visibilitychange` 与自动聚焦守卫 `props.active`；失活收起 popover、失焦、清选区（含 `terminal.clearSelection()`）、清实时输入/粘性 Ctrl/手势/缩放、取消 `followFrame` 并保留 `pendingFit = true` 取消待执行 `fitFrame`/`fitTimer`；
    - **单一生死出口与 60s 握手总截止**：记录拨号 `startedAt` 并复用单元 1 超时纯函数，未 `ready` 前 `ping` 不续期握手截止；后台断线/超时/错误一律直接清理连接并发出 `evict`，不发起 `checkSession()` 或退避重连；离场处于非可保活态时递增 `gen` 撤销在途核对与 timer 并 `evict`；`props.authExpired` 为真时禁止抢跑拨号；
    - **单 WebGL 统一释放与异常清理**：加载前记录 `.xterm-screen` 既有 canvas 快照，加载成功后精确绑定 `{ addon, gl }` 并经单一身份匹配入口统一覆盖失活、`disposeConnection()`（含重连与 `onBeforeUnmount()`）与 `onContextLoss`（先清引用 → `dispose()` → 未 lost 时 `loseContext()`）；`loadAddon()` 构造中途抛错时在 `catch` 分支基于前快照回收新增 canvas/GL 并调用 `addon.dispose()` 回退 DOM；
    - **单一激活与偏好对账**：后台 `submitScrollback()` 不触发 `connect()`，`connect()` 同步最新 `limpet.lock-width` 并一律取 `store` 最新 `loadScrollback()`；**切回激活（`flush: 'post'`）、活跃期 `props.scrollback` 变化与活跃态 `ready` 就绪共用同一对账入口**——先守卫终态（`props.ended` / `props.authExpired` / 本地 `ended`/`authExpired`/`error` 严禁重建），再 `checkLiveness()`、一次性合并 `scrollback`/`lockWidth`/`fontSize` 重建判定（最多 1 次 `connect()`）；无需重建时于 `syncViewport()` + `nextTick` 后复核 `props.active && connection === current`，完成 WebGL 重挂、去重 `fit`（守卫 `pendingFit || reportedSize === null` 与旧 worker 缺 `remoteSize` 初 fit）、**与 fit 解耦的移动端 `followOuter(false)`**（有 fit 放 FIFO 后、无 fit 在 `nextTick` 后直接执行；锁宽刷新宽度与 `syncRail()`）及桌面聚焦。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build`（`vue-tsc -b` + `vite build`）全绿。

---

### 单元 3：内嵌构建、Playwright 专项验收与 `S1–S10` 串行回归

- **目标**：以固定输出路径编译内嵌测试二进制，在 `LIMPET_HOME=~/.limpet-dev` 下串行完成 Spec 016 §6.3 Playwright 专项验收与既有 `S1–S10` 回归。
- **验收要点**：
  - 确认 `server/`、`go.mod`、`go.sum`、`tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json` 零修改；
  - `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-016" ./server` 全部通过；
  - 专项 Playwright 使用 `$PWD/.runtime/limpet-server-016`，以 `main[data-terminal-active="true"][data-session-id="..."]` 定位，按 UUID 统计 WS 建连与关闭，并独立识别 `/api/term` 请求来源（全局轮询 vs 终端断线核对），验证 Spec 016 §6.3 全部条款：
    - 秒切与后台输出、舞台 `getBoundingClientRect`/`elementFromPoint`/Tab 与 `visualViewport` 模拟、`popstate`/未读/重命名/主题、LRU=6 淘汰与改序；
    - 桌面 `viewportY` + 顶部可见行与移动/锁宽 `.terminal-frame` 滚动保持（含同尺寸往返后台输出后自动贴底）；
    - 按住鼠标切走再释放无隐藏输入写入 + 后台查询回复/`pong` 正常、popover/焦点/零重复 `id`；
    - 后台断线即时淘汰无重连、中继短暂扣住活跃 WS `1000` 验证 `session_ended` 先到时离场立即清退、活跃退出尾输出保留，以及活跃 A + 后台 B 复测 `S4`（保持真实 `/api/settings` 302 不被拦截）；
    - 后台拖侧栏 `0` 帧与延后首报 `1` 帧；
    - hook `getContext` 实证**实际启用 WebGL（创建数 `>= 1`）**、旧 context `isContextLost() === true` 与同页非 lost 终端 WebGL2 上下文 `<= 1`；
    - **仅在偏好子用例作用域内**拦截 `GET/PUT /api/settings`（测完 `unroute`），验证延迟 `PUT` 回包在后台/切回/终态活跃 A（不破坏最终输出）、延迟 `ready` 锁宽对账及组合 `lockWidth`+`scrollback` 单次重建；
  - 清理专项测试会话并普通 `kill` 停服后，传入 `SERVER_BIN="$PWD/.runtime/limpet-server-016"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全绿；
  - 普通 `kill` 收尾并清理临时脚本与 `.runtime/limpet-server-016`（不动正式 `~/.limpet` 与历史 handoff 文件），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **槽位生命周期统一收口**：稳定 DOM 序与 LRU 活跃序分离；`slot.ended` 分离活跃尾输出与后台即刻清理；纯函数 60s 握手/心跳超时判定与后台 `evict` 单一生死出口杜绝死槽与后台重连风暴。
2. **输入闸门与后台静默隔离**：后台实例拦截所有用户输入与鼠标事件（仅放行 `\x1b` 开头非鼠标自动回复），清零原生/画布选区与弹窗污染，并发 `0` 帧非零 PTY `resize`。
3. **单一激活对账与 FIFO Fit 流水线**：激活、活跃 `props.scrollback` 变化与活跃 `ready` 共用一条带终态守卫的对账入口，合并 `connect()` 并经 `nextTick` 复核后执行去重 `fit` 与解耦后的移动端 `followOuter(false)`。
4. **单 WebGL 精确持有与统一释放**：同页至多 `1` 个活跃终端 WebGL renderer，精确绑定 `{ addon, gl }` 统一释放并 `loseContext()`，加载中途抛错按前快照清理新增 canvas/GL 后回退 DOM。

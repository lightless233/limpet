# Plan 016：前端 6 会话 LRU 保活池（Session Keepalive Pool）

- 对应 Spec：[Spec 016](../specs/016-2026-12-01-session-keepalive-pool.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：单元 1 建立无 DOM/Vue 依赖的纯 TypeScript LRU 保活池状态模块与单测；单元 2 打通 `sessions.ts` 结束通知、`App.vue` + `style.css` 稳定挂载与显隐分层、`TerminalView.vue` 的 `active` 静默/对账生命周期、多实例 DOM `id` 隔离及单 WebGL 上下文配额回收；单元 3 串行完成内嵌构建、Playwright 专项验收与既有 `S1–S10` 回归。

---

### 单元 1：LRU 保活池纯逻辑模块与单测

- **目标**：建立纯 TypeScript 保活池状态模块，将**稳定 DOM 挂载序**与**LRU 淘汰序**解耦，覆盖容量上限、命中激活、溢出淘汰、按 ID 淘汰及非活跃批量淘汰，并以既有 Node 测试入口验证。
- **涉及模块**：新建 `web/src/terminal-pool.ts`、`web/tests/terminal-pool.test.mjs`。
- **核心边界与要求**：
  - 导出常量 `TERMINAL_POOL_CAPACITY = 6`；
  - 维护稳定顺序的 `mounted: string[]` 与最近使用顺序的 `lru: string[]`：
    - 命中已在池内的 `id`：仅把 `id` 升至 MRU，**绝不改变 `mounted` 数组内既有元素顺序**；
    - 接入不在池内的 `id`：达到容量 `6` 时先淘汰 LRU 队尾条目（从 `mounted` 与 `lru` 移除并记录被淘汰 `id`），再将新 `id` 追加到 `mounted` 尾部并设为 MRU；
    - 提供按单个 `id` 移出与按当前 `activeId` 批量淘汰非活跃条目的纯状态迁移（用于后台结束、后台断线、离开非可保活态及 `authExpired` 收口）；
  - 仅使用 Node 原生类型擦除兼容的 TypeScript 语法。
- **完成标准**：`npm --prefix web test`（含 `terminal-pool.test.mjs`）全绿。

---

### 单元 2：壳层保活池挂载、`TerminalView` 生命周期隔离与单 WebGL 回收

- **目标**：在 `App.vue`、`style.css`、`sessions.ts` 与 `TerminalView.vue` 中落地 6 会话保活池挂载、零重排隐式隐藏、多实例 DOM/事件隔离、后台零 `resize`/重连风暴及单 WebGL 上下文配额防护。
- **涉及模块**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/style.css`、`web/src/components/TerminalView.vue`。
- **核心边界与要求**：
  - **结束事件联动（`sessions.ts`）**：`useSessions` 支持注入或注册会话结束回调，使 `endSession(id)` 无论由 `session_ended`、`snapshot` 缺席、`/api/term` 差集还是侧栏关闭触发，都能同步通知壳层收口（后台会话立即从保活池移出，当前活跃会话仍保留展示直至用户切走）；
  - **壳层挂载与分层布局（`App.vue` + `style.css`）**：
    - `App.vue` 集成单元 1 保活池状态，在 `.terminal-stage` 内以稳定 `v-for`（`:key="id"`）挂载全部池内 `<TerminalView>`，同步覆盖 `open()`、`back()`、`onPopState()`（前后台恢复）、`endSession`、离开非可保活态即时淘汰及 `authExpired` 保留活跃会话并清空非活跃槽位；
    - 非活跃 `<TerminalView>` 使用 `visibility: hidden` + `pointer-events: none` + `inert` + `aria-hidden="true"` + `data-terminal-active="true" | "false"` 隐藏于底层，保留原生 `scrollTop`/`scrollLeft` 且对辅助技术与 `S1–S10` 完全不可见；
    - 移动端（`< 64rem`）在 `!activeId` 时使 `.terminal-stage` 脱离网格流退居 `<SessionList>` 之下且保持内部盒子尺寸；桌面端（`>= 64rem`）在 `!activeId` 时保留右栏占位 `<main>`；严格遵守 Tailwind v4 `@layer` 优先级，且 `<main class="terminal-page">` 在 `.terminal-stage` 内使用 `inset-inline: 0; top: 0` 保留软键盘 `visualViewport` 适配；
  - **多实例隔离、单 WebGL 与静默/对账生命周期（`TerminalView.vue`）**：
    - 新增 `active: boolean` prop 与 `evict` emit，响应最新 `sessionName` 与 `activeHarness`；所有静态 DOM `id` 与对应 `for`/`popovertarget`/`aria-describedby` 迁为每实例 `useId()`；
    - 扩展 Spec 015 的 `fitPaused()` 为 `Boolean(pinching) || props.sidebarResizing || !props.active`，并在 `ResizeObserver`、`onWriteParsed`、全局 `keydown`/`visualViewport`/`online`/`visibilitychange` 与 `openTerminal()` 自动聚焦中遵守 `!props.active` 静默守卫；后台期间持续消费 WS 数据、应答 `pong` 与自动查询，严禁发送任何非零 `resize` 帧；
    - 后台异常断线 / 60s 无声超时 / `error` 直接 emit `evict` 由壳层移除，绝不发起后台 `checkSession()` 或退避重连循环；
    - **失活同步清理**：收集 `.xterm-screen` 内 `<canvas>`，调用 `webgl.dispose()` 回退 DOM 渲染后触发 `WEBGL_lose_context.loseContext()` 归还 GPU 配额；关闭打开中的 popover、失焦实例内焦点、清选区/手势/缩放/复制提示/实时输入/待执行定时器；若处于 `ended`/`error`/`authExpired`/`reconnecting` 则发出 `evict`；
    - **激活后对账（`flush: 'post'`）**：执行 `checkLiveness()`、同步 `scrollback` / `limpet.lock-width` / `limpet.font-size` 变更、在可用时重挂 `WebglAddon`、执行 `syncViewport()` 与去重 `fit` / `followOuter(false)`（或锁宽宽度与 `syncRail()` 刷新），并在桌面端按既有焦点守卫恢复 `term.focus()`。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build`（`vue-tsc -b` + `vite build`）全绿。

---

### 单元 3：内嵌构建、Playwright 专项验收与 `S1–S10` 串行回归

- **目标**：以固定输出路径编译内嵌测试二进制，在 `LIMPET_HOME=~/.limpet-dev` 下串行完成 Spec 016 §6.3 Playwright 专项验收与既有 `S1–S10` 回归。
- **验收要点**：
  - 确认 `server/`、`go.mod`、`go.sum` 及 `tests/limet-reconnect-browser-test.mjs` 零改动；
  - `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-016" ./server` 全部通过；
  - 专项 Playwright 使用 `$PWD/.runtime/limpet-server-016` 覆盖 Spec 016 §6.3 全部条款（桌面/移动切会话与返回列表 `0` 重连、后台新输出立即可见、移动列表无遮挡、`popstate` 前进后退、LRU=6 淘汰第 1 个与 MRU 刷新改淘汰第 2 个、上翻滚动位保持与贴底自动跟随、后台拖侧栏 `0` `resize` 帧与切回去重帧、全页活跃 WebGL2 上下文 `<= 1` 与切回正常渲染、零重复 DOM `id` 与 popover/Escape 隔离、后台断线/超时即时淘汰无重连风暴、后台结束释放槽位与活跃结束切走释放、`authExpired` 仅保当前、`fontSize`/`scrollback`/`lockWidth` 后台变更切回对账）；
  - 先经 API 关闭本轮测试会话并确认清理完成，再普通 `kill` 停止专项 server 释放 `server.lock` 与端口，然后传 `SERVER_BIN="$PWD/.runtime/limpet-server-016"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全绿；
  - 普通 `kill` 收尾并清理临时测试脚本与 `.runtime/limpet-server-016`（不动正式 `~/.limpet` 与历史 handoff 文件），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **稳定 DOM 序 + 非 `display: none` 隐藏保滚动位**：池内节点只追加与原地淘汰、不随 MRU 重排，以 `visibility: hidden` + `inert` 保留浏览器原生滚动偏移且保持单活跃无障碍树。
2. **全页活跃 WebGL2 上下文恒 `<= 1`**：仅活跃实例持有 `WebglAddon`，失活后通过公开 `dispose()` + `WEBGL_lose_context` 同步归还 GPU 上下文，切回无感重挂。
3. **后台零风暴、零污染与既有契约零回归**：后台实例不抢 PTY 尺寸、不做后台重连、不泄漏 popover/焦点/`Escape`/重复 `id`，且全部桌面/移动既有回归（含 `S1–S10`）零回归。

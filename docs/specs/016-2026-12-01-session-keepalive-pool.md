# Spec 016：前端 6 会话 LRU 保活池（Session Keepalive Pool）

- 日期：2026-12-01
- 状态：定稿（可实施）
- 关联与范围：
  - 纯前端实现（`web/`）；**零后端改动**：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，不改变侧边栏 `session.attached` 绿点语义；
  - 不修改既有 `tests/limet-reconnect-browser-test.mjs` 或 `~/.limpet-dev/settings.json`；
  - 保留既有 [Spec 004](004-2026-11-23-multi-view-session.md) 多视图、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 心跳重连与终态分流、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 锁宽、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) xterm.js FIFO 保序、[Spec 009](009-2026-11-28-configurable-scrollback.md) 可配回滚、[Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 分组排序、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) 状态感知、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区及 [Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与全部桌面/移动端测试契约（含 `S1–S10`）。
- 代码实况基线（编写与核对）：
  - `web/src/App.vue` 当前以 `<TerminalView v-if="activeId" :key="activeId">` 挂载单一终端，每次切换会话或返回会话列表（`back()` / `popstate`）均会销毁 `TerminalView` 并关闭其 WebSocket，切回时只能重建终端并重新回放快照；
  - `web/src/components/TerminalView.vue` 当前包含静态 DOM `id`（`quick-switch`、`terminal-tools`、`terminal-scrollback`、`scrollback-hint`、`scrollback-error`、`terminal-draft`）、全局事件监听（`document` 捕获 `keydown`、`window.visualViewport`、`online`、`visibilitychange`）、各自持有的 `fontSize` / `lockPreference` 偏好状态，以及 Spec 015 建立的 `fitPaused()` 与 `Connection.reportedSize` 去重机制；
  - 项目当前依赖 `@xterm/addon-webgl@0.19.0` 的 `dispose()` 会移除其 canvas 并恢复 xterm 内置 DOM 渲染器，但不会主动调用 `WEBGL_lose_context.loseContext()` 归还 GPU 上下文；
  - `web/src/sessions.ts` 通过 `endSession(id)` 统一收口会话结束（全局 `/api/ws/events` 的 `session_ended`/`snapshot`、`/api/term` 差集与侧栏关闭），并通过 `authExpired` 表达全局 Access 登录态失效；
  - `server/workerapp.go` 与 `server/bridge.go` 已原生支持单 worker 多并发 viewer、20s ping/pong 心跳及 8 MiB / 5s 慢消费者背压丢弃（`4001`/`4002`）。

## 目标

让浏览器标签页内最多同时保活 `6` 个最近使用过的终端会话实例（LRU 池）：在会话之间切换、或「返回会话列表」后再点回最近会话时，无需重连 WebSocket、无需重建 xterm 实例、无需重复回放历史，实现秒切秒连并保留原滚动位置。

## 一、LRU 保活池模型与生命周期契约

### 1.1 容量与统一策略

- **统一定容 `TERMINAL_POOL_CAPACITY = 6`**：桌面端（`>= 64rem`）与移动端（`< 64rem`）均使用固定上限 `6`，不区分端别、不增加用户配置开关。
- **作用域**：单浏览器标签页内存态（页面刷新或重载后从空池重新积累）。

### 1.2 稳定挂载序与 LRU 活跃序分离（核心不变量）

- **稳定渲染顺序**：池内条目在 DOM 树中的渲染顺序必须保持稳定——新会话仅在尾部追加挂载，被淘汰会话原地移除，**严禁**在每次切换活跃会话时重排既有 DOM 节点顺序（避免浏览器在节点移动 / `insertBefore` 时重置滚动容器的 `scrollTop`/`scrollLeft`）。
- **独立 LRU 活跃序**：单独维护最近使用顺序（MRU → LRU）：
  - **打开已在池内的会话**（点击侧栏、快速切换、或经 `popstate` 切回）：保持其现有 DOM 与 WebSocket 实例不变（`0` 新建 WS 连接），仅将其在 LRU 顺序中移至 MRU，并切换为当前活跃项；
  - **打开不在池内的会话**：若当前池已达上限 `6`，先淘汰最久未用（LRU）的 1 个条目（卸载对应 `TerminalView`、关闭其 WebSocket、释放 xterm 与资源），再于挂载列表尾部追加该新会话并置为 MRU；
  - **返回会话列表**（点击「返回」、快速切换「返回会话列表」或 `popstate` 无 `limpetSession`）：清空 `activeId` 回到列表，原存活会话**保留在池内并保持 MRU 位置**，之后再次点开秒连不断开；
  - **浏览器前进/后退（`popstate`）**：当 `popstate` 携带 `limpetSession` 时，必须走与 `open()` 一致的池入池/激活语义，不得出现 `activeId` 已切换但对应会话未在池中挂载的空白画面；若历史条目对应的会话在后台期间已结束（不再存在于会话列表中），仍按标准流程接入或由 `endSession` / `1000` 自然呈现或收口。

### 1.3 即时淘汰与终态收敛规则

为避免已结束、已失联或鉴权失效的后台实例空占 `6` 个保活槽位，或在锁屏/网络恢复时引发并发重连风暴，必须遵守以下即时淘汰规则：

1. **后台会话结束**：非活跃会话通过全局 `endSession(id)`（`/api/ws/events` 收到 `session_ended` / `snapshot` 缺席、`/api/term` 列表差集或侧栏「关闭会话」完成）或自身 WebSocket 收到关闭码 `1000` 结束时，**立即从保活池中移除并卸载释放**；
2. **活跃会话结束**：当前正在观看的会话结束时（`1000`、Shell `exit`、列表关闭或 worker 被杀），**保留**其在当前画面展示「会话已结束」与最终输出（与 `S6`、`S7`、`S8` 一致）；当用户离开该会话（切换到其他会话或返回会话列表）时，**立即将其从保活池移除**；
3. **后台异常断线 / 无声超时 / 致命错误**：非活跃会话在后台发生非 `1000` 断线（如 `1006`、`1011`、`4001`、`4002`）、看门狗判定超过 `60s` 无消息、或进入 `error` 态时，**严禁**在后台发起 `/api/term` 核对（`checkSession()`）或退避重连循环，而是直接向壳层发出淘汰请求，立即从保活池移除并销毁资源；后续用户再次点击该会话时，按正常新入池会话重新建连接入；
4. **离开非可保活态会话**：用户离开当前会话（切换到另一会话或返回列表）时，若刚离开的会话处于 `ended`、`error`、`authExpired` 或 `reconnecting` 状态，**立即将其移出保活池**（处于 `connecting` 首次握手中的会话允许暂留池中等待完成；若其在后台握手失败或超时，将触发规则 3 自动移出）；
5. **全局登录失效（`authExpired`）**：当 `store.authExpired` 变为 `true` 时，立即移出池中所有**非活跃**保活会话；保持当前活跃会话（若有）留在页面上继续完成核对并展示「登录已失效」与「刷新页面」按钮（兼容 `S4`）。

## 二、DOM 隐藏、布局分层与滚动位保持

### 2.1 `.terminal-stage` 容器与视口适配

- 在 `.limpet-layout` 内引入专用右栏舞台容器 `.terminal-stage` 统一承载所有保活 `<TerminalView>` 实例（以及桌面端无活跃会话时的空态占位 `<main>`），避免多个 `<TerminalView>` 直接成为 `.limpet-layout` 的隐式网格行而破坏 `h-dvh` 高度约束。
- **隐藏策略（非卸载、非 `display: none`）**：
  - 不使用 Vue `<KeepAlive>`（其会卸载并重建 DOM 节点，导致浏览器清零原生滚动条 `scrollTop`）；
  - 不使用 `display: none`（销毁布局盒同样会导致 `scrollTop` 丢失与 xterm 尺寸塌缩）；
  - 非活跃 `<TerminalView>` 在 `.terminal-stage` 内叠放于底层，以 `visibility: hidden` + `pointer-events: none` + `z-index` 隐藏，同时在宿主元素上设置 `inert`、`aria-hidden="true"`、`data-terminal-active="true" | "false"` 与 `data-session-id`：
    - 浏览器原生保留 `.xterm-viewport` 与 `.terminal-frame`（锁宽及粗指针模式）的 `scrollTop`/`scrollLeft`；
    - 无障碍树与常规 DOM 交互（`getByRole`、Tab 导航、点击与 `S1–S10` 断言）在任何时刻至多只能看到 **1 个**可见 `<main>` 与 **1 套**活跃终端控件。
- **桌面端与移动端无活跃会话（`!activeId`）布局隔离**：
  - **移动端 / 窄屏（`< 64rem`）**：当 `!activeId` 时，`.terminal-stage` 脱离网格流退居 `<SessionList>` 之下且 `visibility: hidden; pointer-events: none` 不可交互（同时保持自身宽高与内部滚动盒尺寸不塌缩），确保 `<SessionList>` 完整占据 `100dvh` 不被挤压或遮挡；当 `activeId` 存在时，`.terminal-stage` 占满单栏网格，`<SessionList>` 保持隐藏；
  - **桌面端（`>= 64rem`）**：`.terminal-stage` 始终位于右侧网格列；当 `!activeId` 时展示空态占位 `<main>`（「选择会话以打开终端」+ 非 `authExpired` 下的「新建会话」按钮），当 `activeId` 存在时激活对应 `<TerminalView>`；
  - **样式层与软键盘尺寸**：严格遵守 Tailwind v4 `@layer` 级联顺序，不得让无层 CSS 覆盖 `hidden` / `@media (min-width: 64rem)` 规则；`<main class="terminal-page">` 在 `.terminal-stage` 内通过 `inset-inline: 0; top: 0` 贴顶铺开（不设置与 `:style="{ height: viewportHeight }"` 冲突的 `bottom: 0`），确保移动端 `visualViewport` 软键盘高度缩窄与 `marginTop` 适配无回归。

### 2.2 多实例 DOM `id` 隔离与元数据保鲜

- `TerminalView.vue` 内所有原本静态写死的 `id` 与关联属性（`quick-switch`、`terminal-tools`、`terminal-scrollback`、`scrollback-hint`、`scrollback-error`、`terminal-draft` 及对应 `for` / `popovertarget` / `aria-describedby`）必须全部改为组件实例级 `useId()` 生成的唯一 ID，保证同时挂载最多 6 个实例时页面零重复 `id`。
- 池中每个 `<TerminalView>` 实例必须持续绑定响应式最新 `sessionName` 与 `activeHarness`：当后台会话在侧栏被重命名或状态更新时，切回该会话顶栏立即显示最新名称与对应快捷键兼容语义。

## 三、单 WebGL 上下文配额防护

- **全页最多 1 个活跃 WebGL 上下文**：只有当前处于活跃状态（`active === true`）且硬件加速探测为 `'webgl'` 的终端实例才允许持有 `WebglAddon`。
- **失活即释放（`active: true -> false`）**：
  1. 先记录当前终端 `.xterm-screen` 下的 `<canvas>` 列表；
  2. 调用 `webgl.dispose()` 使 xterm.js 切回内置 DOM 渲染器（终端缓冲区、历史滚动、WS 连接全部保持原样，不依赖 xterm 私有内部属性）；
  3. 对失活前记录的 canvas 调用 `getContext('webgl2')?.getExtension('WEBGL_lose_context')?.loseContext()`，立即同步归还浏览器 WebGL 上下文槽位，防止 Safari / 移动端多页配额耗尽。
- **激活恢复（`active: false -> true`）**：在切回激活后（DOM 更新完成），若当前支持 WebGL、终端已建立且处于正常渲染状态（非 `ended`/`error`/`authExpired`），重新创建并加载 `WebglAddon`（附带既有 `onContextLoss` 仅清理自身引用并安全回退 DOM）。
- **后台就绪不抢占**：若会话在后台期间（`active === false`）收到 `ready` 并执行 `openTerminal()`，此时不得挂载 `WebglAddon`；待后续该会话激活时再挂载。

## 四、后台静默隔离与切回对账

### 4.1 复用并扩展 `fitPaused()` 契约

- 将 `TerminalView.vue` 内的 `fitPaused()` 统一定义为：
  `Boolean(pinching) || props.sidebarResizing || !props.active`
- **后台静默行为（`active === false`）**：
  - **零 PTY `resize` 风暴**：`ResizeObserver` 跳过布局读写与拟合计算（非锁宽时仅置 `pendingFit = true`）；无论是侧边栏自由拖拽（Spec 015）、浏览器窗口缩放、移动端软键盘弹收，还是后台会话刚收到 `ready`，后台会话均不得向 worker 发送任何非零 `resize` 帧，避免后台实例误改多视图共享的 PTY 尺寸；
  - **持续消费与保活**：后台实例继续消费 WS 二进制输出喂入本地 `terminal.write()`、按协议应答 `{"type":"pong"}`（避免触发 `4001` 慢消费或 `4002` 心跳超时），并保留既有自动终端查询应答；
  - **暂停后台外层滚动 DOM 写入**：`onWriteParsed` 在 `!active` 时跳过 `followOuter()` 对 DOM 几何与 `scrollTop` 的读写，但保留 `following` 内部标志状态（原本贴底的会话在切回时继续跟随到底部，原本上翻查看历史的会话切回时停在原处）。

### 4.2 全局监听屏蔽与失活瞬态清理

- **全局事件隔离**：
  - `document` 捕获阶段 `keydown`（`selectionEscape`）：仅在 `active === true` 时响应；
  - `window.visualViewport` 的 `resize` / `scroll`（`syncViewport`）：仅在 `active === true` 时更新视口高度与触发 `fit`；
  - `online` / `visibilitychange`（`reconnectNow`）：仅在 `active === true` 且处于允许重连态时执行。
- **失活瞬态清理（`active: true -> false`）**：
  - 立即收起本实例内处于打开状态的 `quick-switch` 或 `terminal-tools` popover（防止 `:root:has(.terminal-popover:popover-open)` 隐藏新活跃会话的选区工具栏，或旧 popover 跨会话悬停）；
  - 若当前 `document.activeElement` 位于本实例宿主 DOM 内，执行失焦（`blur()`）；
  - 清除画布选区（`canvas?.clear()`）、取消触摸手势（`touch?.cancel()`）、结束双指缩放（`endPinch(false)`）、清除复制提示、重置实时输入镜像与粘性 Ctrl 状态，并取消尚未执行的 `fitFrame` / `fitTimer`；
  - 在 `openTerminal()` 末尾的桌面自动聚焦逻辑中增加 `props.active` 守卫，防止后台晚到的 `ready` 抢走当前活跃输入焦点；
  - 按 §1.3 规则 4 检查：若失活时本实例状态为 `ended`、`error`、`authExpired` 或 `reconnecting`，立即通知壳层从保活池中淘汰。

### 4.3 切回激活对账（`active: false -> true`）

当用户切回一个已保活的会话且 DOM 已切换为激活态（`flush: 'post'`）后，按以下顺序对账：

1. **立即活性检查**：执行一次 `checkLiveness()`；若后台期间已超过 `60s` 未收到任何消息，立即淘汰或按规则重连，不干等 1 秒看门狗周期；
2. **后台全局偏好同步**：
   - `scrollback`：若 `connection.scrollback !== props.scrollback`（且当前非 `ended`/`authExpired`），使用最新 `props.scrollback` 重新建连加载；
   - `lockWidth`：重新读取 `localStorage` 中的 `limpet.lock-width`；若支持锁宽且目标状态与当前 `lockedWidth` 不一致且处于 `connected`，同步 `lockPreference` 并重新建连应用；
   - `fontSize`：重新读取 `localStorage` 中的 `limpet.font-size`（缺失时取当前响应式默认字号）；若与当前实例 `fontSize` 不同，原地调用 `applyFontSize()` 并标记 `pendingFit = true`（不断连 WS）；
3. **恢复硬件渲染与视口**：挂载 `WebglAddon`（按 §三 规则）并执行 `syncViewport()`；
4. **布局与滚动对账**：
   - 非锁宽模式：当存在 `pendingFit`（或视口/字号变化）时，经当前连接的 FIFO 写入屏障（`terminal.write('', callback)`）执行一次 `fitLayout()` 与 `reportResize()`（借助 `reportedSize` 去重契约：当前尺寸未变发 `0` 帧、尺寸变化仅发 `1` 帧）；粗指针下调用 `followOuter(false)`，在不破坏历史回看位置的前提下对贴底会话滚至最新底端；
   - 锁宽模式：若布局宽度变化，刷新 `host.style.width`、`horizontalRange`、`syncRail()`，并调用 `followOuter(false)`；
5. **焦点恢复**：在桌面细指针下按既有焦点守卫（非输入条/composer/dialog/popover/分隔条）将焦点恢复到 `term.focus()`。

## 五、非目标

- 修改 Go 后端（`server/`、`go.mod`、`go.sum`）或新增/变更任何 HTTP / WebSocket 协议帧；
- 改变侧边栏 `session.attached` 绿点语义（保活会话持续在线连接，绿点维持既有含义）；
- 提供保活数量用户设置项，或跨页面刷新持久化保活终端内容；
- 为后台保活会话提供后台自动退避重连；
- 修改 `tests/limet-reconnect-browser-test.mjs` 或未获明确指示执行 `git push` / `./deploy/install.sh`。

## 六、验收标准

### 6.1 纯逻辑单元测试（`web/tests/terminal-pool.test.mjs`）

1. `npm --prefix web test` 全部通过（含新增 `terminal-pool.test.mjs`），覆盖：
   - `TERMINAL_POOL_CAPACITY === 6`；
   - 连续打开 6 个会话全数保留且 `mounted` 保持插入顺序；打开已有会话不重排 `mounted`、仅更新 LRU 顺序；
   - 打开第 7 个会话时精确淘汰最久未用（LRU）的那个会话并返回被淘汰 ID，其余 5 个原有 `mounted` 相对顺序不变；
   - 精确按 ID 淘汰（如后台结束/断线淘汰）、批量淘汰非活跃项（`authExpired` 保留活跃项）与空池/未命中边界。

### 6.2 构建与零后端变动基线

2. `server/`、`go.mod`、`go.sum` 与 `tests/limet-reconnect-browser-test.mjs` 零修改；
3. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-016" ./server` 全部通过。

### 6.3 自动化浏览器专项验收（`LIMPET_HOME=~/.limpet-dev`）

4. 使用 `$PWD/.runtime/limpet-server-016` 搭配可控 TCP 中继，在桌面（`1440×900`）与移动（`375×812`，`hasTouch: true`）视口下验证：
   - **秒切与零重连**：创建会话 A、B；在 A 中输入标记并确认执行；切至 B 后再切回 A（经侧栏、快速切换及移动「返回会话列表」再点进），抓包统计 `/api/ws/term/{id}` 建连次数严格为每会话 `1` 次（切回 `0` 次重连）；且在 A 切走期间向 A 写入的新输出，切回 A 后立即完整可见；
   - **移动端列表回退无遮挡**：移动视口打开会话并「返回会话列表」后，会话列表占满视口且所有交互按钮可点击，不被隐藏终端层拦截或挤压；
   - **浏览器前进/后退（`popstate`）**：依次打开列表 → A → B → 浏览器后退回列表 → 前进回 B，页面与池中活跃会话一致，无空白屏或失联；
   - **LRU=6 淘汰语义**：连续打开 7 个会话（1→2→3→4→5→6→7），验证前 6 个均不重连、打开第 7 个时仅关闭并销毁第 1 个会话的 WebSocket（池内保持 6 个）；若在打开第 7 个前先切回访问过第 1 个（使其升为 MRU），则第 7 个淘汰第 2 个而非第 1 个；
   - **滚动位置保持**：在长输出会话 A 中上翻历史（离开底部）→ 切至 B → 切回 A，验证 A 仍停留在原上翻位置；贴底会话切走期间持续产生新输出，切回后自动处于最新底部；
   - **后台静默与无 Resize 风暴**：在 A 活跃时开启 B 后切回 A，于桌面端连续拖拽侧栏改变宽度（如 `288px -> 420px`），断言拖拽中 A、B 均发 `0` 帧非零 `resize`，松手后仅 A 发 `1` 帧、后台 B 仍发 `0` 帧；切回 B 时 B 仅对账发 `1` 帧（若 B 当前与之前尺寸未变则发 `0` 帧）；
   - **单 WebGL 上下文配额**：在启用 WebGL 的浏览器环境下依次打开多个保活会话，验证同一时刻全页处于活跃状态的 WebGL2 上下文数量 `<= 1`（或失活实例无未释放 WebGL2 canvas），切回旧会话后仍正常渲染且可继续输入；
   - **多实例 DOM 隔离**：池中有多个保活会话时，全页无重复 DOM `id`；A 打开 `quick-switch` / `terminal-tools` 后直接从侧栏切到 B，A 的 popover 自动关闭且 B 选区工具栏与 `Escape` 键正常工作；
   - **后台断线与终态收敛**：
     - 后台会话 B 发生连接切断（中继断线）或无声超时后，B 立即被移出池（不触发后台 `/api/term` 核对或退避重连风暴），再次点开 B 才正常重连接入；
     - 后台会话 B 在服务端被关闭 / `exit` 后，立即释放槽位（此后即使再开第 6 个新会话也不误淘汰其他存活会话）；
     - 活跃会话 A 在前台 `exit` 保持显示「会话已结束」，切走或返回列表后立即从池中移出；
     - 活跃会话处于 `authExpired` 时，后台池中其他非活跃会话立即释放，当前活跃会话仍保留「登录已失效」与「刷新页面」（兼容 `S4`）；
   - **后台偏好同步**：切到 B 后修改全局 `scrollback`、切回 A 验证 A 自动应用新 `scrollback`；同理验证后台修改字号/锁宽后切回 A 的同步对账。

### 6.4 既有回归与清理

5. 清理专项验收会话并普通 `kill` 停服后，传入 `SERVER_BIN="$PWD/.runtime/limpet-server-016"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全部通过；
6. 普通 `kill` 停测服并清理临时测试脚本与 `.runtime/limpet-server-016`（不触碰正式 `~/.limpet` 与历史 `.runtime/handoff-20261126-2007-limpet-post-spec007.md`）。

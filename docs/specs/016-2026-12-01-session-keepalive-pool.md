# Spec 016：前端 6 会话 LRU 保活池（Session Keepalive Pool）

- 日期：2026-12-01
- 状态：已实施并上线验收通过（`aa902b7`）
- 关联与范围：
  - 纯前端实现（`web/`）；**零后端改动**：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，不改变侧边栏 `session.attached` 绿点语义；
  - 不修改既有 `tests/limet-reconnect-browser-test.mjs`，不更改共享开发 home `~/.limpet-dev/settings.json`；
  - 保留既有 [Spec 004](004-2026-11-23-multi-view-session.md) 多视图、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 心跳重连与终态分流、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 锁宽、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) xterm.js FIFO 保序、[Spec 009](009-2026-11-28-configurable-scrollback.md) 可配回滚、[Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 分组排序、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) 状态感知、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区及 [Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与全部桌面/移动端测试契约（含 `S1–S10`）。
- 代码实况基线（编写与核对）：
  - `web/src/App.vue` 当前以 `<TerminalView v-if="activeId" :key="activeId">` 挂载单一终端，每次切换会话或返回列表（`back()` / `popstate`）都会销毁 `TerminalView` 并关闭 WebSocket，历史栈采用「列表进 A `pushState`，A→B `replaceState`」；
  - `web/src/components/TerminalView.vue` 当前包含静态 DOM `id`（`quick-switch`、`terminal-tools`、`terminal-scrollback`、`scrollback-hint`、`scrollback-error`、`terminal-draft`）、全局事件监听（`document` 捕获 `keydown`、`window.visualViewport`、`online`、`visibilitychange`）、组件级 `fontSize` / `lockPreference` 偏好与看门狗（当前仅判 `status === 'connected'`，且 `lastMsgAt` 自 `onopen` 开始计时），以及 Spec 015 建立的 `fitPaused()` 与 `Connection.reportedSize` 去重机制；
  - `@xterm/xterm@6.0.0` 的 `Viewport` 真值为 `terminal.buffer.active.viewportY`（`ydisp`）而非 `.xterm-viewport.scrollTop`；`CoreBrowserTerminal` 启用鼠标跟踪时会在 `document` 注册 `mousemove`/`mouseup`（经 `onBinary` 或 `onData` 发送），`CompositionHelper` 存在延迟 IME 提交；
  - `@xterm/addon-webgl@0.19.0` 的 `dispose()` 会清理监听器、移除其 canvas 并恢复内置 DOM 渲染器，但不会调用 `WEBGL_lose_context.loseContext()`；
  - `web/src/sessions.ts` 通过 `endSession(id)` 统一收口会话结束并维护 `authExpired`；`server/settings.go` 的 `PUT /api/settings` 会修改所在 `LIMPET_HOME` 的 `settings.json` 并向在线 worker 广播。

## 目标

让浏览器标签页内最多同时保活 `6` 个最近使用过的终端会话实例（LRU 池）：在会话之间切换、或「返回会话列表」后再点回最近会话时，无需重连 WebSocket、无需重建 xterm 实例、无需重复回放历史，实现秒切秒连并保留原滚动位置与可见内容。

## 一、槽位生命周期与统一收口

### 1.1 槽位模型、稳定挂载序与导航共用入口

- **统一定容 `TERMINAL_POOL_CAPACITY = 6`**：桌面端（`>= 64rem`）与移动端（`< 64rem`）统一上限 `6`，单标签页内存态（刷新/重载后重新积累）。
- **槽位字段与稳定挂载序**：每个池内槽位保存不可变 `id`、创建/命中时捕获的 `initialName` 与单一终态标记 `ended: boolean`（初始 `false`）。池在 DOM 中的渲染顺序保持稳定——新会话仅在尾部追加挂载，被淘汰会话原地移除，**严禁**因命中提升 MRU 而重排既有 DOM 节点顺序。
- **独立 LRU 活跃序与历史导航共用入口**：
  - `open()` 与 `onPopState()` 共用同一套槽位激活、入池与离场收口逻辑；浏览器历史栈写入仍仅由 `open()` 负责（列表进 A `pushState`，A→B `replaceState`）；`open()` 显式调用 `store.markSeen(id)`，`popstate` 沿用 `activeId` 同步 watcher 驱动 `store.syncFocus()`；
  - **命中池内会话**：保持现有 DOM 与 WebSocket 不变（`0` 新建 WS），仅更新 `slot.initialName`（若有新值）并将该槽位升至 MRU；
  - **接入池外会话**：若当前池已达 `6` 个，先淘汰 LRU 队尾条目（卸载其 `TerminalView`、关闭 WS、释放资源；**仅因 LRU 淘汰不得误清未读计数**），再于挂载列表尾部追加新槽位并设为 MRU；
  - **返回列表与前进/后退边界**：`back()` 或 `popstate` 无 `limpetSession` 时清空 `activeId`，原可保活会话留在池内 MRU 位置；`popstate` 携带已不在池中的历史会话时走常规新入池接入，若该会话在后台已结束则按标准终态收敛、绝不残留死槽在后台。

### 1.2 两级统一终态收口与连接活性截止

1. **全局会话结束（`endSession(id)`）与活跃尾输出分离**：
   - `endSession(id)` 触发时，若 `id` 为**后台**槽位，立即从保活池中移出并卸载释放；
   - 若 `id` 为**当前活跃**槽位，仅置 `slot.ended = true` 并保持前台挂载，让活跃 `TerminalView` 继续排空 worker 缓冲队列尾部字节并走完 WS `1000` 或 `S8` 核对（兼容 `S6`–`S8`）；用户一旦离开该槽位（切向其他会话或返回列表），因 `slot.ended === true` 立即将该槽位从池中移出（避免 `session_ended` 早于 WS `1000` 到达时残留死槽）。
   - 同一槽位的全局结束、`evict` 与离场淘汰操作保持**幂等**（`TerminalView` 卸载后不再触发 `evict`）。
2. **连接期统一活性截止与单一生死出口**：
   - 每次 `connect()` 从发起建连起记录 `startedAt`：
     - **握手期（尚未收到 `ready` 前）**：适用 `60s` 总截止时间（`Date.now() - startedAt > 60_000`）；**未 `ready` 前收到的 `ping` 仅维持连接不延长握手总截止**；
     - **已就绪（`status === 'connected'`）**：沿用 Spec 005 的 `60s` 无声心跳超时（`Date.now() - lastMsgAt > 60_000`）。
   - **单一生死出口（按 `active` 分流）**：任何 `onclose`、握手/心跳超时或致命错误统一检查当前 `props.active`：
     - **后台（`!props.active`）**：**严禁**发起 `/api/term` `checkSession()` 核对或启动退避重连，直接清理当前连接并发出 `evict` 立即移出保活池（若关闭码为 `1000`，顺带触发一次静默列表刷新）；
     - **前台（`props.active`）**：保留既有 `S2`–`S9` 异常断线核对、退避重连与终态展示。
   - **离场撤销非可保活态**：离开会话（`active: true -> false`）时，若本实例处于 `ended`、`error`、`authExpired` 或 `reconnecting`（含前台断线后 `checkSession()` 仍在途），立即递增连接代次 `gen`、撤销退避定时器、丢弃在途 `checkSession()` 返回结果、清理连接并发出 `evict`；所有异步恢复路径（`checkSession()` 返回、`reconnectTimer`、`reconnectNow()`）均必须复查连接代次与当前 `props.active`。首次 `connecting` 状态允许暂留后台，若随后握手失败或超过 `60s` 握手总截止则经上述后台统一出口淘汰。
3. **全局 `authExpired` 边界（兼容 `S4`）**：
   - 当 `store.authExpired` 变为 `true` 时，壳层立即清退池中所有**非活跃**槽位，并在后续 `authExpired` 为真期间（含经历史导航切往其他会话时）不再在后台保留任何非活跃槽位；
   - 当前活跃会话保留原有画面与既有异常断线 `/api/term` 核对路径，确保最终转入 `'authExpired'` 并呈现「刷新页面」（兼容 `S4`）；当 `props.authExpired` 为真时，`reconnectNow()`（`online`/`visibilitychange`）与看门狗不得抢跑重连销毁旧终端，核对完成进入 `'authExpired'` 后禁止一切再拨号。

## 二、DOM 隐藏、布局分层与多实例隔离

### 2.1 `.terminal-stage` 网格定位、隐式隐藏与视口适配

- **舞台容器与布局包含块**：
  - `.limpet-layout` 保持单栏 `h-dvh` 网格、`64rem` 起切双列；不给 `SessionList` 自身施加无层 `display` 规则，保留 `App.vue` 上 Tailwind v4 `hidden lg:flex` 的响应式切换；
  - 右侧新增单一 `.terminal-stage` 容器统一承载所有保活 `<TerminalView>`（以及桌面端 `!activeId` 时的空态占位 `<main>`），具备确定的定位包含块与铺满高度：
    - **桌面端（`>= 64rem`）**：`.terminal-stage` 始终占据右栏网格列；`!activeId` 时渲染空态占位 `<main>`（「选择会话以打开终端」+ 非 `authExpired` 下的「新建会话」按钮）；
    - **移动端（`< 64rem`）**：`activeId` 存在时 `.terminal-stage` 占满单栏网格；`!activeId` 时 `.terminal-stage` 脱离网格流退居 `<SessionList>` 之下（同尺寸定位覆盖、`visibility: hidden`、`pointer-events: none`），使 `<SessionList>` 独占网格行占满 `100dvh` 无挤压、无点击拦截，同时保证池内所有终端布局盒与内部滚动尺寸不塌缩。
- **非卸载隐藏与无障碍隔离**：
  - 不使用 Vue `<KeepAlive>` 与 `display: none`；
  - 每个 `<TerminalView>` 根节点 `<main class="terminal-page">` 在 `.terminal-stage` 内以 `position: absolute; inset-inline: 0; top: 0`（**不设置**与 `:style="{ height: viewportHeight }"` 冲突的 `bottom: 0`）定位，保留移动端 `visualViewport` 软键盘高度缩窄与 `marginTop` 偏移、外层 `.terminal-frame` 滚动与桌面锁宽 `.terminal-pan` 行为；
  - 非活跃实例设置 `visibility: hidden`、`pointer-events: none`、底层 `z-index`、宿主 `inert`、`aria-hidden="true"`、`data-terminal-active="true" | "false"` 与 `data-session-id`：宿主 `inert` 同步封住自带 `pointer-events: auto` 的画布手柄，确保辅助技术与 `S1–S10` 选择器在任何时刻至多见 `1` 个可见活跃 `<main>`。

### 2.2 多实例 DOM `id` 隔离与元数据保鲜

- `TerminalView.vue` 内所有静态 DOM `id` 及对应 `for` / `popovertarget` / `aria-describedby`（`quick-switch`、`terminal-tools`、`terminal-scrollback`、`scrollback-hint`、`scrollback-error`、`terminal-draft`）必须使用组件实例级 `useId()`（或单前缀派生）生成唯一 ID，保证池内至多 6 个实例并存时页面零重复 `id`。
- 每个保活实例持续接收响应式的 `sessionName`（缺失时回退槽位 `initialName`）与 `activeHarness`，后台期间重命名或状态变更后切回立即生效；`resolvedTheme` 保持全局响应式联动，后台与晚到 `ready` 均套用最新主题。

## 三、单 WebGL 上下文持有与释放契约

- **应用侧不变量**：同页同一时刻至多只有 **`1` 个**持有终端 `WebglAddon` 渲染器的实例（仅归当前活跃终端所有）。
- **精确捕获与统一释放**：
  - 挂载 `WebglAddon` 前先记录 `.xterm-screen` 既有 `<canvas>` 集合，加载成功后比对新增 `<canvas>` 并记录该 addon 对应的 `{ addon, gl }`（绝不对未绑定或 2D 的 canvas 探测调用 `getContext('webgl2')`）；
  - 由单一释放入口按 addon 身份匹配统一负责**失活（`active: true -> false`）**、**`disposeConnection()`**（同步覆盖重连与 `onBeforeUnmount()`）与**自然 `onContextLoss`**：先核对并清除当前连接持有引用（避免旧回调误清后续新 addon）→ 调用 `addon.dispose()`（摘除监听器、移除 canvas、恢复 xterm 内置 DOM 渲染）→ 若已捕获的 `gl` 支持 `WEBGL_lose_context` 且 `!gl.isContextLost()`，调用 `loseContext()` 使旧上下文进入 `lost` 状态；
  - **加载中途异常兜底**：若 `terminal.loadAddon(addon)` 在创建 GL / 追加 canvas 之后、构造完成之前抛错，异常分支基于加载前的 canvas 快照回收本次新增的 canvas（存在已绑定 `webgl2` 上下文时调 `loseContext()` 并移出 DOM）同时调用 `addon.dispose()`，安全回退至 DOM 渲染（对第三方 addon 构造抛错前尚未注册的内部资源仅作尽力回收，不作越界承诺）。
- **交接与回退**：
  - 切会话时先由失活路径同步释放旧实例 WebGL，再由激活路径在 DOM 更新后（`flush: 'post'`）复核当前仍活跃、连接代次有效且未进入重建后，按需挂载新 `WebglAddon`；后台收到 `ready` 不挂 WebGL；加载失败静默回退 DOM 渲染且终端功能不受影响。
- **未核实运行时边界**：GPU 进程底层显存实际回收时机与 Safari 多标签页/系统级 WebGL 配额，须通过浏览器专项实测验证。

## 四、后台输入封锁、静默隔离与单一激活对账流水线

### 4.1 后台用户输入封锁与原生选区清理

- **输入闸门（`props.active`）**：
  - 所有用户输入通道（`sendUserInput()`、`terminal.onBinary`、`terminal.onData`）必须检查 `props.active === true`：后台时一律拦截 `sendUserInput()` 与 `terminal.onBinary`；
  - 后台 `terminal.onData` 仅放行以 `ESC`（`\x1b`）开头且非鼠标跟踪报告（X10 `\x1b[M` / SGR `\x1b[<`）的自动查询回复，直接拦截普通文本、粘性 Ctrl、桌面 IME 延迟提交与鼠标事件（不在前端重写整套后端字节解析器）。
- **原生选区与即时清理**：失活时除清空 Limpet 自有 `canvas?.clear()` 外，同步调用 `term.value?.clearSelection()` 收掉 xterm 原生文档级选区拖拽状态。

### 4.2 后台静默隔离与失活瞬态清理

- **复用并扩展 `fitPaused()`**：`fitPaused() = Boolean(pinching) || props.sidebarResizing || !props.active`。
  - 非活跃期间：`ResizeObserver` 跳过布局读写，非锁宽时置 `pendingFit = true`；后台 `onWriteParsed` 与外层 `scroll` 监听跳过对 `following` 重算、`followOuter()` 与 `syncRail()` 的 DOM 读写；
  - **取消待执行 fit 时保留需求**：失活时取消已排队的 `followFrame`，并取消待执行 `fitFrame` / `fitTimer`，但**必须保留 `pendingFit = true`**（不得清除挂起需求）；
  - 全局 `selectionEscape`、`syncViewport`、`reconnectNow` 及 `openTerminal()` 末尾自动聚焦均增加 `props.active` 守卫。
- **失活瞬态清理**：收起本实例打开中的 `quick-switch` / `terminal-tools` popover（避免 `:root:has(.terminal-popover:popover-open)` 隐藏新会话选区工具栏）、若焦点在本实例内部则 `blur()`、结束双指缩放（`endPinch(false)`）、取消触摸手势、清除复制提示、重置实时输入镜像与粘性 Ctrl。

### 4.3 单一激活与偏好对账流水线

为消除后台保存回包晚于切换、`ready` 前后偏好漂移、多次重建与旧布局读数竞态，**切回激活**、**活跃态 `props.scrollback` 变化**与**活跃态 `ready` 就绪**统一收敛到同一条对账流水线：

- **设置保存与建连唯一真相**：后台实例上完成的 `submitScrollback()` 仅更新表单反馈与响应式 `store.scrollback`，**绝不在后台直接触发 `connect()`**；`connect()` 统一先同步最新 `limpet.lock-width` 并 `await props.loadScrollback()` 以 `store` 最新值为准，不再允许传入过期 `confirmedScrollback` 覆盖最新设置。
- **终态守卫（先于一切对账）**：`App.vue` 将槽位 `ended` 状态透传给 `<TerminalView>`；只要处于 `props.ended === true`、`props.authExpired === true` 或本地 `status` 为 `ended` / `authExpired` / `error`，偏好变化**严禁**触发重建 `connect()`，防止晚到的设置回包摧毁已结束活跃终端的最终输出或干扰鉴权终态。
- **统一对账步骤（活跃态下执行）**：
  1. **活性初检**：立即执行 `checkLiveness()`；若已超时则直接转前台重连并终止本轮后续步骤；
  2. **一次性快照目标偏好**：同时读取最新 `props.scrollback`、`localStorage['limpet.lock-width']` 与 `localStorage['limpet.font-size']`（缺省时按当前响应式默认字号 `matchMedia('(min-width: 768px)').matches ? 13 : 11`）；
  3. **单一重建判定**（仅当当前连接已处于非终态且 `status === 'connected'`）：以本次连接实际生效的 `connection.scrollback` 与 `lockedWidth` 为准，若 `connection.scrollback !== targetScrollback` 或（`supportsLockWidth === true && lockedWidth !== targetLockWidth`），同步 `lockPreference` 后仅发起 **1 次** `connect()` 并立即结束本轮（不再对即将销毁的旧 xterm 挂载 WebGL、fit 或聚焦）。活跃态 `openTerminal()` 收到 `ready` 完成初始化后同样复核此条件，避免 `connecting` 期间于其他会话切走并修改锁宽导致永久失配；
  4. **原地对账（无需重建时）**：
     - 若字号变化则原地 `applyFontSize()` 并置 `pendingFit = true`（不断连）；
     - 挂载 `WebglAddon` 并调用 `syncViewport()`；
     - **等待下一个 `nextTick` 让视口高度与 `marginTop` 样式落入 DOM 后，先复核 `props.active && connection === current`** 再执行布局与滚动对账：
       - **非锁宽**：当 `current.pendingFit || current.reportedSize === null` 时，**在非暂停前提下**由 `scheduleFit(current, true) → FIFO` 写入屏障执行一次 `fitLayout()` 与 `reportResize()`（保留旧 worker 缺失 `remoteSize` 时回放前那次仅本地初始 fit；确保后台 `ready` 的延后首报发 `1` 帧、已申报同尺寸发 `0` 帧、尺寸变化发 `1` 帧、锁宽发 `0` 帧非零申报，`0×0` 握手另计），仅在真正完成 fit 时清零 `pendingFit`；**移动端跟随与是否触发 fit 解耦**——有 fit 时在 FIFO 完成后执行 `followOuter(false)`，无 fit（同尺寸后台持续输出）时在 `nextTick` 后直接执行一次 `followOuter(false)`；
       - **锁宽**：刷新 `host.style.width`、`horizontalRange`、`syncRail()` 与 `followOuter(false)`；
  5. **焦点恢复**：在 `nextTick` 复核仍活跃且未换连接后，桌面细指针下按既有焦点守卫恢复 `term.focus()`。

## 五、非目标与已知边界

- 修改 Go 后端（`server/`、`go.mod`、`go.sum`）或任何 HTTP/WS 协议；
- 改变侧边栏 `session.attached` 绿点语义（保活会话持续在线连接）；
- 改变 Spec 004 多端并发 viewer 下自动终端查询可能多份回复的既有边界；
- 新增保活数量 UI 配置，或跨页面刷新持久化保活终端内容；
- 为后台保活会话提供后台自动退避重连；
- `visibility: hidden` 下 xterm 内部 `RenderService` 依赖 `IntersectionObserver.isIntersecting` 仍可能继续执行 DOM 渲染，多会话持续高输出下的资源开销边界以专项实测观察为准。

## 六、验收标准

### 6.1 纯逻辑单元测试（`npm --prefix web test`）

1. `terminal-pool.test.mjs` 覆盖：
   - 池模型：`TERMINAL_POOL_CAPACITY === 6`、稳定 `mounted` 与独立 LRU 顺序、命中升 MRU 不重排 `mounted`、第 7 个淘汰第 1 个且不误清未读、`slot.ended` 标记与离场移出、按 `id` 幂等淘汰、及 `authExpired` 批量清退非活跃项；
   - 连接超时纯判定函数：`connecting` 阶段以 `startedAt` 计算 60s 总截止且期间 `ping` 刷新 `lastMsgAt` 不续期握手截止；`connected` 阶段以 `lastMsgAt` 计算 60s 心跳超时；终态（`ended`/`authExpired`/`error`）永不触发超时（以 1ms 确定性单测替代全页 `page.clock` 劫持）。

### 6.2 构建与零后端变动基线

2. `server/`、`go.mod`、`go.sum`、`tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json` 零修改；
3. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-016" ./server` 全部通过。

### 6.3 自动化浏览器专项验收（`LIMPET_HOME=~/.limpet-dev`）

4. 使用 `$PWD/.runtime/limpet-server-016` 搭配可控 TCP 中继，在桌面（`1440×900`）与移动（`375×812`，`hasTouch: true`）下以 `main[data-terminal-active="true"][data-session-id="..."]` 定位活跃终端，按 UUID 统计 WS 建连与关闭，并独立识别 `/api/term` 请求来源（全局轮询 vs 终端断线核对），验证以下行为：
   - **秒切、零重连与后台实时输出**：桌面侧栏/快速切换、移动「返回会话列表」再点进，均零新增 WS 连接且后台期间写入的输出切回立即可见；
   - **舞台几何与命中**：在 `64rem` 两侧与移动列表态用 `getBoundingClientRect()`、`elementFromPoint()`、实际点击与 Tab 校验布局和命中无遮挡；分别以 layout viewport 缩高和 `visualViewport.height/offsetTop` 模拟验证 header、输入条、`.terminal-frame` 与锁宽 `.terminal-pan` 无回归（标注实机软键盘仍需真机复核）；
   - **历史导航与 Spec 012 联动**：验证 `popstate` 命中池中会话零重连、LRU 未命中走一次新接入、指向后台已结束会话收敛终态无残槽；覆盖未读数、重命名与深/浅色主题后台同步；
   - **LRU=6 淘汰语义**：连续打开 7 个会话淘汰第 1 个并关闭其 WS；访问第 1 个后再开第 7 个改淘汰第 2 个；
   - **可见内容滚动保持**：桌面端记录 `viewportY/baseY` 与顶部可见行标记、移动端与锁宽记录 `.terminal-frame` 纵横偏移与 rail 偏移，覆盖上翻历史停留原处、同尺寸往返后台持续输出后贴底自动跟随，以及尺寸变化后的恢复；
   - **后台隔离与多实例安全**：覆盖「按住鼠标切换再释放」不向隐藏会话 PTY 发鼠标/用户输入，且后台仍可正常回 `pong` 与自动查询报告；全页零重复 DOM `id`，失活自动关闭 popover 后 Tab/焦点/B 选区工具栏与 `Escape` 正常，且后台 `ready` 晚到不抢当前焦点；
   - **后台断线与终态竞态收敛**：
     - 后台 WS 被切断后立即移出池且 `0` 后台重连（跨过初始退避窗口观察无新增终端核对与拨号）；
     - 后台会话结束立即释放槽位；
     - 活跃退出用例验证保留最终尾输出与「会话已结束」直至离开；另用中继短暂扣住活跃会话 A 的终端 WS（使 `/api/ws/events` 的 `session_ended` 先于 WS `1000` 到达），在两路通知之间切离 A，断言 `slot.ended` 立即释放 A 的槽位；
     - 活跃 A + 后台 B 重跑 `S4`（保持真实 `/api/settings` 302 路径不被 route 遮蔽，断言 B 零新增终端请求、A 完成 `/api/term` 核对并展示「刷新页面」）；
   - **Spec 015 协同与延后首报**：后台拖拽侧栏 `0` 帧 `resize`、前台松手 `1` 帧、后台 `ready` 首次激活延后首报 `1` 帧、已申报同尺寸 `0` 帧、锁宽 `0` 非零帧（`0×0` 另计）；
   - **WebGL 上下文实证**：页面初始化 hook `HTMLCanvasElement.prototype.getContext` 追踪成功创建的 GL 对象（含脱离 DOM 的 canvas），并**首先断言本用例实际启用了 WebGL（创建的终端 WebGL2 context 数 `>= 1`，严禁在 DOM fallback 下以 `0 <= 1` 空通过）**，再验证切会话与重连后旧对象 `isContextLost() === true`、同页非 lost 终端 WebGL2 上下文 `<= 1`，切回旧会话后正常渲染且可继续输入；
   - **偏好对账与只读保护**：**仅在偏好子用例作用域内**通过浏览器 route 拦截 `GET/PUT /api/settings`（测完立即 `unroute`，不影响 `S4` 与 `~/.limpet-dev/settings.json`），覆盖：延迟 `PUT` 回包时 A 在后台、已切回、及 A 已进入终态（断言已结束活跃终端输出不被销毁重建）；延迟 A 的 `ready`，在 B 改锁宽并先切回 A 再放行 `ready` 完成一次对账；同时改 `lockWidth` + `scrollback` 仅触发 `1` 次重建；以及 `fontSize` 切回同步。

### 6.4 既有回归与清理

5. 清理专项测试会话并普通 `kill` 停服后，传入 `SERVER_BIN="$PWD/.runtime/limpet-server-016"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全部通过；
6. 普通 `kill` 收尾并清理临时测试脚本与 `.runtime/limpet-server-016`（不触碰正式 `~/.limpet` 与历史 `.runtime/handoff-20261126-2007-limpet-post-spec007.md`）。

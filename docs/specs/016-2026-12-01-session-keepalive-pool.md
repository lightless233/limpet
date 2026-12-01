# Spec 016：前端 6 会话 LRU 保活池（Session Keepalive Pool）

- 日期：2026-12-01
- 状态：定稿（可实施）
- 关联与范围：
  - 纯前端实现（`web/`）；**零后端改动**：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，不改变侧边栏 `session.attached` 绿点语义；
  - 不修改既有 `tests/limet-reconnect-browser-test.mjs`，不更改共享开发 home `~/.limpet-dev/settings.json`；
  - 保留既有 [Spec 004](004-2026-11-23-multi-view-session.md) 多视图、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 心跳重连与终态分流、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 锁宽、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) xterm.js FIFO 保序、[Spec 009](009-2026-11-28-configurable-scrollback.md) 可配回滚、[Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 分组排序、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) 状态感知、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区及 [Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与全部桌面/移动端测试契约（含 `S1–S10`）。
- 代码实况基线（编写与核对）：
  - `web/src/App.vue` 当前以 `<TerminalView v-if="activeId" :key="activeId">` 挂载单一终端，每次切换会话或返回列表（`back()` / `popstate`）都会销毁 `TerminalView` 并关闭 WebSocket，历史栈采用「列表进 A `pushState`，A→B `replaceState`」；
  - `web/src/components/TerminalView.vue` 当前包含静态 DOM `id`（`quick-switch`、`terminal-tools`、`terminal-scrollback`、`scrollback-hint`、`scrollback-error`、`terminal-draft`）、全局事件监听（`document` 捕获 `keydown`、`window.visualViewport`、`online`、`visibilitychange`）、组件级 `fontSize` / `lockPreference` 偏好与看门狗（当前仅判 `status === 'connected'`，且 `lastMsgAt` 自 `onopen` 开始计时），以及 Spec 015 建立的 `fitPaused()` 与 `Connection.reportedSize` 去重机制；
  - `@xterm/xterm@6.0.0` 的 `Viewport` 真值为 `terminal.buffer.active.viewportY`（`ydisp`）而非 `.xterm-viewport.scrollTop`；`CoreBrowserTerminal` 启用鼠标跟踪时会在 `document` 注册 `mousemove`/`mouseup`（经 `onBinary` 或 `onData` 发送），`CompositionHelper` 存在延迟 IME 提交；
  - `@xterm/addon-webgl@0.19.0` 的 `dispose()` 会清理监听器、移除其 canvas 并恢复内置 DOM 渲染器，但不会调用 `WEBGL_lose_context.loseContext()`；
  - `web/src/sessions.ts` 通过 `endSession(id)` 统一收口会话结束并维护 `authExpired`；`server/workerapp.go` 经 `isTerminalReportOnly` 豁免纯终端查询报告的尺寸与活动更新，而普通鼠标/文本输入会按对应 viewer 申报尺寸调整共享 PTY；`server/settings.go` 的 `PUT /api/settings` 会原子写入 `settings.json` 并向同一 `LIMPET_HOME` 下所有在线 worker 广播新回滚配置。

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

为统一覆盖并发终态时序、后台握手卡死、在途核对与全局鉴权失效，采用以下两条单一出口契约：

1. **全局会话结束（`endSession(id)`）与活跃尾输出分离**：
   - `endSession(id)` 触发时，若 `id` 为**后台**槽位，立即从保活池中移出并卸载释放；
   - 若 `id` 为**当前活跃**槽位，仅置 `slot.ended = true` 并保持前台挂载，让活跃 `TerminalView` 继续排空 worker 缓冲队列尾部字节并走完 WS `1000` 或 `S8` 核对（兼容 `S6`–`S8`）；用户一旦离开该槽位（切向其他会话或返回列表），因 `slot.ended === true` 立即将该槽位从池中移出（彻底避免 `session_ended` 早于 WS `1000` 到达时残留死槽）。
   - 同一槽位的全局结束、`evict` 与离场淘汰操作保持**幂等**，且按槽位实例/连接代次匹配，迟到的旧淘汰请求不得误删同 ID 新建槽位。
2. **连接期统一活性截止与单一生死出口**：
   - 每次 `connect()` 从发起建连起记录 `startedAt`：
     - **握手期（尚未收到 `ready` 前）**：适用 `60s` 总截止时间（`Date.now() - startedAt > 60_000`）；**未 `ready` 前收到的 `ping` 仅维持连接不延长握手总截止**（防止卡死在 WS 升级前或只发 `ping` 不发 `ready`）；
     - **已就绪（`status === 'connected'`）**：沿用 Spec 005 的 `60s` 无声心跳超时（`Date.now() - lastMsgAt > 60_000`）。
   - **单一生死出口（按 `active` 分流）**：任何 `onclose`、握手/心跳超时或致命错误统一检查当前 `props.active`：
     - **后台（`!props.active`）**：**严禁**发起 `/api/term` `checkSession()` 核对或启动退避重连，直接清理当前连接并发出 `evict` 请求立即移出保活池（若关闭码为 `1000`，顺带触发一次静默列表刷新）；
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
- **精确捕获与五路统一释放**：
  - 挂载 `WebglAddon` 前后比对 `.xterm-screen` 内新增 `<canvas>`，并在 `loadAddon` 成功后立即记录该 addon 对应的 `{ addon, gl }`（绝不对未绑定或 2D 的 canvas 探测调用 `getContext('webgl2')`）；
  - 由单一释放入口按 addon 身份匹配统一负责全部 5 条路径：**失活（`active: true -> false`）**、**`disposeConnection()`**、**`onBeforeUnmount()`**、**加载异常回滚**与**自然 `onContextLoss`**；
  - 释放动作：先核对并清除当前连接持有引用（避免旧回调误清后续新 addon）→ 调用 `addon.dispose()`（摘除监听器、移除 canvas、恢复 xterm 内置 DOM 渲染）→ 若已捕获的 `gl` 支持 `WEBGL_lose_context` 且 `!gl.isContextLost()`，调用 `loseContext()` 使旧上下文同步进入 `lost` 状态。
- **交接与回退**：
  - 切会话时先由失活路径同步释放旧实例 WebGL，再由激活路径在 DOM 更新后（`flush: 'post'`）复核当前仍活跃、连接代次有效且未进入重建后，按需挂载新 `WebglAddon`；后台收到 `ready` 不挂 WebGL；加载失败静默回退 DOM 渲染且终端功能不受影响。
- **未核实运行时边界**：GPU 进程底层显存实际回收时机、Safari 多标签页/系统级 WebGL 配额及极端 context 创建失败后的恢复行为，须通过浏览器专项实测验证，不在文档中作超证据保证。

## 四、后台输入封锁、静默隔离与单一激活对账流水线

### 4.1 后台用户输入封锁与原生选区/协议清理

- **输入闸门（`props.active`）**：
  - 所有用户输入通道（`sendUserInput()`、`terminal.onBinary`、`terminal.onData` 的按键/粘性 Ctrl/鼠标/IME 延迟提交）必须检查 `props.active === true`，后台实例**严禁**向 PTY 发送任何用户输入或鼠标事件（阻止 `document` 级鼠标跟踪监听与桌面 `CompositionHelper` 延迟提交跨会话写入后台 PTY 或误抢共享 PTY 尺寸）；
  - **后台自动查询报告白名单**：`props.active === false` 时，`terminal.onData` 仅当整段载荷完全由标准终端自动查询响应构成时放行（判定规则与 `server/workerapp.go` 的 `isTerminalReportOnly` 对齐：放行 DA/DSR/CPR/DECRQM/OSC 颜色/DCS/APC 等自动回复，明确拦截普通文本、IME 提交与 SGR/X10 鼠标报告）；
- **原生选区与即时清理**：失活时除清空 Limpet 自有 `canvas?.clear()` 外，同步调用 `term.value?.clearSelection()` 收掉 xterm 原生文档级选区拖拽状态。

### 4.2 后台静默隔离与失活瞬态清理

- **复用并扩展 `fitPaused()`**：`fitPaused() = Boolean(pinching) || props.sidebarResizing || !props.active`。
  - 非活跃期间：`ResizeObserver` 跳过布局读写，非锁宽时置 `pendingFit = true`；后台 `onWriteParsed` 与外层 `scroll` 监听跳过对 `following` 重算、`followOuter()` 与 `syncRail()` 的 DOM 读写；
  - **取消待执行 fit 时保留需求**：失活时取消已排队的 `followFrame`，并取消待执行 `fitFrame` / `fitTimer`，但**必须保留 `pendingFit = true`**（不得清除挂起需求）；
  - 全局 `selectionEscape`、`syncViewport`、`reconnectNow` 及 `openTerminal()` 末尾自动聚焦均增加 `props.active` 守卫。
- **失活瞬态清理**：收起本实例打开中的 `quick-switch` / `terminal-tools` popover（避免 `:root:has(.terminal-popover:popover-open)` 隐藏新会话选区工具栏）、若焦点在本实例内部则 `blur()`、结束双指缩放（`endPinch(false)`）、取消触摸手势、清除复制提示、重置实时输入镜像与粘性 Ctrl。

### 4.3 单一激活与偏好对账流水线

为消除后台保存回包晚于切换、多次重建与旧布局读数竞态，切回激活与活跃态设置变更统一收敛到同一条对账流水线：

- **设置保存唯一真相**：后台实例上完成的 `submitScrollback()` 仅更新表单反馈与响应式 `store.scrollback`，**绝不在后台直接触发 `connect()`**；`connect()` 统一先 `await props.loadScrollback()` 并以 `store` 最新值为准，不再允许传入过期 `confirmedScrollback` 覆盖最新设置。
- **统一对账步骤（`active: false -> true` 且 `flush: 'post'`，以及活跃期 `props.scrollback` 变化）**：
  1. **活性初检**：立即执行 `checkLiveness()`；若已超时则直接转前台重连并终止本轮后续步骤；
  2. **一次性快照目标偏好**：同时读取最新 `props.scrollback`、`localStorage['limpet.lock-width']` 与 `localStorage['limpet.font-size']`（缺省时按当前响应式默认字号 `matchMedia('(min-width: 768px)').matches ? 13 : 11`）；
  3. **单一重建判定**：若 `connection.scrollback !== targetScrollback` 或（`supportsLockWidth === true && lockedWidth !== targetLockWidth`），同步 `lockPreference` 后仅发起 **1 次** `connect()` 并立即结束本轮（不再对即将销毁的旧 xterm 挂载 WebGL、fit 或聚焦）；若尚未收到 `ready`（`supportsLockWidth === null`），先同步 `lockPreference`，并在 `openTerminal()` 确定 `supportsLockWidth` 后复核一次，若与握手申报不一致再按需重建；
  4. **原地对账（无需重建时）**：
     - 若字号变化则原地 `applyFontSize()` 并置 `pendingFit = true`（不断连）；
     - 挂载 `WebglAddon` 并调用 `syncViewport()`；
     - **等待下一个 `nextTick` 让视口高度与 `marginTop` 样式落入 DOM 后**再执行布局测量：
       - **非锁宽**：当 `current.pendingFit || current.reportedSize === null` 时，**在非暂停前提下**由 `scheduleFit(current, true) → FIFO` 写入屏障执行一次 `fitLayout()` 与 `reportResize()`（保留旧 worker 缺失 `remoteSize` 时回放前那次仅本地初始 fit；确保后台 `ready` 的延后首报发 `1` 帧、已申报同尺寸发 `0` 帧、尺寸变化发 `1` 帧、锁宽发 `0` 帧非零申报，`0×0` 握手另计）；仅在真正完成 fit 时清零 `pendingFit`；粗指针下在最终 fit 完成后执行 `followOuter(false)`；
       - **锁宽**：刷新 `host.style.width`、`horizontalRange`、`syncRail()` 与 `followOuter(false)`；
  5. **焦点恢复**：桌面细指针下按既有焦点守卫恢复 `term.focus()`。

## 五、非目标与已知边界

- 修改 Go 后端（`server/`、`go.mod`、`go.sum`）或任何 HTTP/WS 协议；
- 改变侧边栏 `session.attached` 绿点语义（保活会话持续在线连接）；
- 改变 Spec 004 多端并发 viewer 下自动终端查询可能多份回复的既有边界；
- 新增保活数量 UI 配置，或跨页面刷新持久化保活终端内容；
- 为后台保活会话提供后台自动退避重连；
- `visibility: hidden` 下 xterm 内部 `RenderService` 依赖 `IntersectionObserver.isIntersecting` 仍可能继续执行 DOM 渲染，多会话持续高输出下的资源开销边界以专项实测观察为准。

## 六、验收标准

### 6.1 纯逻辑单元测试（`npm --prefix web test`）

1. `terminal-pool.test.mjs` 覆盖：`TERMINAL_POOL_CAPACITY === 6`、稳定 `mounted` 与独立 LRU 顺序、命中升 MRU 不重排 `mounted`、第 7 个淘汰第 1 个且不误清未读、`slot.ended` 标记与离场移出、按实例/代次幂等淘汰、及 `authExpired` 批量清退非活跃项；
2. `terminal-report.test.mjs` 覆盖自动终端查询报告白名单（对齐 `workerapp.go` `isTerminalReportOnly`）：放行 DA/DSR/CPR/DECRQM/OSC 颜色/DCS/APC 自动报告及多报告拼接，拦截普通文本、IME 提交与 SGR/X10 鼠标报告。

### 6.2 构建与零后端变动基线

3. `server/`、`go.mod`、`go.sum`、`tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json` 零修改；
4. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-016" ./server` 全部通过。

### 6.3 自动化浏览器专项验收（`LIMPET_HOME=~/.limpet-dev`）

5. 使用 `$PWD/.runtime/limpet-server-016` 搭配可控 TCP 中继，在桌面（`1440×900`）与移动（`375×812`，`hasTouch: true`）下以 `main[data-terminal-active="true"][data-session-id="..."]` 定位活跃终端，按 UUID 分别统计 WS 尝试/升级/关闭帧，区分全局 `/api/term` 轮询与终端断线核对，验证以下全部行为：
   - **秒切、零重连与后台实时输出**：桌面侧栏/快速切换、移动「返回会话列表」再点进，均零新增 WS 连接且后台期间写入的输出切回立即可见；
   - **舞台几何与命中**：在 `64rem` 两侧与移动列表态用 `getBoundingClientRect()`、`elementFromPoint()`、实际点击与 Tab 校验布局和命中无遮挡；分别以 layout viewport 缩高和 `visualViewport.height/offsetTop` 模拟验证 header、输入条、`.terminal-frame` 与锁宽 `.terminal-pan` 无回归（标注实机软键盘仍需真机复核）；
   - **历史导航与 Spec 012 联动**：验证 `popstate` 命中池中会话零重连、LRU 未命中走一次新接入、指向后台已结束会话收敛终态无残槽；覆盖未读数、重命名与深/浅色主题后台同步；
   - **LRU=6 淘汰语义**：连续打开 7 个会话淘汰第 1 个并关闭其 WS；访问第 1 个后再开第 7 个改淘汰第 2 个；
   - **可见内容滚动保持**：在桌面 DOM、桌面 WebGL、移动粗指针与锁宽下分别记录顶部可见行标记、`viewportY/baseY`、外层纵横偏移与 rail 偏移；覆盖上翻历史停留原处、贴底随后台新输出保持最新底部、分数 DPR、同尺寸往返与尺寸变化；
   - **后台输入封锁与隔离**：在 A 上按住鼠标拖动、或桌面 IME 延迟提交未完成时切至 B，按 UUID 抓帧确认隐藏会话 A 零用户鼠标/文本写入 PTY、仍可正常回 `pong` 与自动查询报告，且 B 的鼠标、键盘、选区工具栏与 `Escape` 正常；验证后台 `ready` 晚到不抢当前会话焦点，全页零重复 DOM `id`，且失活自动关闭 popover；
   - **后台握手超时、在途核对与终态竞态**：分别卡住 WS 升级与 `ready`（只发 `ping` 不发 `ready`）验证后台 60s 截止淘汰；延迟前台 `checkSession()` 后切走，跨过旧重试窗口观察无后续核对与拨号；分别延后 `session_ended` 与 WS `1000` 覆盖两种到达顺序及中间离场，确认活跃态尾部输出完整、离场立即移除；活跃 A + 后台 B 重跑 `S4`（B 零新增终端请求、A 完成 `/api/term` 核对并展示「刷新页面」，后续历史切换不留后台槽）；
   - **Spec 015 协同与延后首报**：后台拖拽侧栏 `0` 帧 `resize`、前台松手 `1` 帧、后台 `ready` 首次激活延后首报 `1` 帧、已申报同尺寸 `0` 帧、锁宽 `0` 非零帧（`0×0` 另计）；
   - **WebGL 上下文实证**：页面初始化 hook `HTMLCanvasElement.prototype.getContext` 追踪所有成功创建的 GL 对象（含脱离 DOM 的 canvas），验证切会话与重连后旧对象 `isContextLost() === true`、同页非 lost 终端 WebGL2 上下文 `<= 1`，以及强制丢失或禁用扩展后可安全回退 DOM 并正常显示与输入；
   - **偏好对账与只读保护**：在共享 `~/.limpet-dev` 中通过浏览器 fixture 拦截 `GET/PUT /api/settings` 模拟延迟回包，覆盖回包时 A 在后台与已切回两种情形，以及同时改 `lockWidth` + `scrollback` 仅触发 `1` 次重建（不污染 `~/.limpet-dev/settings.json` 与其他在线开发 worker；若需实测真实 `PUT` 落盘与 worker 广播，在独立临时 `LIMPET_HOME` 单跑并清理）。

### 6.4 既有回归与清理

6. 清理专项测试会话并普通 `kill` 停服后，传入 `SERVER_BIN="$PWD/.runtime/limpet-server-016"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全部通过；
7. 普通 `kill` 收尾并清理临时测试脚本与 `.runtime/limpet-server-016`（不触碰正式 `~/.limpet` 与历史 `.runtime/handoff-20261126-2007-limpet-post-spec007.md`）。

# Spec 015：PC Web 侧边栏自由调宽与收起图标轨（Icon Rail）

- 日期：2026-12-01
- 状态：已实施并上线验收通过（`330bd5f`）
- 关联与范围：
  - 仅针对桌面双栏布局（与 Tailwind `lg:` 统一为 `>= 64rem`）；移动端与窄屏（`< 64rem`）单栏列表 ↔ 终端切换交互保持完全不变；
  - 零后端改动：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，偏好仅存浏览器 `localStorage`；
  - 保留既有 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 工作区分组/排序、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) Harness 状态感知与提示、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 移动端画布选区及全部桌面端终端交互与既有测试契约（含 `S1–S10`）。
- 代码实况基线（编写与审计核对）：
  - `web/src/App.vue:69` 当前写死 `lg:grid-cols-[18rem_minmax(0,1fr)]`（`288px`），Tailwind v4 `lg` 断点为 `64rem`；
  - `web/src/style.css:302-304` 的 `.terminal-switcher` 写死 `@media (min-width: 1024px)` 与 `18rem` 偏移，须统一迁移到 `@media (min-width: 64rem)` 并消费 CSS 自定义属性；
  - `web/src/components/TerminalView.vue` 的非锁宽 fit 存在多条执行路径：`scheduleFit()` 调度（`:713`）、rAF/定时器回调（`:723/:733`）、FIFO 写入屏障 `terminal.write('', callback)`（`:406-424`）以及新连接 `ready` 时的首次 `fitLayout()` + `reportResize()`（`:541-545`）；
  - `web/src/components/SessionList.vue` 顶栏 `.control` 图标按钮默认 `padding-inline: 0.5rem` 加 `18px` 图标实宽 `34px`，粗指针下最小 `44px`；
  - `tests/limet-reconnect-browser-test.mjs` 依赖 `<aside aria-label="会话列表">`（`S4/S10`）、`heading "Limpet"`（`S4:337`）、精确按钮名 `"新建"`（`S10:513`）、`authExpired` 下的可见 `"刷新页面"` 按钮（`S4:327`）及关闭中的禁用态（`S10:534`）。

## 目标

让 PC Web 用户能够自由拖拽调整左侧会话侧边栏宽度，并可一键或拖过阈值收起为仅占一列图标的紧凑图标轨（Icon Rail），在最大化终端可视面积的同时，保持多会话的快速辨识、状态感知、一键切换与新建能力，且拖拽过程中不向后端 PTY 产生非零 `resize` 风暴。

## 一、宽度模型、状态分离与交互

### 1.1 桌面双栏断点与宽度常量

- **统一桌面断点**：JS（`matchMedia('(min-width: 64rem)')`）、自定义 CSS（`@media (min-width: 64rem)`）与 Tailwind `lg:` 全部使用同一 `64rem` 断点，消除非 `16px` 根字号下的分叉。

| 参数 | 约定值 | 说明 |
| --- | --- | --- |
| 默认展开宽 `DEFAULT_WIDTH` | `288px` | 与现有 `18rem` 视觉一致，升级后默认布局无突变 |
| 展开最小宽 `MIN_EXPANDED_WIDTH` | `220px` | 保证展开态列表行、状态与名称仍可读的最小宽度 |
| 展开最大宽 `MAX_EXPANDED_WIDTH` | `480px` | 展开态硬上限（在 `>= 64rem` 下始终为右侧主区保留充足空间，无需额外视口宽度监听） |
| 图标轨固定宽 `RAIL_WIDTH` | `56px` | 收起态（Icon Rail）固定列宽 |
| 拖窄吸附收起阈值 `SNAP_COLLAPSE_THRESHOLD` | `130px` | 展开态左拖目标宽 `< 130px` 时吸附收起为 `56px` |
| 拖宽吸附展开阈值 `SNAP_EXPAND_THRESHOLD` | `154px` | 收起态右拖目标宽 `>= 154px` 时吸附展开（`24px` 滞回带宽，防止边界抖动） |

### 1.2 已提交偏好与拖拽预览分离（单一提交路径）

- 状态拆分为两层，彻底消除“边拖边改状态再回滚”的竞态：
  - **`committed: { width: number; collapsed: boolean }`**（已提交并持久化到 `localStorage` 的偏好，其中 `width` 恒夹逼在 `[220, 480]`）；
  - **`dragPreview: { width: number; collapsed: boolean } | null`**（仅在主动拖拽期间存在；有效显示状态恒为 `dragPreview ?? committed`）。
- **提交与取消规则**：
  - 仅在有效 `pointerup`（匹配起拖 `pointerId` 且已进入拖拽态）提交一次：更新 `committed` 并写入 `localStorage`；若 `dragPreview.collapsed === true`，提交时保留原 `committed.width` 不覆盖，确保后续一键展开恢复拖前展开宽度；
  - 以下任一情况立即执行 `cancelDrag()`（清空待判定起手指针与 `dragPreview = null`、按需 `releasePointerCapture` 释放尚未解除的指针捕获、归零 `sidebarResizing = false`、移除临时监听，**绝不**写回 `localStorage`；即使指针位移尚未越过 `3px` 阈值也一并清理）：
    1. 拖拽期间按 `Escape`；
    2. 触发 `pointercancel` 或意外 `lostpointercapture`（正常 `pointerup` 释放 capture 后不得二次触发）；
    3. 视口退出 `>= 64rem` 桌面断点；
    4. 收到同源其他标签页针对 `limpet.sidebar-layout` 或 `clear()` 的 `storage` 事件（先取消本地预览，再应用外部新偏好且不回写）；
    5. 根组件卸载。

### 1.3 分隔条拖拽、双击、一键切换与键盘无障碍

- **拖拽分隔条**：
  - 仅在 `>= 64rem` 桌面双栏显示，作为根容器相对定位层上的 `6px` 不可见热区（`left: calc(var(--limpet-sidebar-width, 18rem) - 3px)`），**不占用网格列宽**；悬停、键盘聚焦或拖动时居中显示 `2px` `--limpet-accent` 高亮线，`cursor: col-resize`，`touch-action: none`；
  - 使用 Pointer Events（仅响应主指针/鼠标左键，按同一 `pointerId` 绑定并 `setPointerCapture`）；水平位移 `>= 3px` 才进入拖拽态（避免与双击冲突）；拖拽基准按 `startRenderedWidth + (ev.clientX - startX)` 计算，按下瞬间零跳变；
  - **阻力与滞回**：展开态左拖在 `[130px, 220px)` 停在 `220px` 阻力预览，`< 130px` 预览切换为 `56px` 图标轨；收起态右拖在 `[56px, 154px)` 保持 `56px`，`>= 154px` 预览展开并跟手至 `clamp(Math.max(220, rawWidth), 220, 480)`；
  - **拖拽期光标与防选隔离**：仅在 `sidebarResizing === true` 时，通过根容器属性 `[data-sidebar-resizing="true"]` 覆盖后代（含 `.xterm` 自身的 `cursor: text` / `user-select: text`）为 `cursor: col-resize` 与 `user-select: none`，结束后立即恢复；
  - **`Escape` 捕获优先级**：仅在主动拖拽期间于 `window` 捕获阶段注册 `keydown` 监听（早于 `TerminalView` 在 `document` 的捕获监听），命中 `Escape` 时 `preventDefault()` + `stopImmediatePropagation()` 并调用 `cancelDrag()`，不误清终端选区或透传给输入控件；非拖拽态不拦截任何按键。
- **双击分隔条**：仅在未进入拖拽态的点击序列上生效——收起态双击展开至 `committed.width`；展开态双击将 `committed.width` 重置为 `288px`。
- **一键收起 / 展开按钮与焦点保持**：
  - 展开态顶栏提供「收起侧边栏」按钮（仅 `lg:` 桌面端可见）；图标轨顶栏提供「展开侧边栏」按钮；切换仅改 `committed.collapsed`；
  - 点击或键盘激活收起/展开按钮导致旧按钮卸载时，在 `nextTick` 将焦点转移到对应的展开/收起按钮（不丢失到 `<body>`）；在图标轨中通过键盘展开已折叠工作区后，将焦点移至该组展开后的首条会话按钮。
- **键盘无障碍（`role="separator"`）**：
  - 分隔条具备 `role="separator"`、`aria-orientation="vertical"`、`tabindex="0"`、`aria-label="调整侧边栏宽度"`、`aria-controls`（指向 `<aside>` 唯一 ID）、`aria-valuemin="56"`、`aria-valuemax="480"`、`aria-valuenow`（当前有效宽度）、`aria-valuetext`（收起态读出「已收起（56px）」，展开态读出当前像素值）；
  - 按键行为均调用 `preventDefault()` 阻止默认滚动：`ArrowLeft` / `ArrowRight` 按 `16px`（`Shift` 为 `48px`）步进调宽（展开态已在 `220px` 按 `ArrowLeft` 收起；收起态按 `ArrowRight` 展开回 `committed.width`）；`Enter` / `Space` 切换收起/展开；`Home` 收起为图标轨；`End` 展开并重置为 `288px`。

### 1.4 持久化与跨标签同步

- `localStorage` 键名：`limpet.sidebar-layout`，JSON 结构：`{"width": 288, "collapsed": false}`；
- 缺省、损坏 JSON、非有限数值或非法字段类型均安全回退为 `{ width: 288, collapsed: false }`；存储异常静默降级为内存态；
- 监听 `window` `storage` 事件（过滤 `e.key === 'limpet.sidebar-layout' || e.key === null`，同 `web/src/theme.ts`），跨标签同步偏好；
- 窄屏回退（`< 64rem`）：始终以单栏全宽展开模式渲染 `SessionList`，隐藏分隔条与收起按钮，不修改 `localStorage`，拉回 `>= 64rem` 后恢复桌面状态。

## 二、跨层联动：布局单一真相源与 PTY Resize 统一暂停

### 2.1 CSS 自定义属性单一真相源

- 在 `:root` 定义 `--limpet-safe-left: env(safe-area-inset-left, 0px)`；桌面双栏根容器（`App.vue`）维护 `--limpet-sidebar-width`：展开态为 `<effectiveWidth>px`，图标轨态为 `calc(56px + var(--limpet-safe-left))`（桌面默认安全区为 `0`，等价 `56px`；默认值 `18rem`）；
- `@media (min-width: 64rem)` 下，根网格列模板（`var(--limpet-sidebar-width, 18rem) minmax(0, 1fr)`）、分隔条左偏移与 `.terminal-switcher`（`left: calc(var(--limpet-sidebar-width, 18rem) + max(0.5rem, var(--limpet-safe-left)))`）共用同一变量，零硬编码 `18rem` 残留，且可通过覆盖 `--limpet-safe-left` 直接实测非零左安全区联动。

### 2.2 拖拽期统一暂缓终端 Fit 与 PTY Resize

- `App.vue` 向 `TerminalView.vue` 传递 `sidebarResizing: boolean`（仅主动拖拽期间为 `true`；一键切换、双击、键盘步进均不置 `true`）；
- **连接级唯一状态与去重发送（替代零散布尔标记）**：
  - 在每个 `Connection` 上仅维护两个连接级字段：`pendingFit: boolean`（默认 `false`）与 `reportedSize: Dimensions | null`（本连接已向 PTY 发送过的最后尺寸，新建连接初始为 `null`）；
  - `reportResize(current, size)` 统一负责去重与记录：仅在 `connection === current && !lockedWidth.value && current.socket.readyState === WebSocket.OPEN` 时生效；若 `current.reportedSize` 已等于 `{ cols: size.cols, rows: size.rows }` 则直接返回，否则发送 `{"type":"resize",...}` 并写入 `current.reportedSize = { cols: size.cols, rows: size.rows }`。
- **统一暂停条件**：在 `TerminalView.vue` 内把现有 `pinching` 暂停点统一扩展为 `fitPaused() = Boolean(pinching) || props.sidebarResizing`，覆盖全部非锁宽 fit 路径：
  1. `scheduleFit()` 入口及已排队的 `requestAnimationFrame` / 粗指针定时器回调（命中暂停时置 `current.pendingFit = true` 并跳过）；
  2. FIFO 写入屏障 `terminal.write('', callback)` 内部即将执行 `fitLayout()` 之前（命中暂停时置 `current.pendingFit = true` 并跳过 fit 与上报）；
  3. 新连接 `openTerminal()` 收到 `ready` 时：若此时 `fitPaused()` 为真，有合法 `remoteSize` 时先以 `remoteSize` 初始化 `new Terminal({ ...remoteSize })`，缺失 `remoteSize` 时在注册 `terminal.onResize(...)` 之前先执行一次本地 `fitLayout(current, terminal, true)`，确保随后的 VT 回放快照按真实网格解析（不落入默认 `80×24` 截断）；此时暂不调用 `reportResize()`（保持 `current.reportedSize === null`）并置 `current.pendingFit = true`，随后正常注册 `terminal.onResize(...)` 与 `observeLayout(...)`。
- **统一 FIFO 释放**：由 `watch(() => props.sidebarResizing)`（`immediate = true`）与既有 `endPinch()`（`immediate = false`）共同调用同一释放入口 `flushPendingFit(immediate)`；其中 `endPinch(settle = true)` 在正常收尾（`settle && gesture`）且字号确实变化（`fontSize.value !== gesture.size`）时，**须先为当前连接置 `current.pendingFit = true`** 再调用 `flushPendingFit(false)`（断线与销毁时的 `settle = false` 保持不置位、不触发）。仅当 `!fitPaused() && current?.pendingFit && !lockedWidth.value && term.value` 时清零 `current.pendingFit = false`，并**经 `scheduleFit(current, immediate)` 走当前连接的 FIFO 写入屏障（`terminal.write('', callback)`）合并执行一次 `fitLayout(current, terminal)` 后无条件紧接一次 `reportResize(current, terminal)`**（严禁绕过写入屏障在 watcher 中直接调用 `fitLayout()`，遵守 Spec 008 保序契约）。由 `reportedSize` 不变量天然保证：
  - 延后首报（`reportedSize === null`）：若 `fitLayout()` 改变行列则 `onResize` 触发 `reportResize()` 发出 `1` 帧并写入 `reportedSize`，随后那次 `reportResize()` 命中去重；若行列未变则直接发出 `1` 帧并写入 `reportedSize`；
  - 普通挂起（`reportedSize !== null`）：尺寸变化时发出 `1` 帧，同尺寸命中去重发出 `0` 帧；
  - 锁宽模式（`lockedWidth === true`）：`reportResize()` 直接跳过，始终 `0` 非零尺寸帧；
- **锁宽与焦点守卫**：
  - 锁宽模式（`lockedWidth === true`）的 `onopen` 握手帧 `{"type":"resize","cols":0,"rows":0}` 与本地 `horizontalRange`/`syncRail()` 同步不受暂停影响；
  - `openTerminal()` 结束时的自动 `terminal.focus()` 仅额外避让 `.sidebar-resizer`（避免重连抢走正在操作分隔条的键盘焦点），**保留**点击侧栏会话后自动聚焦终端的既有流畅体验。

## 三、展开态窄宽自适应（`220px ~ 288px`）

- 在 `<aside class="session-list">` 启用 CSS 容器查询（`container-type: inline-size; container-name: sidebar;`），并保留 `aria-label="会话列表"` 与 `data-sidebar-mode="expanded" | "rail"`：
- **精确水平预算（默认 `288px` 与窄展开 `220px`）**：
  - **细指针桌面顶栏（`@media (min-width: 64rem) and (pointer: fine)`）**：顶栏图标按钮同步收紧 `min-inline-size: 28px; padding-inline: 0.25rem`（图标 `18px` + 左右各 `4px` = `26px`，实际落位 `28px`），拆分新建按钮适当紧凑，确保在默认 `288px` 下「`>_ Limpet` + `↻` + `☀` + `+ 新建 | ▾` + `◧`」单行宽松不溢出；
  - **容器查询阶梯（限定桌面展开态）**：
    - `@container sidebar (max-width: 270px)`：使用视觉隐藏样式（`.sr-only` 等效规则，**非 `display: none`**）隐藏新建按钮内的「新建」文案并保留 `title="新建会话"`——既腾出宽度又保持精确无障碍名 `"新建"`，与 `S10` 兼容；
    - `@container sidebar (max-width: 244px)`：同理使用视觉隐藏样式隐藏 `Limpet` 品牌文案（保留 `>_` 图标与 `heading "Limpet"` 无障碍名，与 `S4` 兼容），同时适度收紧列表外边距、缩进与行操作按钮内边距，确保 `220px` 下会话名与 `SessionStatus` 均有合理可读宽度且整栏零横向溢出；
  - **粗指针桌面降级（`@media (min-width: 64rem) and (pointer: coarse)`）**：保留同一套会话行与全部 `44px` 触控热区，允许顶栏控件在窄宽下自然 `flex-wrap: wrap`；并在 `@container sidebar (max-width: 244px)` 下视觉隐藏行内 `SessionStatus` 文字（保留现有状态色点与完整状态无障碍文本），让 `220px` 窄栏下会话名称始终可辨识、可点击，不为小众触屏宽屏额外引入复杂折叠菜单。
- Top Layer 弹窗（`dialog`、`presetMenu`、`cwdTip`、`railTip`）定位由浏览器 Top Layer 相对视口结算，并在浏览器验收中逐一核验无裁切与偏移。

## 四、图标轨（`56px` 收起态）界面与交互

当且仅当桌面端（`>= 64rem`）且有效状态为 `collapsed === true` 时，`SessionList` 以 `data-sidebar-mode="rail"` 渲染（仍为 `<aside aria-label="会话列表">`）：

### 4.1 纵向三段结构与 `56px` 空间预算

- 图标轨滚动容器采用 `scrollbar-width: none`（配合 `::-webkit-scrollbar { display: none }`），避免 Windows/Linux 传统 `16px` 滚动条挤占 `56px` 宽度导致按钮溢出或偏心；所有角标严格绘制在 `40×40px` 按钮盒模型内部（不使用外伸负偏移）；左侧安全区由 §2.1 共用 `--limpet-sidebar-width: calc(56px + var(--limpet-safe-left))` 统一承担，确保网格、分隔条与快速切换弹窗同步移动。
1. **顶部固定区**（下边界分隔线）：
   - **展开侧边栏**按钮（`panelOpen` 图标，`aria-label="展开侧边栏"`，`title="展开侧边栏"`）；
   - **新建会话**按钮（`add` 图标，`aria-label="新建会话"`，`title="新建会话"`，`authExpired` 时隐藏；点击直接调用 `openCreate()`，不强制展开侧栏）。
2. **中间可滚动会话轨**（`overflow-y: auto; overscroll-behavior: contain`，滚动立即收起悬停浮卡）：
   - **`authExpired` 状态**：显示告警态「刷新页面」图标按钮（`aria-label="刷新页面"`，`title="登录已失效，点击刷新页面"`，点击重载页面，兼容 `S4` 契约）；
   - **错误提示态**（存在 `loadError` / `createError` / `closeError` / `orderError`）：顶部显示紧凑告警图标按钮（悬停/标题展示错误摘要，点击展开侧栏查看详情或重试）；
   - **工作区分组**：
     - 沿用现有 `workspaces` 顺序，跳过空且未折叠组（如空「临时工作区」不留孤立分隔线）；
     - 相邻可见组之间渲染轻细水平分隔线；
     - **已折叠非空工作区（`collapsed.has(group.key)` 且 `group.items.length > 0`）**：渲染 1 个 `40×40px` 文件夹按钮（具备含完整工作区名与会话数的 `aria-label`、`folder` 图标 + 内置右下角数量角标；组内关注状态通过既有 `rowStatus(s)` 聚合，按 `error > blocked > working > done` 优先级显示右上角微状态点，已读 `done` 不误亮），点击原地展开该组；
   - **会话图标块**（未折叠组内每个会话）：
     - `40×40px` 圆角按钮，具备含完整会话名与可见状态的 `aria-label`，绑定 `:disabled="closing.has(s.id)"`（沿用 `S10` 关闭中禁用语义）与 `:aria-current="activeId === s.id ? 'true' : undefined"`；
     - **工具色系**：复用 `command-badge` 深/浅双主题色系（`codex` 紫、`agy` 琥珀、`zsh/bash/sh/fish` 蓝、其余灰）作低饱和底色与边框；
     - **中心紧凑首标（Monogram）**：纯函数确定性生成（不维护庞大手工 Unicode 表）：
       - 跳过首部空白与标点；空串兜底 `?`；
       - 若首字符为 CJK（汉字/假名/韩文）或非 ASCII 宽字符/Emoji（按字素/码点切分），取该 **1 个显示字符**（如 `部署监控` → `部`、`🚀deploy` → `🚀`）；
       - ASCII/拉丁字母数字按 `-` / `_` / `/` / `.` / 空白分词：存在第 2 词且以数字开头取「词 1 首字符大写 + 词 2 首数字」（`codex-2` → `C2`、`zsh-1` → `Z1`）；否则 `>= 2` 词取前两词首字符大写（`limpet-dev` → `LD`、`codex-fix` → `CF`）；单词取前 2 字符首大写次小写（`limpet` → `Li`、`café` → `Ca`、`a` → `A`）；全标点取首字符；
     - **选中与 Spec 012 状态双通道不互盖**：
       - 当前激活会话使用独立外框/outline 环（`--limpet-accent`）与 `--limpet-control` 底色；
       - 存在 `rowStatus(s)` 时使用左 `3px` 状态色条 + 微染底色 + `.row-effect`（`working` 扫光、`blocked` 呼吸、`done` 沿用 `completions.get(s.id)` 一次性扫光），并在内部右上角显示实际状态微标（旋转 `activity` / 呼吸点 / `check` / `alert`）；无 Harness 状态且 `s.attached` 时显示小 accent 圆点；
     - **点击语义**：直接触发 `emit('open', s.id, s.name)` 切换终端，不强制展开侧栏；不渲染拖拽排序手柄、重命名与关闭按钮。
3. **底部固定工具区**（上边界分隔线，`authExpired` 时隐藏）：
   - **刷新列表**与**深浅色切换**两个图标按钮。

### 4.2 图标轨右侧悬停详情浮卡

- 使用原生 `popover="hint"` + `role="tooltip"`，由鼠标悬停（`pointerType === 'mouse'`）或键盘聚焦（`:focus-visible`）触发，与展开态 `cwdTip` 互斥并共用一套稳健的显示/延时关闭生命周期：
  - **跨间隙可移入与焦点保持（WCAG 1.4.13）**：触发器 `pointerleave` / `blur` 使用约 `120ms` 延迟关闭（与现有 `cwdTip` 一致）；若触发器仍处于键盘聚焦可见状态（`:focus-visible`）仅鼠标移出不误关，指针移入浮卡时取消关闭定时器，直至鼠标移出与失焦皆成立后再延迟关闭；
  - **显式立即收口**：按 `Escape`（应用显式监听关闭，兼容不支持 `popover="hint"` 退化为 `manual` 的浏览器，关闭后须待新的悬停/聚焦再触发）、列表滚动、点击打开会话/新建/展开组、切换 `isRail`、打开模态框或开始拖拽分隔条时，同步取消待显示定时器并立即隐藏；
  - **可见性校验与边界约束**：显示前检查触发元素 `isConnected` 且 `rect.width > 0 && rect.height > 0`；锚定在目标右侧 `left = rect.right + 8`，垂直夹逼在视口 `[8, innerHeight - height - 8]`，设 `max-width: min(20rem, calc(100vw - 72px))` 与 `max-height: calc(100dvh - 16px); overflow: auto`，长会话名/长路径不溢出视口；
  - **内容**：会话块显示完整名、状态文案（复用 `SessionStatus` `:compact="true"` 或 `使用中`/`空闲`）、所属工作区名、命令标签与创建时间；折叠工作区块显示工作区名、会话数与完整路径。

## 五、非目标

- 后端 Go 代码（`server/`、`go.mod`、`go.sum`）与多端服务端同步侧栏宽度；
- `< 64rem` 窄屏的侧栏调宽或图标轨；
- 图标轨内行内重命名、关闭或拖拽排序；
- 前端 6 会话 LRU 保活池（单独后续 Spec）；
- 修改既有 `tests/limet-reconnect-browser-test.mjs` 或擅自修改 `~/.limpet-dev/settings.json`；
- 未获用户明确指示前执行 `git push` 或 `deploy/install.sh` 上线。

## 六、验收标准

### 6.1 构建与后端零变动基线

1. **后端零改动**：`server/`、`go.mod`、`go.sum` 无任何修改。
2. **构建与编译通过**：`npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）以及内嵌测试二进制 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-015" ./server` 全部通过。

### 6.2 纯逻辑单元测试（`web/tests/sidebar-layout.test.mjs`）

3. 覆盖：`[220, 480]` 宽度夹逼；拖拽滞回状态机（展开态 `[130, 220)` 阻力、`< 130` 吸附收起、收起态 `< 154` 保持、`>= 154` 展开、拖成收起提交保留原 `committed.width`）；`limpet.sidebar-layout` 损坏/非法值容错；首标生成（CJK、Emoji、带数字后缀 `C2`/`Z1`、多词 `LD`/`CF`、单词 `Li`/重音 `Ca`、单字/标点/空串）；`rowStatus()` 折叠组聚合优先级（`error > blocked > working > done`，已读 `done` 不亮）。

### 6.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

4. **专项 Playwright 验收**（使用 `$PWD/.runtime/limpet-server-015`，桌面 `1440×900` / `1024×768` + 窄屏 `375×812`）：
   - **默认与窄宽预算**：`288px` 与 `220px` 展开态下顶栏、工作区标题与会话行均零横向溢出，`288px` 下精确保留 `heading "Limpet"` 与按钮 `"新建"`（`exact: true`）；补充 `220px` 粗指针桌面场景，验证带进度状态（如 `工作中 100%`）的会话行仍可辨识名称并可点击；自由拖宽至 `420px` 并刷新持久化恢复；双击重置回 `288px`；
   - **状态分离与异常取消**：从 `340px` 左拖过 `< 130px` 吸附收起为 `56px` 后点击展开恢复 `340px`；从 `56px` 右拖过 `>= 154px` 展开；拖拽中按 `Escape` 取消还原且不误清终端选区；活动拖拽期间缩窄窗口跨过 `< 64rem` 自动取消预览；双标签页 `storage` 同步（含拖拽中收到外部更新取消本地预览并应用外部偏好）；键盘聚焦分隔条测试 `ArrowLeft/Right`、`Shift+Arrow`、`Enter`、`Home`、`End` 及焦点保持；
   - **零 PTY 非零 Resize 风暴**：在已连接真实 PTY 终端上抓包 WebSocket，15+ 步连续拖拽分隔条跨显著列宽变化（如 `288px -> 420px`）后松手，断言拖拽中发出的非零 `{"type":"resize",...}` 帧数为 **`0`**、松手后严格按三档语义验证（普通尺寸变化发 `1` 帧匹配最终尺寸、普通同尺寸 `0` 帧、锁宽始终 `0` 非零尺寸帧且不误算握手 `resize(0,0)`）；同时验证拖拽期间宽屏重连换代场景（延后首报解除暂停后发 `1` 帧、回放第 `> 80` 列光标未落入默认 `80×24` 网格截断）；一键收起/展开立即更新终端列数；
   - **图标轨、浮卡与联动**：`56px` 滚动状态下零横向溢出；验证首标、双主题工具色系、选中环与 Spec 012 状态条不互盖、关闭中会话按钮禁用（`closing`）；鼠标悬停图标块右侧弹出详情浮卡，指针跨 `8px` 间隙移入浮卡不消失，`Escape`/滚动/切态立即关闭；点击会话直切不展开侧栏、点击已折叠文件夹原地展开、点击 `+` 打开新建弹窗；验证 `.terminal-switcher` 在 `56/288/400px` 下紧贴侧栏右缘对齐（并覆盖 `--limpet-safe-left: 24px` 验证非零左安全区下网格列、分隔条与 `.terminal-switcher` 三处同步偏移），以及 `container-type: inline-size` 下 4 类 Top Layer 浮层（`dialog`、`presetMenu`、`cwdTip`、`railTip`）无裁切错位；
   - **窄屏回退与 `authExpired`**：收起为 `56px` 后缩至 `375×812` 恢复全宽展开且无分隔条，拉回 `1440×900` 恢复 `56px`；验证图标轨 `authExpired` 态下仍可见可点「刷新页面」按钮。
5. **既有回归串行全绿**：先经 API 关闭本轮测试会话并确认清理完成，再普通 `kill` 停止专项测试 server 释放 `server.lock` 与端口，然后传入 `SERVER_BIN="$PWD/.runtime/limpet-server-015"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（S1–S10）全部通过；最后用普通 `kill` 收尾并清理临时脚本与 `.runtime/limpet-server-015`（不动正式 `~/.limpet` 与历史 handoff 文件）。

### 6.4 人工观感与手感验收（自动化通过后由用户确认）

6. 实际桌面浏览器（浅色/深色主题）体验拖拽阻力与滞回吸附手感、`220–288px` 窄展开态与 `56px` 图标轨信息密度及悬停浮卡节奏。

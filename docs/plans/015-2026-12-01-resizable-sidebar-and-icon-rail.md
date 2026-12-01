# Plan 015：PC Web 侧边栏自由调宽与收起图标轨（Icon Rail）

- 对应 Spec：[Spec 015](../specs/015-2026-12-01-resizable-sidebar-and-icon-rail.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：单元 1 建立无 DOM/Vue 依赖的纯 TypeScript 布局/滞回/首标模块与单测；单元 2 在 `App.vue`、`style.css`、`TerminalView.vue` 打通 `64rem` 统一断点、已提交偏好与拖拽预览分离、无障碍分隔条与统一 `fitPaused` 暂缓契约；单元 3 在 `SessionList.vue` 与 `AppIcon.vue` 完成 `220–288px` 窄宽自适应、`56px` 图标轨三段布局与跨缝可移入的右侧详情浮卡；单元 4 串行完成构建、Playwright 专项验收与既有 S1–S10 回归。

---

### 单元 1：侧栏布局状态与首标纯逻辑模块

- **目标**：建立纯 TypeScript 状态与格式化模块，覆盖宽度夹逼、滞回吸附、存储容错、会话首标与折叠组状态聚合，并以既有 Node 测试入口验证。
- **涉及模块**：新建 `web/src/sidebar-layout.ts`、`web/tests/sidebar-layout.test.mjs`。
- **核心边界与要求**：
  - 导出 Spec 015 §1.1 全部常量（`DEFAULT_WIDTH=288`、`MIN_EXPANDED_WIDTH=220`、`MAX_EXPANDED_WIDTH=480`、`RAIL_WIDTH=56`、`SNAP_COLLAPSE_THRESHOLD=130`、`SNAP_EXPAND_THRESHOLD=154`），直接按 `[220, 480]` 夹逼（不引入多余视口宽度监听）；
  - 实现拖拽预览迁移与提交纯函数：基于当前预览模式（起手取 `committed.collapsed`，确保滞回状态跨帧保持）与指针目标宽计算下一帧 `dragPreview`，实现展开态 `[130, 220)` 阻力、`< 130` 收起、收起态 `< 154` 保持、`>= 154` 展开；`committed` 仅作起手与提交基线，提交函数在最终为收起态时保留原 `committed.width`；
  - 实现 `limpet.sidebar-layout` 解析/序列化容错（缺失、坏 JSON、非有限数值、非布尔值回退默认 `{ width: 288, collapsed: false }`）；
  - 实现通用会话首标函数（跳过前导标点，CJK/宽字符/Emoji 取首显示字符，ASCII/拉丁支持数字后缀 `C2`/`Z1`、多词 `LD`/`CF`、单词 `Li`/`Ca`，空串兜底 `?`）及基于 `rowStatus()` 结果的折叠组状态优先级聚合（`error > blocked > working > done`）。
- **完成标准**：`npm --prefix web test`（含 `sidebar-layout.test.mjs`）全绿（仅使用 Node 原生类型擦除兼容的 TS 语法）。

---

### 单元 2：桌面双栏壳层、分隔条与终端 Fit 统一暂停

- **目标**：统一 `64rem` 桌面断点与 `--limpet-sidebar-width` 单一真相源，实现 `committed` / `dragPreview` 分离的分隔条控制，并在 `TerminalView.vue` 将 PTY resize 暂停收口到所有实际执行 fit 的路径。
- **涉及模块**：`web/src/App.vue`、`web/src/style.css`、`web/src/components/TerminalView.vue`。
- **核心边界与要求**：
  - **统一断点与 CSS 变量**：`App.vue` 监听 `matchMedia('(min-width: 64rem)')` 与 `storage`（过滤 `limpet.sidebar-layout` 与 `null`），驱动 `--limpet-sidebar-width`（展开态为 `<effectiveWidth>px`，图标轨态为 `calc(56px + var(--limpet-safe-left))`）与 `isRail = desktop && effective.collapsed`；`style.css` 在 `:root` 定义 `--limpet-safe-left: env(safe-area-inset-left, 0px)`，将根网格与 `.terminal-switcher` 统一迁移到 `@media (min-width: 64rem)` 并共用 `var(--limpet-sidebar-width, 18rem)` 与 `var(--limpet-safe-left)`，零硬编码 `18rem`；
  - **分隔条与 `cancelDrag()` 收口**：在根相对定位层渲染 `6px` 覆盖热区（`hidden lg:block`），绑定唯一 `pointerId`、`>= 3px` 起拖阈值、`setPointerCapture`；活动拖拽时置 `[data-sidebar-resizing="true"]` 覆盖后代（含 `.xterm`）的 `cursor: col-resize` 与 `user-select: none`，并在 `window` 捕获阶段独占 `Escape` 取消拖拽；退出 `>= 64rem`、收到外部 `storage` 更新、`pointercancel`、意外 `lostpointercapture`（不与正常 `pointerup` 重复）或卸载时一律 `cancelDrag()`（清空待判定起手指针与预览、按需 `releasePointerCapture`、不回写存储）；实现未拖拽序列双击重置/展开及 `role="separator"` 键盘导航（含 `aria-controls`、`aria-valuetext`、`preventDefault()`）；
  - **终端 Fit 统一暂停与 `reportedSize` 去重**：`TerminalView.vue` 接收 `sidebarResizing?: boolean`，在每个 `Connection` 上仅维护 `pendingFit: boolean` 与 `reportedSize: Dimensions | null`（初始为 `false` / `null`）；`reportResize()` 按 `current.reportedSize` 去重后再发送并记录；将既有 `pinching` 暂停点统一扩展为 `fitPaused() = Boolean(pinching) || props.sidebarResizing`，覆盖 `scheduleFit()`、rAF/timer 回调、FIFO `terminal.write('', callback)` 以及 `openTerminal()` 首次尺寸（`fitPaused()` 为真且有合法 `remoteSize` 时用 `remoteSize` 初始化本地 xterm，无 `remoteSize` 则注册 `onResize` 前本地初 fit，保持 `reportedSize === null` 且置 `pendingFit = true`，保证回放不落入 `80×24` 且暂不发 PTY `resize`）；由 `watch(sidebarResizing)` 与既有 `endPinch()` 共同调用统一释放入口 `flushPendingFit()`（`endPinch(true)` 若检测到字号变化先为当前连接置 `pendingFit = true` 再调用，`settle = false` 保持不触发），仅经 `scheduleFit(current, immediate)` 走当前连接 FIFO 写入屏障执行 `fitLayout(current, terminal)` 后无条件调一次 `reportResize(current, terminal)`（借助 `reportedSize` 去重消除独立初报清除分支）；保持 `lockedWidth` 的 `resize(0,0)` 握手与本地横滚更新不变；`openTerminal()` 自动聚焦仅额外避让 `.sidebar-resizer`。
- **完成标准**：`npm --prefix web run build` 通过；拖拽期间零非零 `resize` 帧；释放后严格满足延后首报 `1` 帧、普通 fit 仅尺寸变化时 `1` 帧（同尺寸 `0` 帧）、锁宽 `0` 非零帧，各种中断路径均不卡死在暂停态。

---

### 单元 3：展开态窄宽自适应与图标轨视图（Icon Rail）

- **目标**：在保证 `S4`/`S10` 精确语义与 `220–288px` 水平预算的前提下，为 `SessionList.vue` 与 `AppIcon.vue` 落地收起入口、窄宽自适应、`56px` 图标轨三段布局与跨缝可移入的右侧详情浮卡。
- **涉及模块**：`web/src/components/SessionList.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css`（仅共享样式需要时）。
- **核心边界与要求**：
  - **图标补充**：在 `AppIcon.vue`（`viewBox="0 0 24 24"`，默认 `18×18`）新增 `panelClose` 与 `panelOpen` 路径；
  - **展开态预算与容器查询**：在 `<aside :id="sidebarId" aria-label="会话列表" class="session-list">` 启用 `container-type: inline-size; container-name: sidebar;` 与 `data-sidebar-mode="expanded" | "rail"`；桌面细指针顶栏按钮同步收紧 `min-inline-size: 28px; padding-inline: 0.25rem` 容纳收起按钮而不溢出 `288px`；`@container sidebar` 在 `<= 270px` / `<= 244px` 用视觉隐藏样式（保 `S4` `heading "Limpet"` 与 `S10` 精确按钮名 `"新建"`）折叠文字并收紧列表边距，确保 `220px` 零横向溢出；粗指针桌面保持 `44px` 热区、允许顶栏 `flex-wrap: wrap`，并在 `@container sidebar (max-width: 244px)` 下视觉隐藏行内 `SessionStatus` 文字（保留色点与完整状态无障碍文本），确保 `220px` 会话名可辨识；
  - **图标轨（`isRail === true`）**：滚动区设 `scrollbar-width: none` 防传统滚动条挤破 `56px`，所有角标落于 `40×40px` 盒内（左安全区由共用 `--limpet-sidebar-width` 统一承担）；顶区放展开与 `+` 新建按钮（切换展开/收起后 `nextTick` 转移焦点到对侧按钮）；中区保留 `authExpired` 可见可点的「刷新页面」图标按钮、错误告警入口、相邻可见组轻分隔线、折叠非空组文件夹按钮（含完整工作区名+数量 `aria-label`、数量角标与 `rowStatus()` 聚合状态点，点击原地展开并处理键盘焦点）及会话首标块（含完整会话名+状态 `aria-label`、复用深/浅双主题 `command-badge` 色系、`:disabled="closing.has(s.id)"`、独立选中环与 Spec 012 状态条/动效/内角标，点击直切终端）；底区放刷新与深浅色切换；
  - **右侧悬停详情浮卡**：使用 `popover="hint"` + `role="tooltip"`，支持鼠标悬停与 `:focus-visible` 触发，与 `cwdTip` 互斥，采用 `120ms` 跨缝延时关闭 + 移入浮卡或触发器仍聚焦时保留 + 显式 `Escape`/滚动/切态/拖拽/开弹窗立即关闭，显示前校验触发器可见尺寸，限制最大宽高并复用 `SessionStatus` `:compact="true"`。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过；`288px`/`220px`/`56px` 与双主题、窄屏均零溢出与遮挡。

---

### 单元 4：构建、Playwright 专项验收与 S1–S10 串行回归

- **目标**：以固定输出路径编译内嵌测试二进制，在 `LIMPET_HOME=~/.limpet-dev` 下串行完成 Playwright 专项验收与既有 `S1–S10` 回归。
- **验收要点**：
  - `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-015" ./server` 全部通过，确认 `server/`、`go.mod`、`go.sum` 零改动；
  - 专项 Playwright 使用 `$PWD/.runtime/limpet-server-015` 覆盖 Spec 015 §6.3 全部条款（含 `288px`/`220px`（含粗指针带进度会话行）/`56px` 滚动预算与 `S4`/`S10` 语义、自由调宽持久化、滞回吸附与展开宽保留、`Escape`/跨断点/跨标签取消预览、WebSocket 抓包验证拖拽中 `0` 非零 `resize` 与三档松手帧数、锁宽拖拽与拖拽中重连宽屏回放网格核验、图标轨首标/双通道状态/`closing` 禁用/跨缝浮卡/切会话/折叠组/新建弹窗、`.terminal-switcher` 偏移联动与 `--limpet-safe-left` 非零左安全区同步偏移、4 类 Top Layer 定位、`< 64rem` 回退与 `authExpired` 刷新按钮）；
  - 先经 API 关闭本轮测试会话并确认清理完成，再普通 `kill` 停止专项 server 释放 `server.lock` 与端口，然后传 `SERVER_BIN="$PWD/.runtime/limpet-server-015"` **原样运行** `tests/limet-reconnect-browser-test.mjs`（S1–S10）全绿；
  - 普通 `kill` 收尾并清理临时脚本与 `.runtime/limpet-server-015`（不动正式 `~/.limpet` 与历史 handoff 文件），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **单一断点与单一宽度真相源**：`64rem` 统一控制 JS、CSS 与 Tailwind 响应式；`--limpet-sidebar-width` 统一驱动网格轨道、分隔条与 `.terminal-switcher` 偏移。
2. **偏好与预览分离、拖拽零 PTY 风暴**：仅有效 `pointerup` 提交预览；所有中断路径经 `cancelDrag()` 清理且不回写；`fitPaused` 在实际执行点覆盖所有非锁宽 fit 路径，绝不发送中间尺寸或卡死在暂停态。
3. **既有契约与窄屏零回归**：`< 64rem` 完整回退单栏且不改桌面存储；`<aside aria-label="会话列表">`、`heading "Limpet"`、精确按钮名 `"新建"`、`closing` 禁用与 `authExpired`「刷新页面」在对应视图下全部保持不变。

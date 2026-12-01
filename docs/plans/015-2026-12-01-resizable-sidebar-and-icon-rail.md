# Plan 015：PC Web 侧边栏自由调宽与收起图标轨（Icon Rail）

- 对应 Spec：[Spec 015](../specs/015-2026-12-01-resizable-sidebar-and-icon-rail.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：单元 1 先建立纯 TypeScript 布局/吸附/首标逻辑模块与单元测试；单元 2 在 `App.vue`、`style.css` 与 `TerminalView.vue` 打通桌面布局宽度状态、分隔条交互、`--limpet-sidebar-width` 单一真相源与 PTY resize 暂缓契约；单元 3 在 `SessionList.vue` 与 `AppIcon.vue` 完成展开态窄宽自适应、图标轨三段布局与右侧悬停详情浮卡；单元 4 完成构建、Playwright 专项验收与既有 S1–S10 全量回归。

---

### 单元 1：侧栏布局状态与首标纯逻辑模块

- **目标**：抽离不依赖 DOM/Vue 的纯 TypeScript 模块并覆盖全边界单元测试，确保宽度边界、滞回吸附、存储容错与会话首标规则可独立验证。
- **涉及模块**：新建 `web/src/sidebar-layout.ts`、`web/tests/sidebar-layout.test.mjs`。
- **核心边界与要求**：
  - 导出 Spec 015 §1.1 全部宽度/阈值常量，实现视口感知的展开上限计算 `maxExpandedWidth(viewportWidth)` 与有效宽度解析（区分渲染夹逼值与持久化 `storedWidth`）；
  - 实现拖拽滞回状态迁移纯函数：展开态在 `[120, 200)` 保持 `200` 阻力、`< 120` 吸附收起为 `56`；收起态 `< 144` 保持 `56`、`>= 144` 展开至 `>= 200`；松手提交时若为收起态保留拖前 `storedWidth`；
  - 实现 `limpet.sidebar-layout` 存储解析/序列化容错（坏 JSON、缺字段、NaN/Infinity、非布尔值回退默认 `{ width: 288, collapsed: false }`）；
  - 实现会话紧凑首标生成（CJK 单字、带数字后缀 `C2`/`Z1`、多词首字母 `LD`/`CF`、单词 `Li`/`Ba`、单字/标点/空串兜底）与折叠工作区聚合关注状态优先级（`error > blocked > working > done`）。
- **完成标准**：`node --test web/tests/sidebar-layout.test.mjs` 全部通过（Node 原生类型擦除直接导入 `.ts`，不使用非擦除语法）。

---

### 单元 2：桌面双栏调宽壳层、分隔条与终端 Resize 暂缓

- **目标**：在应用根壳层接入响应式侧栏宽度控制、无障碍拖拽分隔条与跨标签同步，统一 `--limpet-sidebar-width` 消费端，并在 `TerminalView.vue` 实现拖拽期 PTY `resize` 暂缓与松手单次同步。
- **涉及模块**：`web/src/App.vue`、`web/src/style.css`、`web/src/components/TerminalView.vue`。
- **核心边界与要求**：
  - **桌面断点与 CSS 变量**：`App.vue` 监听 `matchMedia('(min-width: 1024px)')` 与 `window` `resize`、`storage` 事件，在桌面双栏下驱动根容器 `--limpet-sidebar-width`（`56px` 或夹逼后的展开宽）与 `isRail = desktop && collapsed`；`style.css` 在 `@media (min-width: 1024px)` 下让根网格与 `.terminal-switcher` 共同消费 `var(--limpet-sidebar-width, 18rem)`，彻底移除硬编码 `18rem`；
  - **分隔条交互**：在根布局相对定位层渲染 `6px` 覆盖热区（`hidden lg:block`，不占用网格轨道），实现 `>= 3px` 起拖阈值、Pointer Capture、拖拽期全局 `col-resize` + `user-select: none`、捕获期 `Escape` 取消还原、`pointercancel`/`lostpointercapture`/卸载全链路清理、双击重置/展开，以及 `role="separator"` 键盘导航（`ArrowLeft/Right`、`Shift+Arrow`、`Enter`/`Space`、`Home`/`End`）；
  - **终端 PTY Resize 暂缓**：`TerminalView.vue` 接收 `sidebarResizing?: boolean` prop；`sidebarResizing === true` 时在 `scheduleFit()` 中挂起 `fit` 不发 WebSocket `resize`（不干扰 `lockedWidth` 本地滚动条同步）；监听 `sidebarResizing` 由 `true -> false` 时若有挂起且连接有效，立即执行一次 `scheduleFit(connection, true)`；连接销毁/重连换代清理挂起状态。
- **完成标准**：`npm --prefix web run build` 通过；拖动分隔条时布局实时跟手且终端仅在松手时重排一次，点击一键切换/双击/键盘操作立即重排。

---

### 单元 3：展开态窄宽自适应与图标轨视图（Icon Rail）

- **目标**：在不破坏现有展开态与移动端体验的前提下，为 `SessionList.vue` 补齐收起入口、`200–288px` 容器查询自适应、`56px` 图标轨三段渲染与右侧悬停详情浮卡。
- **涉及模块**：`web/src/components/SessionList.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css`（仅在需要共享样式变量时）。
- **核心边界与要求**：
  - **图标补充**：在 `AppIcon.vue` 新增与既有 `24×24` `stroke-width="1.6"` 风格一致的 `panelClose` 与 `panelOpen` 路径；
  - **展开态顶栏与窄宽自适应**：在 `<aside class="session-list">` 启用 `container-type: inline-size; container-name: sidebar;`，保留 `aria-label="会话列表"` 并标注 `data-sidebar-mode="expanded" | "rail"`；桌面端顶栏加入「收起侧边栏」按钮并控制按钮宽度预算，使 `288px` 下单行不挤出；利用 `@container sidebar` 在 `<= 274px` 隐藏「新建」文字（保 `aria-label`/`title`）、在 `<= 244px` 隐藏 `Limpet` 品牌文字并收紧列表边距，确保 `200px` 无横向溢出；
  - **图标轨三段结构（`isRail === true`）**：
    - 顶区：展开侧栏按钮 + `+` 新建会话按钮（直接调用 `openCreate()`）；
    - 中区：`authExpired` 态保留可见可点的「刷新页面」图标按钮；错误态提供紧凑告警入口（点击展开查看）；按既有 `workspaces` 顺序渲染，跳过空且未折叠组，组间以轻细横线分隔；已折叠非空组显示带数量角标与聚合状态点的文件夹图标（点击原地展开该组）；未折叠会话渲染 `40×40px` 首标色块（复用深/浅两套 `command-badge` 色系 + 选中态 + Spec 012 左竖条/动效/右上角状态角标），点击直接切会话不展开侧栏；
    - 底区：固定刷新列表与深浅色切换按钮（`authExpired` 时隐藏）；
  - **右侧悬停详情浮卡**：使用 `popover="hint"` + `role="tooltip"`，鼠标悬停或键盘聚焦图标块时在右侧显示会话/工作区完整信息（支持移入不消失、`Escape`/滚动/切态/开始拖拽立即关闭，与展开态 `cwdTip` 互斥）。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过；深/浅双主题、展开/极窄/图标轨及移动端视图均无溢出与遮挡。

---

### 单元 4：全量构建、Playwright 端到端验收与回归

- **目标**：验证纯逻辑单测、前端构建、内嵌 Go 编译，以及在 `LIMPET_HOME=~/.limpet-dev` 真实 PTY 环境下的 Playwright 专项验收与既有 S1–S10 回归。
- **验收要点**：
  - `npm --prefix web test`、`npm --prefix web run build`、`go build -tags limpet_embed ./server` 全绿，确认 `server/`、`go.mod`、`go.sum` 零改动；
  - 专项 Playwright 覆盖 Spec 015 §6.3 全部条款（默认 `288px` / `200px` 窄展开无溢出、自由调宽持久化、拖拽滞回吸附与展开宽记忆、`Escape` 取消、键盘操作、WebSocket 抓包验证拖拽中 `0` 次 `resize` 与松手 `<= 1` 次 `resize`、图标轨首标/状态角标/右侧浮卡/切会话/展开折叠组/新建弹窗、`.terminal-switcher` 偏移联动、`container-type` 下 Top Layer 定位、缩窄至 `375×812` 回退与恢复、图标轨 `authExpired`「刷新页面」按钮）；
  - 原样运行 `tests/limet-reconnect-browser-test.mjs`（S1–S10）全绿；
  - 用普通 `kill` 停掉测试 server 并清理临时脚本与 `.runtime/` 测试产物（不动正式 `~/.limpet` 与历史 handoff 文件），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **单一宽度与模式真相源**：桌面侧栏宽度与收起状态仅由 `App.vue` 持有并经 `--limpet-sidebar-width` 与 `isRail` 向下分发，网格轨道、分隔条位置与 `.terminal-switcher` 偏移共用同一变量，零硬编码 `18rem` 残留。
2. **拖拽零 PTY 风暴且绝不卡死**：拖拽期间 `TerminalView` 严格暂缓 `fit` 与 WebSocket `resize`，任何正常或异常退出拖拽（`pointerup` / `pointercancel` / `lostpointercapture` / `Escape` / 卸载）都必须归零 `sidebarResizing` 并恢复正常重排。
3. **窄屏与既有契约零回归**：`< 1024px` 始终回退为完整单栏交互且不改写桌面 `localStorage`；`<aside aria-label="会话列表">` 与 `authExpired` 下的「刷新页面」按钮在展开态与图标轨态均保持可用可定位。

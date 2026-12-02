# Plan 019：全局 UI 设计系统重建、视觉质感精修与锁宽双滚动条根治

- 对应 Spec：[Spec 019](../specs/019-2026-12-02-global-ui-design-system-and-scrollbar-fix.md)
- 日期：2026-12-02
- 范围：纯前端（`web/`，通过 `pnpm` 引入 `@lucide/vue` 并更新 `web/pnpm-lock.yaml`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不动正式 `~/.limpet` 与既有 `~/.limpet-dev`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：先安装官方 `@lucide/vue` 图标包并建立全局基础令牌、控件层与统一浮层高程/入场动效（单元 1），再分别重构侧边栏/图标轨/弹窗（单元 2）与终端顶栏/工具面板/锁宽单滚动条/空态（单元 3），最后统一内嵌构建与隔离环境下的量化专项验收加 `S1–S10` 全量回归（单元 4）。

---

### 单元 1：引入 `@lucide/vue` 与建立全局 Design Token / 控件体系

- **目标**：通过 `pnpm --dir web add @lucide/vue` 安装官方 Lucide Vue v1 包（更新 `web/pnpm-lock.yaml`，绝不生成 `package-lock.json`），重构 `AppIcon.vue` 替代全部手绘 SVG；在 `web/src/style.css` 落地新字体栈、深/浅双主题全达标 4 档前景色明度（含浅色 `--limpet-done: #046c4e`）、4 档字阶基础、3 层控件形态（`@layer components`）、统一浮层高程/同心圆角、纯入场 `@starting-style` 微动效、细滚动条与 `.sidebar-resizer` 防误闪过渡。
- **涉及模块**：`web/package.json`、`web/pnpm-lock.yaml`、`web/src/components/AppIcon.vue`、`web/src/style.css`。
- **关键边界与防错点**：
  - 安装 `@lucide/vue` 后核对 `node_modules/@lucide/vue` 实际导出名，按需静态命名导入确保 tree-shaking，确认 `class` 与 `aria-hidden` 透传到 SVG 根节点；`<AppIcon>` 默认 `size="16" stroke-width="1.75" aria-hidden="true"`；
  - 所有基础控件类（`.icon-btn-inline`、`.icon-btn`、`.segmented`、`.control`）必须留在 `@layer components` 中，**严禁在无层 CSS 中设置 `display`**；同时移除旧无层覆盖（`.terminal-header-ghost`、`.terminal-lock[aria-pressed]` 等随调用点同步迁移清理）；
  - 浮层高程与同心圆角统一收口到 `web/src/style.css` 单一权威来源（避免组件 scoped 同属性覆盖）；
  - `@starting-style` 仅做平滑入场（`120ms` 淡入 + `prefers-reduced-motion: no-preference` 下的 `scale(0.97) → 1`，`reduce` 下 `60ms` 纯淡入），不写 `allow-discrete` 退场延留，保持关闭干脆且避免 Vue `v-if` 卸载闪烁；
  - 移除 `:root` 上的 `font-size-adjust: from-font` 并保持 `@media (pointer: coarse)` 下输入框 `16px` 防 iOS 缩放；粗指针 `.icon-btn` 设为 `38×38px` 兼顾触控与 `44px` 顶栏齐平。
- **完成标准**：`npm --prefix web run build` 编译与类型检查通过。

---

### 单元 2：侧边栏、56px 图标轨与弹窗体系全面重建

- **目标**：按 Spec 019 §3 重建 `SessionList.vue` 与 `SessionStatus.vue`，彻底解决悬停遮挡状态、大灰块贴边、工作区菜单语义错位、主次色阶倒置、框套框噪点与图标轨割裂。
- **涉及模块**：`web/src/components/SessionList.vue`、`web/src/components/SessionStatus.vue`。
- **关键边界与防错点**：
  - **清理旧冲突样式**：移除 `.sidebar-ghost` 与 scoped 中重复的 `.action-popover`/`.session-dialog` 底色边框圆角声明；拆分 `.rail-tool`（`36×36px` `.icon-btn`）与 `.rail-session`/`.rail-folder`（`40×40px`），避免旧 `40px` 最小尺寸压过图标轨工具按钮；
  - **顶栏、新建条与底栏**：展开态顶栏固定 `44px` + `border-b` + `py-0.5`（对齐终端顶栏 `2px` 纵向内边距，粗指针 `38px` 收起按钮下亦维持 `44px`）；主新建区域改为单按钮「`+ 新建会话`」（精确名称兼容 `S10`，删 `▾` 与 `presetMenu`）；底栏与排序恢复条轻量化并统一 `12px` 左/右对齐基线；
  - **工作区行与复制/新建入口**：普通工作区改用留白分组、仅临时工作区上方留淡分隔线；移除 `.workspace-toggle` 上的 `.control`；细指针 hover 浮现无底色 `22×22px` `+` 与 `❐`（`copyText()` 兜底容器在非弹层上下文退回 `document.body` 防空引用崩溃，并保留请求身份与卸载清理；「自定义新建…」在关菜单前捕获 `groupKey` 并扩展 `openCreate(preset, cwd?)` 复用历史工作区加载）；粗指针保留单 `+` 并在其菜单顶提供路径与复制；`startDrag` 一次迁移排除 `.row-action-trigger`（覆盖 `+`、`❐`、`···`）；
  - **会话行与桌面右键**：第一行右端单槽位实现细指针 hover/聚焦/本行菜单展开时 `<SessionStatus>` 隐退与无底色 `22×22px` `···` 原地替换（无状态长名在会话名内容盒内侧留足 `28px` 净空防重叠，保留按钮 Tab 可达）；移动常规宽（`360px`/`375px`）保持状态与 `···` 并排，显式保留 `>= 64rem` 粗指针 `<= 244px` 紧凑降级；桌面右键行传入真实 `.session-menu-trigger` 按钮与指针坐标，右键始终打开或重定位不切关，已打开时不重复调用 `showPopover()` 避免 `InvalidStateError`；`closeActionMenu()` 同步判定焦点归还意向后在 `nextTick`（且无新菜单或弹窗接管时）执行 `restoreActionFocus()`，避免目标行被移除时失焦；定位夹逼改用 `el.offsetWidth` / `el.offsetHeight`；
  - **色阶与无边框徽章**：拉清激活行（Ink 1 + 高亮底 + 短竖条，且激活行第二行时间升为 Ink 3 保 `--limpet-control` 上 `>= 4.5:1` 对比度）> 需关注态 > `done`（去重绿底与通高左条）> 静默态（Ink 2）；命令徽章去掉硬边框，靠浅淡底染与达标前景色（不用 `opacity` 压对比度）降噪；保留三通道正交绘制；新建弹窗预设改用 `.segmented`（限定单个 `<label>` 的 `:has(> input:checked)` 并保留 `:has(> input:focus-visible)`）、历史路径改紧凑 chip、桌面输入框 `13px`。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 3：终端顶栏、工具面板、快速切换、桌面空态与锁宽单滚动条根治

- **目标**：按 Spec 019 §4–§5 根治锁宽双滚动条（保留键盘横滚可达性），并重建终端顶栏右上角、`.terminal-tools` 工具面板、`.terminal-switcher` 快速切换与桌面未选会话空态。
- **涉及模块**：`web/src/components/TerminalView.vue`、`web/src/App.vue`、`web/src/style.css`。
- **关键边界与防错点**：
  - **锁宽双滚动条根治与键盘横滚迁移**：删除 `TerminalView.vue` 中 `.terminal-pan`、`rail`、`horizontalRange`、`syncRail`、`panTerminal` 与 `style.css` 中 `.terminal-pan`、`scrollbar-color: auto`、`::-webkit-scrollbar:horizontal`、`scrollbar-gutter: stable`（保留 `syncLockedLayout()` 中的宿主宽度测量与 `followOuter()`）；锁宽时为 `.terminal-frame` 赋予 `tabindex="0"`、`role="region"`、`aria-label="横向滚动终端"` 及 `:focus-visible` 焦点环，并在 `reconcileActive()` 自动聚焦守卫中保留已落在 `terminalFrame.value` 上的焦点；
  - **终端顶栏与画布**：桌面 `44px` 顶栏与侧栏横线贯通；**保持 `header [data-status]` 为同一 DOM 节点不替换（兼容 `S5` `MutationObserver`）**，`connected` 态以 `6px` 绿点 + `12px` Ink 3 文案呈现并加竖分隔线；右上角 3 按钮改 `.icon-btn`（桌面 `28×28px` / 粗指针 `38×38px`，`16px` 图标，锁定态淡翠绿微衬），顶栏内错误/失效态保留的 `.control` 在粗指针下约束 `min-block-size: 38px` 守住 `44px` 高度；桌面细指针画布内边距微增至 `8px 12px`（窄屏/移动端维持 `4px 6px`）；
  - **终端工具面板**：宽 `296px`，套用统一浮层高程与 `12px` 设置行（字号 `.segmented` 步进器 + 按显式 `localStorage` 覆盖状态判断可用性的纯文本「重置」、主题三段 `.segmented`、桌面 `28px` 紧凑回滚输入框与「应用」按钮且触屏保 `16px`、底部独立幽灵行「重载页面」）；
  - **快速切换与桌面空态**：`quick-switch` 套用统一浮层高程并将列表项改为幽灵行；`App.vue` 空态更新为克制视觉锚点与统一轻按钮。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 4：内嵌构建、隔离环境量化 Playwright 专项验收与 `S1–S10` 全量回归

- **目标**：验证全量构建、双滚动条根治与键盘横滚、侧栏/面板/字阶/色阶/移动端量化断言及 `S1–S10` 全量回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  - 核对 `server/`、`go.mod`、`go.sum`、`~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json` 零改动，确认无 `web/package-lock.json`；
  - 执行 `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-019" ./server`；
  - 在独立绝对路径临时 `LIMPET_HOME`（如 `$PWD/.runtime/limpet-test-019`）与空闲端口下运行专项 Playwright：
    1. **双滚动条与锁宽组合实证**（传统滚动条桌面环境 `ignoreDefaultArgs: ['--hide-scrollbars']`）：断言 `.terminal-pan` 为 0、全页面含水平溢出且可横滚的可见元素仅 `.terminal-frame` 1 个且 `document.scrollingElement` 无水平溢出、原生横滚条拖动与开启鼠标跟踪 TUI 下拖动生效、Tab 聚焦 `.terminal-frame` 方向键平移 `scrollLeft` 且无 PTY 按键帧，并复核锁宽恢复、横滚后触摸选区与保活切回；
    2. **桌面细指针 `288px` / `220px` 深浅双主题**：断言会话行 hover 零遮挡（带状态行与超长无状态名行均与 `···` 零水平重叠、`22×22px` 透明无灰块距右 `>= 4px`）、右键开菜单与重复右键重定位/跨行切换无报错且边界不溢出、键盘开菜单后移除目标行焦点稳定落回可用入口、工作区双纯图标 `+`/`❐` 复制（含降级路径）与「自定义新建…」预填、弹出菜单与工具面板 `12px` 字阶及桌面回滚输入框 `<= 32px`、字号「调回默认后仍可重置清除存储」、4 档 Ink/激活行时间/浅色 `done`/无边框徽章合成对比度达标（`>= 4.5:1`）、44px 顶栏横线对齐与 56px 图标轨幽灵按钮；
    3. **粗指针场景（`>= 64rem` 桌面粗指针 `220px` + 移动 `375×812` & `360×800`，`hasTouch: true`）**：`>= 64rem` 粗指针 `220px` 单独断言行内 `>= 36px` 按钮、工作区单 `+`、状态紧凑降级下会话名可读、顶栏不撑破 `44px`（含错误态）与零横向溢出；移动 `375×812` & `360×800` 断言工作区单 `+` 与菜单顶路径复制、会话行 `<SessionStatus>`（含 `working 100%`）与 `···` 并排不重叠、输入框 `16px` 且全栏零横向溢出；
  - 清理专项会话并普通 `kill` 停服后，在独立绝对路径临时 `LIMPET_HOME` 与空闲 `PORT` / `PORT+2` 传入 `SERVER_BIN="$PWD/.runtime/limpet-server-019"` 跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
  - 普通 `kill` 停服，清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-019`，按 `AGENTS.md` 自动 commit（不 push、不部署）。

## 跨单元关键不变量

1. **控件分层与级联正交**：`.icon-btn-inline` / `.icon-btn` / `.segmented` / `.control` 严禁混用，全部定义在 `@layer components` 内并清除旧无层/scoped 冲突规则；行内微按钮在桌面细指针下永不渲染实心灰块。
2. **零遮挡、单滚动条与键盘可达铁律**：会话行第一行右端槽位细指针下严格互斥（无状态长名留足 `28px` 净空）；终端锁宽仅保留 `.terminal-frame` 自身唯一原生横向滚动条且承接键盘横滚焦点。
3. **全局最简动效与既有契约零回归**：顶层弹层采用纯 CSS `@starting-style` 入场 + 瞬时关闭（零退场状态机与空壳闪烁）；`S1–S10`（含 `S5` `header [data-status]` 同节点观察）与 Spec 010/012/015/016/018 核心契约完整保持，零后端改动。

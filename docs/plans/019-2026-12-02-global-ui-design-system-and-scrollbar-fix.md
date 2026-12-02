# Plan 019：全局 UI 设计系统重建、视觉质感精修与锁宽双滚动条根治

- 对应 Spec：[Spec 019](../specs/019-2026-12-02-global-ui-design-system-and-scrollbar-fix.md)
- 日期：2026-12-02
- 范围：纯前端（`web/`，新增 `lucide-vue-next` 依赖）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不动正式 `~/.limpet` 与既有 `~/.limpet-dev`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：先建立全局基础令牌与 Lucide 图标层（单元 1），再分别重构侧边栏/图标轨/弹窗（单元 2）与终端顶栏/工具面板/锁宽单滚动条/空态（单元 3），最后统一内嵌构建与禁用 `--hide-scrollbars` 的量化专项验收加 `S1–S10` 全量回归（单元 4）。

---

### 单元 1：引入 `lucide-vue-next` 与建立全局 Design Token / 控件体系

- **目标**：在 `web/package.json` 引入 `lucide-vue-next`，重构 `AppIcon.vue` 替代全部手绘 SVG；在 `web/src/style.css` 落地新字体栈、4 档前景色明度（深/浅双主题）、4 档字阶基础、3 层控件形态（`@layer components`）、浮层高程/同心圆角、原生 `@starting-style` 顶层微动效、细滚动条与 `.sidebar-resizer` 防误闪过渡。
- **涉及模块**：`web/package.json`、`web/package-lock.json`、`web/src/components/AppIcon.vue`、`web/src/style.css`。
- **关键边界与防错点**：
  - 安装 `lucide-vue-next` 后核对 `node_modules/lucide-vue-next` 实际导出名，按需静态命名导入（确保 tree-shaking）；`<AppIcon>` 默认 `size="16" stroke-width="1.75" aria-hidden="true"` 并兼容外部 `size-*` class 覆盖；
  - 所有基础控件类（`.icon-btn-inline`、`.icon-btn`、`.segmented`、`.control`）必须留在 `@layer components` 中，**严禁在无层 CSS 中设置 `display`**（防止压掉 Tailwind v4 的 `hidden`、`lg:hidden`、`lg:inline-flex`）；
  - `@starting-style` 与 `transition-behavior: allow-discrete` 写在非 scoped 的 `web/src/style.css` 顶层，且 `allow-discrete` 独立声明、`transform` 仅置于 `@media (prefers-reduced-motion: no-preference)` 内；
  - 移除 `:root` 上的 `font-size-adjust: from-font` 并保持 `@media (pointer: coarse)` 下输入框 `16px` 防 iOS 缩放。
- **完成标准**：`npm --prefix web run build` 编译与类型检查通过。

---

### 单元 2：侧边栏、56px 图标轨与弹窗体系全面重建

- **目标**：按 Spec 019 §3 重建 `SessionList.vue` 与 `SessionStatus.vue`，彻底解决悬停遮挡状态、大灰块贴边、工作区菜单语义错位、主次色阶倒置、框套框噪点与图标轨割裂。
- **涉及模块**：`web/src/components/SessionList.vue`、`web/src/components/SessionStatus.vue`。
- **关键边界与防错点**：
  - **顶栏、新建条与底栏**：展开态顶栏固定 `44px` + `border-b`；主新建区域改为单按钮「`+ 新建会话`」（精确名称兼容 `S10`，删 `▾` 与 `presetMenu`）；底栏与排序恢复条轻量化并统一 `12px` 左/右对齐基线；
  - **工作区行**：普通工作区改用留白分组、仅临时工作区上方留淡分隔线；去掉 `.workspace-toggle` 的 `.control`；细指针 hover 浮现无底色 `22×22px` `+` 与 `❐`（点 `❐` 直接复制并 `✓` 反馈 1.2s，点 `+` 开带「在此工作区新建」标题 + 3 预设直建 + 「自定义新建…」预填弹窗的共享菜单）；粗指针保留单 `+` 并在其菜单顶提供路径与复制；`startDrag` 排除所有 `.row-action-trigger`；
  - **会话行**：第一行右端单槽位实现细指针 hover/聚焦/菜单展开时 `<SessionStatus>` 淡出与无底色 `22×22px` `···` 原地无缝替换（无状态超长名行 hover 时右端让位 `26px` 零重叠），保留粗指针并排常规流；增加桌面右键行唤起同一 `.action-popover`；拉清激活行（Ink 1 + 高亮底 + 短竖条）> 需关注态 > `done`（去重绿底与通高左条）> 静默态（Ink 2）层级；无边框命令徽章静默降噪；保留三通道正交绘制；
  - **共享浮层与弹窗**：`toggleActionMenu` 改用 `el.offsetWidth` / `el.offsetHeight` 做视口夹逼避免被 `@starting-style` 初始缩放影响；菜单项统一 `12px` / `28px` 行高 / `14px` 图标与同心圆角；56px 图标轨顶/底按钮改为透明幽灵 `.icon-btn`；新建弹窗预设改用 `.segmented`、历史路径改紧凑 chip、桌面输入框 `13px`。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 3：终端顶栏、工具面板、快速切换、桌面空态与锁宽双滚动条根治

- **目标**：按 Spec 019 §4–§5 根治锁宽双滚动条并重建终端顶栏右上角、`.terminal-tools` 工具面板、`.terminal-switcher` 快速切换与桌面未选会话空态。
- **涉及模块**：`web/src/components/TerminalView.vue`、`web/src/App.vue`、`web/src/style.css`。
- **关键边界与防错点**：
  - **锁宽双滚动条根治**：彻底删除 `TerminalView.vue` 中 `.terminal-pan`、`rail`、`horizontalRange`、`syncRail`、`panTerminal` 与 `style.css` 中 `.terminal-pan`、`scrollbar-color: auto`、`::-webkit-scrollbar:horizontal` 及 `.terminal-locked .terminal-frame` 的 `scrollbar-gutter: stable`；仅保留 `.terminal-locked .terminal-frame` 单条原生 `thin` 滚动条（保持位于 `.xterm` 事件树外层、不破坏 Spec 018 锁宽恢复与 TUI 滚轮/拖动）；
  - **终端顶栏与画布**：桌面 `44px` 顶栏与侧栏横线贯通；`connected` 收敛为 `6px` 绿点 + `12px` Ink 3 文案 + 竖分隔线；右上角 3 按钮改 `28×28px` `.icon-btn`（`16px` 图标，锁定态淡翠绿微衬）；桌面细指针画布内边距微增至 `8px 12px`（移动端维持 `4px 6px`）；
  - **终端工具面板**：宽 `296px`，套用统一浮层高程与 `12px` 设置行（字号 `.segmented` 步进器 + 轻文本「重置」、主题三段 `.segmented`、桌面 `28px` 紧凑回滚输入框与「应用」按钮且触屏保 `16px`、底部独立幽灵行「重载页面」）；
  - **快速切换与桌面空态**：`quick-switch` 补齐高程阴影并将列表项改为幽灵行；`App.vue` 空态更新为克制视觉锚点与统一轻按钮。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 4：内嵌构建、量化 Playwright 专项验收与 `S1–S10` 全量回归

- **目标**：验证全量构建、双滚动条根治（禁用 `--hide-scrollbars`）、侧栏/面板/字阶/色阶/移动端量化断言及 `S1–S10` 回归。
- **涉及模块**：无产品代码变更（仅在独立临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  - 核对 `server/`、`go.mod`、`go.sum`、`~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json` 零改动；
  - 执行 `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-019" ./server`；
  - 使用独立临时 `LIMPET_HOME`（如 `.runtime/limpet-test-019`）运行专项 Playwright：
    1. **双滚动条实证**（`ignoreDefaultArgs: ['--hide-scrollbars']`）：断言 `.terminal-pan` 为 0、锁宽溢出时 `.terminal-frame` 仅单条横向滚动条且可滚动；
    2. **桌面 `288px` / `220px` 深浅双主题**：断言会话行 hover 零遮挡（状态淡出、`···` 透明 `22×22px` 距右 `>= 4px`、与会话名零重叠，超长无状态名亦零重叠）、右键行开菜单且边界夹逼不溢出、工作区双纯图标 `+`/`❐` 复制反馈与「自定义新建…」预填、弹出菜单与工具面板 `12px` 字阶与桌面回滚输入框 `<= 32px`、激活/未选中前景色分档、44px 顶栏横线对齐、56px 图标轨幽灵按钮与零横向溢出；
    3. **移动 `375×812`（`hasTouch: true`）**：断言工作区单 `+` 与菜单顶路径复制、会话行状态与 `···` 不重叠、输入框 `16px`、全栏零横向溢出；
  - 在独立临时 `LIMPET_HOME` 传入 `SERVER_BIN="$PWD/.runtime/limpet-server-019"` 跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
  - 普通 `kill` 停服，清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-019`，按 `AGENTS.md` 自动 commit（不 push、不部署）。

## 跨单元关键不变量

1. **控件分层与级联正交**：`.icon-btn-inline` / `.icon-btn` / `.segmented` / `.control` 严禁混用，全部定义在 `@layer components` 内不破坏 Tailwind 断点显隐；行内微按钮在桌面细指针下永不渲染实心灰块。
2. **零遮挡与单滚动条铁律**：会话行第一行右端槽位在细指针下严格互斥展示状态与 `···`（无状态长名 hover 自动让位）；终端锁宽仅保留 `.terminal-frame` 自身唯一横向滚动条。
3. **既有交互与契约零回归**：Spec 010/012/015/016/018 及 `S1–S10` 全部行为与无障碍名称完整保持，零后端改动。

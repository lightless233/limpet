# Spec 019：全局 UI 设计系统重建、视觉质感精修与锁宽双滚动条根治

- 日期：2026-12-02
- 状态：草案（待审计复审）
- 关联与范围：
  - **纯前端**（`web/`：`package.json`、`package-lock.json`、`src/style.css`、`src/App.vue`、`src/components/AppIcon.vue`、`src/components/SessionList.vue`、`src/components/SessionStatus.vue`、`src/components/TerminalView.vue`）；**零后端改动**（`server/`、`go.mod`、`go.sum` 不变），不触碰正式 `~/.limpet`、共享开发 `~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json`；
  - 完整保留既有功能契约：[Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 工作区分组/排序/预设新建、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) Harness 状态感知与提示、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏自由调宽（`220–480px`）与 `56px` 图标轨、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 6 会话保活池、[Spec 018](018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md) 锁宽恢复与移动端双输入框 Bracketed Paste；
  - 完整兼容 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 契约（`heading "Limpet"`、`aside[aria-label="会话列表"]`、精确按钮名 `"新建会话"`、`.session-entry`、`.action-popover:popover-open`、`会话操作：<name>`、`"重命名"` / `"关闭会话"` 及 `authExpired` 下的 `"刷新页面"`）。
- 代码实况与问题基线：
  - **侧栏遮挡与笨重控件**：`SessionList.vue` 中工作区与会话行的 `···` 均套用全局重型 `.control`（`34×32px` 灰块）与默认 `18px` 手绘图标；会话行 `.session-menu-trigger` 使用垂直居中绝对定位 + 不透明底色，悬停直接遮挡截断右端 `<SessionStatus>`（如 `✓ 已完成` 被切为 `✓ 已`）；工作区行 `···` 贴死上/下/右边缘，且点开菜单在无分组标题下裸列 3 个新建预设，语义错位；
  - **主次倒置与全站平面化**：全站字号几乎平铺 `14px`（弹出菜单、工具面板、底栏与正文同大），前景色缺少明度层级（未选中会话与激活会话同亮、`done` 态叠加四重绿盖过激活行），命令徽章带亮边框且工作区间密布硬横线；全局 `font-size-adjust: from-font` 叠加中文字体优先导致拉丁字符发胖钝重；
  - **终端顶栏与工具面板**：右上角 3 按钮套用 `.control` 大方块；`.terminal-tools` 全是实心灰块按钮，无标签、无阴影，回滚行数在桌面端也被 `.terminal-scrollback` 强撑 `44px` 高且输入框 `16px`；
  - **锁宽双滚动条 Bug**：`TerminalView.vue` 在 `.terminal-locked .terminal-frame`（`overflow: auto`）下方又叠了一层 `.terminal-pan`（`overflow: auto hidden`），`style.css` 仅声明 `.terminal-frame::-webkit-scrollbar:horizontal { height: 0 }`（未定义基础 `::-webkit-scrollbar`），在真实浏览器（禁用 `--hide-scrollbars`）下 Chromium 与 Firefox 均忽略该规则，导致锁宽溢出时底部同时渲染两条 `15px` 横向滚动条。

---

## 目标

以「**精密、克制的开发者终端仪表**」为统一美学方向，建立完整的 Design Token 体系（4 档前景色明度、4 档字阶、3 层控件形态、`lucide-vue-next` 3 档图标尺度、半透明微边与同心圆角、原生顶层微动效），整体重建侧边栏、图标轨、终端顶栏、终端工具面板、弹窗/浮层与桌面空态，并彻底根治 PC Web 锁宽双滚动条。

> **设计锁定声明**：本文档第 一～五 节中已量化的色阶、字阶、尺寸、间距、控件形态、图标库与信息架构均已与用户对齐锁定。审计与实施聚焦于正确性、边界 Bug、可访问性、响应式防溢出与既有契约兼容性，**不得擅自改回 `.control` 大灰块、不得恢复工作区 `···` 或顶部 `▾` 拆分下拉、不得替换已确认的配色与字阶策略**（仅当发现真实对比度不达标或布局 Bug 时提出最小修正）。

---

## 一、全局 Design Token 与基础规范（`web/src/style.css`）

### 1.1 中英文混排字体栈（修正英文字形发胖）

- 移除 `:root` 上的 `font-size-adjust: from-font;`；
- 主 UI 字体栈将现代拉丁无衬线置于中文字体之前，保证英文项目名、会话名与中文状态混排修长利落：
  ```css
  font-family: system-ui, -apple-system, "Segoe UI", "Noto Sans SC Variable", "Noto Sans SC",
    "Noto Sans CJK SC", "PingFang SC", "HarmonyOS Sans SC", "MiSans", sans-serif;
  ```
- `--limpet-mono` 保持不变，用于终端画布、命令徽章、路径、会话 ID、预设参数与等宽数字。

### 1.2 4 档前景色明度阶梯与表面/微边令牌（深/浅双主题专门精校）

在 `:root`（深色）与 `:root[data-theme="light"]`（浅色暖纸感）中统一提供以下令牌，明确前景/背景层级：

| 语义用途 | CSS 变量 | 深色值 | 浅色值 | 使用归属 |
|---|---|---|---|---|
| 终端底层画布 | `--limpet-canvas` | `#121417` | `#f3f2ee` | 终端背景、内凹输入框/分段槽底 |
| 主面板表面 | `--limpet-surface` | `#181b20` | `#eae8e2` | 侧栏、终端顶栏、图标轨 |
| 浮层/弹窗抬升表面 | `--limpet-elevated` | `#1e2229` | `#f7f6f2` | 弹出菜单、工具面板、快速切换、`<dialog>` |
| 实体控件表面 | `--limpet-control` | `#252a33` | `#e0ddd5` | 激活会话行、分段选中项、表单按钮 |
| 按下态表面 | `--limpet-pressed` | `#2e3440` | `#d4d0c6` | 按下反馈 |
| 半透明微边（主边框） | `--limpet-line` | `rgb(255 255 255 / 7%)` | `rgb(0 0 0 / 8%)` | 面板边界、顶底分割线、浮层外框 |
| 浮层受光内顶边 | `--limpet-highlight` | `rgb(255 255 255 / 6%)` | `rgb(255 255 255 / 75%)` | 浮层与弹窗 `inset 0 1px 0` 微光泽 |
| 柔淡分割线 | `--limpet-divider` | `rgb(255 255 255 / 6%)` | `rgb(0 0 0 / 7%)` | 菜单内分隔线、临时工作区上方分隔线 |
| Hover 轻底 | `--limpet-hover` | `rgb(255 255 255 / 5.5%)` | `rgb(0 0 0 / 5%)` | 工具栏按钮与菜单项悬停 |
| Hover 极淡底 | `--limpet-hover-soft` | `rgb(255 255 255 / 3.5%)` | `rgb(0 0 0 / 3.5%)` | 工作区行、轻行悬停 |
| **Ink 1（主焦点）** | `--limpet-text` | `#e6eaf0` | `#1f242c` | 当前激活会话名、终端当前会话名、品牌 `Limpet`、弹窗标题、hover/激活态文字、输入正文 |
| **Ink 2（次主内容）** | `--limpet-text-secondary` | `#c4ccd8` | `#374151` | 未选中会话名、弹出菜单默认项、工具面板当前值、「新建会话」默认态 |
| **Ink 3（辅助标签）** | `--limpet-muted` | `#848e9f` | `#5c6573` | 工作区分组名（hover 提亮）、工具面板字段标签、底栏默认态、终端工作区前缀与「已连接」文字、未选中分段项、静态图标 |
| **Ink 4（微元信息）** | `--limpet-subtle` | `#636d7e` | `#7c8491` | 会话创建时间、预设参数（`--yolo`）、折叠计数、回滚提示说明、面包屑 `/`、禁用「重置」 |
| 浮层阴影 | `--limpet-shadow` | `0 10px 28px rgb(0 0 0 / 48%), 0 2px 6px rgb(0 0 0 / 28%)` | `0 10px 28px rgb(31 36 44 / 14%), 0 2px 6px rgb(31 36 44 / 8%)` | 全部浮层与 `<dialog>` |

- 保留 `--limpet-heading` 兼容别名指向 `var(--limpet-muted)`（如仍有零散引用不致失效），并保留既有语义色 `--limpet-accent`、`--limpet-working`、`--limpet-done`、`--limpet-warn`、`--limpet-danger`、`--limpet-on-accent`；
- 对比度守卫：所有可交互菜单项、标签与按钮在静默、hover、active 下满足可读对比度（浅色危险操作文字继续使用 `#991b1b` 保证 `>= 4.5:1`）。

### 1.3 全局 4 档字阶体系

| 档位 | 桌面字号 | 适用位置 |
|---|---|---|
| **L1 标题层** | `15px`（`font-semibold`） | 品牌 `Limpet`（`<h1>`）、模态弹窗标题（`<h2>`） |
| **L2 主内容层** | `13.5px`（`font-medium` / 激活与面包屑 `font-semibold`） | 侧栏会话名、桌面终端顶栏当前会话名 |
| **L3 操作 / 菜单 / 面板层** | `12px`（主按钮「新建会话」`12.5px`） | **会话 `···` 菜单项**、**工作区 `+` 菜单项**、**终端 `···` 工具面板全部标签/分段控件/桌面输入框/底部重载**、工作区分组名、底栏「刷新 / 浅色·深色」、终端状态与面包屑工作区前缀、会话状态标签 |
| **L4 微元信息层** | `11px` | 会话第二行命令徽章与创建时间、预设参数副注（`--yolo` 等）、折叠计数、回滚行数提示说明 |

- **移动端防缩放守卫**：`@media (pointer: coarse)` 下所有 `<input>` 与 `<textarea>`（含新建、重命名、目录跳转/筛选、回滚行数、终端输入）维持 `font-size: 16px`（`1rem`），防止 iOS Safari 聚焦输入框自动放大页面。

### 1.4 三层控件形态与 CSS `@layer components` 级联守卫

所有基础控件类**必须定义在 `@layer components` 内**，绝不在无层 CSS 中覆写 `display`（确保 Tailwind v4 `@layer utilities` 的 `hidden`、`lg:hidden`、`lg:inline-flex` 永远生效）；所有非禁用 `<button>` 统一 `cursor: pointer`，统一清晰柔和的 `:focus-visible` 焦点环（`2px solid var(--limpet-accent)`）。

1. **`.icon-btn-inline`（行内纯图标微按钮）**：
   - 用于侧栏工作区行（`+`、`❐`）与会话行（`···`），**禁止同时挂 `.control`**；
   - 桌面细指针：`inline-size: 22px; block-size: 22px; padding: 0; border-radius: 5px; background: transparent; color: var(--limpet-muted);`；
   - Hover：**无灰底方块**，仅图标提亮至 `var(--limpet-text)`（按下 `:active` 给极轻 `var(--limpet-hover)` 反馈，`:focus-visible` 显柔和焦点环）；
   - 粗指针（`@media (pointer: coarse)`）：扩至 `min-inline-size: 36px; min-block-size: 36px;`（在窄侧栏与移动端列表行内兼顾触控舒适与防挤压）。
2. **`.icon-btn`（工具栏幽灵图标按钮）**：
   - 用于展开态顶栏收起、展开态底栏、56px 图标轨顶/底工具按钮、终端右上角 3 按钮、弹窗关闭按钮，**禁止同时挂 `.control`**；
   - 桌面细指针：`min-inline-size: 28px; min-block-size: 28px; padding-inline: 6px; border-radius: 6px; background: transparent; color: var(--limpet-muted);`；
   - Hover：`background: var(--limpet-hover); color: var(--limpet-text);`；Active：`background: var(--limpet-pressed); color: var(--limpet-text);`；
   - 切换激活态（`[aria-pressed="true"]`，如锁定原宽）：`background: color-mix(in srgb, var(--limpet-accent) 13%, transparent); color: var(--limpet-accent);`；
   - 粗指针（`@media (pointer: coarse)`）：扩至 `min-inline-size: 40px; min-block-size: 40px;`（终端顶栏与独立工具栏仍满足触控舒适，且不超出 44px 顶栏高度）。
3. **`.segmented`（内凹分段控件）**：
   - 外槽：`display: inline-flex; align-items: center; gap: 2px; padding: 2px; border-radius: 7px; border: 1px solid var(--limpet-line); background: var(--limpet-canvas);`；
   - 子项：无背景、无边框、`height: 24px`（粗指针 `34px`）、`border-radius: 5px`（满足外圆角 7 = 内圆角 5 + 内边距 2）、默认 `color: var(--limpet-muted)`，hover 提亮至 `var(--limpet-text-secondary)`；
   - 激活项（`[aria-pressed="true"]` 或 `:has(input:checked)`）：`background: var(--limpet-control); color: var(--limpet-text); box-shadow: inset 0 1px 0 var(--limpet-highlight), 0 1px 2px rgb(0 0 0 / 16%);`（或文字带克制主题色点缀）。
4. **`.control`（实体表单/动作按钮）**：
   - 仅保留给模态弹窗主/次提交按钮、错误态「重试 / 重新连接 / 刷新页面」按钮与移动端终端按键栏。

### 1.5 同心圆角、浮层高程与原生 `@starting-style` 微动效

- **浮层高程（`.action-popover`、`.terminal-popover`、`.rail-tooltip`、`.session-dialog`）**：
  - 统一使用 `background: color-mix(in srgb, var(--limpet-elevated) 94%, transparent)`、`backdrop-filter: blur(12px)`、`border: 1px solid var(--limpet-line)`、`box-shadow: inset 0 1px 0 var(--limpet-highlight), var(--limpet-shadow)`；
  - 严格遵守同心圆角规律：弹出菜单外容器 `border-radius: 10px; padding: 4px;`，内部菜单行 `border-radius: 6px; min-block-size: 28px;`（触屏 `40px`）；`<dialog>` 外容器 `border-radius: 12px; padding: 16px;`。
- **原生顶层微动效（写在非 scoped 的 `web/src/style.css` 顶层）**：
  - 为 `dialog.session-dialog` 与非 tooltip 的 `[popover]`（`.action-popover`、`.terminal-popover`）添加纯 CSS 进出场过渡：
    - 闭态 `opacity: 0;`、`transition-property: opacity, transform, display, overlay; transition-duration: 120ms; transition-timing-function: cubic-bezier(0.16, 1, 0.3, 1);` 并单独声明 `transition-behavior: allow-discrete;`（**不写进 `transition` 简写**）；
    - 开态（`dialog[open], [popover]:popover-open`）`opacity: 1;` 并在其后/内部紧跟 `@starting-style { opacity: 0; }`；
    - `transform`（`scale(0.97)` → `scale(1)`）**仅写在 `@media (prefers-reduced-motion: no-preference)` 内**；`@media (prefers-reduced-motion: reduce)` 下缩短过渡至 `60ms` 纯淡入；
    - `<dialog>::backdrop` 同步平滑过渡背景色；不引入额外 JS `data-closing` 延迟状态机（Chrome/Edge 原生支持完整出入场，Firefox/Safari 优雅降级为平滑入场 + 瞬时关闭）。
  - **定位测量防缩放偏差**：`SessionList.vue` 中 `toggleActionMenu` 计算浮层宽高夹逼时，**必须使用 `el.offsetWidth` / `el.offsetHeight`**（而非受 `transform: scale(0.97)` 影响的 `el.getBoundingClientRect().width/height`）。
- **细滚动条**：侧栏列表 `.session-groups` 与锁宽终端 `.terminal-locked .terminal-frame` 统一使用标准 `scrollbar-width: thin;` + `:root` 的 `scrollbar-color`。
- **侧栏拖拽分隔线防误闪（`.sidebar-resizer`）**：hover 时带 `150ms` 延迟柔和浮现低对比度 `1px` 中性细线（`var(--limpet-muted)` 半透明），仅在 `[data-sidebar-resizing="true"]` 真正按下拖拽或 `:focus-visible` 时亮起 `2px` `--limpet-accent`。

---

## 二、图标体系升级：`lucide-vue-next`（`web/package.json` & `web/src/components/AppIcon.vue`）

- 在 `web/package.json` 新增运行时依赖 `lucide-vue-next`（安装后以 `node_modules/lucide-vue-next` 实际导出名为准，按需命名导入确保 Vite tree-shaking 仅打包用到的图标）；
- 保留 `<AppIcon name="..." />` 作为薄包装组件：
  - 内部映射全部既有语义名，并新增 `lockOpen`（或区分解锁/锁定图标）按需选用；替换全部 27 个手绘 SVG 路径（彻底解决 `more` 的 `h.01` 针尖圆点问题）；
  - 默认属性设为 `:size="16" :stroke-width="1.75" aria-hidden="true"`（支持通过 `size` prop 或 `size-*` class 覆盖），严格落实三档尺度：
    - **`14px`**（`size-3.5`）：侧栏行内 `+`、`❐`、`···`、折叠箭头、状态小图标、菜单项图标、底栏图标；
    - **`16px`**（`size-4`）：侧栏顶栏收起、终端右上角 3 按钮、新建按钮 `+`、弹窗头尾图标；
    - **`18px`**：品牌 `Limpet` 终端标与 56px 图标轨按钮。

---

## 三、侧边栏与 56px 图标轨整体重建（`web/src/components/SessionList.vue`）

### 3.1 统一 12px 栅格与连续 44px 顶栏

- **展开态顶栏**：高度固定 `min-h-[44px]`（精确与右侧 `.terminal-header` 44px 齐平），增加 **`border-b border-[var(--limpet-line)]`**，左右横线在 `>= 64rem` 桌面双栏无缝贯通；左侧 `<h1>` 为 `15px font-semibold`（`Limpet` + `18px` 翠绿 `terminal` 图标），右侧为 `28×28px` `.icon-btn` 收起按钮（细指针静默 `opacity: 0`，悬停侧栏或聚焦时 `opacity: 1`；粗指针低对比度常驻）；
- **主新建入口（去重轻量化）**：
  - 顶栏下方（`!authExpired`）渲染**单条简洁通栏按钮**「`+ 新建会话`」（精确按钮名 `"新建会话"`，兼容 `S10`），**彻底移除冗余的右侧 `▾` 拆分触发器与 `presetMenu` 浮层**；
  - 外观：外边距 `mx-3 mt-2.5 mb-1`，高度 `32px`（粗指针 `40px`），圆角 `7px`，`1px solid var(--limpet-line)`，极轻表面底 `color-mix(in srgb, var(--limpet-control) 55%, transparent)`，文字 `12.5px` Ink 2（hover 提亮至 Ink 1 与 `--limpet-hover`），视觉融入侧栏不再喧宾夺主；
- **底栏统一对齐**：`px-3 py-1.5`，`border-t border-[var(--limpet-line)]`，内部「刷新」「浅色/深色」使用 `.icon-btn` 配合负外边距微收或零额外左偏，使图标左缘与上方 `12px` 品牌/新建条左缘齐平，文字 `12px` Ink 3（hover 提亮至 Ink 1），图标 `14px`；
- **排序恢复条降噪**：`.order-restore` 中的「恢复按时间排序」移除 `.control` 实心灰块，改为 `11.5px` 轻量纯文本按钮（Ink 3 → hover 提亮为 `--limpet-accent` 或 Ink 1）。

### 3.2 工作区分组行重塑（留白分组 + 双纯图标 `+` / `❐`）

- **留白自然分组**：移除普通工作区之间横贯全宽的硬横线（`border-top`），改用 `margin-top: 14px` 自然留白分组；**仅在底部「临时工作区」（`[data-workspace-key=""]`）上方保留一条 `1px solid var(--limpet-divider)` 极淡分隔线**，区分普通项目与临时区；
- **行布局与排版**：
  - `.workspace-heading` 不再对 `.workspace-toggle` 套用 `.control`；整行高度约 `28px`（粗指针 `38px`），圆角 `6px`，左右内边距与列表一致，hover 给 `--limpet-hover-soft`；
  - 左侧：`14px` 折叠箭头（Ink 4，折叠旋转 `-90deg`）+ `<bdi dir="ltr">` 工作区名（`12px font-medium` Ink 3，hover 提亮至 Ink 2，与 `13.5px` 会话名拉开清晰层级）；
  - **桌面细指针（`@media (hover: hover) and (pointer: fine)`）右端动作槽**：
    - **静默态**：展开时不占任何右侧宽度（工作区标题享受 100% 宽度）；**折叠时**在右端 `6px` 内边距处精准右对齐显示 `11px tabular-nums` Ink 4 会话数；
    - **整行 hover / `:focus-within` / 本组 `+` 菜单展开或创建中**：折叠数字淡出，右端浮现 **2 个 `22×22px` 无底色 `.icon-btn-inline`**（间距 `2px`，距右边缘 `6px`）：
      1. **`+` 按钮**（`aria-label="在此工作区新建：<组名>"`，`:popovertarget="actionMenuId"`，创建中显示旋转加载图标并禁用）：点击打开共享菜单的**工作区新建分支**；
      2. **`❐` 复制路径按钮**（`aria-label="复制工作区路径：<组名>"`，`:title="'复制路径：' + (group.key || '~')"`）：点击直接复制 `group.key || '~'`，真实复制成功后图标原地短暂变为翠绿 `✓`（`1.2s`，失败保持原图标或短暂提示失败），无须点开菜单再点复制；
    - 悬停时工作区标题右侧平滑让位（不与 `+` / `❐` 图标重叠）；
  - **粗指针（`@media (pointer: coarse)`）**：为避免两个触控按钮挤压窄工作区行，仅在右端常规流常驻保留 **1 个轻量 `+` 按钮**（折叠计数排在其左侧不重叠），点击打开的工作区新建菜单顶部提供完整路径展示与一键「复制」按钮，保证移动端功能零缺失；
  - `startDrag` 排除所有 `.row-action-trigger`（覆盖 `+`、`❐`、`···`），确保点击微按钮绝不触发工作区/会话拖拽。

### 3.3 会话行彻底重构（零遮挡状态 ↔ `···` + 主次色阶重塑 + 桌面右键）

- **零遮挡「状态 ↔ `···`」第一行单槽位（根治图 1 与图 2）**：
  - 会话行第一行（`.session-summary`）结构：`状态/连接圆点` + `会话名（flex-1 truncate）` + `右端单槽位`；
  - **桌面细指针（`@media (hover: hover) and (pointer: fine)`）**：
    - 静默态：有 Harness 状态时完整展示 `<SessionStatus>`（绝不被裁字），`···` 不可见且 `pointer-events: none`；无状态时会话名享受完整右侧宽度；
    - 整行 hover / `:focus-within` / 本行菜单展开（`aria-expanded="true"`）时：
      - 若本行存在 `<SessionStatus>`：状态文案平滑淡出（`opacity: 0; pointer-events: none`），**在同一第一行右端、距行右缘 `6px` 处原地无缝浮现 `22×22px` 无底色纯图标 `···`**（`aria-label="会话操作：<会话名>"`，与会话名基线垂直居中对齐，零遮挡、零抖动、零大灰块）；
      - 若本行无 `<SessionStatus>`：第一行右端预留 `26px` 缓冲空间（仅 hover/聚焦/展开态生效）放置无底色 `···`，保证哪怕超长会话名也不会与 `···` 图标重叠半个字符；
  - **粗指针（`@media (pointer: coarse)`）**：`<SessionStatus>` 与 `···` 在常规流内并排不重叠（`pointer-events: auto`）；
  - **桌面右键增强**：桌面细指针下右键点击非 `closing` 且 `!authExpired` 的会话行（`@contextmenu`），阻止默认浏览器菜单并在指针坐标处（经视口夹逼）直接唤起同一共享 `.action-popover` 会话菜单。
- **重塑「激活选中态 vs Harness 状态」视觉权重（解决主次倒置与四重绿噪音）**：
  - **当前激活会话（`.session-row-active`）**：明显的高亮表面 `--limpet-control` + 左侧 `3px` 翠绿（无状态）或状态色（有状态）上下内缩 `6px` 圆角短竖条（`::before`）+ **Ink 1（`#e6eaf0` / `#1f242c`）`font-semibold`**，成为整栏唯一最清晰焦点；
  - **未选中 + `done`（已完成）**：**彻底取消通高左竖条与 13% 重绿底**，背景保持透明（或仅 `3%` 极淡底染）、会话名保持 **Ink 2**，仅右侧清晰呈现克制的绿色 `✓ 已完成`（保留新完成一次性 `.completion-sweep` 扫光提示）；
  - **未选中 + `working` / `blocked` / `error`（需关注态）**：保留克制的 `6–7%` 状态微染底色 + 左侧 `2.5px` 状态色竖条（`::before`）+ 原有 `.row-effect` 动效，权重明显高于 `done` 又不抢夺激活行；
  - **未选中 + 无状态（静默态）**：透明底、会话名 **Ink 2**（hover 提亮至 Ink 1），彻底告别全栏齐刷刷高亮白字；
  - **前置圆点去重**：有 Harness 状态且显示右侧 `<SessionStatus>` 时，前置小圆点统一保持低干扰中性连接点（或让位给状态），不再出现「左条 + 绿底 + 绿点 + 绿勾」四重重复着色；
  - **保留三通道正交绘制**：左指示条独占 `::before`，排序插入线独占 `box-shadow`，扫光/呼吸独占 `.row-effect`，互不覆盖。
- **会话第二行（`.session-meta`）降噪与无边框徽章**：
  - 统一 `11px`、Ink 4（创建时间 `tabular-nums`）；
  - **命令徽章（`codex` / `agy` / `zsh` 等）去掉硬边框**：改为 `border: none`、极淡柔和色底 + 柔和着色等宽小字（`11px`、`padding: 1px 5px`、`border-radius: 4px`）；非选中行默认 `opacity: 0.78`，hover 或选中行恢复 `1`；
  - **窄宽（`220px`）保留分组层级**：`@container sidebar (max-width: 244px)` 下保留 `6px` 轻量分组缩进（不再清零拍平父子关系），细指针下不隐藏有效信息且 `scrollWidth <= clientWidth`。

### 3.4 共享操作浮层（`.action-popover`）内容与排版精修

- **统一紧凑质感**：宽度收敛至 `min(14.5rem, calc(100vw - 1rem))`（工作区菜单有长参数时 `min(16rem, calc(100vw - 1rem))`），内边距 `4px`，外圆角 `10px`，菜单项统一 `12px` Ink 2、`28px` 行高、`6px` 圆角、`14px` 图标（hover 提亮至 Ink 1 + `--limpet-hover`）；
- **工作区新建菜单（点击 `+` 打开）**：
  1. 顶部小节头：`11px` Ink 3「在此工作区新建」，副行 `11px` 等宽 Ink 4 展示当前目录 `menuGroup.key || '~'`（**仅粗指针移动端**在该行右侧附带轻量「复制」按钮，桌面已有行内 `❐` 不重复堆砌）；
  2. 预设快捷直建项：`Shell`、`Codex`、`Agy`（`12px` Ink 2 名称 + 右/同行 `11px` 等宽 Ink 4 精简参数说明，点击直接在该工作区静默新建）；
  3. 极淡分隔线 +「**自定义新建…**」（`12px`，点击以 `cwd = menuGroup.key` 预填打开新建会话 `<dialog>`，支持自定义名称与切换预设）；
- **会话操作菜单（点击 `···` 或右键行打开）**：
  - `重命名`（`14px` `edit` 图标）、`会话详情`（`14px` `info` 图标）、极淡分隔线、危险高亮 `关闭会话`（`14px` `close` 图标，浅色保持 `#991b1b` 达标对比度）。

### 3.5 56px 图标轨与模态弹窗去灰块

- **56px 图标轨**：顶栏「展开」「新建」与底栏「刷新」「主题」全部切换为透明幽灵 `.icon-btn`（`36×36px`，`18px` 图标），与展开态完全连贯；仅中间会话首标块保持实体表面与状态双通道；
- **新建会话弹窗**：
  - 顶部 `Shell / Codex / Agy` 切换改为 `.segmented` 三段滑槽（等宽 3 格）；
  - 历史工作区快捷路径改为紧凑 chip（无 `.control`，`24px` 高、`11px` 等宽 Ink 3、细边极轻底，hover 提亮）；
  - 桌面输入框字号 `13px`（触屏保持 `16px`），统一细边与聚焦环；
- **会话详情 / 重命名 / 关闭确认 / 目录浏览器弹窗**：统一套用 4 档字阶、4 档明度、同心圆角、阴影高程与 Lucide 图标（原有功能与快照/复制容错逻辑完全不变）。

---

## 四、终端顶栏、工具面板、快速切换与空态重建（`web/src/components/TerminalView.vue` & `web/src/App.vue`）

### 4.1 终端顶栏与画布留白

- **高度与横线**：保持 `44px` + `border-b border-[var(--limpet-line)]`，与展开态侧栏顶栏齐平；
- **面包屑排版**：桌面 `>= 64rem` 工作区前缀 `12px` Ink 3、分隔符 `/` `12px` Ink 4、当前会话名 `13.5px font-semibold` Ink 1；
- **状态与右上角工具区**：
  - `connected` 状态收敛为「`6px` 翠绿圆点 + `12px` Ink 3 文字 `已连接`」（不再亮高饱和绿字抢眼）；`reconnecting` 保留琥珀色、`error`/`authExpired` 保留红色与操作按钮；
  - 状态区与右侧操作图标之间增加 `1px × 14px` 淡竖分隔线（`var(--limpet-divider)`）；
  - 「滚到底部」「锁定原宽」「终端工具」3 按钮统一换为 `28×28px` `.icon-btn`（`16px` Lucide 图标，右侧 `8px` 留白）；「锁定原宽」未锁与已锁态视觉区分清晰（激活态柔和翠绿微衬 + `--limpet-accent` 图标）；
- **终端画布透气留白**：桌面细指针（`@media (min-width: 64rem) and (pointer: fine)`）将 `.terminal-frame` 内边距微调为 `8px 12px`（窄屏/移动端维持 `4px 6px` 节省列宽）。

### 4.2 终端工具面板（`.terminal-tools`）彻底重构

- 容器宽度 `min(18.5rem, calc(100vw - 1rem))`（`296px`），套用统一浮层高程（`--limpet-elevated` + 阴影 + 微光顶边 + `10px` 圆角 + `12px` 内边距）；
- 全盘采用 `12px` 设置行排版（左 Label Ink 3，右紧凑控件）：
  1. **字号行**：左「字号」 | 右一体 `.segmented` 步进器（`−` | `13px` 等宽数字 | `+`）+ 轻量纯文本按钮「重置」（当当前字号等于默认值时呈 Ink 4 弱态，非默认值时呈 Ink 2 可点）；
  2. **主题行**：左「主题」 | 右一体三段 `.segmented` 滑槽（`系统` | `深色` | `浅色`）；
  3. **回滚行数区块**（上分隔线 `--limpet-divider`）：
     - 上行：左「回滚行数」（`<label>` `12px` Ink 3）+ 右紧凑数字输入框（桌面 `height: 28px; width: 5.5rem; font-size: 12px;`，触屏 `height: 36px; font-size: 16px;`）+ 精致小号「应用」按钮（桌面 `height: 28px; padding-inline: 10px; font-size: 12px;`，移除无条件 `min-height: 2.75rem` 硬撑）；
     - 下行：`11px` Ink 4 精简说明「0 表示不限（上限 100 万行）；历史过大可能影响内存与重连速度」（值为 `0` 时转 `--limpet-warn`），保留既有校验报错与保存反馈语义；
  4. **底部分隔菜单行**（上分隔线 `--limpet-divider`）：独立一条 `28px` 幽灵菜单行「`↻ 重载页面`」（`14px` 图标 + `12px` Ink 2），从原字号行解耦并与侧栏菜单视觉同源；
  5. 旧版 worker 不支持锁宽提示保持 `11px` Ink 4 底部轻提示。

### 4.3 移动端快速切换浮层与桌面空态

- **快速切换浮层（`.terminal-switcher`）**：补齐统一浮层高程与阴影；内部工作区分组头 `11px` Ink 3，每条会话移除 `.control` 实心灰块，改为透明幽灵列表行（`12.5px` Ink 2，当前会话高亮微底 + Ink 1）；底部「返回会话列表」改为分隔线下的轻量幽灵菜单行；
- **桌面未选会话空白态（`App.vue`）**：柔和低对比图标容器（`44×44px` 圆角细边微底 + `20px` Ink 3 终端图标）+ `13px` Ink 3「选择一个会话开始」+ 轻盈次级按钮「`+ 新建会话`」（与侧栏新建按钮视觉统一）。

---

## 五、PC Web 锁宽双滚动条根治（`web/src/components/TerminalView.vue` & `web/src/style.css`）

- **彻底删除冗余的第二条滚动条与脆弱 hack**：
  - 从 `TerminalView.vue` 删除 `<div ref="rail" class="terminal-pan">` 及其响应式状态与同步函数（`rail`、`horizontalRange`、`syncRail`、`panTerminal`）；
  - 从 `style.css` 删除 `.terminal-pan` 全部样式、无效的 `.terminal-locked .terminal-frame::-webkit-scrollbar:horizontal { height: 0; }` 与 `.terminal-locked .terminal-frame { scrollbar-color: auto; }` 覆盖；
- **统一单条原生滚动条契约**：
  - `.terminal-locked .terminal-frame` 保持 `overflow: auto; overscroll-behavior: contain; overflow-anchor: none; scrollbar-width: thin;`（移除不必要的 `scrollbar-gutter: stable` 以避免无纵滚时右侧空留宽槽与 xterm 内部滚动条并排），继承 `:root` 的深/浅 `scrollbar-color`；
  - 锁宽时无论桌面细指针还是触屏粗指针，均由 `.terminal-frame` 自身提供**唯一一条**原生横向（及超视口高度时的纵向）滚动条，且位于 `.xterm` 事件树外层，拖动滚动条不被开启鼠标跟踪的 TUI 拦截。

---

## 六、非目标

- 修改 Go 后端（`server/`、`go.mod`、`go.sum`）或新增/变更 HTTP / WebSocket API；
- 改变移动端终端按键栏（`.terminal-keys`）与画布选区浮条的 `44px` 触控热区或 Spec 018 粘贴/锁宽恢复协议；
- 为触屏笔记本（主指针 `fine`）常驻显示移动端触控手柄；
- 新增后端驱动的工作区批量关闭或目录重命名功能；
- 未获用户明确指示前执行 `git push` 或 `./deploy/install.sh`。

---

## 七、验收标准

### 7.1 构建、单测与零后端改动

1. `server/`、`go.mod`、`go.sum`、`~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json` 零修改；
2. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`，验证 `lucide-vue-next` tree-shaking 与类型零报错）及 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-019" ./server` 全部通过。

### 7.2 自动化浏览器专项验收（独立临时 `LIMPET_HOME`，测完清理）

使用独立临时 `LIMPET_HOME`（如 `.runtime/limpet-test-019`，绝不扰动正式 `~/.limpet` 与既有 `~/.limpet-dev`）启动 `$PWD/.runtime/limpet-server-019`，覆盖桌面（`1440×900` 含默认 `288px` 与窄展开 `220px`，深/浅双主题）与移动（`375×812`，`hasTouch: true`）：

3. **双滚动条根治实证（必须禁用 `--hide-scrollbars`）**：
   - 使用 Playwright 启动参数 `ignoreDefaultArgs: ['--hide-scrollbars']`，打开锁宽且远端列宽大于视口的会话，量化断言：
     - 页面中 `.terminal-pan` 数量为 `0`；
     - `.terminal-frame` 存在且仅存在自身横向可滚（`scrollWidth > clientWidth` 且 `offsetHeight - clientHeight > 0`），拖动/设置 `scrollLeft` 生效且全页面无任何第二条底部横向滚动条；
4. **侧栏零遮挡与行内微按钮量化验证**：
   - 桌面 `288px` 与 `220px` 下，在**带 `done`/`working` 状态的会话行**和**无状态超长名会话行**上分别校验静默态与 hover 态：
     - `.session-menu-trigger` 尺寸为 `22×22px`、透明背景（hover 无实心方块）、距行右边缘有正向留白（`>= 4px`）；
     - hover 带状态行时，`<SessionStatus>` 的计算透明度为 `0` 且 `···` 与会话名 `getBoundingClientRect()` **零水平重叠**；hover 无状态超长名行时，`···` 与截断后的会话名元素**零水平重叠**；
     - 桌面右键点击会话行可打开共享 `.action-popover` 且定位在视口边界内（含 `@starting-style` 入场下 `offsetWidth/offsetHeight` 夹逼无溢出）；
   - 工作区行：桌面 hover 浮现 `+`（`22×22px`）与 `❐`（`22×22px`）两个无底色纯图标且与标题无重叠；点 `❐` 复制路径反馈 `✓`；点 `+` 弹出带「在此工作区新建」标题的菜单，验证快捷直建与「自定义新建…」预填目录打开弹窗；普通工作区之间无硬横线、临时工作区上方保留淡分隔线；
   - 移动端（`375×812`，`hasTouch: true`）：工作区仅展示单个 `+`（菜单顶含路径复制），会话行 `<SessionStatus>` 与 `···` 并排不重叠，所有行无异常换行且 `scrollWidth <= clientWidth`；
5. **全局字阶、明度色阶、控件与工具面板量化校验**：
   - 校验侧栏弹出菜单项与 `.terminal-tools` 字段字号为 `12px`（显著小于会话名 `13.5px`），桌面回滚行数输入框高度 `<= 32px` 且移动端保持 `16px` 字号；
   - 校验激活会话名与未选中会话名计算前景色不同（Ink 1 vs Ink 2），非选中 `done` 行无重底色与通高左条；
   - 校验 `.terminal-tools` 内含字号 `.segmented` 步进器、主题三段 `.segmented`、紧凑回滚行数行及底部独立「重载页面」菜单行，且容器具备非 `none` 的 `box-shadow`；
   - 校验终端右上角 3 按钮为 `28×28px` `.icon-btn`、侧栏与终端顶栏均为 `44px` 且底部边框齐平、56px 图标轨顶/底按钮为透明幽灵态；
6. **既有回归全绿**：
   - 传入 `SERVER_BIN="$PWD/.runtime/limpet-server-019"` 在独立临时 `LIMPET_HOME` 跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
   - 截图留档（供人工视觉终验核对深/浅主题、侧栏悬停、弹出菜单、终端工具面板与锁宽单滚动条），清理临时 server、测试会话与临时二进制。

### 7.3 人工视觉终验（上线前/后由用户确认）

7. 实际 PC 桌面浏览器（深/浅双主题、默认与窄侧栏、锁宽状态）与手机端核验整体视觉层次、中英文字体混排、无底色纯图标微按钮、弹出菜单小字阶与终端工具面板质感。

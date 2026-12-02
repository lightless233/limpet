# Spec 019：全局 UI 设计系统重建、视觉质感精修与锁宽双滚动条根治

- 日期：2026-12-02
- 状态：已实施并上线验收通过（`fc67d0c`）
- 关联与范围：
  - **纯前端**（`web/`：`package.json`、`pnpm-lock.yaml`、`src/style.css`、`src/App.vue`、`src/components/AppIcon.vue`、`src/components/SessionList.vue`、`src/components/SessionStatus.vue`、`src/components/TerminalView.vue`）；依赖通过 `pnpm` 安装并更新 `web/pnpm-lock.yaml`（仓库锁文件为 `pnpm-lock.yaml`，不得另建 `package-lock.json`）；**零后端改动**（`server/`、`go.mod`、`go.sum` 不变），不触碰正式 `~/.limpet`、共享开发 `~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json`；
  - **既有功能契约保留与视觉替代声明**：完整保留 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md)、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md)、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md)、[Spec 016](016-2026-12-01-session-keepalive-pool.md)、[Spec 018](018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md) 的全部核心业务行为；本 Spec 显式替代以下旧视觉/局部实现条款：Spec 010/017 的顶部 `▾` 拆分菜单与工作区 `···` 入口、Spec 012/017 中未选中 `done` 会话的通高左条与重底色、Spec 008 中已冗余的 `.terminal-pan` 镜像横滚轨；
  - 完整兼容 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 契约（含 `heading "Limpet"`、`aside[aria-label="会话列表"]`、精确按钮名 `"新建会话"`、`.session-entry`、`.action-popover:popover-open`、`会话操作：<name>`、`"重命名"` / `"关闭会话"`、`authExpired` 下的 `"刷新页面"`，以及 `S5` 对同一 `header [data-status]` DOM 节点的持续属性监听）。
- 代码实况与问题基线：
  - **侧栏遮挡与笨重控件**：`SessionList.vue` 中工作区与会话行的 `···` 均套用全局重型 `.control`（`34×32px` 灰块）与默认 `18px` 手绘图标；会话行 `.session-menu-trigger` 使用垂直居中绝对定位 + 不透明底色，悬停直接遮挡截断右端 `<SessionStatus>`（如 `✓ 已完成` 被切为 `✓ 已`）；工作区行 `···` 贴死上/下/右边缘，且点开菜单在无分组标题下裸列 3 个新建预设，语义错位；
  - **主次倒置与全站平面化**：全站字号几乎平铺 `14px`（弹出菜单、工具面板、底栏与正文同大），前景色缺少明度层级（未选中会话与激活会话同亮、`done` 态叠加四重绿盖过激活行），命令徽章带亮边框且工作区间密布硬横线；全局 `font-size-adjust: from-font` 叠加中文字体优先导致拉丁字符发胖钝重；
  - **终端顶栏与工具面板**：右上角 3 按钮套用 `.control` 大方块；`.terminal-tools` 全是实心灰块按钮，无标签、无阴影，回滚行数在桌面端也被 `.terminal-scrollback` 强撑 `44px` 高且输入框 `16px`；
  - **锁宽双滚动条 Bug**：`TerminalView.vue` 在 `.terminal-locked .terminal-frame`（`overflow: auto`）下方又叠了一层 `.terminal-pan`（`overflow: auto hidden`），`style.css` 仅声明 `.terminal-frame::-webkit-scrollbar:horizontal { height: 0 }`（未定义基础 `::-webkit-scrollbar`），在真实浏览器（禁用 `--hide-scrollbars`）下 Chromium 与 Firefox 均忽略该规则，导致锁宽溢出时底部同时渲染两条 `15px` 横向滚动条。

---

## 目标

以「**精密、克制的开发者终端仪表**」为统一美学方向，建立完整的 Design Token 体系（4 档全达标前景色明度、4 档字阶、3 层控件形态、`@lucide/vue` 3 档图标尺度、半透明微边与同心圆角、原生顶层入场微动效），整体重建侧边栏、图标轨、终端顶栏、终端工具面板、弹窗/浮层与桌面空态，并彻底根治 PC Web 锁宽双滚动条。

> **设计锁定声明**：本文档第 一～五 节中已量化的色阶、字阶、尺寸、间距、控件形态、图标库与信息架构均已与用户对齐锁定。实施阶段须严格遵循已定视觉规格，**不得擅自改回 `.control` 大灰块、不得恢复工作区 `···` 或顶部 `▾` 拆分下拉、不得替换已确认的配色与字阶策略**。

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

### 1.2 4 档前景色明度阶梯与表面/微边令牌（深/浅双主题专门精校，全档满足 WCAG AA `>= 4.5:1`）

在 `:root`（深色）与 `:root[data-theme="light"]`（浅色暖纸感）中统一提供以下令牌，明确前景/背景层级；**4 档前景色在对应主表面与抬升浮层上均经 WCAG 相对亮度验算 `>= 4.5:1`**：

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
| **Ink 1（主焦点）** | `--limpet-text` | `#e6eaf0`（14.3:1） | `#1f242c`（12.7:1） | 当前激活会话名、终端当前会话名、品牌 `Limpet`、弹窗标题、hover/激活态文字、输入正文 |
| **Ink 2（次主内容）** | `--limpet-text-secondary` | `#c4ccd8`（10.7:1） | `#374151`（8.4:1） | 未选中会话名、弹出菜单默认项、工具面板当前值、「新建会话」默认态 |
| **Ink 3（辅助标签）** | `--limpet-muted` | `#949eae`（6.4:1 / 5.9:1） | `#4f5866`（5.9:1 / 6.7:1） | 工作区分组名（hover 提亮）、工具面板字段标签、底栏默认态、终端工作区前缀与「已连接」文字、未选中分段项、静态图标 |
| **Ink 4（微元信息）** | `--limpet-subtle` | `#7f899b`（4.9:1 / 4.52:1） | `#5e6775`（4.67:1 / 5.29:1） | 会话创建时间、预设参数（`--yolo`）、折叠计数、回滚提示说明、面包屑 `/` |
| 浮层阴影 | `--limpet-shadow` | `0 10px 28px rgb(0 0 0 / 48%), 0 2px 6px rgb(0 0 0 / 28%)` | `0 10px 28px rgb(31 36 44 / 14%), 0 2px 6px rgb(31 36 44 / 8%)` | 全部浮层与 `<dialog>` |

- **语义色精校**：浅色 `--limpet-done` 调整为 `#046c4e`（对 `#eae8e2` 达到 `5.26:1`，修复原 `#047857` 仅 `4.48:1` 的边界不足）；浅色危险操作文字继续使用 `#991b1b`（`>= 4.5:1`）；保留 `--limpet-heading: var(--limpet-muted)` 兼容别名，其余既有语义色（`--limpet-accent`、`--limpet-working`、`--limpet-warn`、`--limpet-danger`、`--limpet-on-accent`）保持不变。

### 1.3 全局 4 档字阶体系

| 档位 | 桌面字号 | 适用位置 |
|---|---|---|
| **L1 标题层** | `15px`（`font-semibold`） | 品牌 `Limpet`（`<h1>`）、模态弹窗标题（`<h2>`） |
| **L2 主内容层** | `13.5px`（`font-medium` / 激活与面包屑 `font-semibold`） | 侧栏会话名、桌面终端顶栏当前会话名 |
| **L3 操作 / 菜单 / 面板层** | `12px`（主按钮「新建会话」`12.5px`） | **会话 `···` 菜单项**、**工作区 `+` 菜单项**、**终端 `···` 工具面板全部标签/分段控件/桌面输入框/底部重载**、工作区分组名、底栏「刷新 / 浅色·深色」、终端状态与面包屑工作区前缀、会话状态标签 |
| **L4 微元信息层** | `11px` | 会话第二行命令徽章与创建时间、预设参数副注（`--yolo` 等）、折叠计数、回滚行数提示说明 |

- **移动端防缩放守卫**：`@media (pointer: coarse)` 下所有 `<input>` 与 `<textarea>`（含新建、重命名、目录跳转/筛选、回滚行数、终端输入）维持 `font-size: 16px`（`1rem`），防止 iOS Safari 聚焦输入框自动放大页面。

### 1.4 三层控件形态与 CSS `@layer components` 级联守卫

所有基础控件类**必须定义在 `@layer components` 内**，绝不在无层 CSS 中覆写 `display`（确保 Tailwind v4 `@layer utilities` 的 `hidden`、`lg:hidden`、`lg:inline-flex` 永远生效）；同时**必须清理并移除旧无层/scoped 覆盖规则**（原 `.sidebar-ghost`、`.terminal-header-ghost`、`.terminal-lock[aria-pressed]` 及 `.rail-button` 对工具按钮的 `40px` 强覆盖），避免旧规则压过新控件。所有非禁用 `<button>` 统一 `cursor: pointer`，统一 `:focus-visible` 焦点环（`2px solid var(--limpet-accent)`）。

1. **`.icon-btn-inline`（行内纯图标微按钮）**：
   - 用于侧栏工作区行（`+`、`❐`）与会话行（`···`），**禁止同时挂 `.control` 或 `.sidebar-ghost`**；
   - 桌面细指针：`inline-size: 22px; block-size: 22px; padding: 0; border-radius: 5px; background: transparent; color: var(--limpet-muted);`；
   - Hover：**无灰底方块**，仅图标提亮至 `var(--limpet-text)`（按下 `:active` 给极轻 `var(--limpet-hover)` 反馈，`:focus-visible` 显柔和焦点环）；
   - 粗指针（`@media (pointer: coarse)`）：扩至 `min-inline-size: 36px; min-block-size: 36px;`（在窄侧栏与移动端列表行内兼顾触控舒适与防挤压）。
2. **`.icon-btn`（工具栏幽灵图标按钮）**：
   - 用于展开态顶栏收起、展开态底栏、56px 图标轨顶/底工具按钮、终端右上角 3 按钮、弹窗关闭按钮，**禁止同时挂 `.control`**；
   - 桌面细指针：`min-inline-size: 28px; min-block-size: 28px; padding-inline: 6px; border-radius: 6px; background: transparent; color: var(--limpet-muted);`；
   - Hover：`background: var(--limpet-hover); color: var(--limpet-text);`；Active：`background: var(--limpet-pressed); color: var(--limpet-text);`；
   - 切换激活态（`[aria-pressed="true"]`，如锁定原宽）：`background: color-mix(in srgb, var(--limpet-accent) 13%, transparent); color: var(--limpet-accent);`；
   - 粗指针（`@media (pointer: coarse)`）：扩至 `min-inline-size: 38px; min-block-size: 38px;`（在零安全区 `44px` 顶栏中 `38px + 2px×2 + 1px border = 43px <= 44px`，既保触控舒适又不撑破顶栏齐平高度）。
3. **`.segmented`（内凹分段控件）**：
   - 外槽：`display: inline-flex; align-items: center; gap: 2px; padding: 2px; border-radius: 7px; border: 1px solid var(--limpet-line); background: var(--limpet-canvas);`；
   - 子项（支持 `<button>` 与承载 radio 的单个 `<label>`）：无背景、无边框、`height: 24px`（粗指针 `34px`）、`border-radius: 5px`（外圆角 7 = 内圆角 5 + 内边距 2）、默认 `color: var(--limpet-muted)`，hover 提亮至 `var(--limpet-text-secondary)`；
   - 激活项（`[aria-pressed="true"]` 或限定于单个子项 `<label>` 的 `:has(> input:checked)`）：`background: var(--limpet-control); color: var(--limpet-text); box-shadow: inset 0 1px 0 var(--limpet-highlight), 0 1px 2px rgb(0 0 0 / 16%);`，并保留 `:has(> input:focus-visible)` 焦点环。
4. **`.control`（实体表单/动作按钮）**：
   - 仅保留给模态弹窗主/次提交按钮、错误态「重试 / 重新连接 / 刷新页面」按钮与移动端终端按键栏。

### 1.5 同心圆角、统一浮层高程与原生 `@starting-style` 入场微动效

- **浮层高程（单一权威来源，统一写在 `web/src/style.css`，移除组件 scoped 中重复的底色/边框/圆角/阴影声明）**：
  - `.action-popover`、`.terminal-popover`、`.rail-tooltip`、`.session-dialog` 统一使用 `background: color-mix(in srgb, var(--limpet-elevated) 94%, transparent)`、`backdrop-filter: blur(12px)`、`border: 1px solid var(--limpet-line)`、`box-shadow: inset 0 1px 0 var(--limpet-highlight), var(--limpet-shadow)`；
  - 严格遵守同心圆角规律：弹出菜单外容器 `border-radius: 10px; padding: 4px;`，内部菜单行 `border-radius: 6px; min-block-size: 28px;`（触屏 `40px`）；`<dialog>` 外容器 `border-radius: 12px; padding: 16px;`。
- **原生顶层入场微动效（写在非 scoped 的 `web/src/style.css` 顶层，采用「平滑入场 + 瞬时干脆关闭」）**：
  - 为 `dialog.session-dialog[open]` 与非 tooltip 的 `[popover]:popover-open`（`.action-popover`、`.terminal-popover`）添加纯 CSS `@starting-style` **入场过渡**：
    - 开态声明 `opacity: 1; transition: opacity 120ms cubic-bezier(0.16, 1, 0.3, 1);` 并在内部紧跟 `@starting-style { opacity: 0; }`；
    - 仅在 `@media (prefers-reduced-motion: no-preference)` 内叠加 `transform: scale(1); transition: opacity 120ms cubic-bezier(0.16, 1, 0.3, 1), transform 120ms cubic-bezier(0.16, 1, 0.3, 1);` 及 `@starting-style { opacity: 0; transform: scale(0.97); }`；`@media (prefers-reduced-motion: reduce)` 下仅 `60ms` 纯淡入；
    - `dialog.session-dialog[open]::backdrop` 同步以 `@starting-style` 从 `transparent` 淡入 `--limpet-backdrop`；
    - **刻意不启用退场离散延留**（不写 `transition-behavior: allow-discrete` / `overlay` 退场）：全局最优权衡——避免 Vue `v-if` 关闭清空状态时留下空壳缩塌闪烁、免去维护快照缓存与 `transitionend` 状态机，且关闭动作干脆利落并在 Chrome/Edge/Firefox/Safari 行为完全一致；
  - **定位测量防缩放偏差**：`SessionList.vue` 中定位浮层做视口夹逼时，**必须使用 `el.offsetWidth` / `el.offsetHeight`**（不受 `transform: scale(0.97)` 影响）。
- **细滚动条**：侧栏列表 `.session-groups` 与锁宽终端 `.terminal-locked .terminal-frame` 统一使用标准 `scrollbar-width: thin;` + `:root` 的 `scrollbar-color`。
- **侧栏拖拽分隔线防误闪（`.sidebar-resizer`）**：hover 时带 `150ms` 延迟柔和浮现低对比度 `1px` 中性细线，仅在 `[data-sidebar-resizing="true"]` 真正按下拖拽或 `:focus-visible` 时亮起 `2px` `--limpet-accent`。

---

## 二、图标体系升级：`@lucide/vue`（`web/package.json` & `web/src/components/AppIcon.vue`）

- 通过 `pnpm --dir web add @lucide/vue` 引入 Lucide 官方 Vue v1 包（`lucide-vue-next` 已在 npm 标记 deprecated，官方替代包为 `@lucide/vue`，同步更新 `web/pnpm-lock.yaml`）；安装后以 `node_modules/@lucide/vue` 实际 ESM 导出名为准按需静态命名导入（确保 Vite tree-shaking 仅打包用到的约 28 个图标，并确认 SVG 根节点正确透传 `class` 与 `aria-hidden`）；
- 保留 `<AppIcon name="..." />` 作为薄包装组件，替换全部手绘 SVG 路径（彻底解决 `more` 的 `h.01` 针尖圆点问题），并可按需增加 `lockOpen` 区分未锁/已锁状态；
- 默认属性设为 `:size="16" :stroke-width="1.75" aria-hidden="true"`（支持通过 `size` prop 或 `size-*` class 覆盖），严格落实三档尺度：
  - **`14px`**（`size-3.5`）：侧栏行内 `+`、`❐`、`···`、折叠箭头、状态小图标、菜单项图标、底栏图标；
  - **`16px`**（`size-4`）：侧栏顶栏收起、终端右上角 3 按钮、新建按钮 `+`、弹窗头尾图标；
  - **`18px`**：品牌 `Limpet` 终端标与 56px 图标轨按钮。

---

## 三、侧边栏与 56px 图标轨整体重建（`web/src/components/SessionList.vue` & `SessionStatus.vue`）

### 3.1 统一 12px 栅格与连续 44px 顶栏

- **展开态顶栏**：高度固定 `min-h-[44px]`（与右侧 `.terminal-header` 同用 `2px` 上下内边距 `py-0.5`，使桌面细指针与粗指针 `38px` `.icon-btn` 下均严丝合缝维持 `44px` 齐平），增加 **`border-b border-[var(--limpet-line)]`**，左右横线在 `>= 64rem` 桌面双栏贯通；左侧 `<h1>` 为 `15px font-semibold`（`Limpet` + `18px` 翠绿 `terminal` 图标），右侧为 `28×28px` `.icon-btn` 收起按钮（细指针静默 `opacity: 0`，悬停侧栏或聚焦时 `opacity: 1`；粗指针低对比度常驻）；
- **主新建入口（去重轻量化）**：
  - 顶栏下方（`!authExpired`）渲染**单条简洁通栏按钮**「`+ 新建会话`」（精确按钮名 `"新建会话"`，兼容 `S10`），**彻底移除冗余的右侧 `▾` 拆分触发器与 `presetMenu` 浮层**；
  - 外观：`mx-3 mt-2.5 mb-1`，高度 `32px`（粗指针 `40px`），圆角 `7px`，`1px solid var(--limpet-line)`，极轻表面底 `color-mix(in srgb, var(--limpet-control) 55%, transparent)`，文字 `12.5px` Ink 2（hover 提亮至 Ink 1 与 `--limpet-hover`）；
- **底栏统一对齐**：`px-3 py-1.5`，`border-t border-[var(--limpet-line)]`，内部「刷新」「浅色/深色」使用 `.icon-btn`，通过对称微调使左右图标外缘与上方 `12px` 品牌/新建条齐平，文字 `12px` Ink 3（hover 提亮至 Ink 1），图标 `14px`；
- **排序恢复条降噪**：`.order-restore` 中的「恢复按时间排序」移除 `.control` 实心灰块，改为 `11.5px` 轻量纯文本按钮（Ink 3 → hover 提亮至 `--limpet-accent` 或 Ink 1）。

### 3.2 工作区分组行重塑（留白分组 + 双纯图标 `+` / `❐`）

- **留白自然分组**：移除普通工作区之间横贯全宽的硬横线（`border-top`），改用 `margin-top: 14px` 自然留白分组；**仅在底部「临时工作区」（`[data-workspace-key=""]`）上方保留一条 `1px solid var(--limpet-divider)` 极淡分隔线**；
- **行布局与排版**：
  - `.workspace-heading` 移除 `.workspace-toggle` 上的 `.control`；整行高度约 `28px`（粗指针 `38px`），圆角 `6px`，hover 给 `--limpet-hover-soft`；
  - 左侧：`14px` 折叠箭头（Ink 4，折叠旋转 `-90deg`）+ `<bdi dir="ltr">` 工作区名（`12px font-medium` Ink 3，hover 提亮至 Ink 2）；
  - **桌面细指针（`@media (hover: hover) and (pointer: fine)`）右端动作槽**：
    - **静默态**：展开时不占任何右侧宽度（工作区标题享受 100% 宽度）；**折叠时**在右端 `6px` 内边距处精准右对齐显示 `11px tabular-nums` Ink 4 会话数；
    - **整行 hover / `:focus-within` / 本组 `+` 菜单展开或创建中**：折叠数字淡出，右端浮现 **2 个 `22×22px` 无底色 `.icon-btn-inline`**（间距 `2px`，距右边缘 `6px`）：
      1. **`+` 按钮**（`aria-label="在此工作区新建：<组名>"`，`:popovertarget="actionMenuId"`，创建中显示旋转加载图标并禁用）：点击打开共享菜单的**工作区新建分支**；
      2. **`❐` 复制路径按钮**（`aria-label="复制工作区路径：<组名>"`，`:title="'复制路径：' + (group.key || '~')"`）：点击直接复制 `group.key || '~'`，真实复制成功后图标原地短暂变为翠绿 `✓`（`1.2s`）；**兼容行内降级复制**：`copyText()` 需容错非弹层上下文（当 `button.closest('dialog[open], [popover]:popover-open')` 为空时以 `document.body` 挂载临时 textarea，保留既有请求身份防乱序与卸载清定时器）；
    - 悬停/聚焦/展开态时工作区标题右侧留足让位空间，绝不与 `+` / `❐` 重叠；
  - **粗指针（`@media (pointer: coarse)`）**：为避免两个触控按钮挤压窄工作区行，仅在右端常规流常驻保留 **1 个轻量 `+` 按钮**（折叠计数排在其左侧不重叠），点击打开的工作区新建菜单顶部提供完整路径展示与一键「复制」按钮；
  - `startDrag` 统一排除 `.row-action-trigger`（覆盖 `+`、`❐`、`···` 三个动作按钮），确保点击微按钮绝不触发拖拽。

### 3.3 会话行彻底重构（零遮挡状态 ↔ `···` + 主次色阶重塑 + 桌面右键）

- **零遮挡「状态 ↔ `···`」第一行单槽位（根治图 1 与图 2）**：
  - 会话行第一行（`.session-summary`）结构：`连接圆点` + `会话名（flex-1 truncate）` + `右端单槽位`；
  - **桌面细指针（`@media (hover: hover) and (pointer: fine)`）**：
    - 静默态：有 Harness 状态时完整展示 `<SessionStatus>`（绝不被裁字），`···` 通过 `opacity: 0; pointer-events: none` 隐藏但**保留键盘 Tab 可达性**；无状态时会话名享受完整右侧宽度；
    - 整行 hover / `:focus-within` / 本行菜单展开（仅匹配本行 `.session-menu-trigger[aria-expanded="true"]`）时：
      - 若本行存在 `<SessionStatus>`：状态文案切为 `opacity: 0; pointer-events: none`，**在同一第一行右端、距行右缘 `6px` 处原地浮现 `22×22px` 无底色纯图标 `···`**（`aria-label="会话操作：<会话名>"`，与会话名垂直居中对齐，零遮挡、零抖动、零大灰块）；
      - 若本行无 `<SessionStatus>`：第一行右端在会话名内容盒内侧预留足额缓冲（确保 `22px` 按钮 + `6px` 右距 = **`28px`** 净空，绝不与截断后的长会话名重叠哪怕 `1px`）；
  - **粗指针（`@media (pointer: coarse)`）**：
    - 常规移动宽（如 `360px` / `375px`）：`<SessionStatus>` 与 `···` 在常规流内并排可见、零重叠（`pointer-events: auto`）；
    - 极端桌面窄栏 + 粗指针（`>= 64rem`、`pointer: coarse` 且侧栏 `<= 244px`）：保留既有 `<SessionStatus>` 视觉降级（由前置圆点承担状态色，避免 `36px` 手柄 + `36px` `···` + 状态文字把会话名压死），保障会话名可读且零横向溢出；
  - **桌面右键增强（独立事件语义，避免与按钮切换冲突）**：
    - 桌面细指针下右键点击非 `closing` 且 `!authExpired` 的会话行（`@contextmenu`），`preventDefault()` 后显式查找本行真实触发按钮 `.session-menu-trigger` 并传入指针坐标 `{ x: event.clientX, y: event.clientY }` 调用共享菜单打开逻辑；
    - **明确区分模式**：点击 `···` 按钮保留「同目标切换关闭 / 换目标原地切换」语义（继续 `preventDefault()` 接管 `popovertarget`）；右键打开则始终执行「打开或重定位到新指针坐标（重复右键同一行不关菜单）」；仅当浮层当前未打开（`!el.matches(':popover-open')`）时调用 `el.showPopover({ source: trigger })`（已打开时原地更新 `menuTarget` 与坐标，避免重复调用 `showPopover` 抛出 `InvalidStateError`）；**焦点归还时序守卫**：关闭时同步判定是否需要归还焦点，并在 `nextTick`（DOM 更新完毕且无新菜单或弹窗接管焦点时）执行 `restoreActionFocus(target.trigger)`，确保因列表刷新移除目标行或折叠工作区触发关闭时，不会把焦点误归还给即将卸载的旧节点；
- **重塑「激活选中态 vs Harness 状态」视觉权重（解决主次倒置与四重绿噪音）**：
  - **当前激活会话（`.session-row-active`）**：明显高亮表面 `--limpet-control` + 左侧 `3px` 翠绿（无状态）或状态色（有状态）上下内缩 `6px` 圆角短竖条（`::before`）+ **Ink 1 `font-semibold`**；其第二行元信息时间局部升为 **Ink 3（`--limpet-muted`）**，保证在 `--limpet-control` 激活底色上深/浅主题均满足 `>= 4.5:1` 对比度且选中卡片整体更利落；
  - **未选中 + `done`（已完成）**：**彻底取消通高左竖条与 13% 重绿底**，背景保持透明（或仅 `3%` 极淡底染）、会话名 **Ink 2**，仅右侧清晰呈现克制绿色 `✓ 已完成`（保留新完成一次性 `.completion-sweep` 扫光）；
  - **未选中 + `working` / `blocked` / `error`（需关注态）**：保留克制的 `6–7%` 状态微染底色 + 左侧 `2.5px` 状态色竖条（`::before`）+ 原有 `.row-effect` 动效；
  - **未选中 + 无状态（静默态）**：透明底、会话名 **Ink 2**（hover 提亮至 Ink 1）；
  - **前置圆点去重**：有 Harness 状态且右侧 `<SessionStatus>` 可见时，前置小圆点统一保持低干扰中性连接点（`attached` 淡绿或中性灰），仅在状态文字被窄栏粗指针隐藏时用状态色点兜底；
  - **保留三通道正交绘制**：左指示条独占 `::before`，排序插入线独占 `box-shadow`，扫光/呼吸独占 `.row-effect`，互不覆盖。
- **会话第二行（`.session-meta`）降噪与无边框徽章**：
  - 统一 `11px`、Ink 4（创建时间 `tabular-nums`）；
  - **命令徽章去掉硬边框，且不靠 `opacity` 压低对比度**：改为 `border: none`、`padding: 1px 5px`、`border-radius: 4px`，采用更轻柔的底色微染（深色约 `10%`、浅色约 `9%`；激活或 hover 略加深至 `14–16%`）配独立校准的高可读前景色（深浅双主题均满足合成对比度 `>= 4.5:1`），既清爽无噪点又不损失清晰度；
  - **窄宽（`220px`）保留分组层级**：`@container sidebar (max-width: 244px)` 下保留 `6px` 轻量分组缩进（不再清零拍平父子关系），细指针下不隐藏有效信息且 `scrollWidth <= clientWidth`。

### 3.4 共享操作浮层（`.action-popover`）内容与排版精修

- **统一紧凑质感**：宽度 `min(14.5rem, calc(100vw - 1rem))`（工作区菜单 `min(16rem, calc(100vw - 1rem))`），复用全局浮层高程与同心圆角（`10px` 外圆角、`4px` 内边距、`6px` 菜单行圆角、`28px` 行高、`12px` Ink 2 文字、`14px` 图标）；
- **工作区新建菜单（点击 `+` 打开）**：
  1. 顶部小节头：`11px` Ink 3「在此工作区新建」，副行 `11px` 等宽 Ink 4 展示当前目录 `menuGroup.key || '~'`（**仅粗指针移动端**在该行右侧附带轻量「复制」按钮，桌面已有行内 `❐`）；
  2. 预设快捷直建项：`Shell`、`Codex`、`Agy`（`12px` Ink 2 名称 + `11px` 等宽 Ink 4 精简参数，点击直接在该工作区静默新建）；
  3. 极淡分隔线 +「**自定义新建…**」（`12px`，在关闭菜单前捕获稳定 `groupKey`，调用 `openCreate('shell', groupKey)` 预填目录并沿用既有加载 `workspaceHistory` 流程打开新建弹窗）；
- **会话操作菜单（点击 `···` 或右键行打开）**：
  - `重命名`（`14px` `edit`）、`会话详情`（`14px` `info`）、极淡分隔线、危险高亮 `关闭会话`（`14px` `close`，浅色 `#991b1b`）。

### 3.5 56px 图标轨与模态弹窗去灰块

- **56px 图标轨**：将顶/底工具按钮（`rail-tool`）与中间会话/文件夹块（`rail-session` / `rail-folder`，保持 `40×40px`）分离样式；顶栏「展开」「新建」与底栏「刷新」「主题」切换为透明幽灵 `.icon-btn`（`36×36px`，`18px` 图标），与展开态完全连贯；
- **新建会话弹窗**：
  - 顶部 `Shell / Codex / Agy` 切换改为 `.segmented` 三段滑槽（保留 `:has(> input:focus-visible)` 焦点环）；
  - 历史工作区快捷路径改为紧凑 chip（无 `.control`，`24px` 高、`11px` 等宽 Ink 3、细边极轻底，hover 提亮）；
  - 桌面输入框字号 `13px`（触屏保持 `16px`），统一细边与聚焦环；
- **会话详情 / 重命名 / 关闭确认 / 目录浏览器弹窗**：统一套用 4 档字阶、4 档明度、同心圆角、阴影高程与 `@lucide/vue` 图标（原有功能与快照/复制容错逻辑完全不变）。

---

## 四、终端顶栏、工具面板、快速切换与空态重建（`web/src/components/TerminalView.vue` & `web/src/App.vue`）

### 4.1 终端顶栏与画布留白

- **高度与横线**：保持 `44px` + `border-b border-[var(--limpet-line)]`，与展开态侧栏顶栏齐平；
- **面包屑排版**：桌面 `>= 64rem` 工作区前缀 `12px` Ink 3、分隔符 `/` `12px` Ink 4、当前会话名 `13.5px font-semibold` Ink 1；
- **状态与右上角工具区（保持 `S5` DOM 节点身份不变）**：
  - 继续复用**同一个** `<span class="terminal-status" :data-status="status" role="status">` 节点（绝不用 `v-if` 替换外层节点，确保 `S5` 的 `MutationObserver` 持续观测同一元素）；
  - `connected` 态在节点内以 `6px` 翠绿圆点（伪元素或内部圆点）+ `12px` Ink 3 文案「已连接」呈现；`reconnecting` 保留琥珀色、`error`/`authExpired` 保留红色与操作按钮；
  - 状态区与右侧操作图标之间增加 `1px × 14px` 淡竖分隔线（`var(--limpet-divider)`）；
  - 「滚到底部」「锁定原宽」「终端工具」3 按钮统一换为 `28×28px` `.icon-btn`（`16px` Lucide 图标，右侧 `8px` 留白；粗指针 `38×38px` 不撑破 44px 顶栏），删除旧 `.terminal-header-ghost` 与 `.terminal-lock[aria-pressed]` 无层覆盖；终端顶栏内错误/失效态保留的 `.control`（「重新连接」「刷新页面」）在粗指针下约束 `min-block-size: 38px`，确保零安全区下所有状态均维持 `44px` 顶栏高度；
- **终端画布透气留白**：桌面细指针（`@media (min-width: 64rem) and (pointer: fine)`）将 `.terminal-frame` 内边距微调为 `8px 12px`（窄屏/移动端维持 `4px 6px` 节省列宽）。

### 4.2 终端工具面板（`.terminal-tools`）彻底重构

- 容器宽度 `min(18.5rem, calc(100vw - 1rem))`（`296px`），套用统一浮层高程（`--limpet-elevated` + 阴影 + 微光顶边 + `10px` 圆角 + `12px` 内边距）；
- 全盘采用 `12px` 设置行排版（左 Label Ink 3，右紧凑控件）：
  1. **字号行**：左「字号」 | 右一体 `.segmented` 步进器（`−` | `13px` 等宽数字 | `+`）+ 轻量纯文本按钮「重置」；
     - **「重置」可用性按是否存在显式 `localStorage` 覆盖值判断**（追踪 `limpet.font-size` 覆盖状态，仅无持久化覆盖时禁用并呈弱态；即使手动调回当前视口默认字号仍可点击清除持久化覆盖，不影响跨视口默认字号适配）；
  2. **主题行**：左「主题」 | 右一体三段 `.segmented` 滑槽（`系统` | `深色` | `浅色`）；
  3. **回滚行数区块**（上分隔线 `--limpet-divider`）：
     - 上行：左「回滚行数」（`<label>` `12px` Ink 3）+ 右紧凑数字输入框（桌面 `height: 28px; width: 5.5rem; font-size: 12px;`，触屏 `height: 36px; font-size: 16px;`）+ 精致小号「应用」按钮（桌面 `height: 28px; padding-inline: 10px; font-size: 12px;`，移除无条件 `min-height: 2.75rem` 硬撑）；
     - 下行：`11px` Ink 4 精简说明「0 表示不限（上限 100 万行）；历史过大可能影响内存与重连速度」（值为 `0` 时转 `--limpet-warn`），保留既有校验报错与保存反馈语义；
  4. **底部分隔菜单行**（上分隔线 `--limpet-divider`）：独立一条 `28px` 幽灵菜单行「`↻ 重载页面`」（`14px` 图标 + `12px` Ink 2）；
  5. 旧版 worker 不支持锁宽提示保持 `11px` Ink 4 底部轻提示。

### 4.3 移动端快速切换浮层与桌面空态

- **快速切换浮层（`.terminal-switcher`）**：套用统一浮层高程与阴影；工作区分组头 `11px` Ink 3，会话项移除 `.control` 实心灰块改为透明幽灵列表行（`12.5px` Ink 2，当前会话高亮微底 + Ink 1）；底部「返回会话列表」改为分隔线下的轻量幽灵菜单行；
- **桌面未选会话空白态（`App.vue`）**：柔和低对比图标容器（`44×44px` 圆角细边微底 + `20px` Ink 3 终端图标）+ `13px` Ink 3「选择一个会话开始」+ 轻盈次级按钮「`+ 新建会话`」。

---

## 五、PC Web 锁宽双滚动条根治与键盘横滚保留（`web/src/components/TerminalView.vue` & `web/src/style.css`）

- **彻底删除冗余的第二条滚动条与脆弱 hack**：
  - 从 `TerminalView.vue` 删除 `<div ref="rail" class="terminal-pan">` 及其响应式状态与同步函数（`rail`、`horizontalRange`、`syncRail`、`panTerminal`），保留 `syncLockedLayout()` 中的宿主宽度测量与 `followOuter()`；
  - 从 `style.css` 删除 `.terminal-pan` 全部样式、无效的 `.terminal-locked .terminal-frame::-webkit-scrollbar:horizontal { height: 0; }`、`.terminal-locked .terminal-frame { scrollbar-color: auto; }` 及 `.terminal-locked .terminal-frame` 上的 `scrollbar-gutter: stable`；
- **统一单条原生滚动条与键盘横滚契约**：
  - `.terminal-locked .terminal-frame` 保持 `overflow: auto; overscroll-behavior: contain; overflow-anchor: none; scrollbar-width: thin;` 并继承 `:root` 的深/浅 `scrollbar-color`；
  - **独立键盘横滚入口迁移**：锁宽时为 `.terminal-frame` 赋予 `:tabindex="lockedWidth ? 0 : undefined"`、`:role="lockedWidth ? 'region' : undefined"`、`:aria-label="lockedWidth ? '横向滚动终端' : undefined"` 及清晰 `:focus-visible` 焦点环；同时在 `reconcileActive()` 的桌面自动聚焦守卫中保留已落在 `terminalFrame.value` 上的焦点，确保用户 Tab 聚焦到 `.terminal-frame` 后可用左右方向键平移 `scrollLeft` 且不向 PTY 发送按键帧；
  - `.terminal-frame` 位于 `.xterm` 事件树外层，拖动其原生横向滚动条不被开启鼠标跟踪的 TUI 拦截。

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

1. `server/`、`go.mod`、`go.sum`、`~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json` 零修改；仅更新 `web/pnpm-lock.yaml`（无新增 `package-lock.json`）；
2. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`，验证 `@lucide/vue` tree-shaking 与类型零报错）及 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-019" ./server` 全部通过。

### 7.2 自动化浏览器专项验收（独立隔离临时 `LIMPET_HOME`，测完清理）

> **隔离例外说明**：为保护共享 `~/.limpet-dev`（含既有 5 个 dev worker 与 `order.json`/`settings.json`）及正式 `~/.limpet`，本轮两段 Playwright 验收均显式传入绝对路径的独立临时 `LIMPET_HOME`（如 `$PWD/.runtime/limpet-test-019`）与空闲端口，并在收尾时串行清理临时会话、普通 `kill` 停服后删除临时目录。

使用 `$PWD/.runtime/limpet-server-019`，覆盖桌面（`1440×900` 含默认 `288px` 与窄展开 `220px`，深/浅双主题）、`>= 64rem` 粗指针窄栏 `220px`，以及移动（`375×812` 与 `360×800`，`hasTouch: true`）：

3. **双滚动条根治与键盘/锁宽组合路径实证**：
   - 在禁用 `--hide-scrollbars` 的传统滚动条桌面 Chromium 中打开锁宽且远端列宽超出视口的会话，验证：
     - 页面 `.terminal-pan` 数量为 `0`；
     - 扫描活跃终端及页面所有可见元素，存在水平溢出且可横滚（`scrollWidth > clientWidth + 1` 且 `overflowX` 为 `auto`/`scroll`）的元素**恰好仅有 `.terminal-frame` 1 个**，且单独断言根滚动视口无水平溢出（`document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth + 1`）；
     - 实测鼠标拖动/平移 `.terminal-frame` 原生横滚条及在开启鼠标跟踪 TUI 下拖动有效；
     - Tab 聚焦到 `.terminal-frame` 按左右方向键可改变 `scrollLeft` 且不向 PTY 发送按键；
     - 联合复核锁宽宽屏恢复（Spec 018）、横滚后触摸选区与保活切回后的滚动/焦点；
4. **侧栏零遮挡、右键菜单与行内微按钮量化验证**：
   - 桌面 `288px` 与 `220px` 下，在**带 `done`/`working` 状态的会话行**和**无状态超长名会话行**上分别校验静默态与 hover 态：
     - `.session-menu-trigger` 尺寸 `22×22px`、透明背景、距行右边缘 `>= 4px`；
     - hover 带状态行时 `<SessionStatus>` 透明度为 `0` 且 `···` 与会话名 `getBoundingClientRect()` **零水平重叠**；hover 无状态超长名行时 `···` 与截断后的会话名**零水平重叠**；
     - 桌面右键点击会话行打开 `.action-popover`，重复右键同一行原地重定位不关闭，跨行点击/右键切换无 `InvalidStateError`、无空壳残留且视口夹逼不溢出；键盘打开菜单后移除目标行时焦点在 DOM 更新后稳定落回可用入口（不掉到 `document.body`）；
   - 工作区行：桌面 hover 浮现 `+`（`22×22px`）与 `❐`（`22×22px`）无底色纯图标且与长组名无重叠；点 `❐` 复制路径（含无 Clipboard API 降级路径）不报错并反馈 `✓`；点 `+` 弹出带「在此工作区新建」标题的菜单，验证快捷直建与「自定义新建…」预填目录打开弹窗且加载历史工作区；普通工作区之间无硬横线、临时工作区上方保留淡分隔线；
   - 移动 `375×812` 与 `360×800`（`hasTouch: true`）：工作区仅展示单个 `+`（菜单顶含路径复制），会话行 `<SessionStatus>`（含 `working 100%`）与 `···` 并排不重叠，所有行无异常换行且 `scrollWidth <= clientWidth`；`>= 64rem` 粗指针 `220px` 下零横向溢出且会话名保持可读；
5. **全局字阶、色阶、控件与工具面板量化校验**：
   - 校验侧栏弹出菜单项与 `.terminal-tools` 字段字号为 `12px`（小于会话名 `13.5px`），桌面回滚行数输入框高度 `<= 32px` 且移动端保持 `16px`；
   - 校验激活会话名与未选中会话名计算前景色不同（Ink 1 vs Ink 2），非选中 `done` 行无重绿底与通高左条，深/浅主题 4 档 Ink、激活行时间（Ink 3 对 `--limpet-control`）、浅色 `done` 与无边框命令徽章合成对比度均达标（`>= 4.5:1`）；
   - 校验 `.terminal-tools` 内含字号 `.segmented` 步进器（含「减→加回默认字号后仍可点重置清除 `localStorage` 覆盖」）、主题三段 `.segmented`、紧凑回滚行数行及底部独立「重载页面」菜单行，且容器具备非 `none` 的 `box-shadow`；
   - 校验终端右上角 3 按钮桌面 `28×28px` / 粗指针 `<= 38px` 且顶栏高度 `44px` 与侧栏顶栏横线齐平、56px 图标轨顶/底按钮为透明幽灵态；
6. **既有回归全绿**：
   - 传入 `SERVER_BIN="$PWD/.runtime/limpet-server-019"` 在独立临时 `LIMPET_HOME` 与空闲端口下跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
   - 清理临时 server、测试会话、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-019`。

### 7.3 人工视觉终验（上线前/后由用户确认）

7. 实际 PC 桌面浏览器（深/浅双主题、默认与窄侧栏、锁宽状态）与手机端核验整体视觉层次、中英文字体混排、无底色纯图标微按钮、弹出菜单小字阶与终端工具面板质感。

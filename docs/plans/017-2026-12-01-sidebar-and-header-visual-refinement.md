# Plan 017：侧边栏与终端顶栏整体视觉与交互精修

- 对应 Spec：[Spec 017](../specs/017-2026-12-01-sidebar-and-header-visual-refinement.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）及 `tests/limet-reconnect-browser-test.mjs`（仅同步 `S10` 契约）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不动 `~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：单元 1 完成图标补充与 `SessionList.vue` 的三段式结构、三通道正交绘制、共享 `···` 菜单控制器、会话详情只读弹窗及桌面直拖/移动手柄分离；单元 2 完成 `TerminalView.vue` 与 `style.css` 的终端顶栏分层精修、跨断点 `quick-switch` 收口及全局非 tooltip popover 守卫统一；单元 3 同步更新 `S10`、构建内嵌二进制并串行完成 Playwright 专项验收与 `S1–S10` 全量回归。

---

### 单元 1：侧边栏三段式重构、三通道绘制、共享 `···` 菜单与直拖排序

- **目标**：在 `AppIcon.vue`、`SessionList.vue` 与 `App.vue`（仅当侧栏有效宽度需联动关闭菜单时）中落地统一侧栏体验，彻底解决高亮截断、手柄分裂、状态/选中/排序线绘制冲突、`cwdTip` 遮挡与共享 popover 切换竞态。
- **涉及模块**：`web/src/components/AppIcon.vue`、`web/src/components/SessionList.vue`、`web/src/App.vue`（按需传 `sidebarWidth` 或通过有效布局监听收口菜单）。
- **核心边界与要求**：
  - **图标补充（`AppIcon.vue`）**：新增 `copy` 与 `info` 两个 18×18 SVG 路径（`viewBox="0 0 24 24"`）；
  - **三段式结构与幽灵按钮（`SessionList.vue`）**：
    - 顶栏仅保留 `heading "Limpet"` 与桌面收起按钮（`panelClose`，细指针默认 `opacity: 0`、悬停侧栏或 `:focus`/`:focus-visible` 为 `1`，粗指针常驻低对比可见）；移除旧 `@container` 隐藏品牌与新建文案的补丁，保留有用窄栏紧凑排版与粗指针状态降级；
    - 顶栏下方独立渲染通栏拆分主按钮「`+ 新建会话 | ▾`」（`!authExpired` 时显示）；
    - 底部固定 `<footer class="sidebar-footer">` 渲染无底色幽灵「刷新」与「浅色/深色」按钮（`!authExpired` 时显示，与 `56px` 图标轨底栏对称）；幽灵样式不覆盖无层 `display` 且显式保留 hover/active 反馈；
  - **工作区行、会话行与三通道正交绘制**：
    - 移除展开态 `cwdTip`（保持 `railTip` 完整）；
    - 工作区行整行圆角 hover 高亮，左侧单折叠箭头 + 标题；细指针展开无数字、折叠右端轻显数字并在 hover/聚焦/菜单打开时原地切为 `···`（粗指针常驻可见且与数字不重叠）；
    - 会话行移除行内「重命名」「关闭」双按钮，细指针静默态回收操作列宽度（未显示时 `opacity: 0; pointer-events: none` 不截走整行点击或起拖，保留 Tab 可达）、hover/聚焦/菜单打开时右端浮现 `···`（粗指针常规流常驻可见，`closing` 禁用入口与 `···`）；
    - **三通道分离**：左指示条独占 `::before`（覆盖未选中+有状态、选中+有状态、选中+无状态三种组合，绝不叠双左条）、排序插入线独占 `box-shadow`、扫光/呼吸独占 `.row-effect`；
  - **单一共享 `popover="auto"` 控制器与会话详情 `<dialog>`**：
    - 单个 `<div :id="actionMenuId" ref="actionMenu" popover="auto">` 承载工作区菜单（完整路径 `group.key || '~'` + 复制 + 预设新建）与会话菜单（重命名、会话详情、分隔线、红色高亮「关闭会话」，浅色配深红文字与微染危险 hover/active 底色保证全态 `>= 4.5:1`），去掉 `aria-haspopup="menu"`，使用原生按钮组与 Tab；
    - 所有 `···` 按钮以 `:popovertarget="actionMenuId"` 原生关联该浮层（避免换目标时被 light-dismiss 先关），`@click` 内 `preventDefault()` 由单一脚本处理器独占「同目标关闭 / 换目标原地切换」；`toggle` 事件按实际 `:popover-open` 状态同步目标与 `aria-expanded`；处理视口夹逼翻转、键盘打开进浮层首项与关闭焦点归还，并在滚动/排序激活/切 `isRail`/侧栏有效宽度变化/`authExpired`/移动端列表隐藏/所属组折叠/目标失效或 `closing` 时走同一关闭入口；菜单动作先取稳定 ID/key 再关浮层执行；
    - 复用 `<dialog ref="dialog">` 新增独立只读 `mode: 'details'` 分支（不落入 `create`/`rename` 表单输入框与提交），保留最后有效会话快照并在会话结束后显示「已结束」；复制助手在当前打开的 `<dialog>` 或 `popover` 容器内执行 `execCommand('copy')` 兜底，检查真实返回值并在 `finally` 清理与恢复焦点，成功才显示「已复制」；
  - **桌面直拖与移动端手柄分离**：
    - 桌面细指针（`pointerType !== 'touch'`，主指针非 `coarse` 隐藏 `.drag-handle`）支持按住普通工作区行与非 `closing` 会话行直拖（`···` 不触发）：单手势 `window` 监测 `>= 6px` 垂直位移后激活并 `setPointerCapture`，统一 `cleanup()` 覆盖松手/`pointercancel`/`lostpointercapture`/`Escape`/`blur`/源行失效/卸载；点击抑制标记保留至本次匹配的指针 `click` 消费或下一次真实 `pointerdown`（若配 `setTimeout(0)` 仅从匹配的 `pointerup` 起计时，绝不从 `Escape` 取消时起计时，且不拦键盘激活）；提交前复核源行有效；
    - 主指针粗指针（`@media (pointer: coarse)`）在工作区行（非临时组）与会话行**统一最左侧**保留轻量 `⋮⋮` 手柄（`touch-action: none` 仅限于手柄，`closing` 禁用）。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全绿。

---

### 单元 2：终端顶栏精修、跨断点 `quick-switch` 收口与全局 popover 守卫统一

- **目标**：隐藏桌面宽屏多余返回按钮、桌面标题改为纯面包屑、顶栏工具按钮幽灵化，并统一终端层对所有非 tooltip `popover` 的 `Escape`/聚焦/选区工具栏守卫。
- **涉及模块**：`web/src/components/TerminalView.vue`、`web/src/style.css`。
- **核心边界与要求**：
  - 「返回会话列表 `←`」增加 `lg:hidden`（仅 `< 64rem` 显示）；
  - 复用 `TerminalView.vue` 既有 `workspaces` 派生消歧工作区标题：`>= 64rem` 纯展示双段可截断「`工作区 / 会话名`」（无下拉箭头与按钮底框），`< 64rem` 保留可点击切换按钮与 `quick-switch`；视口跨入 `>= 64rem` 时自动关闭已打开的 `quick-switch` popover；
  - 顶栏「滚到底部」「锁定原宽」「终端工具」改为无底色幽灵态（保留 `aria-pressed="true"` 亮色与 hover/active 反馈，「重新连接」「刷新页面」保持按钮外观）；
  - 将 `TerminalView.vue` 的 `selectionEscape`、桌面 `reconcileActive` 自动聚焦与 `style.css` 的 `.terminal-canvas-toolbar` 隐藏守卫统一扩展为 `[popover]:not([role="tooltip"]):popover-open`（与 `dialog[open]` 并列），防止侧栏 `···` 菜单被终端抢 `Escape` 或抢焦点。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全绿。

---

### 单元 3：同步 `S10`、内嵌构建、Playwright 专项验收与全量回归

- **目标**：同步更新 `S10` 交互断言，以固定输出路径编译内嵌测试二进制，在 `LIMPET_HOME=~/.limpet-dev` 下串行完成 Spec 017 §6.2 专项验收与 `S1–S10` 回归。
- **涉及模块**：`tests/limet-reconnect-browser-test.mjs`（仅 `S10`）。
- **验收要点**：
  - 确认 `server/`、`go.mod`、`go.sum`、`~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json` 零修改；
  - `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-017" ./server` 全部通过；
  - 专项 Playwright 使用 `$PWD/.runtime/limpet-server-017` 覆盖 Spec 017 §6.2 全部条款（含三段结构与 `220px`/`288px`/`375px` 双主题零溢出、收起按钮静默与悬停/聚焦浮现、工作区整行高亮与折叠数字/悬停 `···` 原地切换、共享菜单同目标切换/换目标原地直切/自动关闭/焦点与终端 `Escape` 协同、三通道绘制验证左条与排序线共存、会话详情结束快照与复制、**在排序子用例中拦截 `GET/PUT /api/order` 且用两个非 `/tmp` 普通组**验证桌面直拖与按住鼠标时按 `Escape` 取消再松手不误触/不吞下次点击、移动粗指针统一左置手柄与可见 `···`、桌面顶栏无返回且纯面包屑、窄屏保留返回与 `quick-switch` 跨断点自动关闭、以及 `56px` 图标轨回归）；
  - 更新 `tests/limet-reconnect-browser-test.mjs` `S10`（`aside` 内精确「新建会话」、区分行入口与 `···` 触发器、共享菜单内完成重命名/关闭并校验关闭中禁用双入口），清理专项会话并普通 `kill` 停服后，传 `SERVER_BIN="$PWD/.runtime/limpet-server-017"` 跑通 `S1–S10`；
  - 普通 `kill` 收尾，清理临时脚本与 `.runtime/limpet-server-017`（保留正式 `~/.limpet` 与历史 handoff），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **视觉与绘制通道全局正交**：展开态与 `56px` 图标轨上下对称；会话行左指示条（`::before`）、排序插入线（`box-shadow`）、状态动效（`.row-effect`）三通道完全分离互不覆盖。
2. **共享 Top Layer 统一守卫**：侧栏单共享 `popover="auto"` 通过 `popovertarget` + 脚本独占控制实现同目标关闭与换目标不闪断，并与终端全局 `Escape`/聚焦/选区工具栏共用非 tooltip `:popover-open` 守卫，所有入口失效条件统一收口。
3. **直拖与点击正交、桌面与触屏清晰分层**：桌面细指针经单手势 `6px` 阈值与绑定到本次手势的指针 `click` 抑制实现直拖；主指针粗指针经统一左置手柄隔离原生滚屏（不为触屏笔记本污染桌面静默态）。

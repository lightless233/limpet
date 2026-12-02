# Spec 017：侧边栏与终端顶栏整体视觉与交互精修

- 日期：2026-12-01
- 状态：已实施并上线验收通过（`bfd0e50`，后续视觉精修见 Spec 019）
- 关联与范围：
  - 纯前端与既有回归对齐（`web/`、`tests/limet-reconnect-browser-test.mjs` 仅同步 `S10` 新菜单交互）；**零后端改动**：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，不修改共享开发 home 的 `~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json`；
  - 保留既有 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 工作区分组/排序/预设新建、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) Harness 状态感知与提示、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏自由调宽（`220–480px`）与 `56px` 图标轨、以及 [Spec 016](016-2026-12-01-session-keepalive-pool.md) 6 会话保活池的全部契约。
- 代码实况基线（编写与核对）：
  - `web/src/components/SessionList.vue` 当前展开态顶栏塞入 5 个带灰底的 `.control` 按钮，与 56px 图标轨底栏位置不对称；工作区行 hover 高亮仅作用于左半按钮 `.workspace-toggle`，右端堆砌 `数量 + ∨ + ⋮⋮ + +`，悬停工作区名弹出的 `cwdTip` 黑条会遮挡组内首条会话；会话行 `⋮⋮` 在左而工作区 `⋮⋮` 在右，选中态常驻显示「重命名」「关闭」两个图标按钮；且 `.session-row-active`、`.session-row[data-session-status]` 与 `.drag-target-before/after` 当前共用 `box-shadow` 通道存在互相覆盖；
  - `web/src/components/TerminalView.vue` 与 `web/src/style.css` 当前全局 `Escape`、自动聚焦与画布选区工具栏守卫仅识别 `dialog[open]` 与 `.terminal-popover:popover-open`；终端顶栏在 PC 宽屏（`>= 64rem`）仍渲染移动端「返回会话列表 `←`」与带下拉箭头的切换按钮，右侧 3 个工具按钮带实心灰底；
  - `tests/limet-reconnect-browser-test.mjs` 的 `S10` 直接断言侧栏精确按钮名 `"新建"` 及会话行内 `[title="重命名"]` / `[title="关闭"]`，须随本轮交互改版同步更新；`S4` 依赖 `heading "Limpet"` 与 `authExpired` 下的「刷新页面」按钮，保持完全兼容。

## 目标

以「**静默阅读、悬停出操作、整行统一语法、展开与图标轨上下对称**」为统一视觉原则，重整会话侧边栏（顶栏、主新建动作、工作区分组行、会话行、底栏）与桌面终端顶栏，消除控件堆砌、高亮截断、手柄分裂、绘制通道冲突与浮条遮挡，同时保持 `220–480px` 桌面窄宽与移动端触屏的良好可用性。

## 一、侧边栏三段式结构（展开态，桌面与移动端统一）

展开态（`!isRail`，覆盖 `>= 64rem` 桌面展开态与 `< 64rem` 移动端列表）统一采用与 `56px` 图标轨完全对称的「顶栏 + 主动作 + 滚动列表 + 底栏」结构：

### 1.1 极净顶栏

- **左侧**：保留 `<h1>` 品牌标识（`>_` 图标 + `Limpet` 文字，兼容 `S4` `heading "Limpet"`）；因顶栏不再堆砌工具按钮，拖窄至 `220px` 时始终完整显示品牌文字（移除旧版 `@container (max-width: 244px)` 隐藏品牌文案的补丁，保留有效的列表紧凑排版规则与粗指针窄宽状态文案降级）。
- **右侧**：仅在桌面宽屏（`>= 64rem`，`lg:inline-flex`）放 1 个「收起侧边栏」幽灵图标按钮（`panelClose`，`aria-label="收起侧边栏"`，保留 Spec 015 切换后的焦点转移）：
  - 主指针为细指针（`@media (hover: hover) and (pointer: fine)`）：默认 `opacity: 0` 静默隐藏，悬停侧边栏（`.session-list:hover`）或聚焦（`:focus` / `:focus-visible`）时平滑浮现（`opacity: 1`）；
  - 主指针为粗指针（`@media (pointer: coarse)`）：保持低对比度常驻可见，不依赖悬停。

### 1.2 通栏主新建动作条

- 位于顶栏下方、`!authExpired` 时固定展示（不随列表滚动）：1 条柔和底色与细边框的通栏拆分按钮：
  - 左半边主按钮（`flex-1`）：`<AppIcon name="add" /> 新建会话`（点击调用 `openCreate()`）；
  - 右半边预设触发器：`▾`（`aria-label="更多新建选项"`，点击弹出既有 `presetMenu` 预设列表：`Shell` / `Codex` / `Agy`）。
- 在 `220px` 窄栏与移动端均单行展示、零溢出、无需视觉隐藏文字（移除旧版 `@container (max-width: 270px)` 隐藏「新建」文案的补丁）。

### 1.3 底部固定全局工具栏

- 位于列表底部、`!authExpired` 时固定展示（顶部分隔线 `--limpet-line`，与 `56px` 图标轨底栏 100% 位置对称）：
  - 左：无底色幽灵按钮「`<AppIcon name="refresh" /> 刷新`」（`aria-label="刷新列表"`，`:disabled="refreshing"`，刷新中图标旋转）；
  - 右：无底色幽灵按钮「`<AppIcon :name="sun|moon" /> 浅色 / 深色`」（保留 `aria-label="切换浅色模式" | "切换深色模式"`）。
- `authExpired` 状态时隐藏主新建动作条与底栏，中间区域继续展示「登录已失效」与「刷新页面」按钮（兼容 `S4`）。

### 1.4 幽灵按钮与 CSS 级联规范

- 幽灵按钮样式不得在无层 CSS 中重设 `display`（确保 Tailwind v4 `@layer utilities` 的 `lg:hidden`、`hidden lg:inline-flex` 等响应式显隐永远生效），且必须显式定义 `:hover` / `:active` 背景与前景色，避免 `background: transparent` 压掉 `.control` 的交互反馈。

## 二、工作区分组行、会话行与共享操作菜单

### 2.1 工作区分组行（`.workspace-heading`）

- **整行统一高亮**：悬停圆角底色与过渡统一施加在整行容器 `.workspace-heading` 上（而非内部左半按钮），消除左右高亮截断感；移除展开态的旧 `cwdTip` 悬停黑条（保留图标轨 `railTip` 完整可用），彻底避免遮挡组内首条会话。
- **精简信息布局**：
  - **左侧**：统一使用单个紧凑折叠箭头（`down` 旋转动画：展开 `0deg`，收起 `-90deg`），不再与文件夹图标双重堆砌；紧接 `<bdi dir="ltr">` 工作区标题（单行省略）；
  - **右侧稳定槽位**：
    - 主指针为细指针：展开静默态不显示数字；**仅折叠时**在右端以低饱和 `tabular-nums` 轻显会话数（如 `2`）；整行 hover、`:focus-within` 或本组菜单打开时，右端原地切换为 **1 个 `···` 幽灵图标按钮**（`more` 图标，`aria-label="工作区操作：<组名>"`，`:aria-expanded`，不使用承诺 ARIA 方向键导航的 `aria-haspopup="menu"`；创建中显示旋转 `refresh` 图标并禁用），零布局跳动；
    - 主指针为粗指针（`@media (pointer: coarse)`）：`···` 按钮保持低对比度常驻可见，折叠时数字独立排在 `···` 左侧不重叠。

### 2.2 会话行（`.session-row`）与三通道正交绘制

- **静默态全宽阅读与右端 `···` 触发器**：
  - 彻底移除行内常驻的「重命名 `✎`」与「关闭 `✕`」双按钮；**选中态（active）与静默态均不展示行内操作按钮**；
  - 主指针为细指针下，静默态回收操作列宽度（会话名与 Harness 状态享受整行完整宽度）；未悬停/未聚焦/未打开菜单时 `···` 按钮 `opacity: 0` 且 `pointer-events: none`（不截走空白热区的点击或起拖，保留 Tab 可达）；整行 hover、`:focus-within` 或本行菜单打开时，右端浮现 **1 个 `···` 幽灵图标按钮**（`opacity: 1; pointer-events: auto`，贴右定位并带行底色微衬，零抖动；`aria-label="会话操作：<会话名>"`，`:aria-expanded`，`:disabled="closing.has(s.id)"`）；主指针为粗指针下 `···` 保持常规流低对比度常驻可见不遮字。
- **三通道正交绘制（彻底消除状态条、选中条与排序线互相覆盖）**：
  1. **左指示条独占 `::before` 伪元素**（不再使用 `box-shadow` 画左条）：
     - **未选中 + 有 Harness 状态**：`::before` 画 Spec 012 全高 `3px` 状态色条（`--limpet-status-color`）；
     - **选中 + 有 Harness 状态**：`::before` 画上下内缩 `6px`、宽 `3px` 圆角短条（`--limpet-status-color`），保留选中染色底色与 `.row-effect` 动效；
     - **选中 + 无状态**：`::before` 画上下内缩 `6px`、宽 `3px` 圆角短条（`--limpet-accent`）；
     - **未选中 + 无状态**：无 `::before`。
  2. **排序插入线独占 `box-shadow`**（`.drag-target-before` / `.drag-target-after`），在任何选中态与 Harness 状态行上均清晰可见不被覆盖；
  3. **扫光/呼吸动效独占 `.row-effect`**（行内 `isolation: isolate` 下层绘制，保留 `prefers-reduced-motion` 行为）。

### 2.3 共享操作浮层（`popover="auto"`）与会话详情 `<dialog>`

- **单一共享 `popover="auto"` 控制器（原生 `popovertarget` 关联 + 脚本独占切换）**：
  - 全侧栏共用 **1 个** `<div :id="actionMenuId" ref="actionMenu" popover="auto">` 浮层承载工作区菜单与会话菜单（普通按钮组与原生 Tab 顺序，非 ARIA `role="menu"`）；所有工作区与会话行的 `···` 按钮均通过 `:popovertarget="actionMenuId"` 原生关联到该浮层（让浏览器识别为合法 invoker，避免从 A 行切点 B 行时触发原生 light-dismiss 提前关浮层），并在 `@click` 中调用 `event.preventDefault()` 取消默认 toggle，由单一脚本处理器独占控制：
    - **同目标关闭 / 换目标原地切换**：命中当前已打开的同一目标时调用 `hidePopover()` 关闭；未打开或切换至另一行时原地更新目标内容与定位，仅在未打开时调用 `showPopover()`；
    - **单一同步与入口失效收口**：监听原生 `toggle` 事件时以实际 `:popover-open` 状态为准清理目标、行高亮与 `aria-expanded`（避免迟到关闭事件误清刚打开的新目标）；保留原生外点关闭与 `Escape`，并在列表滚动、排序拖拽激活、切换 `isRail`、侧栏有效宽度变化（覆盖拖拽与键盘步进调宽）、鉴权失效（`authExpired`）、移动端切入终端导致列表隐藏、所属工作区折叠、或目标会话消失/进入 `closing` 时统一调用同一关闭入口；
    - **定位与焦点**：打开时相对触发按钮做视口边界夹逼与上下翻转定位；键盘打开菜单时将焦点移入浮层首个可操作控件，后续沿用原生 Tab 顺序；通过 `Escape` 关闭浮层或关闭 `<dialog>` 后将焦点交还给仍存活的原 `···` 触发按钮（或回退到可用入口）；
    - **跨组件 Top Layer 守卫统一**：将 `TerminalView.vue` 的全局 `Escape`（`selectionEscape`）、桌面自动聚焦（`reconcileActive`）与 `style.css` 的画布选区工具栏隐藏规则统一扩展为识别所有非 tooltip 的打开态 `popover`（如 `[popover]:not([role="tooltip"]):popover-open`），防止终端选区先吞 `Escape`、终端就绪抢走菜单焦点或选区工具栏压在菜单上方。
- **工作区菜单内容**：
  1. 完整路径展示区（等宽字体展示 `group.key || '~'`，安全换行）+ 一键「复制」按钮；
  2. 分隔线；
  3. 在此新建会话：`Shell`、`Codex`、`Agy` 预设项（先捕获稳定 `groupKey` 再关浮层并执行创建，保留既有 `flag` 说明）。
- **会话菜单内容**：
  1. **重命名**（`edit` 图标）：捕获稳定 `sessionId`、关浮层并打开既有重命名 `<dialog>`；
  2. **会话详情**（`info` 图标）：捕获稳定 `sessionId`、关浮层并打开「会话详情」`<dialog>`；
  3. 分隔线；
  4. **关闭会话**（`close` 图标，危险操作高亮：深色使用 `--limpet-danger`，浅色使用深红文字色与微染危险 hover/active 底色，确保静默、hover 与按下态均满足 `>= 4.5:1` 对比度）：捕获稳定 `sessionId`、关浮层并打开既有「关闭会话」二次确认 `<dialog>`（默认焦点仍在「取消」按钮）。
- **会话详情 `<dialog>` 与真实结果复制**：
  - 复用既有 `<dialog ref="dialog">`，作为**独立只读分支**（不落入 `create`/`rename` 表单输入框与提交逻辑）：以 `<dl>` 展示实时会话名、当前状态、工作目录（`cwd || '~'`）+ 复制按钮、命令/Harness、创建时间、会话 ID + 复制按钮，底部单个「关闭」按钮收尾；
  - **打开期间会话结束容错**：按 ID 追踪当前会话并保留最后一份有效快照；若弹窗打开期间会话结束，保留最后快照并显示「已结束」状态不报错；
  - **真实结果复制反馈**：点击复制优先调用 `navigator.clipboard.writeText()`；不可用或拒绝时在当前打开的 `<dialog>` 或 `popover` 容器内创建临时 textarea 执行 `document.execCommand('copy')`（返回 `false` 视为失败），`finally` 清理 textarea 并恢复焦点；仅确认成功后短暂显示「已复制」（约 `1.2s`），失败显示「复制失败」。

### 2.4 桌面直拖排序与移动端触控手柄

- **桌面细指针（`pointerType !== 'touch'`，且主指针非 `coarse` 时隐藏 `.drag-handle`）**：
  - 工作区行主体（`TEMP_WORKSPACE_KEY` 除外，组内会话仍可排序）与非 `closing` 会话行主体支持鼠标左键/笔直拖排序（`···` 按钮不触发拖拽）；
  - **单一手势与清理契约**：同一时刻只追踪一个主指针手势；`pointerdown` 后先在 `window` 监听 `pointermove`/`pointerup`/`pointercancel`/`blur`，仅垂直位移越过 `6px` 阈值后才激活拖拽态并 `setPointerCapture`（同时监听 `Escape` 与 `lostpointercapture`）；上述任一终止事件、主键松开、源行失效或组件卸载均走同一 `cleanup()` 清理；提交排序前复核源行仍存在且未进入 `closing`；
  - **安全单次点击抑制**：仅在本次手势真正进入拖拽态（完成或取消）时记录当前手势的点击抑制标记；**按 `Escape` 或失捕获取消拖拽时立即清理拖拽态与捕获，但点击抑制标记保留至本次匹配的指针 `click` 消费或下一次真实 `pointerdown` 清除（若配合零延时 `setTimeout(0)` 兜底，仅从匹配的 `pointerup` 起计时，绝不从 `Escape` 取消时起计时）**，既保证「拖后按 `Escape` 仍按住鼠标再松手」不误触折叠/切换，又绝不误吞下一次合法点击或键盘 `Enter`/`Space` 激活。
- **移动端 / 主指针粗指针（`@media (pointer: coarse)`）**：
  - 在工作区行（非临时组）与会话行**统一最左侧**保留轻量 `⋮⋮` 拖动手柄（`touch-action: none` 仅限于手柄自身；`closing` 会话禁用手柄起拖），不干扰原生纵向滚动。
- **全局权衡（明确记录）**：不采用 `@media (any-pointer: coarse)` 在触屏笔记本上强行常驻显示触控手柄与 `···` 按钮，以保证 PC 桌面端静默清爽的全局视觉体验；触屏笔记本使用鼠标/触控板直拖排序，触控点按仍可正常展开工作区与切换会话，操作菜单可通过鼠标或键盘进入。

## 三、桌面与移动端终端顶栏精修（`TerminalView.vue`）

- **PC 宽屏隐藏返回按钮**：`<button aria-label="返回会话列表">` 增加 `lg:hidden`，仅 `< 64rem` 窄屏/移动端显示；`>= 64rem` 桌面双栏隐藏该按钮（移动端返回列表与 Spec 016 保活池零回归）。
- **标题区按断点分层与跨断点清理**：
  - **PC 宽屏（`>= 64rem`）**：左侧渲染纯展示面包屑标题（非按钮、无下拉箭头、无灰底），两段均可弹性收缩并单行截断：`工作区名 / 会话名`（工作区名复用 `TerminalView.vue` 已有的 `workspaces` 消歧标题并以 `--limpet-muted` 呈现；无归属时仅展示 `sessionName`）；
  - **移动 / 窄屏（`< 64rem`）**：保留既有可点击切换按钮与 `quick-switch` 弹窗；
  - **跨断点收口**：视口跨越进入 `>= 64rem` 时自动关闭可能仍打开的 `quick-switch` popover，避免孤立浮层留在 Top Layer 触发 `:popover-open` 守卫。
- **右侧工具按钮幽灵化**：「滚到底部」「锁定原宽」「终端工具」三个图标按钮默认无底色幽灵态，hover/active 亮起柔和底色，「锁定原宽」`aria-pressed="true"` 保留 `--limpet-accent` 高亮；错误/失效态的「重新连接」「刷新页面」保持清晰按钮外观（兼容 `S4`）。

## 四、56px 图标轨保持不变

- `isRail === true` 的首标、状态双通道、跨缝悬停浮卡 `railTip` 与底栏（刷新 + 深浅色）保持 Spec 015 既定行为不变；移除展开态 `cwdTip` 不得影响 `railTip`。

## 五、非目标

- 修改 Go 后端（`server/`、`go.mod`、`go.sum`）或新增任何 API 字段；
- 在触屏笔记本（主指针 `fine`）上展示移动端常驻触控手柄与常驻 `···`；
- 在本轮加入批量关闭工作区或工作区级别设置等新后端功能；
- 未获用户明确指示前执行 `git push` 或 `./deploy/install.sh`。

## 六、验收标准

### 6.1 构建、单测与零后端改动

1. `server/`、`go.mod`、`go.sum`、`~/.limpet-dev/settings.json` 与 `~/.limpet-dev/order.json` 零修改；
2. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-017" ./server` 全部通过。

### 6.2 自动化浏览器专项验收（`LIMPET_HOME=~/.limpet-dev`）

3. 使用 `$PWD/.runtime/limpet-server-017`，在桌面宽屏（`1440×900`、默认 `288px` 与窄展开 `220px`）与移动视口（`375×812`，`hasTouch: true`）下验证：
   - **侧栏三段结构与零溢出**：展开态顶栏仅含 `heading "Limpet"` 与桌面收起按钮（细指针静默 `opacity: 0`，悬停侧栏或 `:focus-visible` 为 `1`）；主新建拆分条「新建会话 + ▾」独立成行可开新建弹窗与预设菜单；刷新与主题切换在底栏；`220px`、`288px` 与 `375px` 及深/浅双主题下零横向溢出（`scrollWidth <= clientWidth`）；
   - **工作区行与共享 `···` 菜单**：整行 hover 高亮覆盖整行；左侧仅单折叠箭头；展开不显示数量、折叠右端轻显数字，hover 原地切换为 `···`；无旧 `cwdTip` 遮挡首条会话；验证共享菜单「同按钮再点关闭、点另一行直接切换、外点/`Escape`/滚动/调宽关闭、焦点归还与终端 `Escape` 不抢占」；工作区菜单内复制路径反馈正确、预设新建成功；
   - **会话行三通道绘制与 `···` 菜单**：选中态与静默态均不常驻显示重命名/关闭；验证「选中+有状态」「未选中+有状态」「选中+无状态」三种左条与排序插入线同时可见互不遮盖；菜单「重命名」「会话详情（含会话结束快照与路径/ID 复制）」「关闭会话（浅色对比度达标，弹确认窗焦点在取消，关闭中禁用行入口与 `···`）」全部通过；
   - **桌面直拖与取消 + 排序写隔离**：**在排序子用例中拦截 `GET/PUT /api/order`**（保护 `~/.limpet-dev/order.json`，并使用两个非 `/tmp` 普通工作区），验证桌面细指针无可见 `⋮⋮` 手柄，直拖工作区与会话可提交正确排序且**松手不误触发折叠/切换**、短按单击正常、**拖拽中仍按住鼠标时按 `Escape` 取消后再松手**不提交且不误触发折叠/切换、也不吞下一次正常点击；移动粗指针保留统一左置 `⋮⋮` 手柄与可见 `···`；
   - **桌面与窄屏终端顶栏**：`>= 64rem` 隐藏返回按钮、纯展示可截断的「`工作区 / 会话名`」、幽灵工具按钮 hover 正常；`< 64rem` 保留返回按钮与 `quick-switch`（含返回再进零新增 WS 兼容 Spec 016），并在打开 `quick-switch` 时拉宽跨越 `>= 64rem` 验证其自动关闭；
   - **56px 图标轨回归**：收起/展开焦点转移、首标、状态、`railTip` 与底栏均无回归。

### 6.3 既有回归同步与收尾

4. 同步更新 `tests/limet-reconnect-browser-test.mjs` 的 `S10`（在 `aside` 内精确点击「新建会话」，用行入口与精确 `···` 触发器定位会话，在共享 popover 内完成重命名/关闭并验证关闭期间禁用本行入口与 `···` 按钮、其他行可用），传入 `SERVER_BIN="$PWD/.runtime/limpet-server-017"` 跑通全部 `S1–S10`；
5. 普通 `kill` 收尾停服，清理本轮测试会话、临时脚本与 `.runtime/limpet-server-017`（不触碰正式 `~/.limpet` 与历史 `.runtime/handoff-20261126-2007-limpet-post-spec007.md`）。

### 6.4 人工观感确认（自动化通过后由用户确认）

6. 实际 PC 桌面浏览器（深/浅双主题、默认 `288px` 与窄展开 `220px`）核验侧栏三段比例、短竖条与状态叠加质感、悬停浮现节奏、菜单层级及桌面终端顶栏观感。

# Spec 017：侧边栏与终端顶栏整体视觉与交互精修

- 日期：2026-12-01
- 状态：定稿（可实施）
- 关联与范围：
  - 纯前端与既有回归对齐（`web/`、`tests/limet-reconnect-browser-test.mjs` 仅同步 `S10` 新菜单交互）；**零后端改动**：不修改 `server/`、`go.mod`、`go.sum` 及任何 HTTP / WebSocket 协议，不修改 `~/.limpet-dev/settings.json`；
  - 保留既有 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md) 工作区分组/排序/预设新建、[Spec 012](012-2026-11-30-harness-status-and-attention-indicators.md) Harness 状态感知与提示、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏自由调宽（`220–480px`）与 `56px` 图标轨、以及 [Spec 016](016-2026-12-01-session-keepalive-pool.md) 6 会话保活池的全部契约。
- 代码实况基线（编写与核对）：
  - `web/src/components/SessionList.vue` 当前展开态顶栏塞入 5 个带灰底的 `.control` 按钮（刷新、主题、新建+下拉、收起），与 56px 图标轨底栏位置不对称；工作区行 hover 高亮仅作用于左半按钮 `.workspace-toggle`，右端堆砌 `数量 + ∨ + ⋮⋮ + +`，悬停工作区名弹出的 `cwdTip` 黑条会遮挡组内首条会话；会话行 `⋮⋮` 放在最左而工作区 `⋮⋮` 在右，且选中态常驻显示「重命名」「关闭」两个图标按钮、左侧 `inset 2px` 竖线沿圆角产生毛刺；
  - `web/src/components/TerminalView.vue` 顶栏在 PC 宽屏（`>= 64rem`）仍渲染移动端语义的「返回会话列表 `←`」按钮与带下拉箭头的切换按钮，右侧 3 个工具按钮带实心灰底；`TerminalView.vue` 已通过 `groupSessions(props.sessions, props.order)` 计算出与侧栏完全一致的消歧工作区标题；
  - `tests/limet-reconnect-browser-test.mjs` 的 `S10` 直接断言侧栏精确按钮名 `"新建"` 及会话行内 `[title="重命名"]` / `[title="关闭"]`，须随本轮交互改版同步更新；`S4` 依赖 `heading "Limpet"` 与 `authExpired` 下的「刷新页面」按钮，保持完全兼容。

## 目标

以「**静默阅读、悬停出操作、整行统一语法、展开与图标轨上下对称**」为统一视觉原则，重整会话侧边栏（顶栏、主新建动作、工作区分组行、会话行、底栏）与桌面终端顶栏，消除控件堆砌、高亮截断、手柄分裂与遮挡问题，同时保持 `220–480px` 桌面窄宽与移动端触屏的良好可用性。

## 一、侧边栏三段式结构（展开态，桌面与移动端统一）

展开态（`!isRail`，覆盖 `>= 64rem` 桌面展开态与 `< 64rem` 移动端列表）统一采用与 `56px` 图标轨完全对称的「顶栏 + 主动作 + 滚动列表 + 底栏」结构：

### 1.1 极净顶栏

- **左侧**：保留 `<h1>` 品牌标识（`>_` 图标 + `Limpet` 文字，兼容 `S4` `heading "Limpet"`）；因顶栏不再堆砌工具按钮，即使拖窄至 `220px` 也始终完整显示品牌文字（移除旧版 `@container (max-width: 244px)` 隐藏品牌文案的补丁）。
- **右侧**：仅在桌面宽屏（`>= 64rem`，`lg:inline-flex`）放 1 个「收起侧边栏」幽灵图标按钮（`panelClose`，`aria-label="收起侧边栏"`，保留 Spec 015 切换后的焦点转移）：
  - 桌面细指针（`@media (hover: hover) and (pointer: fine)`）：默认 `opacity: 0` 静默隐藏，当鼠标悬停在侧边栏（`.session-list:hover`）或该按钮键盘聚焦（`:focus-visible`）时平滑浮现（`opacity: 1`）；
  - 粗指针宽屏（`@media (pointer: coarse)`）：保持低对比度常驻可见，不依赖悬停。

### 1.2 通栏主新建动作条

- 位于顶栏下方、`!authExpired` 时固定展示（不随列表滚动）：1 条柔和底色与细边框的通栏拆分按钮：
  - 左半边主按钮（`flex-1`）：`<AppIcon name="add" /> 新建会话`（点击调用 `openCreate()`）；
  - 右半边预设触发器：`▾`（`aria-label="更多新建选项"`，点击弹出既有 `presetMenu` 预设列表：`Shell` / `Codex` / `Agy`）。
- 在 `220px` 窄栏与移动端均单行展示、零溢出、无需视觉隐藏文字（移除旧版 `@container (max-width: 270px)` 隐藏「新建」文案的补丁）。

### 1.3 底部固定全局工具栏

- 位于列表底部、`!authExpired` 时固定展示（顶部分隔线 `--limpet-line`，与 `56px` 图标轨底栏 100% 位置对称）：
  - 左：无底色幽灵按钮「`<AppIcon name="refresh" /> 刷新`」（`aria-label="刷新列表"`，`:disabled="refreshing"`，刷新中图标旋转）；
  - 右：无底色幽灵按钮「`<AppIcon :name="sun|moon" /> 浅色 / 深色`」（显示当前点击可切换的目标模式文字，保留 `aria-label="切换浅色模式" | "切换深色模式"`）。
- `authExpired` 状态时隐藏主新建动作条与底栏，中间区域继续展示「登录已失效」与「刷新页面」按钮（兼容 `S4`）。

## 二、工作区分组行与会话行统一交互语法

### 2.1 工作区分组行（`.workspace-heading`）

- **整行统一高亮**：悬停圆角底色与过渡统一施加在整行容器 `.workspace-heading` 上（而非内部左半按钮），消除左右高亮截断感；移除工作区名上的旧 `cwdTip` 悬停黑条，彻底避免遮挡组内首条会话。
- **精简信息布局**：
  - **左侧**：统一使用单个紧凑折叠箭头（`down` 旋转动画：展开 `0deg`，收起 `-90deg`），不再与文件夹图标 `folder`/`folderOpen` 双重堆砌；紧接 `<bdi dir="ltr">` 工作区标题（单行省略）；
  - **右侧单一槽位（原地切换、零布局抖动）**：
    - 静默态：**展开时不显示数量数字**；**仅折叠时**在右端以低饱和 `tabular-nums` 轻显该组会话数（如 `2`）；
    - 交互态（整行 hover、键盘 `:focus-within`、或本组菜单打开中）：右端原地浮现 **1 个 `···` 幽灵图标按钮**（`more` 图标，`aria-label="工作区操作：<组名>"`，`aria-haspopup="menu"`，`:aria-expanded`；正在创建时显示旋转 `refresh` 图标并禁用），替换掉静默态的折叠数字；移动端粗指针下 `···` 按钮保持低对比度常驻可见（折叠时数字排在 `···` 左侧或紧邻，不重叠）。
- **工作区 `···` 菜单（共享原生 `popover="auto"`）**：
  - 点击 `···` 在按钮附近弹出紧凑工作区浮层（视口边界夹逼、底部空间不足向上翻转，再次点击同一按钮切换关闭；滚动列表、按 `Escape`、切 `isRail`、开始拖拽或调宽侧栏时自动关闭）：
    1. **完整路径区**：以等宽字体展示完整工作目录（`group.key || '~'`，长路径安全换行）并配一键「复制」图标按钮（复用含 `<dialog>` / `popover` 安全的 clipboard + `execCommand` 兜底，复制后按钮原地短暂反馈「已复制」/ 勾选态约 `1.2s`）；
    2. 分隔线；
    3. **在此新建会话**：直接列出 `Shell`、`Codex`、`Agy` 预设项（保留既有 `flag` 次级说明），点击即在该工作区创建并打开会话（保持 2 步直达，不额外跳弹窗）。

### 2.2 会话行（`.session-row`）

- **静默态与选中态零常驻操作按钮**：
  - 彻底移除行内常驻的「重命名 `✎`」与「关闭 `✕`」两个按钮；**选中态（active）同样不展示操作按钮**，把完整水平宽度还给会话名与 Harness 状态徽标；
  - **精致选中指示条**：将选中态左侧沿圆角弯曲的 `box-shadow: inset 2px 0 0` 改为 `::before` 伪元素居中圆角短竖条（宽 `3px`、上下各内缩 `6px`、圆角 `999px`、`background: var(--limpet-accent)`；存在 Spec 012 `data-session-status` 时按既有语义使用 `--limpet-status-color`），消除圆角边缘毛刺；
  - **右侧单 `···` 触发器**：整行 hover、键盘 `:focus-within`、或本行菜单打开中时右端浮现 **1 个 `···` 幽灵图标按钮**（`aria-label="会话操作：<会话名>"`，`aria-haspopup="menu"`，`:aria-expanded`，`:disabled="closing.has(s.id)"`）；移动端粗指针下保持低对比度常驻可见。
- **会话 `···` 菜单（与工作区菜单共用单个 `<div popover="auto">` 浮层）**：
  - 菜单项严格按以下结构呈现（打开期间对应行保持高亮与 `···` 可见；目标会话消失或进入 `closing` 时自动关闭菜单）：
    1. **重命名**（`edit` 图标）：关闭菜单并打开既有重命名 `<dialog>`；
    2. **会话详情**（`info` 图标）：关闭菜单并打开紧凑「会话详情」`<dialog>`（复用既有 `<dialog ref="dialog">`，以 `<dl>` 展示实时会话名、当前状态、工作目录 + 一键复制、命令/Harness、创建时间、会话 ID + 一键复制；会话在弹窗打开期间结束时安全回退展示「已结束」快照不报错；单个「关闭」按钮收尾，支持 `Escape` 与点遮罩关闭）；
    3. 分隔线；
    4. **关闭会话**（`close` 图标，使用 `--limpet-danger` 红色高亮文字与图标警示高危操作）：关闭菜单并打开既有「关闭会话」二次确认 `<dialog>`（默认焦点仍在「取消」按钮）。

### 2.3 桌面直拖排序与移动端触控手柄分离

- **桌面细指针（`pointerType !== 'touch'`）**：
  - **彻底移除桌面端常驻的 `⋮⋮` 拖动手柄列**（工作区行与会话行左侧边缘完全利落对齐，为窄栏多腾出 ~20px 空间）；
  - 支持直接按住**工作区行主体**（`TEMP_WORKSPACE_KEY` 除外）或**会话行主体**（`closing` 禁用行除外）垂直拖动排序：
    - 仅在 `pointerdown`（主指针鼠标左键）后于 `window` 监听 `pointermove`，垂直位移越过 `6px` 阈值后才正式进入拖拽态并 `setPointerCapture`，松手提交排序（`PUT /api/order`）；
    - **点击与拖拽零冲突**：未越过 `6px` 时按普通点击正常展开/折叠或切会话；一旦进入拖拽态并完成拖拽，必须拦截本次 `pointerup` 紧随产生的单次 `click` 事件，避免拖完工作区顺带误折叠、或拖完会话顺带误切换；点击右端 `···` 按钮不触发行拖拽；按 `Escape`、`pointercancel` 或组件卸载时安全取消拖拽。
- **移动端 / 粗指针（`@media (pointer: coarse)`）**：
  - 保留左侧统一对齐的轻量 `⋮⋮` 拖动手柄（工作区行与会话行**统一置于最左侧**，不再一左一右；`touch-action: none` 仅限于手柄自身），防止触摸排序与列表纵向原生滚动冲突。

## 三、桌面与移动端终端顶栏精修（`TerminalView.vue`）

- **PC 宽屏隐藏返回按钮**：`<button aria-label="返回会话列表">` 仅在 `< 64rem` 窄屏/移动端显示（`lg:hidden`）；`>= 64rem` 桌面双栏隐藏该按钮，消除双栏下的多余控件（移动端返回列表与 Spec 016 保活池行为保持 100% 不变）。
- **标题区按断点区分**：
  - **PC 宽屏（`>= 64rem`）**：左侧渲染纯展示面包屑标题（非按钮、无下拉箭头 `▾`、无按钮底框）：`<span class="text-[var(--limpet-muted)]">{{ workspaceTitle }}</span><span class="text-[var(--limpet-muted)]">/</span><span class="font-semibold">{{ sessionName }}</span>`（若尚无工作区归属则仅展示 `sessionName`），直接复用 `TerminalView.vue` 内已有的 `workspaces` 消歧标题，不新增 `App.vue` prop；
  - **移动 / 窄屏（`< 64rem`）**：保持既有可点击切换按钮（`sessionName` + `▾` 弹出快速切换列表 `quick-switch`）。
- **右侧工具按钮幽灵化**：终端顶栏的「滚到底部」「锁定原宽」「终端工具」三个图标按钮默认无底色（`background: transparent`，`color: var(--limpet-muted)`），hover / active 时呈现柔和底色与正文色；「锁定原宽」激活态（`aria-pressed="true"`）保留 `--limpet-accent` 高亮与微染底色；错误/失效态的「重新连接」「刷新页面」保持清晰可读按钮外观（兼容 `S4`）。

## 四、56px 图标轨保持不变

- `isRail === true` 的全部交互、首标、状态双通道、跨缝悬停浮卡 `railTip` 与底栏（刷新 + 深浅色）保持 Spec 015 既定行为不变；注意移除展开态 `cwdTip` 后，`railTip` 生命周期需保持完整可用。

## 五、非目标

- 修改 Go 后端（`server/`、`go.mod`、`go.sum`）或新增任何 API 字段；
- 修改 `56px` 图标轨布局、侧栏调宽拖拽滞回逻辑或 Spec 016 6 会话保活池逻辑；
- 在本轮加入批量关闭工作区、自定义工作区别名或工作区级别设置等后端新功能；
- 未获用户明确指示前执行 `git push` 或 `./deploy/install.sh`。

## 六、验收标准

### 6.1 构建、单测与零后端改动

1. `server/`、`go.mod`、`go.sum` 与 `~/.limpet-dev/settings.json` 零修改；
2. `npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-017" ./server` 全部通过。

### 6.2 自动化浏览器专项验收（`LIMPET_HOME=~/.limpet-dev`）

3. 使用 `$PWD/.runtime/limpet-server-017`，在桌面宽屏（`1440×900` 及窄展开 `220px`）与移动视口（`375×812`，`hasTouch: true`）下验证：
   - **侧栏三段结构与对称性**：展开态顶栏仅含 `heading "Limpet"` 与桌面收起按钮（细指针静默隐藏、`opacity: 0`，悬停侧栏或 `:focus-visible` 显示为 `1`）；主新建拆分按钮「新建会话 + ▾」独立成行、可开新建弹窗与预设菜单；刷新与主题切换位于底栏；`220px` 窄展开与深/浅双主题下顶栏、新建条、列表行与底栏均零横向溢出（`scrollWidth <= clientWidth`），且 `Limpet` 品牌与「新建会话」文案均完整可见；
   - **工作区行统一高亮与 `···` 菜单**：整行 hover 高亮覆盖整行宽度（无左半截断）；左侧仅单折叠箭头；展开态不显示数量数字、折叠态右端轻显数字，hover 时原地切换为 `···` 无跳动；不再出现遮挡首条会话的 `cwdTip` 黑条；点击 `···` 弹出浮层展示完整路径（可复制并出现短暂成功反馈）及 `Shell`/`Codex`/`Agy` 预设新建（可实际在该目录创建会话）；
   - **会话行精修与 `···` 菜单**：选中态与静默态均不常驻显示重命名/关闭按钮，左侧为上下内缩圆角短竖条；hover/聚焦浮现 `···`；点击 `···` 菜单含「重命名」「会话详情」「关闭会话（红色 danger 样式）」：
     - 点「重命名」弹出重命名弹窗并成功改名；
     - 点「会话详情」弹出 `<dialog>` 展示名称、状态、完整路径（可复制）、命令、创建时间与会话 ID（可复制）；
     - 点「关闭会话」弹出二次确认 `<dialog>`（默认焦点在「取消」），确认后关闭会话且关闭期间禁用行入口与 `···` 按钮；
   - **桌面直拖排序与移动端手柄**：桌面细指针下无可见 `⋮⋮` 手柄列；按住普通工作区行垂直拖拽可重排工作区且**松手不误触发折叠/展开**，普通单击正常折叠/展开；按住会话行垂直拖拽可组内重排且**松手不误切换当前会话**，普通单击正常切换；临时工作区不可拖离底部；移动端粗指针保留统一左置 `⋮⋮` 手柄（工作区与会话均在左）与可见 `···` 按钮；
   - **桌面与窄屏终端顶栏**：`>= 64rem` 下不显示「返回会话列表」按钮、左侧纯展示「`工作区 / 会话名`」（无下拉箭头）、右侧工具按钮静默透明底色；`< 64rem` 下保留「返回会话列表」按钮与点击切换标题（可打开快速切换列表并返回列表，兼容 Spec 016 秒切回）；
   - **56px 图标轨回归**：收起为图标轨后焦点转移、首标、状态、`railTip` 悬停浮卡与底栏刷新/主题均无回归。

### 6.3 既有回归更新与收尾

4. 同步更新 `tests/limet-reconnect-browser-test.mjs` 的 `S10`（对齐「新建会话」按钮及会话行 `···` 菜单内的重命名/关闭与关闭中禁用态），传入 `SERVER_BIN="$PWD/.runtime/limpet-server-017"` 跑通全部 `S1–S10`；
5. 普通 `kill` 收尾停服，清理本轮测试会话、临时脚本与 `.runtime/limpet-server-017`（不触碰正式 `~/.limpet` 与历史 `.runtime/handoff-20261126-2007-limpet-post-spec007.md`）。

### 6.4 人工观感确认（自动化通过后由用户确认）

6. 实际 PC 桌面浏览器（深/浅双主题、默认 `288px` 与窄展开 `220px`）核验侧栏三段比例、选中短竖条质感、悬停浮现节奏、菜单层级及桌面终端顶栏观感。

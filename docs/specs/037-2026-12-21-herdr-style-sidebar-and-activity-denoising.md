# Spec 037 Herdr 风格单行树状侧边栏与活动时间去噪

- 日期：2026-12-21
- 状态：已实现（已验收提交，未执行生产上线）
- 视觉定稿参考：`.runtime/mockups/sidebar-herdr-final-mockup.png`（已由用户验收确认）
- 关联文档：延续 [Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md)（可调宽侧边栏与 Icon Rail）、[Spec 022](022-2026-12-02-session-last-active-and-relative-time.md)（活动时间与相对时间）、[Spec 034](034-2026-12-21-herdr-core-backend-migration.md)（`herdr-core` 父子终端视图与跨端已读）；不抢占 [Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md) / [Spec 036](036-2026-12-21-codex-chat-adapter.md) 的 Chat 模式编号。

## 一、目标

1. **侧边栏视觉与信息密度重构**：复用 Herdr 的「单行紧凑树状行 + 左侧圆角树线 + 左侧 Harness 图标 + 右侧短时间与状态圆环」体系，替换当前两行卡片、生硬 Unicode `↳` 字符、文字命令胶囊和大字状态徽标；同步统一桌面深/浅双主题、最窄 `220px` 侧栏、Icon Rail `56px` 与移动端 `375px` 列表及 `#quick-switch` 弹窗。
2. **工作区批量折叠控制**：在侧边栏顶栏新增单键「展开全部 / 收起全部工作区」按钮，折叠后仍保留工作区级提醒点且刷新后稳定保持，防止漏看未读或待审批会话。
3. **活动时间（`LastActive`）去噪**：消除 PTY 实时输出、点开只读查看、纯终端自动应答和 `working` 期间进度刷新造成的列表频繁抢位与时间失真，使默认排序与右侧相对时间准确反映「用户发起动作」和「Agent 阶段结果」。

---

## 二、后端契约：`LastActive` 活动时间去噪（确认方案 1A）

### 2.1 触发与禁止规则

1. **允许推进 `LastActive` 的事件（单调递增，不回退）**：
   - **终端创建**：初始基线至少为 `herdr-core` 的 `created_ms`；
   - **网页端真实用户输入**：终端 WS 桥接转发上行二进制帧时，**在选帧前独立判定**是否为纯终端自动应答（`isTerminalReportOnly(in.data)`）；对端 `AutomaticInput` 能力位仅决定传输帧类型（`coreAutomatic` vs 回退 `coreData`），不影响活动判定。仅当发送成功且载荷**非空且非纯自动应答**时才推进 `LastActive` 为当前 UTC 时间；
   - **首次进入 `working`**：增量更新时，当终端状态由非 `working` 变为 `working`（或重连对账期间 `turn` 递增且处于 `working`）时，用该次 `status_ms` 推进 `LastActive`；
   - **需要用户关注或收尾的离散终态**：增量更新时，当终端进入 `done`、`blocked` 或 `error`，或在处于这三种状态期间 `status_ms` / `turn` 前进时，用 `status_ms` 推进 `LastActive`；
   - **服务冷启动首次投影**：尚无内存记录时，若 `status.state` 为 `working`、`done`、`blocked` 或 `error`，初值取 `max(created_ms, status_ms)`；否则（`status == nil` 或 `idle`）取 `created_ms`。增量更新严禁把冷启动的 `max` 无条件带入。
2. **严禁推进 `LastActive` 的事件**：
   - 任何实时 PTY 下行输出帧（移除 `server/bridge.go` 对下行实时输出的活动时间刷新，保留既有 `CREDIT` 流控与首绘 `live` 切换）；
   - 打开、附着（attach）、重连、调整终端尺寸或任意能力配置下的纯终端自动应答（含 `AutomaticInput == false` 时回退以 `coreData` 发送的应答帧）；
   - `working -> working` 同轮次内的进度（`progress`）、状态消息（`msg`）或标题（`title`）变更；
   - 切回 `idle`、清空状态或仅更新 `labels`（例如 `herdr.seen` 已读同步、重命名）。

### 2.2 既有边界与不变契约

- `server/projection.go` 沿 `foreground.pid` 经 `/proc` 识别 `Harness`（仅 `agy`、`codex`）的信任边界保持不变，不信任终端自报的 OSC `status.app` 覆写 `Harness`，确保既有 Shift+Enter / IME 协议零回退。
- `herdr-core` 不暴露 PTY I/O 时间戳，未在网页输入且不报 OSC 7501 的本地纯 shell 终端维持 `created_ms`；`limpet-server` 内存中记录的网页输入时间在服务重启后回落到 `herdr-core` 基线。
- 排序语义（默认按活动时间倒序、`tmp` 永远沉底、手动拖拽持久化、拖父带子、子终端挂靠父会话所在工作区）与 `/api/term` JSON 结构保持完全兼容。

---

## 三、前端视觉与交互契约（确认方案 2A + 3B）

### 3.1 侧边栏顶栏与「展开全部 / 收起全部工作区」

1. **保留既有壳层、焦点与无障碍契约（对应 `AGENTS.md`）**：
   - `<aside aria-label="会话列表">`、精确 `<h1>` 标题文本 `"Limpet"`（无冗余前缀图标以确保 `220px` 窄栏裕量；总会话数 `· N` 须作为 `<h1>` 外的同级非标题元素渲染，窄栏 `<= 236px` 隐藏计数）、精确按钮无障碍名 `"新建会话"`（顶栏视觉呈现为紧凑 `+ 新建` 胶囊，设置 `aria-label="新建会话"` 并同步保留 `ref="createButton"` 供关闭菜单后焦点恢复，移除顶栏下方原有的独立全宽新建条）、桌面端 `"收起侧边栏"` 与 `authExpired` 下的 `"刷新页面"` 全部保持一致。
2. **单键智能「展开全部 / 收起全部工作区」按钮**：
   - 位于顶栏「`+ 新建`」左侧，样式为与「收起侧边栏」一致的安静中性图标按钮；在非 Rail、未鉴权失效且可见工作区数量 `> 0` 时展示。
   - **状态与行为**：
     - 存在任意展开的工作区时：显示向内收起图标，无障碍名与提示为 `"收起全部工作区"`；点击将当前全部可见工作区折叠，关闭落在已折叠工作区内的操作浮层，并持久化到 `localStorage`（沿用 `limpet.collapsed-workspaces`）；
     - 全部可见工作区均已折叠时：切换为向外展开图标，无障碍名与提示为 `"展开全部工作区"`；点击展开全部可见工作区并持久化。
   - **折叠持久化与防误清空**：不得因 `/api/workspaces/open` 先于 `/api/term` 返回而按不完整分组清空 `collapsed`（移除对 `openWorkspaces` 的缺席清扫 `watch`），改为仅在显式关闭工作区并确认移除后清理对应 `key`，确保外部 `hc` 创建的未登记目录在刷新后同样稳定保持折叠状态。
   - **与当前活跃会话的联动**：点击「收起全部工作区」时不得因当前 `activeId` 立即反弹展开对应工作区；后续切换 `activeId` 到另一会话时仍自动展开目标会话所属工作区。
   - **折叠态提醒点**：折叠的工作区标题行在会话计数左侧展示聚合状态圆点，仅依据未读与真实活跃状态（`visibleStatus(status, unread.has(id))`，不含 1.2s 短暂完成高亮）按 `aggregateSidebarStatus` 优先级（`error` 红 > `blocked` 琥珀 > `working` 琥珀 > 未读 `done` 绿）显示，确保一键收起后既不漏看提醒也不短暂误报。

### 3.2 工作区标题行与单行树状会话行

1. **工作区标题行**：
   - 布局：`[折叠箭头 ⌄/▸] [10×10 圆角彩色小方块] [工作区标题 truncate] [折叠提醒点] [数量或操作区]`；
   - 彩色小方块按工作区 `key` 确定性映射到低饱和度深浅双色适配调色板（`tmp` 使用固定暖红色块）；不再使用旧文件夹图标，也不在侧边栏拉取 Git 分支或 ahead 计数；
   - 保留既有临时工作区 `+` 新建入口（`在此工作区新建：临时工作区`），移动端操作区顺序固定为 `[+] [⋮⋮（仅非 tmp）] [⋯]`。
2. **统一单行树状会话行（确认 3B：不做父终端折叠）**：
   - 全部根会话与子终端均渲染为单行：桌面端根行约 `30px`、子行约 `28px`；移动端（`pointer: coarse`）根行 `>= 40px`、子行 `>= 38px`。
   - **父终端不显示折叠/展开 `⌄` 按钮**，全部子终端默认展开展示，最大化标题可用宽度。
   - 移除两行卡片的 `.session-meta` 第二行、文字命令胶囊 `.command-badge`、旧未读红点样式及 Unicode `↳`（`.child-marker`）。
   - 选中态改为圆角底色胶囊与高亮字重，移除穿透树线的旧左侧 3px 亮色竖条；**侧边栏局部覆盖浅色选中底色 `#dcd9d0` 与状态圆环颜色**，不修改全局 `--limpet-control` / `--limpet-working` 以免影响其他页面控件。
3. **圆角树状连接线（`│` / `├` / `└`）**：
   - 工作区下 `<ul>` 项间零外边距断缝，由行内 `1.5px` 树线槽无缝衔接；每级缩进 `18px`（`<= 236px` 窄栏收紧为 `16px`），根级树线对齐工作区色块中心，子级树线从父图标正下方引出，末项使用 `6px` 圆角折弯 `└`。
   - 数据层按实际父子关系提供精确 `depth`（并保留 `child: depth > 0 || undefined` 兼容拖拽与 `data-child` 选择器），视觉树线按最终渲染顺序纯函数计算，并将最大视觉缩进深度封顶（3 级），保证深层嵌套在 `220px` 下不挤扁标题。
4. **Harness / Agent 官方 SVG 图标（复用 Herdr 资产）**：
   - 直接引入 `herdrdev/herdr-app/defaults/icons/` 下的 21 枚官方 SVG 及对应开源许可证（覆盖 `antigravity`/`agy`、`claude`/`claude-code`、`codex`、`omp`/`oh-my-pi`、`pi`、`gemini`、`opencode`、`cursor`、`copilot`、`amp`、`kimi`、`kiro`、`goose`、`grok`、`dsh-tui`、`crush`、`qoder`、`ollama`，以及通用 `agent`、`shell` 与 `program` 兜底），零手绘路径。
   - 后端透传经清理的 `status.app`（仅用于图标识别，严禁混入 `/proc` 可信 `v.Harness` 边界）并解包 `bun`/`bunx`/`deno` 解释器，使类似 `claude` 版本号二进制等包装进程也能精确显示对应 Harness 图标；彩色图标以 `<img>` 渲染避免 SVG 内部 `id` 碰撞，单色图标以 CSS `mask` 跟随主题色并在深浅双主题均清晰可辨。
   - 会话详情弹窗与 Icon Rail 悬停提示卡片保留文字命令/Harness 与文字状态信息。
5. **右侧紧凑相对时间**：
   - 保留现有 `formatRelativeTime` 契约不动；列表行展示紧凑格式（`<60s` 为 `刚刚`、分钟 `1m–59m`、小时 `1h–23h`、天 `1d–6d`、同年月/日 `M/D`、跨年 `YYYY/M/D`），`title` 保留完整本地时间。
   - 无未读/活跃状态的普通空闲子终端不显示右侧时间；桌面最窄栏（`<= 236px` 容器查询）隐藏所有子行时间，将宽度留给标题与状态图标。
6. **右侧状态指示体系（默认留白即空闲 · 仅展示 4 类需关注状态）**：
   - 取代列表行与 `#quick-switch` 中的大字状态文案，同时保留完整无障碍名称（`aria-label`）、`title` 与 `data-session-status`：
     - `working`：琥珀色（`--limpet-warn`）旋转加载弧（尊重 `prefers-reduced-motion`）；
     - `done` 且未读（及行内短暂 1.2s 新完成高亮，首屏历史未读不播动画）：实心绿点（`--limpet-accent`：深色 `#34d399`、浅色 `#0d9468`，带柔和光晕）+ 标题提亮；
     - `blocked`：琥珀色实心呼吸光晕点（`--limpet-warn`）；
     - `error`：红色告警圆环 `!`（`--limpet-danger`）；
     - `idle` / 已读 `done` / 普通附着终端（`attached`）：默认不渲染右侧圆环（留白即空闲），桌面端保留右侧静默槽位以保持多行时间纵向对齐及悬停 `⋯` 零位移切入；Icon Rail 同样仅在 4 类需关注状态时展示右上角微标。
   - 桌面端（`pointer: fine`）悬停、键盘聚焦或菜单展开时，工作区 `+`/`⋯` 与会话 `⋯` 严格垂直居中平滑淡入，不触发字重跳变、背景色块突兀遮盖或布局位移；移动端（`pointer: coarse`）常驻触屏友好的 `⋯` 操作按钮。

### 3.3 移动端拖拽手柄与排序兼容（确认方案 2A）

- 保留既有拖拽手势、插入索引计算、服务端排序持久化、「`已自定义排序 ｜ 恢复按时间排序`」条与拖父带子契约。
- **拖拽期间冻结防串父**：`dragOrder` 仅冻结工作区顺序与各工作区**顶层根 ID 顺序**（不再按扁平全部 ID 冻结），在冻结视图中先排根会话、再按当前最新父子关系紧跟展开各根的子树，最后计算树线——确保拖拽中后台派生的新子终端仍挂在真实父会话下，不串父、不断线。
- 桌面端（`pointer: fine`）继续支持整行直接拖拽工作区与顶层根会话，无额外手柄图标。
- 移动端（`pointer: coarse`）将 `.drag-handle`（`⋮⋮`）移至**右侧紧挨 `⋯` 之前**（仅非 `tmp` 工作区与顶层根会话显示）；`.drag-handle` 保持位于 `<button class="session-entry">` 之外、不挂 `.row-action-trigger`、保持 `touch-action: none` 并撑满行高（命中区不小于 `32×38px`），避免与点开会话或 `⋯` 菜单误触；子终端不显示手柄并保留等宽占位使上下行状态圆环纵向对齐，左侧树线与桌面端 100% 同构。

### 3.4 Icon Rail（`56px`）与移动端 `#quick-switch` 一致性

- **Icon Rail**：工作区按钮改用同款彩色圆角小方块；会话按钮改用 `HarnessIcon` + 右上角状态/未读微标（未读 `done` 为绿点、`working` 为小加载环等）；子终端保持内缩并保留可见的 `.rail-child` 圆角折线元素；保留既有 `sessionMonogram` 导出供单测兼容。
- **移动端 `#quick-switch`**：按工作区色块标题分组，复用同款 `1.5px` 圆角树线、`HarnessIcon` 与右侧状态圆环（与侧边栏同套状态优先级，无 `↳` 字符），保留 `data-session-id`、`data-child`、`.session-name` 与触屏舒适行高。

---

## 四、非目标

1. 不在侧边栏查询或展示各工作区 Git 分支名与 ahead/behind 计数；
2. 不实现父终端折叠/展开按钮（已确认 3B）；
3. 不改变 `herdr-core` RPC 协议、本地 SQLite schema 或 Chat 模式范围（留待 Spec 035–036）；
4. 不引入新的第三方图标或 UI 依赖。

---

## 五、验收标准

1. **后端单测（`go test -race -count=1 ./server`）**：
   - 覆盖 1A 全部规则：实时 PTY 下行输出不更新 `LastActive`；`AutomaticInput=true` 与 `AutomaticInput=false` 回退两种能力配置下，纯终端自动应答均不更新 `LastActive` 且帧类型不变，真实网页用户输入均推进 `LastActive`；首次非 `working` → `working` 及跨轮 `working` 更新一次；`working -> working` 同轮次进度/消息/标题刷新不更新；`done`/`blocked`/`error` 跃迁与推进更新；`herdr.seen` 标签变更与切回 `idle` 不更新；冷启动首次投影基线正确且不污染增量更新；`v.Harness` `/proc` 信任边界不变。
2. **前端单测与构建（`pnpm --dir web test` & `pnpm --dir web build`）**：
   - 覆盖紧凑相对时间（不破坏既有 `formatRelativeTime`）、多级 `depth` 与树线纯函数计算（含视觉深度封顶、拖拽仅冻结根序时新增子项不串父与纯时间重排冻结）、Harness 图标分类、工作区色块确定性映射及批量「展开/收起全部」状态切换（混合态 → 全收起 → 全展开）；TypeScript 校验与构建零报错。
3. **纯 Go 内嵌构建**：
   - `env -u PKG_CONFIG_PATH CGO_ENABLED=0 go build -tags limpet_embed -o <tmp-bin> ./server` 编译通过。
4. **隔离真实 `herdr-core` 浏览器端到端回归（`tests/limet-reconnect-browser-test.mjs`）**：
   - 既有全量场景（含 S1–S11、移动端键盘滑动修复、OSC 8 链接、项目面板）全绿；
   - 更新并强化父子树、跨端已读与窄栏布局断言：验证 `220px` 桌面、`375px`/`360px` 手机列表与 `#quick-switch` 的树线缩进、`scrollWidth <= clientWidth`、单行不换行、右侧矩形边界（含桌面 hover `⋯` 切换不遮挡标题且无偏移）；
   - 验证跨端未读呈现为**绿色实心点（`var(--limpet-accent)`）**且首屏无完成动画，桌面已读与本页点开已读（移开鼠标并待附着刷新后）均清除为空白空闲态（无 `.status-ring`），折叠工作区不因短暂完成高亮误报；
   - 验证顶栏「收起全部工作区」→ 全部折叠且显示折叠提醒点 + 按钮切为「展开全部工作区」；在未登记的非 `/tmp` 目录下延迟 `/api/term` 至 `/api/workspaces/open` 返回后再放行刷新，验证折叠记录、按钮态与行隐藏稳定保持；再测点击「展开全部工作区」恢复与切换 `activeId` 自动展开；
   - 验证移动端 `375px` 2A 右侧 `.drag-handle` 命中区足够、仅根行与非 `/tmp` 工作区可见，且点开、开菜单、拖拽互不误触；验证 Icon Rail 展示 `.rail-child`；
   - 验证 PTY 输出不抢排：保持旧会话 WS 附着并进入 `live`，在较新会话活动之后向旧会话持续输出并确认前端收到下行帧，验证 `/api/term` 的 `lastActive` 与默认列表排序未被旧会话抢占。
5. **实机渲染视觉核验**：
   - 使用 Playwright 截取真实渲染后的 `260px` 深色、`260px` 浅色、`220px` 最窄深色、`375px` 手机列表 + `#quick-switch` 与 `56px` Icon Rail 截图，对照 `.runtime/mockups/sidebar-herdr-final-mockup.png` 核验树线连续性、图标清晰度、状态圆环色语义与零裁剪溢出。

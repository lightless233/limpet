# Plan 037 Herdr 风格单行树状侧边栏与活动时间去噪

按 [Spec 037](../specs/037-2026-12-21-herdr-style-sidebar-and-activity-denoising.md) 分四个顺序工程单元实施：先收口后端 `LastActive` 去噪逻辑并跑通 Go 竞态单测，再补齐前端纯逻辑与内联图标/状态圆环组件，随后改造侧边栏、`#quick-switch` 与 Icon Rail 布局样式，最后同步端到端回归测试并做多视口截图视觉验收。

---

## 1. 后端 `LastActive` 活动时间去噪（`server/`）

- **目标**：移除下行 PTY 输出、自动应答回退路径和 `working` 过程刷新对 `LastActive` 的污染，落定 1A 活动时间语义，保持 `/api/term` 契约与 `/proc` Harness 信任边界不变。
- **关键改动与集成点**：
  - `server/bridge.go`：
    - 移除下行实时 PTY 输出对 `m.activity(v.id)` 的调用（完整保留 `CREDIT` 流控与首绘 `live` 切换）；
    - 上行转发在选帧前独立计算 `isReport := isTerminalReportOnly(in.data)`，`a.AutomaticInput` 仅决定以 `coreAutomatic` 还是回退以 `coreData` 发出；发送成功后仅在 `len(in.data) > 0 && !isReport` 时调用 `m.activity(v.id)`。
  - `server/projection.go`：
    - 在 `updateLocked` 分配 `s` 之前记录是否首次投影，并在覆写 `s.term` 之前读取旧状态、`Turn` 与 `StatusMS`；
    - 首次投影仅在 `status.state` 为 `working` / `done` / `blocked` / `error` 时取 `max(created_ms, status_ms)`，其余取 `created_ms`；
    - 增量更新从既有 `s.view.LastActive` 起算保持单调不回退，仅在「非 `working` → `working`」「跨轮 `working`（`turn` 递增）」以及 `done` / `blocked` / `error` 跃迁或同态推进（`status_ms` / `turn` 增长）时采纳 `status_ms`；`working -> working` 同轮次消息/进度/标题刷新、切回 `idle`、清空状态及仅 `labels`（如 `herdr.seen`）更新均保持原值，绝不把冷启动 `max` 无条件带入增量。
  - `server/manager_test.go`、`server/bridge_test.go`：在 `TestAttachFramesAndWidth` 与 `TestAttachRetryAndFallback`（`AutomaticInput` 开/关两种配置）同时断言帧类型、自动应答不改 `LastActive`、真实输入推进 `LastActive` 及下行输出不改 `LastActive`；在 `manager_test.go` 覆盖冷启动基线与增量各跃迁分支，保留既有 `projectTerminal` `/proc` 边界断言。
- **完成标准**：`go test -race -count=1 ./server` 全绿，且不触及 `herdr-core` 协议或 SQLite schema。

## 2. 前端树结构纯逻辑与图标/状态基础组件（`web/src/`、`web/tests/`）

- **目标**：先在不改主视图的前提下建立纯函数层与视觉原语组件，独立单测通过后再接入侧边栏与快速切换弹窗。
- **关键改动与集成点**：
  - `web/src/sessions.ts`：
    - 扩展分组树项携带精确 `depth`（保留 `child: depth > 0 || undefined` 兼容既有消费者），并支持拖拽冻结场景按「冻结顶层根 ID 顺序 + 当前最新父子子树展开」重排，杜绝拖拽中新增子项串父；
    - 提供按最终有序列表与 `depth` 纯函数计算树线槽位（`pipe`/`tee`/`elbow`/`blank` 及 3 级视觉深度封顶），同时服务常规分组、拖拽冻结列表与 `#quick-switch`；
    - 新增紧凑相对时间格式化函数（`刚刚`、`4m`、`1h`、`5d`、`M/D`、`YYYY/M/D`），完整保留原有 `formatRelativeTime` 行为与单测。
  - `web/src/sidebar-layout.ts`（或同级纯模块）：提供工作区 `key` 到深浅双色适配色块的确定性映射（`tmp` 固定暖红）、Harness 图标分类映射（`agy`/`antigravity`、`codex`、`claude`/`claude-code`、`pi`/`omp`、常见 Shell、兜底终端），以及批量「展开全部 / 收起全部工作区」状态切换纯函数；保留既有 `sessionMonogram` 与 `aggregateSidebarStatus` 导出兼容现有单测。
  - `web/src/components/AppIcon.vue`：引入 Lucide 已有图标 `ChevronsDownUp`、`ChevronsUpDown` 供「收起/展开全部工作区」使用。
  - 新增 `web/src/components/HarnessIcon.vue`：内联轻量 SVG 图标组件，还原定稿 `.runtime/mockups/sidebar-herdr-final-mockup.png` 的 6 类图标并在深浅双主题下保持清晰对比度。
  - `web/src/components/SessionStatus.vue`：新增 Herdr 风格右侧状态圆环模式（显式使用 `--limpet-warn` / `--limpet-accent` / `--limpet-danger`，`working` 琥珀加载弧、`done` 未读实心绿点、`blocked` 琥珀脉冲点、`error` 红色告警环、已读 `done` / `idle` 空心灰环、无 Agent 状态 `attached` 中性带心灰环），保留 `aria-label`、`title`、`data-session-status` 与 `prefers-reduced-motion` 约束，并保留文字模式供详情/提示卡复用。
  - `web/tests/`：补充树线纯函数（含多级嵌套、深度封顶、拖拽冻结期新增子项不串父及纯活动重排冻结）、紧凑相对时间、工作区色块、Harness 图标分类及批量展开/收起切换（混合态 → 全收起 → 全展开）单测。
- **完成标准**：`pnpm --dir web test` 全部通过（既有单测零退化）。

## 3. 侧边栏、Icon Rail 与移动端快速切换视觉重构（`web/src/components/`、`web/src/style.css`）

- **依赖**：Unit 2 完成。
- **目标**：严格按已验收视觉稿 `.runtime/mockups/sidebar-herdr-final-mockup.png` 完成桌面深/浅色、最窄 `220px`、`56px` Icon Rail 与移动端 `375px`（含 2A 右侧拖拽手柄与 `#quick-switch`）重构。
- **关键改动与集成点**：
  - `web/src/components/SessionList.vue`：
    - **顶栏**：保持 `<h1>Limpet</h1>` 纯净无障碍名（定稿无前置图标，总会话数放 `<h1>` 外同级元素并在 `<= 236px` 隐藏）；新增单键智能「收起全部工作区 / 展开全部工作区」中性图标按钮；将「新建会话」收进顶栏紧凑 `+ 新建` 胶囊并同步迁移 `ref="createButton"` 与 `aria-label="新建会话"`（移除旧独立全宽新建按钮条）。
    - **折叠持久化与防误清空（B3）**：移除基于不完整分组清扫 `collapsed` 的 `watch(openWorkspaces)`，改为仅在显式关闭工作区确认成功时清理对应 `key`；折叠全部时关闭受影响浮层且不因当前 `activeId` 反弹展开。
    - **工作区标题行**：切换为 `[⌄/▸] [10×10 彩色圆角小方块] [名称] [折叠聚合提醒点] [数量/操作区]`；折叠态聚合提醒点严格基于 `visibleStatus(status, unread.has(id))`（不含 1.2s `completions` 短暂高亮）经 `aggregateSidebarStatus` 渲染；保留临时工作区 `+` 新建入口，移动端操作区保持 `[+] [⋮⋮（非 tmp）] [⋯]` 顺序。
    - **单行树状会话行与拖拽冻结（B2 + 2A + 3B）**：
      - 移除两行 `.session-meta`、`.command-badge`、旧未读红点样式（`.session-row[data-unread] .session-connection`、`.rail-session[data-unread]::after`）与 `↳`；
      - 保留既有拖拽手势、插入索引与持久化规则，将 `dragOrder` 冻结收窄为仅冻结工作区与顶层根 ID 再按最新父子关系展开子树并计算树线；
      - 按 `gap: 0` + 行内 `1.5px` 圆角树线槽实现无缝 `│`/`├`/`└` 连接，浅色选中底色 `#dcd9d0` 仅在侧边栏局部覆盖、不改动全局主题 token；采用 **3B（无父折叠）**；
      - 集成 `HarnessIcon`、紧凑时间（空闲普通子项与 `<= 236px` 窄栏子项隐藏时间）与右侧状态圆环（已读 `done` 优先归静为空心环，无 `status` 的 `attached` 才显示带心环）；桌面 hover 切换 `⋯` 无抖动且不遮挡标题；
      - 移动端（`pointer: coarse`）采用 **2A（右侧紧挨 `⋯` 的 `.drag-handle`）**：位于 `<button class="session-entry">` 之外、不挂 `.row-action-trigger`、保持 `touch-action: none` 并撑满行高（`min-inline-size: 32px`），子行留等宽占位对齐状态圆环，左侧树线零偏移。
    - **Icon Rail `56px`**：切换为工作区色块 + `HarnessIcon` + 右上角微标（未读 `done` 为绿点），子终端保留可见 `.rail-child` 圆角折线元素。
  - `web/src/components/TerminalView.vue` & `web/src/style.css`：
    - 移动端 `#quick-switch` 弹窗同步移除 `↳`，改用工作区色块标题 + 同款 `1.5px` 圆角树线 + `HarnessIcon` + 右侧状态圆环（与侧边栏同套状态优先级）；
    - 补充侧边栏所需的局部树线与圆环变量（不动全局 `--limpet-control` / `--limpet-working`），清理废弃 `.child-marker` 样式。
- **完成标准**：`pnpm --dir web test` 与 `pnpm --dir web build`（含 `vue-tsc -b` 组件类型检查）通过，无死 CSS 或未引用符号。

## 4. 端到端回归迁移、新增验收用例与多视口视觉核验（`tests/`）

- **依赖**：Unit 1–3 完成。
- **目标**：在隔离真实 `herdr-core` 环境下完整验证后端 `LastActive` 去噪、新树状侧边栏功能与量化布局约束，并用真实渲染截图与视觉稿比对验收。
- **关键改动与验收范围**：
  - `tests/limet-reconnect-browser-test.mjs`：
    - 迁移 `checkTree`：不再断言 `.child-marker === '↳'`，改为断言新树线元素、`data-depth` / `data-child`、真实像素缩进 `indent > 0`、`scrollWidth <= clientWidth`、单行不换行与 `width > 30`，并补充 `220px` 窄栏下名称与右侧状态指示/hover `⋯` 按钮的矩形边界非重叠与零位偏移断言（兼顾 `360px` 列表检查）；
    - 迁移 `HC 跨端已读` 断言：保留两个历史未读与真实 `turn` 回写，同步完成动画监听类，验证首屏历史未读呈现**实心绿点（`var(--limpet-accent)`）**、无完成动画，桌面已读与本页打开已读（移开鼠标避开 hover 并待附着刷新后）均退回安静空心灰环 `○`，且折叠工作区不因短暂完成高亮误报；
    - 新增批量折叠持久化回归（覆盖 B3）：用外部 `hc` 创建的未登记非 `/tmp` 目录，点击「收起全部工作区」验证全部折叠与折叠提醒点、按钮切为「展开全部工作区」；刷新页面并路由延迟 `/api/term` 至 `/api/workspaces/open` 返回后再放行，断言折叠记录、按钮态与行隐藏稳定保持；再验证点击「展开全部工作区」恢复与切换目标会话自动展开；
    - 新增移动端 2A 触控交互回归：在 `375px` 下校验 `.drag-handle` 实际命中区尺寸、仅根行/非 `/tmp` 工作区可见，并分别执行点开会话、打开 `⋯` 菜单与拖拽手柄确认互不误触；保留 Icon Rail `.rail-child` 断言；
    - 新增 PTY 输出不抢排回归：保持旧会话 WS 附着并进入 `live`，在较新会话活动之后向旧会话持续输出并确认前端收到下行帧，断言 `/api/term` 的 `lastActive` 未被旧会话推进且默认列表顺序保持较新会话在前。
  - 全量隔离验收命令（使用独立 `LIMPET_HOME="$HOME/.limpet-dev"`、显式 `-o` 临时内嵌二进制并 `trap` 自动清理）：
    1. `go test -race -count=1 ./server`
    2. `pnpm --dir web test` & `pnpm --dir web build`
    3. `env -u PKG_CONFIG_PATH CGO_ENABLED=0 go build -tags limpet_embed -o <tmp-bin> ./server`
    4. `LIMPET_HOME="$HOME/.limpet-dev" SERVER_BIN=<tmp-bin> node tests/limet-reconnect-browser-test.mjs`
  - **视觉对照验收**：用 Playwright 对真实运行的测试二进制截取 `260px` 深色、`260px` 浅色、`220px` 窄深色、`375px` 手机列表 + `#quick-switch`、`56px` Icon Rail 截图落盘 `.runtime/mockups/`（不入 Git），逐项对照 `.runtime/mockups/sidebar-herdr-final-mockup.png` 核实后，再由父 Agent 全局验收提交。

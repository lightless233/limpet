# Plan 017：侧边栏与终端顶栏整体视觉与交互精修

- 对应 Spec：[Spec 017](../specs/017-2026-12-01-sidebar-and-header-visual-refinement.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）及 `tests/limet-reconnect-browser-test.mjs`（仅同步 `S10` 契约）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不动 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：单元 1 完成图标补充与 `SessionList.vue` 的三段式结构、统一 `···` 共享菜单、会话详情弹窗及桌面直拖/移动手柄分离；单元 2 完成 `TerminalView.vue` 与 `style.css` 的终端顶栏精修（桌面隐藏返回、纯面包屑标题与幽灵工具按钮）；单元 3 同步更新 `S10`、构建内嵌二进制并串行完成 Playwright 专项验收与 `S1–S10` 全量回归。

---

### 单元 1：侧边栏三段式重构、共享 `···` 菜单、会话详情与桌面直拖排序

- **目标**：在 `AppIcon.vue` 与 `SessionList.vue` 中落地「静默阅读、悬停出操作、展开与图标轨对称」的统一侧栏体验，消除高亮截断、手柄分裂与 `cwdTip` 遮挡。
- **涉及模块**：`web/src/components/AppIcon.vue`、`web/src/components/SessionList.vue`。
- **核心边界与要求**：
  - **图标补充（`AppIcon.vue`）**：新增 `copy` 与 `info` 两个 18×18 SVG 路径（`viewBox="0 0 24 24"`）；
  - **三段式结构（`SessionList.vue`）**：
    - 顶栏仅保留 `heading "Limpet"` 与桌面收起按钮（`panelClose`，细指针默认 `opacity: 0`、悬停侧栏或 `:focus-visible` 为 `1`；粗指针保持低对比可见）；移除旧 `@container` 隐藏品牌与新建文案的补丁；
    - 顶栏下方独立渲染通栏拆分主按钮「`+ 新建会话 | ▾`」（`!authExpired` 时显示）；
    - 底部固定 `<footer class="sidebar-footer">` 渲染无底色幽灵「刷新」与「浅色/深色」按钮（`!authExpired` 时显示，与 `56px` 图标轨底栏位置对称）；
  - **工作区行与会话行统一交互**：
    - 移除展开态 `cwdTip` 元素与相关逻辑（保持图标轨 `railTip` 完整不受影响）；
    - 工作区行整行统一圆角 hover 高亮，左侧仅保留单个旋转折叠箭头 + 工作区名；静默态仅折叠时右端轻显数量，hover/聚焦/菜单打开时原地切换为 `···`（粗指针常驻可见）；
    - 会话行移除行内「重命名」「关闭」双按钮，选中态左侧改为 `::before` 上下内缩圆角短竖条；hover/聚焦/菜单打开时右端浮现 `···`（粗指针常驻可见，`closing` 时禁用行入口与 `···`）；
    - 使用**单个共享 `<div popover="auto">` 浮层**承载工作区菜单（完整路径 + 一键复制 + `Shell`/`Codex`/`Agy` 预设新建）与会话菜单（重命名、会话详情、分隔线、红色高亮「关闭会话」），统一处理相对触发按钮的视口夹逼定位、同按钮切换关闭、滚动/`Escape`/拖拽/切态/目标结束自动关闭；
    - 复用既有 `<dialog ref="dialog">` 新增 `mode: 'details'` 渲染「会话详情」（名称、状态、完整路径+复制、命令、创建时间、会话 ID+复制）；复制辅助函数支持在 `<dialog>` 内将兜底 textarea 挂入对应容器内执行 `execCommand('copy')`；
  - **桌面直拖与移动端手柄分离**：
    - 桌面细指针（`pointerType !== 'touch'`）隐藏 `⋮⋮` 手柄，支持直接按住普通工作区行或非 `closing` 会话行拖动：先在 `window` 监测垂直位移越过 `6px` 才进入拖拽态并 `setPointerCapture`，且在拖拽结束后拦截紧随的单次 `click` 事件（普通单击零影响；点 `···` 不触发拖拽；`Escape`/`pointercancel`/卸载安全取消）；
    - 粗指针（`@media (pointer: coarse)`）在工作区行（非临时组）与会话行**统一最左侧**保留轻量 `⋮⋮` 拖动手柄（`touch-action: none` 仅限于手柄）。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全绿。

---

### 单元 2：终端顶栏桌面/窄屏分层精修

- **目标**：隐藏桌面宽屏下多余的返回按钮，桌面标题升级为「工作区 / 会话名」纯展示面包屑，并将右侧工具按钮统一为无底色幽灵样式。
- **涉及模块**：`web/src/components/TerminalView.vue`、`web/src/style.css`。
- **核心边界与要求**：
  - 「返回会话列表 `←`」按钮增加 `lg:hidden`，仅 `< 64rem` 窄屏/移动端显示；
  - 复用 `TerminalView.vue` 内既有 `workspaces`（`groupSessions(props.sessions, props.order)`）派生当前会话的消歧工作区标题：`>= 64rem` 渲染纯展示「`工作区 / 会话名`」（不带下拉箭头与按钮底色），`< 64rem` 保持既有可点击切换按钮与 `quick-switch` 弹窗；
  - 顶栏「滚到底部」「锁定原宽」「终端工具」按钮默认无底色幽灵态，hover/active 亮起柔和底色，「锁定原宽」`aria-pressed="true"` 保留 `--limpet-accent` 高亮；「重新连接」「刷新页面」保持清晰按钮外观（兼容 `S4`）。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全绿。

---

### 单元 3：同步 `S10`、内嵌构建、Playwright 专项验收与全量回归

- **目标**：同步更新 `S10` 交互断言，以固定输出路径编译内嵌测试二进制，在 `LIMPET_HOME=~/.limpet-dev` 下串行完成 Spec 017 §6.2 专项验收与 `S1–S10` 回归。
- **涉及模块**：`tests/limet-reconnect-browser-test.mjs`（仅 `S10`）。
- **验收要点**：
  - 确认 `server/`、`go.mod`、`go.sum` 与 `~/.limpet-dev/settings.json` 零修改；
  - `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-017" ./server` 全部通过；
  - 专项 Playwright 覆盖 Spec 017 §6.2 全部条款（三段结构、`220px`/`288px` 与双主题零溢出、收起按钮静默隐藏与悬停/聚焦浮现、工作区整行高亮与折叠数字/悬停 `···` 原地切换、无 `cwdTip` 遮挡、工作区与会话共享 `···` 菜单及复制/重命名/详情/红字关闭确认、桌面直拖排序不误触点击、移动粗指针统一左置手柄与可见 `···`、桌面顶栏无返回箭头且纯面包屑展示、窄屏保留返回与快速切换、以及 `56px` 图标轨 `railTip` 零回归）；
  - 清理专项测试会话并普通 `kill` 停服后，传 `SERVER_BIN="$PWD/.runtime/limpet-server-017"` 运行更新后的 `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全绿；
  - 普通 `kill` 收尾，清理临时脚本与 `.runtime/limpet-server-017`（保留正式 `~/.limpet` 与历史 handoff），按 `AGENTS.md` 自动 commit（不 push）。

## 跨单元关键不变量

1. **视觉语法全局统一**：展开态与 `56px` 图标轨上下功能区 100% 对称；工作区行与会话行共用整行圆角 hover + 右端单 `···` 浮现 + 单共享 `popover="auto"` 菜单，消除零散常驻按钮。
2. **直拖与点击严格正交**：桌面直拖经 `6px` 阈值与单次 post-drag `click` 拦截隔离点击；粗指针触屏经统一左置手柄隔离原生滚屏，互不干扰。
3. **跨断点与既有契约零回归**：桌面宽屏（`>= 64rem`）与窄屏（`< 64rem`）均对齐 `64rem` 断点；Spec 012 状态、Spec 015 图标轨与调宽、Spec 016 6 会话保活池及更新后的 `S1–S10` 全部零回归。

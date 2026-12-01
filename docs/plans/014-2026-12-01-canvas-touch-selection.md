# Plan 014：移动端终端画布原地长按选词、自研双水滴手柄与自控边缘滚屏

- 对应 Spec：[Spec 014](../specs/014-2026-12-01-canvas-touch-selection.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进；单元 1 沉淀纯逻辑与几何真相源，单元 2 接管触控手势与协调状态，单元 3 负责组件 UI 集成与旧只读层拆除，单元 4 集中完成浏览器端到端验收与全量回归。

---

### 单元 1：画布触控选区纯逻辑引擎与旧代码清理

- **目标**：建立不依赖真实浏览器的纯 TS 选区算法与几何定位引擎，同时清理 `web/src/terminal-selection.ts` 中仅服务于旧只读 `<pre>` 快照与 `copy` 裁剪的死代码。
- **涉及模块**：`web/src/terminal-selection.ts`（重构留用 `isTouchContextMenu`，替换为画布选区引擎）及 `web/tests/terminal-selection.test.mjs`。
- **核心边界与要求**：
  - 坐标与宽字符对齐：屏幕坐标到 0-based `(col, bufRow)` 夹逼映射、宽字符右半格（`width === 0`）左对齐与右边界完整包含、跨行 `select(startCol, startRow, length)` 参数换算；
  - 起手智能选词：按字符类别与常见分隔符在单行（并支持 `isWrapped` 软换行跨物理行）向两侧扩展，空白格保底选中 `1` 个单元格；
  - 端点拖动规范化与「选整行」：支持锚点/活动点交叉反转并始终保持最小 `1` 格（宽字符 `2` 格）；「选整行」沿 `isWrapped` 扩展为完整起止逻辑行；
  - 边缘滚屏速度与浮层几何：边缘热区（`40px`）按比例计算 `4–24 行/秒` 速度、`dt ≤ 32ms` 限幅；手柄可视判定与防遮挡坐标计算；操作条按“选区上方 → 选区下方 → 视口顶部居中”自动避让并做视口内边距夹逼。
- **完成标准**：`node --test web/tests/terminal-selection.test.mjs` 覆盖上述全部边界与既有 `isTouchContextMenu` 测试并通过。

---

### 单元 2：画布触控手势协调与选区控制器

- **目标**：在粗指针触控路径上打通「长按进入选区 / 非手柄区滚动或轻点退出 / 手柄拖动与自控边缘滚屏 / 合成鼠标点击抑制」，并与既有单指惯性滚屏、双指缩放共用清晰的单一路权边界。
- **涉及模块**：新建独立控制器模块（如 `web/src/terminal-canvas-selection.ts`），并与 `web/src/terminal-touch-gesture.ts`、`web/src/components/TerminalView.vue` 交互接口对齐。
- **核心边界与要求**：
  - **路权与合成点击抑制（核心跨层约束）**：
    - 画布手势接收需明确区分「待定长按」「双指缩放」「普通单指滚动」「选区手柄拖动」「选区激活态非手柄区操作」五种互斥状态，严禁两套监听各自驱动滚动；
    - 移动端长按在任何 `mouseTrackingMode` 下均优先触发选区；长按触发后与轻点空白退出后，必须在 `capture` 阶段抑制随之而来的合成 `mousedown` / `mouseup` / `click`，绝不向 TUI 误发鼠标坐标或误打开链接；
    - 手柄与悬浮条通过独立 DOM 覆盖层承载并设置 `touch-action: none` 与 `stopPropagation()`，避免把拖拽传给画布滚动或触发双指缩放。
  - **状态同步与边缘滚屏**：
    - 拖动进入上下边缘热区时启动 `rAF` 滚屏并同步衔接 `.terminal-frame` 外层溢出与 `terminal.scrollLines()`，每帧更新 `terminal.select(...)`；到缓冲顶/底自然停住，抬手/取消/回到安全区立即停帧；
    - 订阅 `onSelectionChange`、`onScroll`、`onRender`、`onResize` 与 `.terminal-frame` `scroll`，始终由 `terminal.getSelectionPosition()` 同步手柄与操作条位置；当选区因切屏、缓冲裁剪或外部清除变为空时同步复位控制器。

---

### 单元 3：视图集成、旧只读选择层拆除与剪贴板落地

- **目标**：在 `TerminalView.vue` 完成画布双水滴手柄、悬浮「复制 / 选整行」操作条与轻量提示落地，并彻底移除旧只读选择层残留。
- **涉及模块**：`web/src/components/TerminalView.vue`、`web/src/style.css`、`web/src/components/AppIcon.vue`。
- **核心边界与要求**：
  - 覆盖层渲染两枚视觉水滴手柄（带 `≥44×44` px 透明命中热区、垂柄防遮挡样式、滚出视口即隐藏）与悬浮操作条（「复制」「选整行」，拖动期间隐藏）；
  - 「复制」实现 `navigator.clipboard.writeText` 优先 + 离屏只读 `<textarea readonly tabindex="-1">` 降级，成功清空选区并展示约 1s 轻提示，失败保留选区并提示；
  - 退出与清理钩子齐备：双指缩放、实时/草稿发字、展开草稿、切换会话/锁宽/改回滚、无弹窗 `Escape`、`fatalError` 与 `disposeConnection` 均正确退出选区且不抢焦；
  - 彻底拆除底栏「选择文本」按钮、`<section class="terminal-selection">`、`.terminal-selection*`/`.terminal-selecting` 样式以及 `AppIcon.vue` 中冗余的 `selection` 图标，保留整页 UI 壳层的 `user-select: none` 保护。

---

### 单元 4：构建、自动化端到端验收与既有回归

- **目标**：验证全量前端单测、TypeScript 类型与生产构建、内嵌 Go 编译，并通过 `LIMPET_HOME=~/.limpet-dev` 下真实 PTY 的 Playwright 端到端验收与既有 S1–S10 回归。
- **验收要点**：
  - `npm --prefix web test` 与 `npm --prefix web run build` 全绿；
  - 专项 Playwright（移动视口 `375×812` & `360×780`，`hasTouch: true`；另含桌面端检查）覆盖 Spec 014 §7.3 全部条款（长按选词/空白保底、不弹软键盘/不触发 `contextmenu`、TUI 鼠标模式长按与退出不误发、双手柄反转与最小 1 格、边缘滚屏不跳顶且到边停止、选区激活态滑动跟随与出界隐藏、「选整行」与「复制」含降级/失败语义、互斥清选区、旧 UI 已拆除、桌面端零回归）；
  - 原样运行 `tests/limet-reconnect-browser-test.mjs`（S1–S10）全绿；
  - 用普通 `kill` 停掉测试 server 并清理 `.runtime/` 与临时脚本，不动正式 `~/.limpet` 与 `/opt/limpet`；按 `AGENTS.md` 自动 commit（不 push），清晰列出真机待复测项。

## 跨单元关键不变量

1. **单一选区真相源**：选区范围永远由 `xterm.js` 内部 `SelectionModel`（`terminal.select` / `terminal.getSelectionPosition()` / `terminal.getSelection()`）维护，前端不另存并行文本副本。
2. **手势不互抢、退出不弹键盘**：长按定时器、单指惯性滚屏、双指缩放与手柄拖动共享互斥状态；任何退出路径在 `(pointer: coarse)` 下绝不调用 `terminal.focus()` 或主动聚焦输入框。
3. **绝对有界滚屏**：边缘自动滚屏仅在手柄拖动且指尖在上下热区内时由 `rAF` 步进，到达缓冲边界即止，绝不发生坐标跳回 `0` 行或选中页面 UI 控件。

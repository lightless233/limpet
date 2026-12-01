# Plan 014：移动端终端画布原地长按选词、自研双水滴手柄与自控边缘滚屏

- 对应 Spec：[Spec 014](../specs/014-2026-12-01-canvas-touch-selection.md)
- 日期：2026-12-01
- 范围：纯前端（`web/`）；零后端改动（`server/`、`go.mod`、`go.sum` 不变），不修改 `tests/limet-reconnect-browser-test.mjs` 与 `~/.limpet-dev/settings.json`。

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进；单元 1 仅新增纯逻辑模块保证现有视图随时可编译，单元 2 接管触控手势仲裁与选区同步，单元 3 在同一单元内完成新覆盖层集成与旧只读层/旧导出同步拆除，单元 4 集中完成浏览器端到端验收与全量回归。

---

### 单元 1：画布触控选区纯逻辑引擎

- **目标**：建立不依赖真实浏览器的纯 TS 选区算法与几何定位引擎并完成单元测试（**本单元暂不删除旧只读快照/裁剪导出，确保视图层未迁移前随时可构建通过**）。
- **涉及模块**：`web/src/terminal-selection.ts`（在保留现有导出与 `isTouchContextMenu` 的基础上新增画布选区引擎，或单独拆纯函数文件）及 `web/tests/terminal-selection.test.mjs`。
- **核心边界与要求**：
  - 坐标与可见网格投影：屏幕坐标到 0-based `(col, bufRow)` 的**当帧可见行列夹逼映射**、宽字符右半格（`width === 0`）左对齐与右边界完整包含、`end.x === cols` 行右缘表达、跨行 `select(startCol, startRow, length)` 参数换算；
  - 起手智能选词：按字符类别与常见分隔符在单行（并支持 `isWrapped` 软换行跨物理行）向两侧扩展，空白格保底选中 `1` 个单元格；
  - 端点拖动规范化与「选整行」：基于动态读取的锚点与活动点交叉反转并始终保持最小 `1` 格（宽字符 `2` 格）；「选整行」沿 `isWrapped` 扩展为完整起止逻辑行（含 `end.x === cols` 从当前末行继续向后检查续行）；
  - 边缘滚屏速度与浮层几何：边缘热区（`40px`）按比例计算 `4–24 行/秒` 速度、`dt ≤ 32ms` 限幅；结合经过 `translateY` 变换的屏幕矩形与 `.terminal-frame` 内容裁剪区交集判定手柄可见性与防遮挡坐标；操作条按“可见选区上方 → 末行下方 → 选区横跨或整段离开视口时视口顶部居中”自动避让并做视口边距夹逼。
- **完成标准**：`node --test web/tests/terminal-selection.test.mjs` 覆盖上述全部边界与既有 `isTouchContextMenu` 测试并通过。

---

### 单元 2：统一触控手势仲裁与画布选区控制器

- **目标**：整合单指长按、单指惯性滚屏、双指缩放入口互斥、选区激活态非手柄区纵滚浏览、已消费触摸序列兼容鼠标拦截、手柄拖动与自控边缘滚屏、以及含 `showOffset()` 像素位移在内的全链路选区同步。
- **涉及模块**：`web/src/terminal-touch-gesture.ts`、新建画布选区控制器模块（如 `web/src/terminal-canvas-selection.ts`），并与 `web/src/terminal-touch-scroll.ts` 对接。
- **核心边界与要求**：
  - **统一单指手势仲裁（解决 `8px` 死区与第二指互斥）**：
    - 统一追踪起手指 `identifier`、起手坐标、最大累计位移与归属状态；仅在位移 `>= 8px` 后才锁定并进入滚动（杜绝 `1–7px` 微移提前触发滚屏的同时仍弹出长按）；
    - 任何第二指落下（含宿主外或未达缩放距离）立即取消待定长按；长按触发后的当次抬手只收尾、不退出选区；
    - 选区激活期间，非手柄区的单指纵滚即使在 `mouseTrackingMode !== 'none'` 时也统一走本地 `stepVerticalScroll` 浏览，退出后恢复原 TUI 鼠标路径；手柄拖动起手立即中止已有单指惯性。
  - **已消费触摸序列的捕获拦截**：在终端与 `Linkifier` 监听之前的祖先 `capture` 阶段，仅针对已被长按起手或轻点退出消费的触摸序列拦截随后的兼容 `mousemove` / `mousedown` / `mouseup` / `click`（覆盖 `ANY` 模式无按键 `mousemove`），放行独立短按、真实鼠标与操作条按钮。
  - **裁剪失效追踪、并发换代与自控边缘滚屏**：
    - 使用 `terminal.registerMarker`（或等效起点行裁剪标记）追踪选区起点行，被裁出缓冲顶部时立即清选区退出；
    - 手柄拖动每次写回 `terminal.select(...)` 前实时读取当前规范化固定端点，并将指尖投影限在当帧可见网格内；任意行列变更（含仅改列数）、切屏、重连换代立即收口；
    - 边缘自动滚屏严格沿用 `stepVerticalScroll` 顺序（向上先外层 `scrollTop → 0` 再历史 `viewportY → 0`；向下先历史 `viewportY → baseY` 再外层到底），拖动期间通知布局层暂停方案 B `followOuter()`；活动手柄视觉出界隐藏后仍持续追踪触点直到抬手或取消；
    - `terminal-touch-gesture.ts` 的 `showOffset()` 在每次修改 `.xterm-screen` `translateY`（含拖动余量与回弹帧）时同步回调刷新手柄与操作条几何。

---

### 单元 3：视图集成、旧只读层拆除与输入门控迁移

- **目标**：在 `TerminalView.vue` 完成双水滴手柄、悬浮「复制 / 选整行」操作条与轻量提示集成，并**在同一单元内**完整拆除旧只读选择层、旧 `selectionOpen` 门控与旧代码死导出。
- **涉及模块**：`web/src/components/TerminalView.vue`、`web/src/style.css`、`web/src/components/AppIcon.vue`、`web/src/terminal-selection.ts`、`web/tests/terminal-selection.test.mjs`。
- **核心边界与要求**：
  - 覆盖层渲染双水滴手柄（带 `≥44×44` px 透明命中热区、`touch-action: none`、垂柄防遮挡、出界隐藏）与悬浮操作条（拖动中隐藏；「复制」在 `getSelection() === ''` 时直接清选区提前返回、跳过两种写入路径与「已复制」提示以保留既有剪贴板，非空时优先 `navigator.clipboard.writeText` + 离屏只读 `<textarea readonly tabindex="-1">` 降级，成功清选区轻提示，失败保区提示；「选整行」扩展后保持选区打开）；
  - **迁移与清理门控**：逐一移除底栏「选择文本」按钮、`<section class="terminal-selection">`、`AppIcon` `selection` 图标、`.terminal-selection*`/`.terminal-selecting` 样式，以及 `selectionOpen` 在画布/底栏/输入上的全部旧门控（保留接入/重连 `inert`）；
  - 保留 S9 用户主动点按焦点契约；在 `sendUserInput` 成功发送后先清除画布选区再执行 `scrollToBottom()`；实时框 `realtimeKey()` 在有选中区且无顶层弹窗时优先消费 `Escape` 清选区不发 `\x1b`；
  - 同步删除 `terminal-selection.ts` 中仅服务旧只读 `<pre>` 快照与 `copy` 裁剪的函数与对应旧单测，保留 `isTouchContextMenu` 及全路径单测。

---

### 单元 4：构建、自动化端到端验收与既有回归

- **目标**：验证全量前端单测、TypeScript 类型与生产构建、内嵌 Go 编译，并通过 `LIMPET_HOME=~/.limpet-dev` 下真实 PTY 的 Playwright 端到端验收与既有 S1–S10 回归。
- **验收要点**：
  - `npm --prefix web test` 与 `npm --prefix web run build` 全绿；构建测试二进制 `go build -tags limpet_embed ./server`；
  - 专项 Playwright（移动视口 `375×812` & `360×780`，`hasTouch: true`；另含桌面端检查）覆盖 Spec 014 §7.3 全部条款：统一手势（`1–7px` 慢移、宿主外第二指、长按当次抬手不退出、空白格 1 格）、同一 URL 与 `ANY` 模式（DEFAULT/SGR）下的短点正对照 vs 长按该 URL 与选区激活态轻点同一 URL 退出零出站帧与不打开链接（再点一次恢复打开与上报）、流式裁剪起点行自动退选、仅改列数/切屏/重连换代收口、外层与历史同时有余量时的上下交接顺序与越界指尖不跳行/到边停帧、锁宽横移+惯性 `transform` 回弹不漂移、活动柄出界后继续拖滚、TUI 下激活态滑屏浏览、实时框直接发字清选区与 `Escape` 优先清选区、「选整行」与「复制」含空串保剪贴板提前退出及失败降级/保区、旧 UI 拆除与桌面端零回归；
  - 原样运行 `tests/limet-reconnect-browser-test.mjs`（S1–S10）全绿；
  - 用普通 `kill` 停掉测试 server 并清理 `.runtime/` 与临时脚本，不动正式 `~/.limpet` 与 `/opt/limpet`；按 `AGENTS.md` 自动 commit（不 push），清晰列出真机待复测项（含短点放行与长按/退出抑制）。

## 跨单元关键不变量

1. **单一选区真相源**：选区范围由 `xterm.js` `SelectionModel`（`terminal.select` / `getSelectionPosition()` / `getSelection()`）配合起点行裁剪标记共同维护，前端不另存并行文本副本。
2. **单一手势与单一滚动归属**：待定长按（`8px` 死区）、单指惯性滚屏、双指缩放与手柄拖动共享互斥状态；手柄拖动与边缘滚屏复用 `stepVerticalScroll` 交接顺序且期间暂停 `followOuter()`，避免双路径争抢 `scrollTop`。
3. **退出不弹键盘、绝对不跳顶**：任何退出路径在 `(pointer: coarse)` 下绝不主动聚焦画布或弹出软键盘；边缘滚屏到达边界即停并投影到当帧可见网格，绝不跳回 `0` 行或选中页面 UI。

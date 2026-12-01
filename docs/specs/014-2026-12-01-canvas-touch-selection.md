# Spec 014：移动端终端画布原地长按选词、自研双水滴手柄与自控边缘滚屏

- 日期：2026-12-01
- 状态：已实施并上线验收通过（`72536dd`）
- 替代与关联：
  - 正式替代 [Spec 013](013-2026-11-30-mobile-text-selection-and-contextmenu.md) §4（按钮触发只读 `<pre>` 选择层）及底栏「选择文本」入口；
  - 保留 [Spec 013](013-2026-11-30-mobile-text-selection-and-contextmenu.md) §1–§3（画布压制软键盘与触控 `contextmenu` 隔离、底部实时同步输入框与多行草稿、双指缩放 `8–22px`）及既有移动交互修复（方案 B 键盘防重置、触控惯性滚屏、回车收键盘、PC 中文标点）；
  - 零后端改动：完全保持 `server/`、`go.mod`、`go.sum` 及 WebSocket / control 协议不变。
- 前置实证（基于 `@xterm/xterm@6.0.0` 源码与 Android Edge 真机反馈）：
  - **真机阻断根因**：Android Chrome/Edge（Blink）在内嵌 `overflow: auto` 容器上方存在固定顶栏时，向上拖动原生水滴手柄触碰顶栏会把选区起点吸附到 `<pre>` 的 `offset 0` 并瞬间滚到最顶全选；该引擎缺陷无法仅靠 CSS `user-select: none` 根治，因而改由终端画布原生坐标选区 + 自研手柄 + 自控边缘滚屏替代。
  - **已实证（`xterm.js` v6 选区与坐标契约）**：
    - `terminal.select(column, row, length)` 使用 0-based `(column, bufRow)` 并原生支持跨行选区（`length = (endRow - startRow) * cols + (endCol - startCol)`），高亮由当前渲染器（WebGL / DOM）直接绘制；
    - `terminal.getSelectionPosition()` 运行时直接返回 0-based 的 `{ start: { x, y }, end: { x, y } }`（其中 `end` 为半开右边界，`end.x === cols` 表示该行右缘；注意 `xterm.d.ts` 中 `1-based` 注释与实现不符）；
    - `terminal.select()` 仅写入 `selectionStart` 与 `selectionStartLength`（不写 `selectionEnd`），而 `SelectionModel.handleTrim()` 仅在 `selectionEnd` 存在且 `< 0` 时清除选区，程序化选区起点行被裁出缓冲顶部时会被夹回第 `0` 行继续指向后续行；且 `SelectionService` 仅在行数变化（`rowsChanged`）时清选区，仅列数变化触发 reflow 时旧坐标仍可能残留；
    - `terminal.getSelection()` 原生处理宽字符（中日韩字符 / Emoji）、软换行（`isWrapped`）拼接与行尾空白裁剪；
    - `xterm.js` 在 `.xterm` 上冒泡监听 `mousedown`（并在 `document` 上注册 `mouseup`），`ANY` 鼠标模式下还在 `.xterm` 上监听无按键 `mousemove`（SGR 编码会以 `wasUserInput=true` 调用 `triggerDataEvent` 从而清除选区），`Linkifier` 在 `.xterm-screen` 上冒泡监听 `mousedown` / `mouseup`；触屏设备通常在 `touchend` 后补发兼容鼠标事件。

## 目标

让手机用户在终端画布上**原地长按即可直接选中文字**（无需先点按钮切换模式），通过自研双水滴手柄与自控速度的边缘滚屏稳定跨多屏调整范围，并用悬浮操作条完成「复制」或「选整行」，彻底消除跨屏跳顶全选与误选页面 UI 问题，同时拆除旧的只读 `<pre>` 选择层与底栏「选择文本」按钮。

## 一、统一触控手势仲裁、长按起手与鼠标上报协调

### 1.1 统一手势仲裁与 `8px` 死区

- **适用设备**：仅针对触控交互（`(pointer: coarse)` 下的触摸手势）；桌面 `(pointer: fine)` 鼠标拖选、三击、`Ctrl+C`/`Ctrl+V` 与右键菜单行为保持完全不变。
- **单一手势归属与死区**：画布单指长按、单指纵向滚动与双指捏合缩放共用同一套触控归属仲裁，记录起手指 `identifier`、起手坐标、最大累计位移与本次触摸归属：
  - 单指落入 `.terminal-frame` 内容区后处于待定态并启动长按定时器（`420ms`，允许 `400–450ms`）；
  - **死区一致性**：待定期间若单指累计位移仍 `< 8px`，**不得**锁定方向或提前触发任何外层/历史滚动；仅当位移达到 `>= 8px` 时立即取消长按定时器并把本次触摸归属转为滑动；
  - **第二指互斥**：在定时器到期前，**任何第二指落下**（包括落在宿主外或尚未满足 Spec 013 `≥ 20px` 缩放条件的第二指）立即取消待定长按；仅当两指满足 Spec 013 入场条件时启动双指缩放；
  - **长按触发**：始终仅同一单指、最大位移 `< 8px`、终端未处于 `fatalError` 且已挂载就绪时，于 `420ms` 触发进入选区（可调用 `navigator.vibrate?.(10)` 静默容错），并将本次触摸归属锁定为「长按已消费」——**当次长按后的 `touchend` 只用于收尾，绝不触发退出选区**；
  - `touchend`、`touchcancel`、连接销毁或重建时立即取消待定定时器；
  - 开始拖动任一选区手柄时，立即中止已有单指惯性滚屏并清零 `transform` 像素偏移。
- **与 `contextmenu` 隔离配合**：沿用既有的触控 `contextmenu` 拦截（`isTouchContextMenu`）与 `-webkit-touch-callout: none`，确保长按期间绝不弹出浏览器原生上下文菜单或放大镜，也不重定位 `.xterm-helper-textarea` 唤起软键盘。

### 1.2 TUI 鼠标上报优先权与已消费触摸序列拦截

- **移动端长按优先选择**：在 `(pointer: coarse)` 下，无论当前终端是否处于 TUI 鼠标上报模式（`terminal.modes.mouseTrackingMode` 为 `'none'`、`'x10'`、`'vt200'`、`'drag'` 或 `'any'`），**长按画布一律优先进入本地文本选择**。
- **已消费触摸序列的兼容鼠标拦截**：
  - 仅针对**已被本地消费的触摸序列**（① 长按触发选区后的本次触控周期及其抬手尾部，② 选区激活态下在非手柄区轻点退出选区的该次触控周期）：在 `xterm.js` 与 `Linkifier` 监听之前的祖先节点 `capture` 阶段阻止默认行为并终止传播，覆盖浏览器随后为该触摸序列补发的兼容 **`mousemove`、`mousedown`、`mouseup`、`click`**；
  - 上述拦截必须同时阻断 `ANY` 鼠标模式在 `.xterm` 上接收无按键 `mousemove`（避免 DEFAULT 上报或 SGR 以 `wasUserInput=true` 清掉刚建选区），并阻断 `Linkifier` 激活链接；
  - 正常短按轻点（未触发长按、且未处于选区激活态）、下一次独立轻点、真实鼠标事件与悬浮操作条按钮点击**一律放行**。

### 1.3 起手智能选词与宽字符对齐

- 将触点屏幕坐标换算为 0-based 缓冲坐标 `(col, bufRow)`（`col` 夹逼在 `[0, cols - 1]`，`bufRow` 夹逼在 `[0, buffer.length - 1]`）：
  - 若触点落在宽字符右半格（`cell.getWidth() === 0`），起点左对齐至该字符起始列；
  - 若落在非空白格上，向左右按词边界扩展（以空白与常见分隔标点为界，保留英文标识符、路径片段、URL 子串与连续汉字/词段的可用粒度；遇到 `isWrapped === true` 软换行时允许有界跨物理行连接）；
  - 若落在空白格或超出实际字符的空行区，**保底选中该处 `1` 个单元格**（保证长按必有高亮且两枚手柄始终有明确落点）；
- 通过 `terminal.select(startCol, startRow, length)` 写入 `xterm.js` 内部选区模型，并以 `terminal.getSelectionPosition()` 与起点行裁剪追踪共同维持真实选区有效性。

### 1.4 选区激活态浏览、退出与输入门控

- **激活态非手柄区浏览**：当选区激活且用户在**非手柄、非操作条区域**单指滑动（位移 `>= 8px`）时，统一交由本地纵滚（外层滚屏 + xterm 历史惯性滑行）浏览上下文——**即使当前处于 TUI 鼠标上报模式也允许在选区激活期间走本地纵滚浏览**，选区保持不丢失，退出选区后立即恢复原 TUI 鼠标上报路径。
- **输入可用性与提交清选区**：
  - 选区激活期间，底部实时同步输入框、多行草稿条与快捷键栏**保持可用**（不加 `inert` 或禁用）；
  - 当经 `sendUserInput()` 成功向 PTY 提交输入后，**先清除移动端画布选区再执行既有 `scrollToBottom()`**；
  - 聚焦实时输入框且无顶层弹窗时按下 `Escape`，在实时框将 `Escape` 编码发送 `\x1b` **之前**优先消费并清除当前画布选区（不发 `\x1b`）。
- **确定性退出条件**（满足任一即清除选区退出，且退选动作本身**绝不**主动聚焦画布或输入框；保留 Spec 013 §2.3 / S9 中用户主动点击粘性 `Ctrl` 或「输入条」触发的既有焦点契约）：
  1. 在终端画布非手柄、非操作条区域执行新的独立轻点（单指按下并抬起，位移 `< 8px`，且非长按触发当次抬手），并按 §1.2 抑制其兼容鼠标序列；
  2. 开始双指捏合缩放；
  3. 经 `sendUserInput()` 成功发出输入；
  4. 点击底部「输入条」展开草稿、切换会话、切换「锁定原宽」、保存新回滚行数或重连换代销毁连接；
  5. 无顶层弹窗（`dialog[open]` / `.terminal-popover:popover-open`）时按下 `Escape`；
  6. 发生 `fatalError`、实际行列数发生任意变更（`cols` 变更 reflow 或 `rows` 变更）、缓冲切屏（`normal` ↔ `alternate`）、或选区起点行被流式输出裁出缓冲顶部（以及 `getSelectionPosition()` 变为空）。

## 二、自研双水滴手柄、防遮挡与状态同步

### 2.1 视觉形态与热区

- 选区激活时在终端视口覆盖层上渲染两枚独立手柄：
  - **起点手柄**（对应 `start` 坐标，水滴尖端指向上方起点单元格左下角，柄身向下垂落）；
  - **终点手柄**（对应 `end` 坐标，水滴尖端指向上方终点单元格右下角，柄身向下垂落；当 `end.x === cols` 时绘制在该行右缘）；
- **防手指遮挡与可触达热区**：视觉水滴与手指实际按压区均位于所选行下方，透明命中热区至少 **`44×44` CSS px**；手柄自身设置 `touch-action: none`、`-webkit-user-select: none; user-select: none`，避免被父容器触发滚动。
- **遮罩隔离**：覆盖层容器自身设 `pointer-events: none`，仅手柄命中区与操作条按钮开启 `pointer-events: auto`，不阻挡非手柄区浏览或顶栏弹窗。

### 2.2 手柄拖动、裁剪失效追踪、动态锚点与起止反转

- 拖动开始时阻止原生触摸滚动并中止已有单指惯性滚屏，按当前视口/连接代数绑定本次拖动；
- **向上视觉补偿与可见网格投影**：由于手柄本体垂在行下方，拖动映射屏幕 `y` 时扣除约半行到一行的固定垂直偏移，并**严格将指尖投影夹逼在当帧实际可见的网格行列范围内**（禁止越界指尖在视口未滚动时跳过不可见行）；
- **宽字符对齐**：左边界命中宽字符右半格（`getWidth() === 0`）时左对齐到起始列；半开右边界落入宽字符内部时向右扩至覆盖完整宽字符；
- **裁剪失效追踪与动态固定锚点**：
  - 建立或更新选区时，使用 `xterm.js` 行标记（`terminal.registerMarker`）或等效裁剪失效追踪绑定选区起点行；一旦起点行被流式输出裁出缓冲顶部（如 marker 失效 / 行号 `< 0`），立即清除选区退出，绝不沿用夹回第 `0` 行的旧列号选中下一行错误文本；
  - 拖动过程中每次计算并调用 `terminal.select(...)` 前，必须**实时读取当前规范化固定端点坐标**（吸收后台流式输出与裁剪后的最新行号），严禁使用拖动起手时缓存的陈旧行号；
- **起止无缝反转与最小非空约束**：跨过固定锚点时实时交换左右边界并规范为正序选区（活动手柄仍保持与当前指尖绑定）；向锚点逼近重合时最小保留 **`1` 个单元格**（宽字符为 `2` 列），绝不拖空。

### 2.3 唯一真相源与含 `transform` 的全链路同步

- 始终以 `terminal.getSelectionPosition()` 配合裁剪失效标记作为唯一真相源，不仅监听 `onSelectionChange`、`onScroll`、`onRender`、`onResize` 与 `.terminal-frame` `scroll`，还**必须由 `terminal-touch-gesture.ts` 的 `showOffset()` 在每次修改 `.xterm-screen` `translateY`（含拖动像素余量与松手回弹帧）时同步触发浮层几何刷新**；
- 端点坐标按**经过 `translateY` 变换后的 `.xterm-screen` 实际矩形与 `.terminal-frame` 实际内容裁剪区的交集**计算可视性，纵向或锁定原宽横向滚出可视区的手柄立即隐藏，绝不漂移压到顶栏或底栏之上；
- **视觉出界持续跟踪**：拖动中的活动手柄若因边缘滚屏或容器裁剪暂时不可见，窗口/文档层的触摸跟踪与边缘滚屏必须持续保持有效，直至用户抬手（`touchend`）或取消（`touchcancel`）。

## 三、自控边缘自动滚屏

- **触发热区**：在拖动任一手柄期间，当手指纵坐标进入 `.terminal-frame` 顶部边缘热区（距内容顶边 `≤ 40px` 或向上超出顶边）或底部边缘热区（距内容底边 `≤ 40px` 或向下超出底边）时，启动 `requestAnimationFrame` 自动滚屏循环。
- **有界速度曲线**：帧间隔 `dt` 夹逼在 `[0, 32ms]`；滚屏速度随深入热区比例平滑调节，严格限制在 **`4–24 行/秒`**。
- **与 `stepVerticalScroll` 一致的交接顺序与 `followOuter` 隔离**：
  - **向上边缘滚屏**（`delta < 0`）：先将 `.terminal-frame` 外层 `scrollTop` 滚回 `0`，外层到顶后再由 `terminal.scrollLines(-n)` 向上滚 `xterm` 历史至 `viewportY === 0`；
  - **向下边缘滚屏**（`delta > 0`）：先由 `terminal.scrollLines(+n)` 将 `xterm` 历史滚回 `viewportY === baseY`，历史到底后再将 `.terminal-frame` 外层 `scrollTop` 滚到底；
  - **禁止 `followOuter` 抢写**：手柄拖动期间暂停方案 B 的 `followOuter()` 对 `.terminal-frame.scrollTop` 的自动写入，避免后台流式输出或布局回调把用户正在上滚浏览的视口拉回底部；
  - 每步滚动后立即依据最新视口与动态固定锚点，把指尖投影到当帧可见首/末格并更新 `terminal.select(...)`。
- **绝对不跳顶边界**：一旦到达所在方向总边界（外层到顶且 `viewportY === 0`，或外层到底且 `viewportY === baseY`），立即停在该边界单元，**绝不**发生选区跳回缓冲第 `0` 行或选中任何页面 UI 的现象；手指回到安全区、抬起或取消时立即停帧。

## 四、悬浮操作条与剪贴板语义

- **可见性与避让**：
  - 仅在选区激活、且当前**未处于手柄拖动中**（且无顶层弹窗）时显示，提供 **「复制」** 与 **「选整行」** 两个按钮；
  - 优先停靠在当前可见选区首行上方；上方不足时放在可见选区末行下方（避开垂落的水滴手柄）；当选区横跨整个当前视口（起点在视口上方、终点在视口下方）或整段选区暂滚出视口时，停靠在终端视口顶部居中；水平方向始终夹逼在视口安全边界内。
- **「复制」动作与失败诚实性**：
  - 读取 `const text = terminal.getSelection()`；**若 `text === ''`**（例如 §1.3 在空行或行尾无内容处保底选中 1 个空白格，`xterm.js` 行尾裁剪后返回空串），**直接清除选区并提前返回**——跳过 `navigator.clipboard.writeText` 与离屏 `<textarea>` 两种剪贴板写入路径，不弹「已复制」提示，保留系统剪贴板既有内容；
  - 当 `text !== ''` 时，优先写入 `navigator.clipboard.writeText(text)`，不可用或失败时降级为临时离屏只读 `<textarea readonly tabindex="-1">`（设 `inputmode="none"` 与不可见样式并立即移除）执行 `document.execCommand('copy')`，**绝不**唤起虚拟键盘；
  - 复制**成功**后：清除选区并展示简短非侵入轻提示（如「已复制」，约 `1s` 自动消失）；
  - 复制**失败**时：**保留选区不清除**，给出明确失败提示（绝不静默丢弃或假装成功）。
- **「选整行」动作**：
  - 读取当前 `terminal.getSelectionPosition()`，分别沿 `buffer.getLine(r)?.isWrapped` 向上追溯起点所在逻辑行首行（`startCol = 0`）、向下追溯终点所在逻辑行末行（`endCol = cols`，注意若当前 `end.x === cols` 仍从 `end.y` 本行继续向后检查 `isWrapped` 续行），更新 `terminal.select(...)` 并**保持选区与操作条打开**。

## 五、移除旧只读选择层与零回归保护

- **彻底移除旧实现与旧门控**：
  - 删除底栏快捷键右侧的「选择文本」按钮、`<section class="terminal-selection">` 只读 `<pre>` 浮层及相关状态与方法；
  - 逐一移除 `TerminalView.vue` 中仅属于旧只读层的 `selectionOpen` 门控（底层画布与底栏由 `selectionOpen` 控制的 `inert` / `invisible` / `aria-hidden` / `:disabled`，以及 `realtimeActive()` 对 `!selectionOpen.value` 的拒绝），**保留** `status === 'connecting' || status === 'reconnecting'` 的接入/重连屏蔽；
  - 删除 `AppIcon.vue` 中冗余的 `selection` 图标与 `style.css` 中的 `.terminal-selection*` / `.terminal-selecting` 样式；
  - 清理 `terminal-selection.ts` 中仅服务于只读 `<pre>` 快照与 `copy` 裁剪的旧代码与旧单测。
- **明确保留的全局保护**：
  - 保留 `isTouchContextMenu` 及触控 `contextmenu` 拦截逻辑（Spec 013 §1.2）；
  - 保留整页 UI 壳层不可选样式（`button.control`、`.terminal-header`、`.terminal-key-row`、`SessionList` 标题与列表组设 `-webkit-user-select: none; user-select: none`）；
  - 保留底栏快捷键栏、粘性 `Ctrl`、实时同步输入框、多行草稿条、双指缩放、方案 B 键盘防重置、触控惯性滚屏、回车收键盘、PC 中文标点及桌面端鼠标选区/`Ctrl+C`/`Ctrl+V` 全部契约。

## 六、非目标

- 后端 Go 代码（`server/`、`go.mod`、`go.sum`）及 WebSocket / control 帧协议修改；
- 将移动端终端渲染器从 WebGL 回退或强改为 DOM；
- 自研跟随手指的光学放大镜浮窗；
- 修改既有 [limet-reconnect-browser-test.mjs](../../tests/limet-reconnect-browser-test.mjs) 或擅自修改 `~/.limpet-dev/settings.json`；
- 未获用户明确指示前执行 `git push` 或 `deploy/install.sh` 上线。

## 七、验收标准

### 7.1 构建与后端零变动基线

1. **后端零改动**：`server/`、`go.mod`、`go.sum` 无任何修改。
2. **构建与编译通过**：`npm --prefix web test`、`npm --prefix web run build`（`vue-tsc -b` + `vite build`）以及内嵌测试二进制 `go build -tags limpet_embed ./server` 全部通过。

### 7.2 纯逻辑单元测试（`web/tests/`）

3. **选区计算与几何引擎单测**：
   - 坐标换算与可见网格投影夹逼（`col` / `bufRow` 越界、宽字符右半格左对齐、`length` 跨多行、`end.x === cols` 右缘）；
   - 起手智能选词（英文标识符/路径/汉字分词、`isWrapped` 软换行跨行边界、空白格保底选中 1 格）；
   - 双手柄拖动、无缝反转与最小非空 `1` 格（宽字符 `2` 格）保护；
   - 「选整行」沿 `isWrapped` 扩展为完整起止逻辑行（含 `end.x === cols` 场景）；
   - 边缘自动滚屏速度曲线（安全区为 `0`、深入热区递增且夹逼 `4–24 行/秒`、`dt` 限幅 `32ms`）及交接顺序校验、含 `transform` 偏移的手柄/操作条定位与可见性裁切。
   - 保留既有 `isTouchContextMenu` 全路径测试并通过。

### 7.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

4. **专项 Playwright 端到端验证（移动触控视口 `375×812` & `360×780`，`hasTouch: true`）**：
   - **统一手势仲裁与长按起手**：单指 `1–7px` 慢移不提前触发滚动，静止满 `420ms` 正确进入选区，当次长按抬手**不**退出选区，且不唤起软键盘、无系统 `contextmenu`；位移 `>= 8px` 直接滚动不触发长按；任意第二指（含宿主外）落下立即取消待定长按；空白格长按保底选 `1` 格；
   - **TUI 鼠标上报与 WebLinks 对照**：在同一条 URL 与启用 `ANY` 模式下验证：短点正常打开链接 / 上报鼠标；长按该 URL 进入选区、随后**在选区激活时轻点同一 URL 退出选区**，两次序列均**不**触发链接打开，且 DEFAULT 与 SGR `ANY` 模式在长按与退出序列中均产出 **0 条**鼠标出站帧（包括 `mousemove` 均不送达，长按后选区不被清除，退出轻点仅清除选区）；退出后再短点一次同一 URL，确认链接重新正常打开且鼠标上报恢复；
   - **并发变化与唯一真相源**：验证后台流式输出把选区起点行裁出缓冲顶部时自动清除选区（不选到下一行错字）；验证仅改列数 reflow 与改行数均能正常退出；验证拖动期间触发重连换代时旧回调正确隔离收口；
   - **双手柄拖动、边缘滚屏与交接顺序**：验证起点/终点手柄交叉反转、最小保留 1 格；在**外层与历史同时有余量**的布局下，验证向上边缘滚屏先走外层 `scrollTop` 至 `0` 再滚 `xterm` 历史、向下先滚历史至 `baseY` 再滚外层到底，越界指尖被限在当帧可见网格不跳行，到达缓冲顶/底停帧，**绝不跳顶全选或选中任何页面 UI**；验证锁定原宽横移叠加惯性 `transform` 回弹时手柄同步移动不漂移；验证活动手柄滚出可视区隐藏后仍可持续拖动滚屏、抬手立即停帧；
   - **激活态浏览、输入直通与动作按钮**：验证即使在 TUI 鼠标模式下，选区激活时滑非手柄区仍走本地纵滚且不丢选区；验证选区激活时实时输入框直接提交输入会清除选区并送达 PTY、聚焦实时框按 `Escape` 优先清选区且不发 `\x1b`；验证「选整行」扩至完整逻辑行并保留选区；验证「复制」含 `navigator.clipboard` 成功与失败降级/保区语义，以及**空白格/空行保底选中（`getSelection() === ''`）点击「复制」时提前退选、跳过两种写入路径、不弹「已复制」且保留剪贴板原有内容**；验证旧「选择文本」按钮与 `<section class="terminal-selection">` 已彻底移除，窄屏零横向溢出；
   - **桌面零回归**：验证 `(pointer: fine)` 下鼠标拖选、`Ctrl+C`/`Ctrl+V`、PC 中文标点、`Shift+Enter` 均无回归。
5. **既有回归全绿**：使用同轮内嵌测试二进制**原样运行** `tests/limet-reconnect-browser-test.mjs`（S1–S10，尤其 S9 粘性 `Ctrl` 保焦、草稿保焦与重连保稿）全部通过；清理临时脚本与 `.runtime/` 测试产物，不污染正式 `~/.limpet`。

### 7.4 真机手工验收边界（自动化通过后交由用户确认）

6. 自动化浏览器无法完全复现真实触屏驱动与系统级表现，以下体验须由用户手机真机（Android Edge & iOS Safari）最终确认：
   - **短点放行与长按 / 退出轻点抑制**：真机实际兼容鼠标事件（含 `mousemove`/`mousedown`/`mouseup`/`click`）下，短点 TUI/链接正常、长按与退出不误触；
   - 长按画布的触发延迟手感与震动反馈；
   - 垂柄位置与拖动偏移在手指按压下的可见性（手指不遮挡目标字行）；
   - 拖到顶/底边缘自动滚屏的顺滑度与速度，确认在 Android Edge 上再无“往上一滑跳到最上面全选”的问题；
   - 真实系统剪贴板写入与粘贴表现。

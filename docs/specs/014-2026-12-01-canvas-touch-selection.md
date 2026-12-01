# Spec 014：移动端终端画布原地长按选词、自研双水滴手柄与自控边缘滚屏

- 日期：2026-12-01
- 状态：待评审
- 替代与关联：
  - 正式替代 [Spec 013](013-2026-11-30-mobile-text-selection-and-contextmenu.md) §4（按钮触发只读 `<pre>` 选择层）及底栏「选择文本」入口；
  - 保留 [Spec 013](013-2026-11-30-mobile-text-selection-and-contextmenu.md) §1–§3（画布压制软键盘与触控 `contextmenu` 隔离、底部实时同步输入框与多行草稿、双指缩放 `8–22px`）及既有移动交互修复（方案 B 键盘防重置、触控惯性滚屏、回车收键盘、PC 中文标点）；
  - 零后端改动：完全保持 `server/`、`go.mod`、`go.sum` 及 WebSocket / control 协议不变。
- 前置实证（基于 `@xterm/xterm@6.0.0` 源码与 Android Edge 真机反馈）：
  - **真机阻断根因**：Android Chrome/Edge（Blink）在内嵌 `overflow: auto` 容器上方存在固定顶栏时，向上拖动原生水滴手柄触碰顶栏会把选区起点吸附到 `<pre>` 的 `offset 0` 并瞬间滚到最顶全选；该引擎缺陷无法仅靠 CSS `user-select: none` 根治，因而改由终端画布原生坐标选区 + 自研手柄 + 自控边缘滚屏替代。
  - **已实证（`xterm.js` v6 选区与坐标契约）**：
    - `terminal.select(column, row, length)` 使用 0-based `(column, bufRow)` 并原生支持跨行选区（`length = (endRow - startRow) * cols + (endCol - startCol)`），高亮由当前渲染器（WebGL / DOM）直接绘制；
    - `terminal.getSelectionPosition()` 运行时直接返回 0-based 的 `{ start: { x, y }, end: { x, y } }`（其中 `end` 为半开右边界；注意 `xterm.d.ts` 中 `1-based` 注释与实现不符），且内部 `SelectionModel.handleTrim` 会在滚回缓冲裁剪旧行时自动修正行号；
    - `terminal.getSelection()` 原生处理宽字符（中日韩字符 / Emoji）、软换行（`isWrapped`）拼接与行尾空白裁剪；
    - `xterm.js` 鼠标上报与链接点击监听的是 `mousedown` / `mouseup` / `click`（触屏设备在 `touchend` 后派发合成鼠标事件）。

## 目标

让手机用户在终端画布上**原地长按即可直接选中文字**（无需先点按钮切换模式），通过自研双水滴手柄与自控速度的边缘滚屏稳定跨多屏调整范围，并用悬浮操作条完成「复制」或「选整行」，彻底消除跨屏跳顶全选与误选页面 UI 问题，同时拆除旧的只读 `<pre>` 选择层与底栏「选择文本」按钮。

## 一、画布原地长按起手、智能选词与 TUI 鼠标模式协调

### 1.1 长按判定与双指/滚动互斥

- **适用设备**：仅针对触控交互（`(pointer: coarse)` 下的触摸手势）；桌面 `(pointer: fine)` 鼠标拖选、三击、`Ctrl+C`/`Ctrl+V` 与右键菜单行为保持完全不变。
- **长按触发条件**：
  - 单指落入 `.terminal-frame` 内容区后启动长按定时器（`420ms`，允许 `400–450ms`）；
  - 定时器到期前，仅当**始终只有该 1 指在屏幕内**、相对落点位移 `< 8px`、终端未处于 `fatalError` 且已挂载就绪时触发进入选区；
  - 任一前置破坏条件出现（位移 `>= 8px` 进入滑动、第二指落下进入双指缩放、`touchend`、`touchcancel`、连接销毁或重建）时立即取消定时器；
  - 触发时可调用 `navigator.vibrate?.(10)` 提供触觉反馈（静默忽略不支持或无权限环境）。
- **与 `contextmenu` 隔离配合**：沿用既有的触控 `contextmenu` 拦截（`isTouchContextMenu`）与 `-webkit-touch-callout: none`，确保长按期间绝不弹出浏览器原生上下文菜单或放大镜，也不重定位 `.xterm-helper-textarea` 唤起软键盘。

### 1.2 TUI 鼠标上报优先权与合成点击抑制

- **移动端长按优先选择**：在 `(pointer: coarse)` 下，无论当前终端是否处于 TUI 鼠标上报模式（`terminal.modes.mouseTrackingMode` 为 `'none'`、`'x10'`、`'vt200'`、`'drag'` 或 `'any'`），**长按画布一律优先进入本地文本选择**；短按轻点仍按原样走完鼠标上报或链接点击。
- **抑制合成鼠标事件**：
  - 长按触发选区后，该次触摸周期以及后续紧邻抬起时浏览器补发的合成 `mousedown` / `mouseup` / `click` 必须被抑制（不向 `xterm.js` 派发、不向 PTY 发送鼠标序列、不触发 WebLinks 点击）；
  - 选区激活期间在非手柄区轻点退出选区时，同样抑制该次合成 `mousedown` / `mouseup` / `click`，防止用户只是想取消选区却误点到 TUI 按钮或链接。

### 1.3 起手智能选词与宽字符对齐

- 将触点屏幕坐标换算为 0-based 缓冲坐标 `(col, bufRow)`（`col` 夹逼在 `[0, cols - 1]`，`bufRow` 夹逼在 `[0, buffer.length - 1]`）：
  - 若触点落在宽字符右半格（`cell.getWidth() === 0`），起点左对齐至该字符起始列；
  - 若落在非空白格上，向左右按词边界扩展（以空白与常见分隔标点为界，尽量保留英文标识符、路径片段、URL 子串与连续汉字/词段的可用粒度；遇到 `isWrapped === true` 软换行时允许有界跨物理行连接）；
  - 若落在空白格或超出实际字符的空行区，**保底选中该处 `1` 个单元格**（保证长按必有高亮且两枚手柄始终有明确落点）；
- 通过 `terminal.select(startCol, startRow, length)` 写入 `xterm.js` 内部选区模型，并以 `terminal.getSelectionPosition()` 作为唯一事实源。

### 1.4 选区激活态浏览与退出条件

- **激活态单指浏览**：当选区已激活、用户把手指按在**非手柄区域**滑动时，保持正常的单指滚动（外层滚屏 + xterm 历史惯性滑行）以便浏览上下文；选区本身保留在缓冲中，手柄与操作条随视口滚动同步更新位置或越界隐藏。
- **确定性退出条件**（满足任一即调用 `clearSelection()` 退出，且**绝不**主动聚焦终端画布或弹起软键盘）：
  1. 在终端画布非手柄区轻点（单指按下并抬起，位移 `< 8px`）；
  2. 开始双指捏合缩放；
  3. 用户在底部实时同步输入框或草稿条实际提交输入（`sendUserInput`）；
  4. 点击底部「输入条」展开草稿、切换会话、切换「锁定原宽」、保存新回滚行数重建连接；
  5. 无顶层弹窗（`dialog[open]` / `.terminal-popover:popover-open`）时按下 `Escape`；
  6. 发生 `fatalError`，或缓冲切屏（主屏 ↔ 备用屏）/ 滚回裁剪导致 `terminal.getSelectionPosition()` 为空。

## 二、自研双水滴手柄、防遮挡与状态同步

### 2.1 视觉形态与热区

- 选区激活时在终端视口覆盖层上渲染两枚独立手柄：
  - **起点手柄**（对应 `start` 坐标，水滴尖端指向上方起点单元格左下角，柄身向下垂落）；
  - **终点手柄**（对应 `end` 坐标，水滴尖端指向上方终点单元格右下角，柄身向下垂落）；
- **防手指遮挡与可触达热区**：视觉水滴与手指实际按压区均位于所选行下方，透明命中热区至少 **`44×44` CSS px**；手柄自身设置 `touch-action: none`、`-webkit-user-select: none; user-select: none`，避免被父容器触发页面/终端滚动。
- **遮罩隔离**：手柄与悬浮操作条严禁遮挡或阻止顶栏弹窗或系统手势；覆盖层容器自身设 `pointer-events: none`，仅手柄命中区与操作条按钮开启 `pointer-events: auto`。

### 2.2 手柄拖动、宽字符对齐与起止反转

- 拖动开始时阻止原生触摸滚动（`preventDefault()` / 独立通道），记录被拖拽的端点与另一端固定锚点；
- **向上视觉补偿**：由于手柄本体垂在行下方，拖动映射屏幕 `y` 到终端行号时扣除约半行到一行的固定垂直偏移，使水滴尖端所指文字行刚好落在手指上方清晰可见的位置；
- **宽字符对齐**：
  - 作为选区左边界时，若命中宽字符右半格（`getWidth() === 0`），自动对齐到左半格起始列；
  - 作为选区右边界（半开结束列）时，若落在宽字符内部，覆盖完整宽字符到其后一列；
- **起止无缝反转**：当用户把终点柄拖到起点之前（或把起点柄拖到终点之后）时，实时交换固定锚点与活动端点、更新选区为规范正序区间并保持拖动手柄与指尖对应（仅在抬手或通过 `getSelectionPosition()` 重建渲染时始终显示左下为起、右下为终）；
- **最小非空约束**：任一手柄向另一端逼近并重合时，最小保留 **`1` 个单元格**（宽字符为 `2` 列），绝不将选区拖空或消失。

### 2.3 唯一真相源与同步

- 始终以 `terminal.getSelectionPosition()` 作为坐标真相源，监听终端 `onSelectionChange`、`onScroll`、`onRender`、`onResize` 以及外层 `.terminal-frame` 的 `scroll` 事件（以及窗口尺寸变更）刷新手柄与操作条位置；
- 纵向（`viewportY .. viewportY + rows - 1`）或锁定原宽模式横向滚出 `.terminal-frame` 可视范围的端点手柄自动隐藏，**绝不**漂浮覆盖到顶栏 `<header>` 或底部快捷键/输入栏之上；滚回视野后自动重现。

## 三、自控边缘自动滚屏

- **触发热区**：在拖动任一手柄期间，当手指纵坐标进入 `.terminal-frame` 顶部边缘热区（距内容顶边 `≤ 40px` 或已向上超出 `.terminal-frame` 顶边）或底部边缘热区（距内容底边 `≤ 40px` 或已向下超出 `.terminal-frame` 底边）时，启动 `requestAnimationFrame` 自动滚屏循环。
- **有界速度曲线**：
  - 帧间隔 `dt` 夹逼在 `[0, 32ms]` 防切后台跳变；
  - 滚屏速度随指尖深入热区的比例平滑递增，严格限制在 **`4–24 行/秒`**（按行高换算像素步进），兼顾微调可控性与跨多屏效率。
- **外层与历史无缝衔接**：
  - **向上边缘滚屏**：先沿 `terminal.scrollLines(-n)` 滚到 `viewportY === 0`（或外层先到顶后再滚历史——与当前视口几何一致：先消耗完历史或外层余量，具体按自下而上先历史后外层还是先外层后历史保持与页面当前滚动位置一致：若 `.terminal-frame` 处于滚下状态，先将外层 `scrollTop` 滚回 `0` 露出顶端行，再向上滚 `xterm` 历史至 `viewportY === 0`）；
  - **向下边缘滚屏**：先将 `xterm` 历史滚回 `viewportY === baseY`，若外层 `.terminal-frame` 仍有向下溢出（如键盘展开或锁定原宽），继续将 `frame.scrollTop` 滚到底；
  - 每步滚动后立即依据当前指尖位置与新视口更新 `terminal.select(...)`。
- **绝对不跳顶边界**：一旦到达所在方向总边界（外层到顶且 `viewportY === 0`，或外层到底且 `viewportY === baseY`），立即自然停止在该边界单元，**绝不**发生选区跳转到缓冲区第 `0` 行或选中任何页面 UI 的现象；手指回到安全区、抬起（`touchend`）或取消（`touchcancel`）时立即取消动画循环。

## 四、悬浮操作条与剪贴板语义

- **可见性与避让**：
  - 仅在选区激活、且当前**未处于手柄拖动中**（且未打开页面顶层弹窗）时显示，避免拖动时挡住视线或误触；
  - 提供两个主动作按钮：**「复制」** 与 **「选整行」**（满足触控可点区域与清晰语义）。
- **停靠定位**：
  - 优先停靠在当前可见选区首行上方（避开视觉高亮）；
  - 上方空间不足时放在可见选区末行下方（避开垂落的水滴手柄）；
  - 当选区两头都滚出当前视口（选中超出一整屏且正在浏览中间）时，停靠在终端视口顶部居中；
  - 水平方向始终夹逼在终端视口安全边界内，不溢出屏幕左右边缘。
- **「复制」动作与失败诚实性**：
  - 读取 `terminal.getSelection()`（若为空则直接退出）；
  - 优先写入 `navigator.clipboard.writeText(text)`；若剪贴板 API 不可用或抛错（非 HTTPS / 权限受限），降级为临时离屏只读 `<textarea readonly tabindex="-1">`（设置 `inputmode="none"` 与不可见样式并立即清理）执行 `document.execCommand('copy')`，**绝不**唤起虚拟键盘；
  - 复制**成功**后：清除选区并展示简短非侵入提示（如角落轻提示「已复制」，约 `1s` 自动消失）；
  - 复制**失败**时：**保留选区不清除**，给出明确失败提示（绝不静默丢弃或假装成功）。
- **「选整行」动作**：
  - 读取当前 `terminal.getSelectionPosition()`，分别沿 `buffer.getLine(r)?.isWrapped` 向上追溯起点所在的逻辑行首行（`startCol = 0`）、向下追溯终点所在的逻辑行末行（`endCol = cols`），更新 `terminal.select(...)`；
  - 操作后**保持选区与操作条打开**，方便用户直接点「复制」或继续拖拽调整包含行数。

## 五、移除旧只读选择层与零回归保护

- **彻底移除旧实现**：
  - 删除底栏快捷键右侧的「选择文本」按钮；
  - 删除 `<section class="terminal-selection">` 只读 `<pre>` 浮层及相关响应式状态与方法；
  - 删除 `AppIcon.vue` 中不再使用的 `selection` 图标与 `style.css` 中的 `.terminal-selection*` / `.terminal-selecting` 样式；
  - 清理 `terminal-selection.ts` 中仅服务于只读 `<pre>` 快照与 `copy` 裁剪的旧函数与旧单测。
- **明确保留的全局保护**：
  - 保留 `isTouchContextMenu` 及触控 `contextmenu` 拦截逻辑（Spec 013 §1.2）；
  - 保留已落地的整页 UI 壳层不可选样式（`button.control`、`.terminal-header`、`.terminal-key-row`、`SessionList` 标题与列表组设 `-webkit-user-select: none; user-select: none`），防止非选区状态下误触高亮页面按钮；
  - 保留底栏快捷键栏、粘性 `Ctrl`、实时同步输入框、多行草稿条、双指缩放、方案 B 键盘防重置与触控惯性滚屏的全部现有契约；
  - 桌面端 `(pointer: fine)` 鼠标选区、`Ctrl+C`/`Ctrl+V`、PC 中文标点及 `Shift+Enter` 行为零回归。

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
   - 坐标换算与边界夹逼（含 `col` / `bufRow` 越界、宽字符右半格左对齐、`length` 跨多行计算）；
   - 起手智能选词（英文标识符/路径/汉字分词、`isWrapped` 软换行跨行边界、空白格保底选中 1 格）；
   - 双手柄拖动与无缝反转、宽字符右边界展开、最小非空 `1` 格（宽字符 `2` 格）保护；
   - 「选整行」沿 `isWrapped` 扩展为完整起止逻辑行；
   - 边缘自动滚屏速度曲线（安全区为 `0`、深入热区递增且夹逼在 `4–24 行/秒`、`dt` 限幅 `32ms`）及操作条上下/居中避让停靠定位与边界夹逼。
   - 保留既有 `isTouchContextMenu` 全路径测试并通过。

### 7.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

4. **专项 Playwright 端到端验证（移动触控视口 `375×812` & `360×780`，`hasTouch: true`）**：
   - **长按起手与不唤键盘**：在画布长按 `≥ 420ms` 后自动选中词（空白格保底 1 格），显示两枚水滴手柄与悬浮操作条（含「复制」「选整行」），且 `.xterm-helper-textarea` 不唤起软键盘、无系统 `contextmenu`；普通滑动（`< 420ms` 或位移 `≥ 8px`）正常滚动不误触发选区；
   - **TUI 鼠标上报优先与点击抑制**：在启用 SGR / DEFAULT 鼠标上报的测试程序里，轻点画布仍向 PTY 上报鼠标事件；长按进入选区及轻点空白退出选区均**不**向 PTY 发送鼠标点击序列，也不触发 WebLinks 打开链接；
   - **双手柄拖动、反转与自控边缘滚屏不跳顶**：拖动起点/终点手柄（含越过对端反转、最小保留 1 格不消失）实时更新选区范围；拖至顶部/底部边缘热区持续触发多帧平滑滚屏（先外层后历史或先历史后外层衔接连续），到达历史最顶或底部即停，**绝不发生跳顶全选或选中任何页面 UI**；松手恢复显示操作条；
   - **激活态浏览与「选整行」/「复制」**：选区激活时在非手柄区滑动屏幕，手柄跟随行号移动并在滚出可视区域时隐藏、绝不漂移压到顶/底栏；点「选整行」扩展为完整逻辑行并保持选区；点「复制」写入准确终端文本（含宽字符与软换行合并）、清除选区并展示反馈提示；模拟 `navigator.clipboard.writeText` 失败时验证降级复制与失败保区语义；
   - **互斥与清理**：验证双指缩放、输入发送、展开草稿、`Escape`、切屏清选区（退出不聚焦画布）；验证旧「选择文本」按钮与 `<section class="terminal-selection">` 已彻底移除，窄屏零横向溢出；
   - **桌面零回归**：验证 `(pointer: fine)` 下鼠标拖选、`Ctrl+C`/`Ctrl+V`、PC 中文标点、`Shift+Enter` 均无回归。
5. **既有回归全绿**：使用同轮内嵌测试二进制**原样运行** `tests/limet-reconnect-browser-test.mjs`（S1–S10，尤其 S9）全部通过；清理临时脚本与 `.runtime/` 测试产物，不污染正式 `~/.limpet`。

### 7.4 真机手工验收边界（自动化通过后交由用户确认）

6. 自动化浏览器无法完全复现真实触屏驱动与系统级表现，以下体验须由用户手机真机最终确认：
   - Android Edge 与 iOS Safari 上长按画布的触发延迟手感与震动反馈；
   - 垂柄位置与拖动偏移在手指按压下的可见性（手指不遮挡目标字行）；
   - 拖到顶/底边缘自动滚屏的顺滑度与速度是否适中，确认在 Android Edge 上再无“往上一滑跳到最上面全选”的问题；
   - 真实系统剪贴板写入与粘贴表现。

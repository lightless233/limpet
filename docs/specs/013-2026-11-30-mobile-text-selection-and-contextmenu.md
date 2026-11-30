# Spec 013：移动端长按误弹键盘隔离与只读文本选择层

- 日期：2026-11-30
- 状态：待审计（草案）
- 来源与前置实证：2026-11-30 手机端长按选中与复制故障排查及源码核查，各前置事实与验证边界如下：
  - **已实证（`@xterm/xterm@6.0.0` `contextmenu` 与焦点机制）**：`xterm.js` 在终端元素上监听 `contextmenu` 并调用 `rightClickHandler`，将隐藏的可编辑 `.xterm-helper-textarea` 移动至点击/长按坐标（`20×20px`、`z-index: 1000`）后立即执行 `textarea.focus()`，同时把 `selectionText` 写入 `textarea` 并 `select()`。移动端 `rightClickSelectsWord` 默认为 `false`（仅 `isMac` 为 `true`），导致手机端长按终端时在手指正下方聚焦了一个空的可编辑输入框，直接触发虚拟键盘弹出且系统菜单仅显示「粘贴」。
  - **已实证（`@xterm/addon-webgl@0.19.0` 与触控选区边界）**：[TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 在支持硬件 WebGL2 的设备上启用 `WebglAddon`，`RenderService` 会卸载 `DomRenderer` 并移除 `.xterm-rows`，终端内容区仅保留 `<canvas>` 位图；同时 `xterm.js` 的 `SelectionService` 仅监听 `mousedown` / `mousemove` / `mouseup` 而无触控选区实现，且 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 为绕开 `xterm.js 6.0.0` 触摸纵滚回归对单指垂直 `touchmove` 调用了 `event.preventDefault()`。因此即使 CSS 设置 `user-select: text`，也无法在画布上通过原生触摸长按选词并跨屏拖拽选择。
  - **已实证（缓冲区 API 能力）**：`xterm.js` `terminal.buffer.active`（覆盖 `normal` 主屏与 `alternate` 备用屏）提供 `baseY`、`viewportY`、`length` 及 `getLine(y)`（含 `isWrapped` 软换行标记与 `translateToString(trimRight)`），可稳定提取保持逻辑行完整性与空格原貌的只读纯文本快照。
  - **待真机手工验收边界（归入 §5.4）**：iOS Safari 与 Android Chrome 真机下的触控 `contextmenu` 事件属性表现、虚拟键盘抑制效果、原生水滴手柄跨屏边缘自动滚屏手感、以及轻点终端打字与输入条粘贴体验，须由真机实测最终确认（自动化浏览器测试仅覆盖通路与契约，不替代真机触控手感）。
- 关联：
  - **零后端改动**：完全保持 `server/`、`go.mod`、`go.sum` 及 WebSocket / control 协议不变；
  - 延续 [Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 自动重连与不抢焦契约、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 移动端底部快捷键栏与输入条契约、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) 桌面剪贴板与 WebGL 渲染契约，以及 [Spec 009](009-2026-11-28-configurable-scrollback.md) 大规模 scrollback 性能基线。

## 目标

1. **根治移动端长按终端误弹键盘与空「粘贴」菜单**：在终端画布区域精准拦截触控来源的 `contextmenu`，阻断 `xterm.js` 将隐藏输入框垫到手指下聚焦；保持桌面鼠标右键菜单 100% 正常工作，保留移动轻点终端呼出键盘打字能力，并明确移动端粘贴依托既有「输入条」原生输入框与系统输入法剪贴板栏。
2. **提供低门槛跨屏「选择文本」只读层**：在底部快捷键栏提供「选择文本」模式切换入口，将当前缓冲区快照（含逻辑行软换行还原）渲染为可自由滚屏的只读纯文本视图，复用手机系统原生长按选词、蓝色水滴手柄、放大镜、边缘自动滚屏与「复制」菜单，完成多屏大段落稳定选中与复制。

## 一、触控 `contextmenu` 隔离与粘贴通路契约

### 1.1 终端宿主捕获阶段触控拦截

- 在终端挂载宿主容器（`.terminal-host`）上于 **捕获阶段（`capture: true`）** 监听 `contextmenu`：
  - 当判定本次 `contextmenu` 属于触控来源时，调用 `event.preventDefault()` 与 `event.stopPropagation()`，使其在到达 `xterm.js` 内部元素监听器前终止，绝不触发 `rightClickHandler` 对 `.xterm-helper-textarea` 的重定位与聚焦；
  - 当判定属于非触控（如桌面鼠标右键）时，**完全放行**，保持原有 `xterm.js` 右键选区/粘贴菜单行为不变。
- **触控来源精准判定规则**：
  1. 若 `contextmenu` 事件自身携带非空 `pointerType`（部分现代浏览器 `PointerEvent` 扩展字段）：仅当为 `'touch'` 或 `'pen'` 时判定为触控拦截；若为 `'mouse'` 则直接放行；
  2. 若事件缺失 `pointerType` 或为空字符串，则依据终端宿主内记录的最近一次指针按下/触摸来源（如 `pointerdown` / `touchstart` 与 `mousedown` 的区分）判定：最近输入为触控（`'touch'` / `'pen'`）时拦截，最近输入为 `'mouse'` 时放行；
  3. 若既无事件 `pointerType` 又无任何先验指针记录（如直接合成的 `contextmenu` 事件），则仅在 `matchMedia('(pointer: coarse)').matches && !matchMedia('(any-pointer: fine)').matches` 时拦截，确保带有精确指针的桌面/二合一设备右键不被误伤。
- 在 `@media (pointer: coarse)` 下，仅对 `.terminal-host` 及其内部终端画布施加 `-webkit-touch-callout: none`；**严禁**对只读文本选择层、输入条 `<textarea>` 或回滚设置输入框施加 `-webkit-touch-callout: none` 或 `user-select: none`。

### 1.2 轻点输入与移动端粘贴通路

- **保留单指轻点终端输入**：拦截仅限于触控 `contextmenu`（长按菜单）；单指轻点（tap）终端区域仍按原有路径聚焦终端并唤起软键盘，支持直接按键输入及移动快捷键栏组合发送。
- **移动端粘贴路径不变且可用**：
  - 既有底部「输入条」（`<textarea id="terminal-draft">`）及顶栏工具弹窗均位于 `.terminal-host` 外部，不处于触控 `contextmenu` 拦截范围内，保持系统原生长按选词、拖拽与「粘贴」上下文菜单；
  - 手机端粘贴长文本/剪贴板内容时，用户可通过打开底部「输入条」长按原生粘贴（支持粘贴后预览编辑，再点「发送」或「仅发字」），或轻点终端后直接通过手机输入法工具栏的剪贴板/粘贴快捷项输入。
  - 本 Spec **不**额外在移动快捷栏新增独立一键粘贴按钮（保留 Spec 008 与浏览器剪贴板权限模型的既有边界）。

## 二、移动端只读文本选择层入口、互斥与生命周期契约

### 2.1 底部快捷栏入口与布局约束

- 在底部快捷键栏（`.terminal-footer.terminal-keys`）右侧固定操作区（与「输入条」按钮并排，不随左侧可横滑快捷键条滚出可视区）新增「选择文本」切换按钮：
  - 必须使用 `<button type="button">`，具备明确的 `aria-label="选择文本"`、`title="选择文本"`，并通过 `aria-pressed` 准确反映选择层当前开启状态；
  - 遵循 Spec 007 粗指针热区基线（`@media (pointer: coarse)` 下最小 `44×44` CSS px，`min-inline-size` / `min-block-size` 布局）与 `360px` / `375px` 窄屏零页面横向溢出；
  - 在桌面宽屏细指针（`@media (min-width: 768px) and (pointer: fine)`）下随 `.terminal-keys` 隐藏；在任何窄视口或粗指针设备下可见可用。
- **可用态与禁用边界**：
  - 当底层尚未建立活跃 `Terminal` 实例（首次连接 `ready` 到达前）或已进入致命错误态（`fatalError`）时，「选择文本」按钮呈 `disabled`；
  - 当会话正常结束（`status === 'ended'`）且 `Terminal` 仍保留末屏与历史缓冲区供用户查看时，**允许**打开选择层复制终态输出；
  - 无论当前处于「自适应模式」还是「锁定原宽模式」，只要存在活跃 `Terminal` 实例均允许开启选择层。

### 2.2 焦点控制、输入条互斥与控件联动

- **打开选择层时**：
  1. 主动使终端失焦（收起已打开的虚拟键盘）；
  2. 若底部「输入条」当前处于打开状态，自动收起输入条（**保留 `draft` 草稿文本不清空**），确保同一时刻仅激活一种辅助模式，最大化中间阅读与拖拽选区垂直空间；
  3. 若存在通过外接/系统键盘留下的终端内部选区或仅是普通切换，选择层开启后呈现独立只读文本视图，**绝不**将焦点移入任何 `<textarea>` 或可编辑节点。
- **退出选择层时**（包括点击选择层模式条「完成」按钮、再次点击底部「选择文本」按钮，或外接键盘按下 `Escape`）：
  - 关闭选择层恢复显示底层终端；
  - **严禁在退出时主动调用 `terminal.focus()`**，避免在用户刚完成复制后意外再次顶起手机虚拟键盘遮挡屏幕。
- **选择层打开期间的关联控件行为**：
  - 点击底部「输入条」按钮：自动关闭选择层，并立即打开且聚焦「输入条」（与从正常终端打开输入条一致，恢复保留的草稿）；
  - 底部快捷键栏左侧的终端控制按键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter` 及粘性 `Ctrl`）在选择层打开期间统一置为 `disabled`，防止用户误触盲按向隐藏在背后的实时终端发送控制字符；
  - 顶栏「滚到底部」按钮在选择层打开期间保持可用，点击后将选择层文本容器平稳滚动到底部；
  - 顶栏切换「锁定原宽」（重建连接实例）或发生不可恢复错误（`fatalError`）时，自动关闭选择层。

### 2.3 底层终端存活、`inert` 隔离与重连防抢焦

- **底层终端保持存活与静默更新**：选择层打开期间，底层的 WebSocket 连接与 `Terminal` 实例继续保持运行并正常接收、解析后台输出与心跳，不断线也不暂停写入；选择层展示的是打开瞬间抓取并冻结的缓冲区快照，不受后台持续刷屏顶跑。
- **覆盖隔离与 `inert` 范围收窄**：
  - 选择层覆盖于终端视口区域（`.terminal-viewport`）之上，覆盖期间底层终端承载节点设置 `inert` 与 `aria-hidden="true"`，防止读屏穿透或误触底层画布；
  - 既有断线/重连（`status === 'connecting' || status === 'reconnecting'`）的 `inert` 隔离**必须仅作用于底层终端承载节点，严禁施加在选择层外壳上**：即使用户在选择文本过程中遭遇手机切网、锁屏恢复导致的后台自动重连，选择层仍保持完全可滚、可长按拖拽选择、可复制且可随时退出，且网络重连重建完成后不得静默清空用户正在选择的内容。
- **重连后防抢焦**：重连收到 `ready` 并执行默认自动聚焦检查时，若选择层当前处于打开状态，**绝不**调用 `terminal.focus()`。

## 三、缓冲区快照提取、软换行还原与有界分窗加载契约

### 3.1 缓冲区读取与逻辑行规范化

- 从 `terminal.buffer.active` 读取文本内容（兼容 `normal` 主屏与运行 `vim` / `less` / `htop` / TUI 时的 `alternate` 备用屏）。
- **物理行提取与软换行还原**：
  - 对每条物理行调用 `translateToString(true)` 裁剪行尾未写入的空单元格（含宽字符在行尾触发自动折行留下的尾随空位），同时保留程序实际输出的中间空格；
  - 若某物理行 `isWrapped === true`（由终端自动折行产生，而非程序输出 `\n`），将其无分隔符拼接回上一逻辑行末尾，确保窄屏手机下被折断的长命令、URL 或自然段落恢复为完整连续的一行；
  - 将单元格内的不换行空格 `\u00a0` 规范化为普通空格 `' '`，避免复制命令或代码到编辑器/终端后引发语法或匹配异常。
- **尾部空行裁剪与全空态**：
  - 裁剪整个提取结果末尾的连续空白行直至最后一个非空内容行（保留内容中间的真实空行）；
  - 若缓冲区无任何非空行，选择层显示简洁只读空态提示（如「当前终端暂无可选文本」），不渲染可报错或误导的空白可编辑框。

### 3.2 有界一次性冻结快照与跨屏分窗渲染

为兼顾手机端「一次跨多屏大段落复制」与 [Spec 009](009-2026-11-28-configurable-scrollback.md) 高达 `1,000,000` 行 scrollback 下的低内存与打开瞬时响应：

- **有界一次性冻结快照（防行号漂移与内存爆炸）**：
  - 在用户打开选择层的瞬间，以当前终端视口顶部物理行 `anchorY = buffer.viewportY`（以及视口底缘 `viewportBottom = anchorY + terminal.rows`）为基准，从 `buffer` 一次性向回最多冻结 **`10,000`** 个物理行、向后（仅当视口停在历史回滚区上方时）最多冻结 **`2,000`** 个物理行；
  - 冻结窗口的起点与终点按 `isWrapped` 向外扩展对齐到完整逻辑行边界；为防止极端单行无限无换行输出突破预算，单侧边界对齐最多额外延伸 **`200`** 个物理行；
  - 逻辑行合并后，以冻结快照数组中每条逻辑行对应的起始物理行号作为位置锚点；此后的向上/向下展开**仅读取该冻结快照**，彻底免疫后台持续输出触发旧行淘汰（scrollback trim）或重连清屏导致的索引漂移、重复或漏行。
- **首屏 DOM 分窗渲染**：
  - 首屏不一次性向 DOM 注入全部 `10,000+` 行，而是围绕打开瞬间视口切出首屏渲染窗口：从视口顶部向回最多 **`1,500`** 个物理行、自视口顶部向后最多 **`500`** 个物理行（均对齐到冻结快照中的完整逻辑行）；
  - 渲染文本区保持极简 DOM 结构（避免万级 `<div>`/`<span>` 节点树拖垮手机浏览器的原生文本选区与滚动重排），同时支持在打开后精准定位：
    - 若打开时终端正贴底显示（`viewportY >= baseY`），选择层打开后自动滚动至内容底部；
    - 若打开时用户已在回看更早历史（`viewportY < baseY`），选择层打开后精准滚动，使对应原 `viewportY` 的逻辑行对齐至阅读视口顶部。
- **前后增量展开与阅读位置补偿**：
  - 当冻结快照中在当前渲染窗口之前仍有更早逻辑行时，文本区顶部提供轻量「加载更早（剩余 N 行）」操作条；点击后向渲染窗口前部追加最多 **`2,000`** 个物理行对应的逻辑行，并在 DOM 更新后按 `scrollHeight` 增量同步补偿 `scrollTop`，保证用户当前正在阅读/查看的文字在屏幕上静止不跳动；
  - 当冻结快照在当前窗口之后仍有更新内容时，文本区底部提供「加载更新（剩余 N 行）」操作条，每次向后追加最多 **`2,000`** 个物理行对应的逻辑行；
  - 当已展开至冻结快照最早边界、而打开瞬间缓冲区中仍存在超越 `10,000` 行冻结上限的更早历史时，在顶部明确提示「已显示本次快照最早内容（最多保留打开前 10,000 行）」，避免用户误以为历史丢失。

### 3.3 只读文本区排版、双主题选区高亮与原生菜单兼容性

- **纯文本只读容器**：
  - 必须采用非可编辑语义容器（如 `<pre>`），严禁使用 `<textarea>`、`readonly <input>` 或 `contenteditable`；
  - 字体与排版：`font-family: var(--limpet-mono)`、与当前终端同步的 `fontSize`、`line-height` 保持舒适可读、`white-space: pre-wrap`、`overflow-wrap: anywhere`、`user-select: text`、`-webkit-user-select: text`、`overscroll-behavior: contain`；
  - 选择层顶部轻量模式条（标题/简明提示「长按文字拖拽选择并复制」与「完成」按钮）属于操作 chrome，应用 `user-select: none`（禁止覆盖到文本正文容器上）并适配左右安全区 `env(safe-area-inset-*)`，防止全选或拖过顶边时把按钮文字一起选中。
- **双主题高对比与原生选区样式**：
  - 在暗色（`#121417` 背景 / `#E6EAF0` 文字）与浅色（`#f3f2ee` 背景 / `#1f242c` 文字）两套主题下保持正文对比度 `≥ 4.5:1`，并通过 `::selection` 统一选区高亮配色（暗色 `#60a5fa66`、浅色 `#bfd8f2`），与终端画布主题无缝衔接。
- **不叠加自定义浮动复制气泡**：
  - 触控端系统在长按选中文字后会自动弹出原生操作栏（复制 / 全选 / 翻译 / 分享）；本 Spec **不**额外渲染拦截 `selectionchange` 的浮动复制气泡，避免与系统原生菜单及水滴拖拽手柄遮挡碰撞。

## 四、非目标

以下内容明确不在本 Spec 范围内：

- 后端 Go 代码（`server/`、`go.mod`、`go.sum`）及 worker / WebSocket 二进制或控制帧协议修改；
- 在 `<canvas>` 上自研触摸长按选词、自定义拖拽手柄或边缘滚动状态机，或在移动端禁用 `WebglAddon`；
- 在移动快捷栏新增独立一键粘贴按钮或触控浮动复制菜单；
- 重构 `SessionList.vue`、`App.vue` 会话路由或 PWA Service Worker；
- 未获用户明确指示前执行 `deploy/install.sh` 上线或 `git push`。

## 五、验收标准

### 5.1 构建与后端零变动基线

1. **后端零改动**：`server/`、`go.mod`、`go.sum` 无任何修改。
2. **前端构建与单测**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过；使用 `PKG_CONFIG_PATH="$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}" go build -tags limpet_embed` 内嵌编译成功。

### 5.2 纯逻辑单元测试（`web/tests/`）

3. **缓冲区快照提取与分窗逻辑全覆盖**：
   - `isWrapped` 跨多行软换行无分隔合并（含中文宽字符行尾自动折行、`translateToString(true)` 去除尾部 padding、显式中间空格保留与 `\u00a0` 转 `' '`）；
   - 末尾连续空行裁剪至最后非空行，以及全空缓冲区返回空状态标识；
   - 围绕 `viewportY` 的有界冻结上下界（向回最多 `10,000` 物理行、向后最多 `2,000` 物理行）及逻辑行边界对齐与单侧 `200` 行安全上限；
   - 首屏视口前后分窗切片与视口锚点逻辑行切分（前段 / 视口起点之后段），以及「加载更早」「加载更新」增量步进（每次最多 `2,000` 物理行）与冻结边界 / 截断提示状态；
   - 触控 vs 鼠标 `contextmenu` 判定覆盖：事件 `pointerType` 为 `'touch'`/`'pen'` vs `'mouse'`、缺省 `pointerType` 依赖最近指针记录、以及无先验指针时按粗/细指针媒体特性降级。

### 5.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

4. **专项 Playwright 端到端验证（移动触控与桌面双场景）**：
   - **移动端长按不误弹键盘与不触发空粘贴**：在移动视口 + `hasTouch: true` 下向终端画布派发触控来源 `contextmenu`（覆盖带 `pointerType: 'touch'` 与缺失 `pointerType` 但先发生 `touchstart`/`pointerdown` 两类路径），验证事件被取消、`.xterm-helper-textarea` 保持初始离屏位置且未获得焦点；轻点终端后确认终端仍可正常聚焦输入；
   - **桌面右键零回归**：在桌面细指针下派发鼠标右键 `contextmenu`，验证事件未被拦截，`.xterm-helper-textarea` 仍按 `xterm.js` 原生逻辑响应；
   - **底部入口、跨屏长文复制、锚点定位与加载补偿**：在 375px 窄屏（无页面横向溢出）下点击底部「选择文本」进入只读层，验证文本容器为非 `<textarea>`/`contenteditable` 元素且 `user-select: text`、支持跨行长段落（含长行软换行还原与中文文本）通过浏览器原生 Selection API 选中并读回完整连续无断行错位文本；验证历史回看中段打开时精确对齐对应视觉行、点击「加载更早」后阅读位置保持稳定不跳回顶部、贴底打开时自动滚动到底部；
   - **互斥、重连保护与后台输出隔离**：验证打开选择层收起输入条但保留 `draft`、禁用左滑快捷键、重连期间选择层无 `inert` 且重连 `ready` 不抢焦点、后台持续输出不冲改已打开的选择层内容、退出选择层后不聚焦 `.xterm-helper-textarea`、会话 `ended` 仍可打开选择层复制末屏；验证暗/浅双主题与 `adaptive` / `lockedWidth` 双模式可用。
5. **既有浏览器回归全绿**：使用同轮内嵌二进制运行 `tests/limet-reconnect-browser-test.mjs` 全部场景（S1–S10）通过。

### 5.4 真机手工验收边界（自动化通过后交由用户确认）

6. 自动化环境仅验证通路、DOM 契约与事件隔离，以下依赖手机操作系统与输入法原生的交互表现由用户真机实测拍板：
   - iOS Safari 与 Android Chrome 下长按终端画布不再弹出虚拟键盘和空「粘贴」菜单；
   - 进入「选择文本」层后原生长按选词、拖动蓝色水滴手柄跨多屏边缘自动滚屏与系统「复制」手感；
   - 单指轻点终端唤起键盘输入与通过底部「输入条」长按原生粘贴的日常流程顺畅度。

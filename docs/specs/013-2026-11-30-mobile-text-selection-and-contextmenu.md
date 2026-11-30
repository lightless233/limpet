# Spec 013：移动端长按误弹键盘隔离与只读文本选择层

- 日期：2026-11-30
- 状态：待复审（已按首轮审计修订）
- 来源与前置实证：2026-11-30 手机端长按选中与复制故障排查及源码核查，各前置事实与验证边界如下：
  - **已实证（`@xterm/xterm@6.0.0` `contextmenu` 与焦点机制）**：`xterm.js` 在非 Firefox 浏览器下于终端元素监听 `contextmenu` 并调用 `rightClickHandler`（Firefox 挂在右键 `mousedown` 上），将隐藏的可编辑 `.xterm-helper-textarea` 移动至点击/长按坐标并立即执行 `textarea.focus()`，同时把 `selectionText` 写入 `textarea` 并 `select()`。`rightClickSelectsWord` 取自基于 `navigator.platform` 判定的 `isMac`（不能直接等同于所有桌面设备），手机端默认为 `false`，导致手机长按终端时在手指正下方聚焦了一个空的可编辑输入框，直接触发虚拟键盘弹出且系统菜单仅显示「粘贴」。此外，`xterm.js` 在 `mousedown` 监听器中也会独立调用 `focus()`。
  - **已实证（`@xterm/addon-webgl@0.19.0` 与触控选区边界）**：[TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 在支持硬件 WebGL2 的设备上启用 `WebglAddon`，`RenderService` 会替换并销毁 `DomRenderer`、清除旧 `.xterm-rows`，终端正文由 `<canvas>` 位图绘制（输入助手及其他辅助 DOM 仍保留）；同时 `xterm.js` 的 `SelectionService` 仅监听 `mousedown` / `mousemove` / `mouseup` 而无触控选区实现，且 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 会在单指垂直手势应由 `xterm` 历史滚动处理时取消 `touchmove`。因此即使 CSS 设置 `user-select: text`，也无法在画布上通过原生触摸长按选词并跨屏拖拽选择。
  - **已实证（缓冲区 API 能力与复制语义）**：`xterm.js` `terminal.buffer.active`（覆盖 `normal` 主屏与 `alternate` 备用屏）提供 `baseY`、`viewportY`、`length` 及 `getLine(y)`（含 `isWrapped` 软换行标记与 `translateToString(trimRight)`）。按行裁剪尾部空单元格、合并 `isWrapped` 续行并将 `\u00a0` 转为普通空格的生成结果与 `xterm.js` 原生剪贴板复制语义一致（反映当前缓冲区内容，不还原原始 PTY 字节流，也不保留 TUI 擦除后的空白网格列距）。
  - **真机边界与拦截范围声明（归入 §5.4）**：本 Spec 的触控拦截覆盖到达终端宿主的 `contextmenu` → `xterm.js` `rightClickHandler` 路径；iOS Safari 与 Android Chrome 真机下长按是否触及浏览器自身的命中聚焦路径或系统 callout、原生水滴手柄跨屏边缘自动滚屏手感、以及轻点终端打字与输入条粘贴体验，须由真机实测最终确认（自动化浏览器测试仅覆盖通路与契约，不替代真机触控手感）。
- 关联：
  - **零后端改动**：完全保持 `server/`、`go.mod`、`go.sum` 及 WebSocket / control 协议不变；
  - 延续 [Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 自动重连与不抢焦契约、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 移动端底部快捷键栏与输入条契约、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) 桌面剪贴板与 WebGL 渲染契约，以及 [Spec 009](009-2026-11-28-configurable-scrollback.md) 大规模 scrollback 性能基线。

## 目标

1. **根治移动端长按终端误弹键盘与空「粘贴」菜单**：在终端画布区域精准拦截触控来源的 `contextmenu`，阻断 `xterm.js` 将隐藏输入框垫到手指下聚焦；保持桌面鼠标右键菜单 100% 正常工作，保留移动轻点终端呼出键盘打字能力，并明确移动端粘贴依托既有「输入条」原生输入框与系统输入法剪贴板栏。
2. **提供低门槛跨屏「选择文本」只读层**：在底部快捷键栏提供「选择文本」模式切换入口，将当前缓冲区快照（含逻辑行软换行还原）渲染为可自由滚屏的只读纯文本视图，复用手机系统原生长按选词、蓝色水滴手柄、放大镜、边缘自动滚屏与「复制」菜单，完成多屏大段落稳定选中与复制。

## 一、触控 `contextmenu` 隔离与粘贴通路契约

### 1.1 终端宿主触控拦截与来源判定

- 在终端挂载宿主容器（`.terminal-host`）上，于事件到达 `xterm.js` 内部右键处理器之前拦截触控来源的 `contextmenu`：
  - 当判定本次 `contextmenu` 属于触控来源时，阻止其默认行为并终止传播，确保绝不触发 `xterm.js` 的 `rightClickHandler` 对 `.xterm-helper-textarea` 的重定位与聚焦；
  - 当判定属于鼠标右键或键盘调出的上下文菜单时，**完全放行**，保持原有右键选区/粘贴菜单行为不变。
- **按本次手势窗口精确判定来源（防兼容事件覆盖与陈旧状态污染）**：
  1. 若 `contextmenu` 事件自身携带非空 `pointerType`：`'touch'` 或 `'pen'` 判定拦截，`'mouse'` 直接放行；
  2. 若 `contextmenu` 事件缺失 `pointerType` 或为空字符串，则依据本次手势窗口内终端宿主收到的最近一次指针按下来源（如 `pointerdown`）判定：**绝不**让触摸手势末尾浏览器补发的兼容 `mousedown` 覆盖该次触摸记录；同时任何键盘按键操作（`keydown`）均清除先前的触控手势标记，确保陈旧触摸记录不误伤随后键盘触发的上下文菜单；
  3. 若既无事件 `pointerType` 又无未失效的先验手势记录，仅在纯触控环境（`(pointer: coarse)` 且非 `(any-pointer: fine)`）下拦截，确保主指针为精确指针或同时连接鼠标的设备不被误伤。
- 在 `@media (pointer: coarse)` 下，仅对终端画布宿主施加 `-webkit-touch-callout: none`；**严禁**对只读文本选择层、输入条 `<textarea>` 或回滚设置输入框施加 `-webkit-touch-callout: none` 或 `user-select: none`。

### 1.2 轻点输入与移动端粘贴通路

- **保留单指轻点终端输入**：拦截仅限于触控 `contextmenu`（长按菜单）；单指轻点（tap）终端区域仍保持原有轻点聚焦终端与唤起软键盘的路径，支持直接按键输入及移动快捷键栏组合发送。
- **移动端粘贴路径不变且可用**：
  - 既有底部「输入条」（`<textarea id="terminal-draft">`）及顶栏工具弹窗均位于 `.terminal-host` 外部，不处于触控 `contextmenu` 拦截范围内，保持系统原生长按选词、拖拽与「粘贴」上下文菜单；
  - 手机端粘贴长文本/剪贴板内容时，用户可通过打开底部「输入条」长按原生粘贴（支持粘贴后预览编辑，再点「发送」或「仅发字」），或轻点终端后直接通过手机输入法工具栏的剪贴板/粘贴快捷项输入。
  - 本 Spec **不**额外在移动快捷栏新增独立一键粘贴按钮（保留 Spec 008 与浏览器剪贴板权限模型的既有边界）。

## 二、移动端只读文本选择层入口、互斥与生命周期契约

### 2.1 底部快捷栏入口、混合指针与可用态边界

- 在底部快捷键栏（`.terminal-footer.terminal-keys`）右侧固定操作区（与「输入条」按钮并排，不随左侧可横滑快捷键条滚出可视区）新增「选择文本」切换按钮：
  - 必须使用 `<button type="button">`，具备明确的 `aria-label="选择文本"`、`title="选择文本"`，并通过 `aria-pressed` 准确反映选择层当前开启状态；
  - 遵循 Spec 007 粗指针热区基线（`@media (pointer: coarse)` 下最小 `44×44` CSS px，`min-inline-size` / `min-block-size` 布局）与 `360px` / `375px` 窄屏零页面横向溢出；
  - **混合指针与断点规则**：直接沿用既有 `.terminal-keys` 可见性规则——在宽度 `≥ 768px` 且主指针为 `fine` 的设备上随快捷键栏隐藏；在窄屏或粗指针设备下可见可用。
- **区分「新开」与「已打开操作」的禁用边界**：
  - **选择层未打开时**：仅当尚无可用 `Terminal` 实例（首次接入 `ready` 前）或已进入致命错误态（`fatalError`）时「选择文本」按钮呈 `disabled`；当会话正常结束（`status === 'ended'`）或登录失效终态（`status === 'authExpired'`）且页面仍保留本地 `Terminal` 画面时，**允许**打开选择层复制当前保留的终端输出；无论处于「自适应模式」还是「锁定原宽模式」均允许打开；
  - **选择层已打开时**：底部「选择文本」关闭按钮与顶栏「滚到底部」按钮**始终保持可用**，绝不因后台自动重连短暂销毁/重建 `Terminal` 实例而被禁用。

### 2.2 焦点控制、输入条互斥与关联控件联动

- **打开选择层时**：
  1. 主动使终端失焦（收起已打开的虚拟键盘）；
  2. 若底部「输入条」当前处于打开状态，直接收起输入条（**保留 `draft` 草稿文本不清空**，且收起时不触发回焦终端分支），确保同一时刻仅激活一种辅助模式，最大化中间阅读与拖拽选区垂直空间；
  3. 呈现独立只读文本视图，**绝不**将焦点移入任何 `<textarea>` 或可编辑节点。
- **退出选择层时**（包括点击选择层模式条「完成」按钮、再次点击底部「选择文本」按钮，或在无顶层弹窗阻挡时按下 `Escape`）：
  - 关闭选择层恢复显示底层终端；
  - **严禁在退出时主动调用 `terminal.focus()`**，避免在用户刚完成复制后意外再次顶起手机虚拟键盘遮挡屏幕。
- **选择层打开期间的关联控件行为**：
  - 点击底部「输入条」按钮：关闭选择层并立即作为用户显式发起的编辑路径打开且聚焦「输入条」（恢复保留的草稿）；
  - 底部快捷键栏左侧的终端控制按键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter` 及粘性 `Ctrl`）在选择层打开期间统一置为 `disabled`，防止用户误触盲按向隐藏在背后的实时终端发送控制字符；
  - 顶栏「滚到底部」按钮在选择层打开期间将当前已展示的选择层文本内容滚到底部（**不**隐式自动触发「加载更新」）；
  - 顶层原生 `popover`（快速切换会话、终端工具）可在选择层上方打开；当任一 `popover` 处于打开状态时，`Escape` 优先关闭弹窗，**不得**连带关闭选择层；
  - 切换会话、手动切换「锁定原宽」、保存新回滚行数触发重建连接，或发生不可恢复错误（`fatalError`）时，自动关闭选择层。

### 2.3 底层终端存活、`inert` 隔离与重连防抢焦

- **冻结快照归属当前页面会话**：选择层打开期间，底层 WebSocket 与 `Terminal` 实例继续运行、重连与解析后台输出；**自动重连过程必须完整保留当前已打开的选择层与冻结快照**（不清空已加载文本与选区），直到用户退出、切换会话、手动触发模式/回滚重建或发生 `fatalError`。
- **覆盖隔离与 `inert` 范围收窄**：
  - 选择层覆盖于终端视口区域之上，覆盖期间对底层终端承载区（含横向滚动条）设置 `inert` 与 `aria-hidden="true"`，防止读屏穿透或误触底层画布；
  - 既有断线/重连（`status === 'connecting' || status === 'reconnecting'`）的 `inert` 隔离**必须仅作用于底层终端承载区，严禁施加在选择层外壳上**：即使用户在选择文本过程中遭遇网络闪断或后台自动重连，选择层仍保持完全可滚、可长按拖拽选择、可复制且可随时退出。
- **重叠重连后严格防抢焦**：凡在连接建立/重连期间曾与打开的选择层存在时间重叠的重连轮次——无论是「保持选择层打开直到 `ready`」，还是「重连途中先退出选择层、随后 `ready` 到达」——该轮 `ready` 就绪后均**不得**自动调用 `terminal.focus()`（继续保留既有输入条及打开弹窗的防抢焦条件）。

## 三、缓冲区快照提取、软换行还原与有界分窗加载契约

### 3.1 读取时点与逻辑行规范化

- 在打开选择层的瞬间，读取当时已完成解析的 `terminal.buffer.active`（兼容 `normal` 主屏与 `alternate` 备用屏）；会话在选择层打开后进入 `ended` 终态时，保留既有冻结快照不被清空。
- **物理行提取与软换行还原**：
  - 对每条物理行调用 `translateToString(true)` 裁剪行尾未写入的空单元格（含宽字符行尾折行留下的尾随空位），同时保留程序实际输出的中间空格；
  - 若某物理行 `isWrapped === true`，将其无分隔符拼接回上一逻辑行末尾，把窄屏下被自动折断的长命令、URL 或自然段落恢复为完整连续的一行；
  - 将单元格内的不换行空格 `\u00a0` 规范化为普通空格 `' '`，避免复制命令或代码后引发语法或匹配异常。
- **尾部空行裁剪与全空态**：
  - 裁剪整个提取结果末尾的连续空白行直至最后一个非空内容行（保留内容中间的真实空行）；
  - 若裁剪后无任何非空行，选择层显示简洁只读空态提示（如「当前终端暂无可选文本」），跳过滚动定位。

### 3.2 有界一次性冻结快照、半开区间与跨屏分窗

为兼顾手机端「一次跨多屏大段落复制」与 [Spec 009](009-2026-11-28-configurable-scrollback.md) 高达 `1,000,000` 行 scrollback 下的低内存与打开瞬时响应，并彻底消除超长逻辑行导致的界线冲突：

- **有界一次性冻结快照（半开区间与硬边界优先）**：
  - 以打开瞬间的当前视口顶部物理行 `anchorRow = buffer.viewportY` 与视口底缘（含当前可见区）`viewportEnd = min(buffer.length, anchorRow + terminal.rows)` 为基准，定义冻结物理行半开区间 `[freezeStart, freezeEnd)`：
    1. 基础冻结范围：`baseStart = max(0, anchorRow - 10_000)`，`baseEnd = min(buffer.length, viewportEnd + 2_000)`；
    2. 逻辑行边界对齐：尝试沿 `isWrapped` 向外扩展完整逻辑行，但**单侧额外延伸严格以 `200` 物理行为硬上限**；若该逻辑行跨越超过硬上限，则按硬上限直接截断为冻结快照内的片段（**硬边界优先**，绝不突破内存/行数预算）；
    3. 若缓冲区第 `0` 行本身因上游 scrollback 淘汰而呈现 `isWrapped === true`，照常将其视为本次冻结快照首条逻辑行的起点；
  - 记录该冻结逻辑行列表、每条逻辑行在冻结快照内的相对位置锚点，以及在 `freezeStart > 0` 时标记 `truncatedBefore = true`（表示缓冲区中存在超越本次冻结上限的更早历史）。后续一切展开操作仅读取该冻结快照。
- **首屏 DOM 分窗与增量展开（整条已冻结逻辑行优先）**：
  - 首屏渲染从 `anchorRow` 所在逻辑行起，向回取目标 `1,500` 物理行、向后取目标 `500` 物理行，并按已冻结逻辑行边界取整；
  - 每次点击「加载更早」或「加载更新」时，向对应方向扩展目标 `2,000` 物理行并按已冻结逻辑行边界取整；**当单条已冻结逻辑行本身跨度超过目标预算时，至少完整推进该 `1` 条逻辑行**，避免零推进卡死；
  - 顶部/底部操作条展示的剩余行数与「已显示本次快照最早内容」提示均严格依据当前实际冻结范围计算。
- **视口精准定位与阅读位置补偿**：
  - **自适应与锁定原宽模式均以 `terminal.buffer.active` 的 `viewportY` / `baseY` 作为锚点依据**；
  - 非空快照打开后：若 `viewportY >= baseY`，或原 `viewportY` 落在已被裁剪的尾部空行区，直接滚动至内容底部；否则定位到对应 `viewportY` 的逻辑行（在可滚动范围内尽量靠顶）；
  - 向上点击「加载更早」插入更早文本（包括最后一次展开将顶部操作条替换为边界提示的高度变化场景）后，保持用户当前阅读的文字位置在屏幕上静止不跳动（使用单一位置补偿机制，禁止与浏览器原生滚动锚定互相叠加导致位置偏移）。

### 3.3 只读文本区排版、双主题选区高亮与原生菜单兼容性

- **纯文本只读容器**：
  - 必须采用非可编辑语义容器（如 `<pre>`），严禁使用 `<textarea>`、`readonly <input>` 或 `contenteditable`；
  - 使用与终端一致的等宽字体栈及当前终端字号，保留换行并允许超长无空格串自动换行，开启原生 `user-select: text` 与 `overscroll-behavior: contain`；
  - 选择层顶部轻量模式条（简洁提示与「完成」按钮）属于交互 chrome，应用 `user-select: none` 并遵守左右安全区 `env(safe-area-inset-*)`，防止拖拽/全选误选中按钮文字。
- **双主题高对比与原生选区样式**：
  - 在暗色与浅色两套主题下均保持正文高对比可读（`≥ 4.5:1`）及清晰可见的 `::selection` 选区高亮，与终端画布主题无缝融合。
- **不叠加自定义浮动复制气泡**：
  - 触控端系统在长按选中文字后会自动弹出原生操作栏；本 Spec **不**额外渲染拦截 `selectionchange` 的浮动复制气泡，避免与系统原生菜单及水滴拖拽手柄遮挡碰撞。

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
2. **前端构建与单测**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过；使用 `PKG_CONFIG_PATH="$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}" go build -tags limpet_embed ./server` 内嵌编译成功。

### 5.2 纯逻辑单元测试（`web/tests/`）

3. **缓冲区快照提取、边界冲突消解与触控判定全覆盖**：
   - `isWrapped` 跨多行软换行无分隔合并（含中文宽字符折行、`translateToString(true)` 去尾空、保留显式中间空格与 `\u00a0` 转 `' '`）；
   - 缓冲第 `0` 行为 `isWrapped` 续行时的安全处理、末尾连续空行裁剪、锚点 `viewportY` 落在被裁空行区时的定位回退，以及全空缓冲区返回空态标识；
   - 半开区间冻结硬边界（向回 `10,000` / 自 `viewportEnd` 向后 `2,000` / 对齐上限 `200`）与单条超过 `2,000` 物理行的超长逻辑行在硬边界截断及展开「至少推进 1 条」的协同；
   - 首屏视口分窗、前后增量展开与剩余行数/截断提示标志；
   - 触控 vs 鼠标 `contextmenu` 判定全路径：事件 `pointerType` 为 `'touch'`/`'pen'` vs `'mouse'`、缺省 `pointerType` 时「`pointerdown(touch)` → 兼容 `mousedown` → `contextmenu`」仍判定为触控拦截、「陈旧触摸后发生 `keydown` → 键盘触发 `contextmenu`」放行、同页随后真实鼠标右键放行，以及无先验记录时按粗/细指针能力降级。

### 5.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

4. **专项 Playwright 端到端验证（移动触控、混合指针与桌面场景）**：
   - **移动端长按拦截与轻点输入保留**：在移动视口（`hasTouch: true`）建立**已失焦基线**并记录 `.xterm-helper-textarea` 初始坐标，向终端宿主派发触控 `contextmenu`（覆盖带 `pointerType: 'touch'` 及「`touchstart`/`pointerdown(touch)` + 兼容 `mousedown` + 无 `pointerType` `contextmenu`」），验证事件被取消、`.xterm-helper-textarea` 未发生本次重定位且未获焦；在主指针为 `fine` 且支持触控（`hasTouch: true`）设备上同样拦截触控菜单；通过 Playwright 触控 tap 轻点终端后验证可正常聚焦输入；
   - **桌面右键零回归**：在同页面或桌面细指针下派发鼠标右键 `contextmenu`，验证事件未被拦截，`.xterm-helper-textarea` 按 `xterm.js` 原生逻辑响应；
   - **底部入口、跨屏长文复制、锚点定位与展开补偿**：在 `375px` 窄屏（零页面横向溢出）下点击底部「选择文本」进入只读层，验证文本容器为非 `<textarea>`/`contenteditable` 且 `user-select: text`、支持跨越多个视口高度且含窄屏折行长段落/中文的原生 DOM `Selection` 选中并读出完整连续文本；在**默认 `10,000` scrollback** 下写入约 `2,500` 行测试真实历史回看打开定位与点击「加载更早」（含最后一次展开将顶部按钮替换为边界提示）后阅读位置坐标稳定不变；验证贴底打开自动滚到底部（超过 `10,000` 行冻结边界分支由 U1 单测保证，不修改全局 `settings.json`）；
   - **互斥、重连不丢快照、不抢焦与终态覆盖**：验证打开选择层收起输入条并保留 `draft`、禁用左侧快捷键、顶层 `popover` 打开时按 `Escape` 优先关弹窗而不关选择层；分别验证「重连期间选择层保持打开直到 `ready`」与「重连途中先退出选择层、随后 `ready` 到达」均不触发 `terminal.focus()`，且重连短暂销毁 `term` 期间底部关闭按钮与顶栏「滚到底部」均保持可用、选择层无 `inert` 且快照完整保留；验证后台持续输出不冲改已打开的选择层、退出选择层后不聚焦 `.xterm-helper-textarea`；验证会话正常 `ended`（确认末行输出已渲染入屏后）及 `authExpired` 保留本地 `term` 时仍可打开选择层复制；覆盖暗/浅双主题及自适应/锁定原宽双模式。
5. **既有浏览器回归全绿**：使用同轮内嵌二进制运行 `tests/limet-reconnect-browser-test.mjs` 全部场景（S1–S10）通过。

### 5.4 真机手工验收边界（自动化通过后交由用户确认）

6. 自动化环境仅验证通路、DOM 契约与事件隔离，以下依赖手机操作系统与输入法原生的交互表现由用户真机实测拍板：
   - iOS Safari 与 Android Chrome 下长按终端画布不再弹出虚拟键盘、系统 callout 和空「粘贴」菜单；
   - 进入「选择文本」层后原生长按选词、拖动蓝色水滴手柄跨多屏边缘自动滚屏与系统「复制」手感；
   - 单指轻点终端唤起键盘输入与通过底部「输入条」长按原生粘贴的日常流程顺畅度。

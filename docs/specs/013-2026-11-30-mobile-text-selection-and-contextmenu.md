# Spec 013：移动端输入托管（实时同步输入框 + 禁弹键盘）、双指缩放字号与只读文本选择层

- 日期：2026-11-30
- 状态：已实施并验收（自动化验收通过，§6.4 真机待用户确认）
- 来源与前置实证：2026-11-30 手机端长按选中复制故障排查、Orca 移动端交互参考及源码核查，各前置事实与验证边界如下：
  - **已实证（`@xterm/xterm@6.0.0` `contextmenu`、焦点与 `disableStdin` 副作用）**：
    - `xterm.js` 在非 Firefox 浏览器下于终端元素监听 `contextmenu` 并调用 `rightClickHandler`（Firefox 挂在右键 `mousedown` 上；所查 Gecko 长按路径直接派发 `contextmenu` 而不先发右键 `mousedown`），将隐藏的可编辑 `.xterm-helper-textarea` 移动至点击/长按坐标并立即执行 `textarea.focus()`，同时把 `selectionText` 写入 `textarea` 并 `select()`。`rightClickSelectsWord` 取自基于 `navigator.platform` 判定的 `isMac`（不能直接等同于所有桌面设备），手机端默认为 `false`。
    - `xterm.js` 在 `mousedown` 监听器中会无条件先调用 `this.focus()` 再判断鼠标协议上报；`readOnly` 禁止原生编辑、`inputMode="none"` 提示浏览器压制软键盘、`tabIndex=-1` 移出 Tab 顺序，三者均仍允许脚本或 `mousedown` 程序聚焦（并可能更新 `.focus` 与触发焦点报告 `CSI I/O`），且 `_syncTextArea()` 会按光标位置定位 textarea（与 `rightClickHandler` 按触点坐标重定位是两条独立路径）。
    - `CoreService.ts` 中 `disableStdin: true` 会同时阻断 `triggerDataEvent`（DA/DSR/OSC 自动查询回包及 SGR 鼠标上报）与 `triggerBinaryEvent`（`DEFAULT` X10 鼠标上报）。因此移动端终端画布压制软键盘**严禁**设置 `disableStdin: true`，也不得拦截普通 `mousedown` 阻断鼠标上报，而须动态管理 `.xterm-helper-textarea` 属性并分离「不主动聚焦」「已覆盖触控 `contextmenu` 路径不触发右键重定位」「浏览器压制软键盘」契约。
  - **已实证（`@xterm/addon-webgl@0.19.0` 与触控选区边界）**：[TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 在支持硬件 WebGL2 的设备上启用 `WebglAddon`，`RenderService` 会替换并销毁 `DomRenderer`、清除旧 `.xterm-rows`，终端正文由 `<canvas>` 位图绘制（输入助手及其他辅助 DOM 仍保留）；同时 `xterm.js` 的 `SelectionService` 仅监听 `mousedown` / `mousemove` / `mouseup` 而无触控选区实现，且 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 会在单指垂直手势应由 `xterm` 历史滚动处理时取消 `touchmove`。因此即使 CSS 设置 `user-select: text`，也无法在画布上通过原生触摸长按选词并跨屏拖拽选择。
  - **已实证（缓冲区 API 能力与复制语义）**：`xterm.js` `terminal.buffer.active`（覆盖 `normal` 主屏与 `alternate` 备用屏）提供 `baseY`、`viewportY`、`length` 及 `getLine(y)`（含 `isWrapped` 软换行标记与 `translateToString(trimRight)`）。按行裁剪尾部空单元格、合并 `isWrapped` 续行并将 `\u00a0` 转为普通空格的生成结果与 `xterm.js` 原生剪贴板复制语义一致（反映当前缓冲区内容，不还原原始 PTY 字节流，也不保留 TUI 擦除后的空白网格列距）。
  - **已实证（既有 S9 移动端自动化回归契约）**：[limet-reconnect-browser-test.mjs](file:///home/lightless/program/limpet/tests/limet-reconnect-browser-test.mjs) S9 在移动视口（`375×812`、`hasTouch: true`、`isMobile: true`）中点按粘性 `Ctrl` 后直接经页面键盘输入整行命令，并依赖 `button[name="输入条"]` 与 `textbox[name="终端输入"]` 验收多行草稿模式。
  - **真机手工验收边界（归入 §6.4）**：手机真机上多种中文输入法（Gboard、微信输入法、搜狗、iOS 原生九宫格与语音输入）的实时同步输入/退格/纠错表现、点/长按终端画布实际不弹系统软键盘、带触控板 iPad 或 Safari 下系统 callout 与 `gesture*` 配合、安卓滚动手势接管，以及只读选择层原生长按选词与水滴手柄跨屏边缘自动滚屏手感，须由真机实测最终确认（自动化浏览器测试仅覆盖通路与契约，不替代真机触控手感）。
- 关联：
  - **零后端改动**：完全保持 `server/`、`go.mod`、`go.sum` 及 WebSocket / control 协议不变；
  - 延续 [Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 自动重连与不抢焦契约、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 移动端底部快捷键栏与输入条契约、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) 桌面剪贴板与 WebGL 渲染契约，以及 [Spec 009](009-2026-11-28-configurable-scrollback.md) 大规模 scrollback 性能基线。

## 目标

1. **移动端输入托管（终端画布压制软键盘 + 底部常驻实时同步输入框 + 多行草稿切换）**：将软键盘输入权收敛至底部原生输入框——终端画布在粗指针设备下压制软键盘弹出并拦截触控 `contextmenu`，同时保留自动查询回包与 TUI 鼠标上报；底部常驻单行实时同步输入框支持打字、中文 IME 选词、退格（含空框退格）与粘贴实时同步到 PTY，并可按需切换至既有多行草稿输入条。
2. **终端区双指缩放改字号（`8–22px`）**：支持双指捏合/张开直接调整终端字号，拖动期间流畅预览且全链路门控屏蔽一切远端 `resize`，松手后单次收敛同步到后端（自适应模式）并持久化。
3. **按钮触发跨屏只读文本选择层**：在底部快捷键栏提供「选择文本」只读纯文本视图，复用手机系统原生长按选词、水滴手柄、放大镜与跨多屏自动滚屏复制。

## 一、移动端终端画布压制软键盘与触控 `contextmenu` 隔离

### 1.1 粗指针终端画布压制软键盘（三层契约与鼠标上报保留）

- **契约分层**：明确区分「应用不主动聚焦终端」「已覆盖触控 `contextmenu` 路径不触发右键重定位」「浏览器依据 DOM 属性压制软键盘」三层职责：
  - 当设备主指针为粗指针（`matchMedia('(pointer: coarse)').matches`）时：
    1. 将 `.xterm-helper-textarea` 设为 `readOnly = true`、`inputMode = 'none'`、`tabIndex = -1`，引导浏览器与输入法压制软键盘；
    2. 首次接入 `ready`、重连 `ready`、退出选择层与收起草稿模式时，应用**绝不**主动调用 `terminal.focus()`；
    3. **严禁**设置 `xterm` `disableStdin: true`，且**严禁**拦截终端上的普通 `mousedown`——保证 `xterm.js` 的自动查询回包（`onData`）与 TUI 鼠标上报（`DEFAULT` 走 `onBinary`、SGR 走 `onData`）全程正常；
    4. 外接实体键盘时按主指针是否实际切换为 `(pointer: fine)` 决定终端直敲行为：若仍处于 `(pointer: coarse)`，可经底部实时输入栏或草稿输入条输入（含外接键盘快捷键/导航键）。
  - 监听 `(pointer: coarse)` 变化：若设备切换为精确指针（`(pointer: fine)`，含桌面浏览器窄窗调试或平板接入键鼠切换主指针），立即恢复 `.xterm-helper-textarea` 为可编辑（`readOnly = false`、移除 `inputMode`、`tabIndex = 0`），保留桌面点击终端直敲实体键盘的原有体验。

### 1.2 触控 `contextmenu` 精准拦截

- 在终端挂载宿主容器（`.terminal-host`）上，于事件到达 `xterm.js` 内部右键处理器之前拦截触控来源的 `contextmenu`：
  - 判定本次 `contextmenu` 属于触控来源时，阻止默认行为并终止传播，确保已覆盖的触控 `contextmenu` 路径绝不触发 `xterm.js` 的 `rightClickHandler`（不重定位 `.xterm-helper-textarea` 至触点）；
  - 判定属于鼠标右键或非指针/键盘调出的上下文菜单时，**完全放行**。
- **确定性四级判定顺序（显式事件优先于先验记录）**：
  1. **显式 `pointerType` 优先**：若 `contextmenu` 事件自身携带非空 `pointerType`，`'touch'` 或 `'pen'` 立即拦截，`'mouse'` 立即放行（即使期间发生过键盘 `keydown`，也不得覆盖本次明确带有 `'touch'`/`'pen'` 的事件）；
  2. **明确非指针事件放行**：若 `contextmenu` 事件的 `pointerId === -1 && pointerType === ''`（符合 Pointer Events 规范的非指针/键盘菜单触发），**直接放行**；
  3. **未失效先验手势记录**：当事件缺失 `pointerType` 且非明确非指针触发时，采信当前有效先验记录——`pointerdown` 记录最新指针类型（`'touch'` / `'pen'` / `'mouse'`），**绝不**让触摸手势末尾浏览器补发的兼容 `mousedown` 覆盖触控记录；`keydown` 将先验记录置为 `'keyboard'`（放行）；记录在遇到下一次 `pointerdown` / `keydown` 或超出交互窗口（如 `1500ms`）时失效；
  4. **纯粗指针未知来源兜底**：仅当既无显式 `pointerType`、非明确非指针事件、又无未失效先验记录时，在纯粗指针环境（`(pointer: coarse) && !(any-pointer: fine)`）下拦截，否则放行。
- 在 `@media (pointer: coarse)` 下，仅对终端画布宿主施加 `-webkit-touch-callout: none`；**严禁**对实时同步输入框、多行草稿输入条、只读文本选择层或回滚设置输入框施加 `-webkit-touch-callout: none` 或 `user-select: none`。

## 二、移动端底部常驻实时同步输入框与多行草稿模式（方案 A）

### 2.1 底部栏布局与双模式互斥

- **可见性与入口**：沿用既有 `.terminal-keys` 可见性规则（在宽度 `≥ 768px` 且主指针为 `fine` 的桌面端隐藏；其余窄屏或粗指针设备可见）。
- 底部快捷键栏（`.terminal-footer.terminal-keys`）右侧固定操作区（不随左侧可横滑快捷键滚走）并排保留「选择文本」（`aria-label="选择文本"`、`title="选择文本"`、`:aria-pressed="selectionOpen"`）与「输入条」（`aria-label="输入条"`、`title="输入条"`、`:aria-expanded="composerOpen"`）两个按钮（均满足粗指针 `≥44×44` CSS px 热区与 `360px` / `375px` 零页面横向溢出）。
- **默认常驻单行实时同步输入栏**：
  - 当 `!composerOpen && !selectionOpen` 时，在快捷键栏下方常驻单行实时同步输入栏：
    - 使用独立可访问名 `aria-label="实时输入"`（绝不与多行草稿框 `终端输入` 冲突）；
    - 关闭自动纠错、首字母大写与拼写检查（`autocorrect="off"`、`autocapitalize="off"`、`spellcheck="false"`、`enterkeyhint="send"`），右侧可配紧凑发送回车按钮（`aria-label="发送回车"`，与普通 `Enter` 共用同一提交路径）；
    - 保持原生表单控件字号 `1rem`（不跟随终端字号缩小至 `<16px`，避免 iOS 聚焦输入框时触发页面自动放大）；
    - 当 `status !== 'connected'` 时（或仅作为禁用/不可发状态）禁止向后端发送并及时作废重置本地同步镜像，绝不在非连接态缓冲误发。
- **切换多行草稿模式**：
  - 点击「输入条」打开既有多行草稿输入条时隐藏单行实时输入栏，递增输入代数作废任何未决组合/同步状态并清空实时输入框本地镜像（避免串台），完整保留 Spec 007 / 008 及 S9 全部多行草稿契约（「发送」带 `\r`、「仅发字」不带 `\r`、发送失败与重连中保草稿、IME 组合安全拦截 `Enter`、`Shift+Enter` 换行）；
  - 打开只读选择层时，同时隐藏实时输入栏与多行草稿输入条（递增输入代数作废未决实时同步状态，保留草稿 `draft`）。

### 2.2 实时同步输入协议（已知尾段镜像、唯一写入时点与单次提交）

- **连接态与单次调用提交语义**：
  - 仅在 `status === 'connected'` 时允许向 PTY 发送；本地已同步基线 `synced` 定义为「当前连接已成功排队发送的已知输入尾段」；
  - 同一轮 LCP diff 产出的退格与新增字符合并为**单次 `sendInput()` 调用**（`'\x7f'.repeat(backspaces) + appendText`）；仅当发送返回 `true`（已排队提交）时推进 `synced` 基线；一旦发送返回 `false`、断线、连接换代或切换会话，立即作废清空本地同步镜像，**绝不**保留待重放队列。
- **已知尾段镜像边界、导航键与无焦点陷阱退出**：
  - 实时同步输入框**仅镜像本次本地输入框已知的尾部输入段**（即最近一次清空镜像之后在本框内键入并成功发出的字符序列）。按 Unicode 码点（`Array.from`）计算 LCP diff 可正确覆盖 BMP 文本、中文及单码点代理对 Emoji；对于复合 ZWJ Emoji、带组合附标字符与远端 Shell/TUI 删除单位的差异，以及远端在镜像期间主动移动光标或切换编辑模式，属于通用 PTY 协议的已知边界（不在实时框中反向追踪远端光标）。
  - **外接键盘导航/控制键与焦点退出**：在实时输入框获得焦点且非 IME 组合态时，仅拦截**无修饰键（`!ctrlKey && !altKey && !metaKey && !shiftKey`）**的基础 `Escape`、`Tab`、`ArrowUp`、`ArrowDown`、`ArrowLeft`、`ArrowRight`、`Home`、`End`：阻止浏览器默认动作，向 PTY 发送对应基础终端序列（`\x1b`、`\t`、`\x1b[A/B/C/D`、`\x1b[H`、`\x1b[F`）并立即清空本地镜像；**显式放行 `Shift+Tab`** 等带修饰组合以保留浏览器焦点退出路径（无键盘陷阱）；完整应用光标模式/复杂 TUI 或实体键盘操作在 `(pointer: fine)` 下走终端直输通路。
- **IME 组合唯一出口与代数隔离**：
  - `compositionstart` 起进入组合态并记录/锁定当前输入代数 `inputGen`，组合期间**完全屏蔽** `input` 向 PTY 发送；
  - `compositionend` 触发后通过唯一提交出口校验 `inputGen` 仍有效且处于 `connected` 且实时框仍激活，读取完成组合后的最终逻辑值对已知尾段做单次 LCP diff 提交（依托 `synced` 基线保证幂等，绝不双发）；
  - 当在组合态中发生模式切换（切至草稿/选择层）、断线、连接换代或点击「发送回车」时，立即递增 `inputGen` 并清空实时框与基线，彻底作废任何迟到组合回调。
- **空框退格唯一写入时点与精准哨兵（已知边界声明）**：
  - 当实时输入框处于聚焦状态且逻辑内容为空时，在框内维持组件插入的前导零宽空格哨兵（`\u200B`），并将光标保持在哨兵之后；提取逻辑文本时，若哨兵处于激活态且首字符（或用户点至哨兵前插入后退化到末位）为组件哨兵 `\u200B`，精准剥离该 `1` 个组件哨兵（保留文本其余任何用户/粘贴 `U+200B`）；失焦且逻辑为空时清空原生值以显示占位提示；**显式声明已知边界**：不对“空框手动选中不可见 `0px` 哨兵并粘贴真实 `U+200B`”引入额外选区追踪状态机。
  - **唯一退格写入时点**：当逻辑内容为空且收到 `beforeinput`（`inputType === 'deleteContentBackward'`）时，若事件 `cancelable === true`，立即 `preventDefault()`（阻止浏览器继续删除哨兵触发第二次 `input`）并单次发送 `\x7f`；**仅当** `beforeinput` 未取消（或未触发可取消 `beforeinput`）导致组件哨兵在 `input` 中被删除时，才由 `input` 兜底发送 `1` 次 `\x7f` 并恢复前导哨兵——保证单次退格按键绝对只发 `1` 个 `\x7f`。
- **粘贴分流（`paste` 事件直读）与粘性 `Ctrl`**：
  - 在实时输入框的 `paste` 事件阶段直接读取 `clipboardData.getData('text/plain')`：
    - 若包含 `\r` 或 `\n`（多行粘贴）：立即 `preventDefault()` 取消单行输入框的默认压平编辑，将换行规范化为 `\r`，按当前 `terminal.modes.bracketedPasteMode` 编码（开启时包裹 `\x1b[200~...\x1b[201~`）后经统一 `sendInput()` 单次发出，并清除 `ctrlSticky`、清空本地镜像与已有输入框文本/选区（不依赖无返回值的 `term.paste()`）；
    - 若为单行粘贴：**统一仅作普通文本处理**（若粘贴时 `ctrlSticky` 处于点亮态，先熄灭 `ctrlSticky`，绝不把单行粘贴触发成 Ctrl 组合），若存在既有原生输入框选区则随浏览器默认替换后经唯一 LCP diff 同步。
- **回车与 `Shift+Enter` 确定性提交路径**：
  - **普通 `Enter` 与「发送回车」按钮共用同一提交路径**：先执行一次增量同步刷新任何未发尾差；**仅当尾差同步返回成功（或本无尾差）时**再发送 `\r` 并清空本地镜像（若尾差同步失败则终止本轮提交、不补发 `\r` 并按断线语义作废基线）；
  - 非组合态在实时输入框按下纯 `Shift+Enter`（`shiftKey && !ctrlKey && !altKey && !metaKey`）时独立处理（不复用 `harnessInput.handle()` 返回语义）：若为已实证 `agy` / `codex` 会话，`preventDefault()` 后发送 `\x1b[13;2u]` 并**清空当前本地尾段镜像**，使下一行从空基线重新同步（草稿框继续保留原生 `Shift+Enter` 换行）；
  - 当点亮 `ctrlSticky` 后在实时输入框键盘输入单个可组合 ASCII 字符（经大小写归一落在 `64..95`）时，发送 `Uint8Array.of(code & 0x1f)`、自动熄灭 `ctrlSticky` 并清空镜像；点击底部快捷键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter`）时清空镜像。

### 2.3 移动端焦点策略

- 在 `(pointer: coarse)` 下：
  - 首次连接、重连 `ready`、点击/滑动/长按终端画布、退出选择层、以及收起多行草稿模式时，**均不主动调用 `terminal.focus()`**；
  - 在软键盘未展开时点按底部普通快捷键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter`），仅发送对应字节而**不**主动弹起软键盘；若用户当时已聚焦在实时同步输入框内打字，主指针点按普通快捷键应保持当前输入框焦点不丢失（保留普通按钮的键盘激活与 Tab 聚焦能力）；
  - 点击底部粘性 `Ctrl` 按钮点亮 `Ctrl` 时（若 `!composerOpen && !selectionOpen`），将焦点移至实时同步输入框以便直接键盘输入组合字母；再次点击熄灭 `Ctrl` 时保持当前焦点不丢失（确保 S9 在连点两次 `Ctrl` 后继续键盘输入可直接命中实时同步输入框并送达 Shell）；
  - 点击实时同步输入框弹起虚拟键盘；点击「输入条」按钮打开并聚焦草稿输入框（`composerInput`）。

## 三、双指缩放更改终端字号与 `8–22px` 统一范围

### 3.1 字号范围统一为 `8–22px`

- 全前端终端字号允许范围统一调整为 **`8px–22px`**（整数步长 `1px`；未设置时的默认字号仍为 `<768px` `11px`、`≥768px` `13px`），通过统一字号读写与校验入口管理：
  - `localStorage['limpet.font-size']` 读取校验范围放宽至 `8–22`；
  - 顶栏「终端工具」弹出面板中的减小/增大字号按钮禁用边界同步调整为 `fontSize <= 8` 与 `fontSize >= 22`；
  - 只读选择层正文字号同步跟随当前终端 `fontSize`（`8–22px`），与底部 `1rem` 输入框解耦。

### 3.2 双指缩放手势契约（回调内门控 `fit` 与宿主 `targetTouches` 收口）

- **手势宿主与浏览器接管边界**：
  - 统一以终端视口容器（`.terminal-frame`）作为触摸手势宿主，声明 `touch-action: pan-x pan-y`——允许浏览器承接既有单指原生滚动（含锁宽模式双轴滚动），并在浏览器判定手势前禁止其接管双指 pinch-zoom；同时配合阻止双指缩放过程中的 `touchmove`（与 Safari `gesturestart` / `gesturechange`）默认行为。
  - 若锁宽外层原生滚动（或单指平移）已被浏览器接管导致后续事件 `cancelable === false`，本轮继续放行浏览器原生滚动；应用仅接管仍可取消的手势。
- **双指入场、宿主 `targetTouches` 解锁、取消与重连复位**：
  - **入场条件**：仅当起手两指均位于终端手势宿主内且初始两指距离 `startDist >= 20px` 时进入缩放态（记录该对触摸点 `identifier` 与起始字号 `startFontSize`），同时立即中止单指触摸历史纵滚状态；
  - **收口与防卡死**：当被追踪两指中任一指抬起、第三指加入、或触发 `touchcancel` 时，立即结束缩放预览状态（保留当前已预览的整数字号，**绝不**回跳闪烁）；锁存基于**终端手势宿主内的 `targetTouches.length === 0`**（而非全局 `touches.length`，防止宿主外第三指最后抬起时宿主永远收不到结束事件），并在**下一次新的单指 `touchstart` 起手时自动复位残余锁存**，保证后续单指纵滚永不卡死；连接销毁或监听卸载时同步复位缩放态并清理角标计时器。
- **字号换算、死区定义与两阶段 `fit` 门控**：
  - 死区明确相对**起手初始距离 `startDist`** 计算：当 `|currentDist - startDist| >= 8px` 后解锁缩放，目标整数字号按 `clamp(8, 22, Math.round(startFontSize * (currentDist / startDist)))` 计算并仅在字号实际变化时更新；
  - **两阶段全链路屏蔽缩放期间 `fit` / `resize`**：
    1. 缩放进行期间，**所有**来自 `ResizeObserver`、`visualViewport`、手势前排队的 rAF 以及准备入队的 `'fit'` 均被挂起合并（置待收敛标记），仅实时更新前端 `term.options.fontSize`（与角落瞬时字号指示）；
    2. 在 FIFO 异步写屏障 `terminal.write('', callback)` **实际调用 `fitTerminal()` 的回调内部**，再次检查当前连接与缩放门控状态：若回调执行时已处于缩放态，同样挂起合并至待收敛标记并**立即释放写屏障继续排空后续输出队列**，绝不漏发预测 `resize` 也不卡死终端输出。
  - **松手收敛**：缩放结束且门控解除后，若当前字号较手势前发生变化则统一持久化至 `localStorage['limpet.font-size']`，并在自适应模式下（存在字号变化或挂起 `fit` 时）执行**单次**收敛（行列实际变化时发送恰好 `1` 帧 `resize`，行列未变时 `0` 帧；锁定原宽模式全程仅保留建连协商帧 `0×0`）。

## 四、移动端只读文本选择层

### 4.1 入口、禁用分离与状态互斥

- **入口与禁用边界**：底部快捷键栏右侧「选择文本」按钮沿用 §2.1 布局；
  - **选择层未打开时**：仅当尚无可用 `Terminal` 实例（首次接入 `ready` 前）或已进入 `fatalError` 时呈 `disabled`；会话 `ended` 或 `authExpired` 终态只要页面仍保留本地 `Terminal` 画面均允许打开选择层；自适应与锁定原宽模式均可用；
  - **选择层已打开时**：底部「选择文本」关闭按钮与顶栏「滚到底部」按钮**始终保持可用**，绝不因后台自动重连短暂销毁/重建 `Terminal` 实例而被禁用。
- **打开/退出互斥与联动**：
  - 打开选择层时主动使底层终端与任意输入框失焦（收起软键盘），若草稿输入条处于打开状态则直接收起（**保留 `draft` 草稿**，且收起不走回焦终端分支）；同时隐藏实时同步输入栏并递增输入代数作废未决实时同步状态；
  - 退出选择层时（点击模式条「完成」、再点底部「选择文本」、或无顶层弹窗阻挡时按 `Escape`）**绝不主动聚焦终端画布或输入框**；
  - 选择层打开期间：点击「输入条」关闭选择层并打开聚焦草稿输入框；左侧终端快捷键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter`、粘性 `Ctrl`）置为 `disabled`；顶栏「滚到底部」将当前已展示选择层内容滚到底部（不隐式触发「加载更新」）；原生 `popover` 打开时 `Escape` 优先关闭弹窗而不关选择层；
  - 切换会话、手动切换「锁定原宽」、保存新回滚行数触发重建连接，或发生 `fatalError` 时，自动关闭选择层。

### 4.2 底层终端存活、`inert` 隔离与重叠重连防抢焦

- 冻结快照归属当前页面会话：选择层打开期间底层 WebSocket 与 `Terminal` 保持存活、重连与解析新输出，**自动重连全程保留已打开的选择层快照**。
- 将 `inert` 与 `aria-hidden="true"` 收窄至仅包裹底层终端承载区（`terminalFrame` 与 `rail`），选择层作为同级兄弟覆盖其上；断线重连期间选择层绝不带 `inert`，始终可滚、可选、可复制、可退出。
- 凡与打开的选择层存在时间重叠的重连轮次（包括重连中先点完成退出选择层、随后 `ready` 到达），该轮 `ready` 就绪后均**不得**自动调用 `terminal.focus()`。

### 4.3 快照提取、半开区间冻结、分窗展开与排版

- **读取与行合并规范**：打开瞬间读取已完成解析的 `terminal.buffer.active`（兼容 `normal` / `alternate`；进入 `ended` 后保留已打开快照）；每行调用 `translateToString(true)`、`isWrapped === true` 无分隔拼回上一逻辑行、`\u00a0` 规范化为 `' '`、裁剪末尾连续空白行，全空时展示简洁只读空态提示并跳过定位。
- **有界一次性冻结快照（半开区间与硬边界优先）**：
  - 围绕 `[anchorRow = viewportY, viewportEnd = min(length, viewportY + rows))` 确立基础范围：`[max(0, anchorRow - 10_000), min(length, viewportEnd + 2_000))`；
  - 尝试沿 `isWrapped` 向外对齐完整逻辑行，但单侧额外延伸**硬上限为 `200` 物理行**（超限截断，**硬边界优先**）；第 `0` 行若为 `isWrapped` 续行照常作为快照首条逻辑行起点；当 `freezeStart > 0` 时标记 `truncatedBefore = true`。
- **首屏分窗与增量展开（整条已冻结逻辑行优先）**：
  - 首屏自 `anchorRow` 所在逻辑行向回目标 `1,500`、向后目标 `500` 物理行并按已冻结逻辑行边界取整；
  - 每次「加载更早」/「加载更新」向对应方向扩展目标 `2,000` 物理行并按已冻结逻辑行边界取整；单条已冻结逻辑行跨度超目标预算时至少完整推进该 `1` 条；剩余行数与边界提示严格按实际冻结区间计算。
- **定位、滚动补偿与只读原生兼容性**：
  - 无论自适应或锁定原宽模式均以 `terminal.buffer.active` 的 `viewportY` / `baseY` 为定位依据；非空快照中 `viewportY >= baseY` 或落在被裁尾部空行区时滚到底部，否则定位到对应 `viewportY` 逻辑行（在可滚动范围内尽量靠顶）；
  - 向上展开「加载更早」（含最后一次展开将顶部按钮替换为边界提示的高度变化）后通过单一补偿机制保持当前视觉行静止不跳动；
  - 正文采用非可编辑语义容器（如 `<pre>`），`white-space: pre-wrap`、`overflow-wrap: anywhere`、`user-select: text`、`overscroll-behavior: contain`、暗/浅高对比与 `::selection` 配色；模式条 chrome 设 `user-select: none`；触控端**不**叠加自定义浮动复制气泡，避免与系统原生选区菜单冲突。

## 五、非目标

以下内容明确不在本 Spec 范围内：

- 后端 Go 代码（`server/`、`go.mod`、`go.sum`）及 worker / WebSocket 二进制或控制帧协议修改；
- 在 `<canvas>` 上自研触摸长按选词、自定义拖拽手柄或边缘滚动状态机，或在移动端禁用 `WebglAddon`；
- 在本地实时同步输入框反向同步远端 PTY 命令行、远端光标位置、统一复合 ZWJ/附标字素删除单位差异，或为“空框选区替换不可见哨兵并粘贴真实 `U+200B`”建立额外选区追踪状态机；
- 修改既有 `tests/limet-reconnect-browser-test.mjs` 或擅自修改 `~/.limpet-dev/settings.json`；
- 重构 `SessionList.vue`、`App.vue` 会话路由或 PWA Service Worker；
- 未获用户明确指示前执行 `deploy/install.sh` 上线或 `git push`。

## 六、验收标准

### 6.1 构建与后端零变动基线

1. **后端零改动**：`server/`、`go.mod`、`go.sum` 无任何修改。
2. **前端构建与单测**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过；使用 `PKG_CONFIG_PATH="$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}" go build -tags limpet_embed ./server` 内嵌编译成功。

### 6.2 纯逻辑单元测试（`web/tests/`）

3. **选择层与触控判定单测**：
   - `isWrapped` 合并、宽字符折行、`translateToString(true)`、`\u00a0` 转 `' '`、第 `0` 行为续行、尾空行裁剪与锚点落在已裁空行区、全空态；
   - 半开区间冻结硬边界（`10,000` / `2,000` / `200`）与超 `2,000` 行单逻辑行在硬边界截断及展开至少推进 `1` 条协同；
   - 首屏分窗、前后展开与边界标志；
   - 触控 vs 鼠标 vs 键盘/非指针 `contextmenu` 判定全路径：显式 `pointerType` 优先（含最近发生过 `keydown` 时带 `pointerType: 'touch'` 仍拦截）、`pointerId === -1 && pointerType === ''` 直接放行、缺省时「`pointerdown(touch)` → 兼容 `mousedown` → `contextmenu`」拦截、先 `keydown` 置 `'keyboard'` 后菜单放行、超出手势失效窗口或无先验记录在纯粗指针下拦截、同页随后鼠标右键放行。
4. **移动端实时输入与双指缩放纯逻辑单测**：
   - 基于 Unicode 码点的 LCP diff 与单次合并提交（`'\x7f'.repeat(n) + append`）：连续 ASCII、中文选词、中段编辑重写已知尾段（如 `abc` → `aXbc` 输出 `\x7f\x7fXbc`）、Emoji 删字（`1` 个 `\x7f`）、输入法替换纠错、发送失败/换代作废基线不推进；
   - 精准剥离组件自身 `\u200B` 哨兵（含光标点到哨兵前插入字符导致哨兵移至末尾时仍剥离组件哨兵、保留用户其余 `U+200B`）、非连接态拒绝发送、`inputGen` 代数递增忽略迟到/取消组合回调；
   - 仅无修饰外接导航键（`Escape`/`Tab`/`Arrow*`/`Home`/`End`）序列映射与清镜像 vs 放行 `Shift+Tab`、多行粘贴 `bracketedPasteMode` 编码、粘性 `Ctrl` 控制码转换；
   - 双指缩放比例换算、起手 `<20px` 忽略、相对起手距离 `8px` 死区防抖与 `8–22px` 夹逼（含统一字号校验工具）。

### 6.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

5. **专项 Playwright 端到端验证（移动触控、混合指针与桌面场景）**：
   - **环境前置检查**：读取 `/api/settings` 认可 `scrollback === 0`（近似无限）或足够数值，并在浏览器 fixture 实际核实当前终端缓冲区已留存足以跨越首屏的物理行（不主动修改 `settings.json`）；
   - **粗指针画布压制软键盘、鼠标/查询保留与触控拦截**：在移动视口（`hasTouch: true`）验证 `.xterm-helper-textarea` 具备 `readOnly = true`、`inputMode = 'none'`、`tabIndex = -1`，接入与重连 `ready`、退出选择层、收起草稿均**不**触发应用主动聚焦（`terminal.focus()`），触控 `contextmenu`（覆盖显式 `pointerType: 'touch'`——含先 `keydown` 后触控菜单——及 `pointerdown(touch)` + 兼容 `mousedown` + 无 `pointerType` `contextmenu`）取消且不重定位 `.xterm-helper-textarea`；验证纯粗指针下非指针/键盘菜单（`pointerId: -1, pointerType: ''` 与先 `keydown` 后无来源菜单）放行；验证同时启用了查询应答与 TUI 鼠标模式（分别验证 `DEFAULT` 鼠标走 `onBinary` 与 SGR 鼠标走 `onData`）时输出字节正常到达 PTY；在 `(pointer: fine)` 窄窗与鼠标右键下恢复直敲与右键菜单；
   - **实时同步输入框完整浏览器时序验收（方案 A）**：在 `375px` 窄屏零横向溢出下验证「实时输入」框：
     - `compositionstart` 至 `compositionend` 组合期间零发送、提交后唯一一次提交不双发、取消/切模式后迟到组合回调被 `inputGen` 忽略；
     - 可取消 `beforeinput`（空框退格）与兜底 `input` 哨兵删除各自单次按键均只发出 `1` 个 `\x7f`，哨兵前插入不向 PTY 泄漏 `\u200B`；
     - 中段编辑重写尾段、无修饰导航键清镜像与 `Shift+Tab` 放行焦点退出、单行与多行 `paste` 事件直接读取剪贴板走统一 `sendInput()`（验证 `bracketedPasteMode` 开关、粘性 `Ctrl` 下单行粘贴仅作文本且仅一份）；
     - 断线/尾差失败作废基线不补发 `\r`；连点两次 `Ctrl` 焦点停留在实时输入框且键入 `MARK-9` 恰好到达 Shell 一次；`Shift+Enter` 在已实证 harness 发 `\x1b[13;2u]` 并清空镜像；切换「输入条」多行草稿模式（「终端输入」）保稿/发送正常；
   - **双指缩放 `8–22px`、回调内 `fit` 门控与宿主外触摸序列**：模拟双指缩放到边界 `8px` 与 `22px`，验证拖动期间即使触发 `ResizeObserver` 或 `'fit'` 已进入 FIFO 异步写屏障、回调前开始捏合，既**不**产生 WebSocket `resize` 帧也**不**阻塞后续终端输出；松手后持久化并按最终行列是否变化发送恰好 `1` 帧或 `0` 帧 `resize`（锁宽模式全程仅建连 `0×0` 帧）；覆盖「一指滚动再加二指」「第三指/`touchcancel` 立即收口不回跳」「宿主外第三指最后抬起后下一次单指仍可正常纵滚」序列；验证「终端工具」面板字号按钮边界为 `8–22` 且实时输入框保持 `1rem`；
   - **底部「选择文本」只读层完整验收**：覆盖跨屏长文原生 `Selection` 选中、`2,500` 行历史回看对齐与「加载更早」位置补偿（含末次替换顶部条）、贴底滚底、互斥保草稿、左侧快捷键禁用、`popover` `Escape` 优先、两条重叠重连时序不抢焦与保留快照、重连期按钮可用且无 `inert`、后台刷屏不破坏快照、退出不聚焦、`ended`（确认末行落屏后）与 `authExpired` 可复制、以及暗/浅双主题与自适应/锁定原宽双模式。
6. **既有浏览器回归全绿**：使用同轮内嵌二进制**原样运行** `tests/limet-reconnect-browser-test.mjs` 全部场景（S1–S10）通过（不修改该回归脚本）；专项测试脚本自身清理其创建的会话 UUID 与对应归档。

### 6.4 真机手工验收边界（自动化通过后交由用户确认）

7. 自动化环境仅验证通路、DOM 契约与事件隔离，以下依赖手机操作系统、输入法与触摸驱动原生的体验由用户真机实测拍板：
   - iOS Safari 与 Android Chrome 下点击/滑动/长按终端画布实际不弹出虚拟键盘、系统 callout 与空「粘贴」菜单（含带触控板 iPad 的表现）；
   - 多种中文输入法（Gboard、微信输入法、搜狗、iOS 原生九宫格/语音）在底部实时同步输入框内的连打、选词、纠错、空框退格与粘贴手感；
   - 双指捏合/张开缩放字号、Safari `gesture*` 协同与安卓滚动接管实际跟手度；
   - 进入「选择文本」层后原生长按选词、拖动蓝色水滴手柄跨多屏边缘自动滚屏与系统「复制」手感。

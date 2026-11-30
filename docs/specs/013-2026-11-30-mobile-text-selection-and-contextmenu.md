# Spec 013：移动端输入托管（实时同步输入框 + 禁弹键盘）、双指缩放字号与只读文本选择层

- 日期：2026-11-30
- 状态：待复审（纳入方案 A 实时同步输入框与 8–22px 双指缩放）
- 来源与前置实证：2026-11-30 手机端长按选中复制故障排查、Orca 移动端交互参考及源码核查，各前置事实与验证边界如下：
  - **已实证（`@xterm/xterm@6.0.0` `contextmenu`、焦点与 `disableStdin` 副作用）**：
    - `xterm.js` 在非 Firefox 浏览器下于终端元素监听 `contextmenu` 并调用 `rightClickHandler`（Firefox 挂在右键 `mousedown` 上），将隐藏的可编辑 `.xterm-helper-textarea` 移动至点击/长按坐标并立即执行 `textarea.focus()`，同时把 `selectionText` 写入 `textarea` 并 `select()`。`rightClickSelectsWord` 取自基于 `navigator.platform` 判定的 `isMac`（不能直接等同于所有桌面设备），手机端默认为 `false`，且 `xterm.js` 在 `mousedown` 监听器中也会独立调用 `focus()`，导致手机点按、滑动或长按终端时频频误弹虚拟键盘与空「粘贴」菜单。
    - `CoreService.ts` 中 `disableStdin: true` 会同时阻断 `triggerDataEvent`（DA/DSR/OSC 自动查询回包）与 `triggerBinaryEvent`（TUI 鼠标报告）。因此移动端终端画布禁弹软键盘**严禁**设置 `disableStdin: true`，而须动态管理 `.xterm-helper-textarea` 的只读/输入模式属性（`readOnly`、`inputMode`、`tabIndex`）并跳过终端自动聚焦。
  - **已实证（`@xterm/addon-webgl@0.19.0` 与触控选区边界）**：[TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 在支持硬件 WebGL2 的设备上启用 `WebglAddon`，`RenderService` 会替换并销毁 `DomRenderer`、清除旧 `.xterm-rows`，终端正文由 `<canvas>` 位图绘制（输入助手及其他辅助 DOM 仍保留）；同时 `xterm.js` 的 `SelectionService` 仅监听 `mousedown` / `mousemove` / `mouseup` 而无触控选区实现，且 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 会在单指垂直手势应由 `xterm` 历史滚动处理时取消 `touchmove`。因此即使 CSS 设置 `user-select: text`，也无法在画布上通过原生触摸长按选词并跨屏拖拽选择。
  - **已实证（缓冲区 API 能力与复制语义）**：`xterm.js` `terminal.buffer.active`（覆盖 `normal` 主屏与 `alternate` 备用屏）提供 `baseY`、`viewportY`、`length` 及 `getLine(y)`（含 `isWrapped` 软换行标记与 `translateToString(trimRight)`）。按行裁剪尾部空单元格、合并 `isWrapped` 续行并将 `\u00a0` 转为普通空格的生成结果与 `xterm.js` 原生剪贴板复制语义一致（反映当前缓冲区内容，不还原原始 PTY 字节流，也不保留 TUI 擦除后的空白网格列距）。
  - **已实证（既有 S9 移动端自动化回归契约）**：[limet-reconnect-browser-test.mjs](file:///home/lightless/program/limpet/tests/limet-reconnect-browser-test.mjs) S9 在移动视口（`375×812`、`hasTouch: true`、`isMobile: true`）中点按粘性 `Ctrl` 后直接经页面键盘输入整行命令，并依赖 `button[name="输入条"]` 与 `textbox[name="终端输入"]` 验收多行草稿模式。
  - **真机手工验收边界（归入 §6.4）**：手机真机上多种中文输入法（Gboard、微信输入法、搜狗、iOS 原生九宫格与语音输入）的实时同步输入/退格/纠错表现、点/长按终端画布不弹键盘与不触及系统 callout、双指缩放字号流畅度，以及只读选择层原生长按选词与水滴手柄跨屏边缘自动滚屏手感，须由真机实测最终确认（自动化浏览器测试仅覆盖通路与契约，不替代真机触控手感）。
- 关联：
  - **零后端改动**：完全保持 `server/`、`go.mod`、`go.sum` 及 WebSocket / control 协议不变；
  - 延续 [Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md) 自动重连与不抢焦契约、[Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 移动端底部快捷键栏与输入条契约、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) 桌面剪贴板与 WebGL 渲染契约，以及 [Spec 009](009-2026-11-28-configurable-scrollback.md) 大规模 scrollback 性能基线。

## 目标

1. **移动端输入托管（终端画布不弹键盘 + 底部常驻实时同步输入框 + 多行草稿切换）**：将软键盘输入权收敛至底部原生输入框——终端画布在粗指针设备下彻底不弹出虚拟键盘且拦截触控 `contextmenu`，同时保留自动查询回包与 TUI 鼠标上报；底部常驻单行实时同步输入框支持打字、中文 IME 选词、退格（含空框退格）与粘贴实时同步到 PTY，并可按需切换至既有多行草稿输入条。
2. **终端区双指缩放改字号（`8–22px`）**：支持双指捏合/张开直接调整终端字号，拖动期间流畅预览不发 `resize` 风暴，松手后统一同步到后端（自适应模式）并持久化。
3. **按钮触发跨屏只读文本选择层**：在底部快捷键栏提供「选择文本」只读纯文本视图，复用手机系统原生长按选词、水滴手柄、放大镜与跨多屏自动滚屏复制。

## 一、移动端终端画布禁弹键盘与触控 `contextmenu` 隔离

### 1.1 粗指针终端画布禁弹软键盘

- **动态按 `(pointer: coarse)` 启用，不误伤桌面窄窗与外接鼠标设备**：
  - 当设备主指针为粗指针（`matchMedia('(pointer: coarse)').matches`）时，禁止终端画布自身唤起虚拟键盘：
    - 将 `.xterm-helper-textarea` 设为 `readOnly = true`、`inputMode = 'none'`、`tabIndex = -1`；
    - 接入/重连 `ready` 后**绝不**调用 `terminal.focus()`；
    - **严禁**设置 `xterm` `disableStdin: true`，确保 DA/DSR/OSC 自动查询回包（`onData`）与 TUI 鼠标上报（`onBinary`）继续正常发出。
  - 监听 `(pointer: coarse)` 变化：若设备切换为精确指针（`(pointer: fine)`，含桌面浏览器窄窗调试或平板接入键鼠切换主指针），恢复 `.xterm-helper-textarea` 为可编辑（`readOnly = false`、移除 `inputMode`、`tabIndex = 0`），保留桌面点击终端直敲实体键盘的原有体验。

### 1.2 触控 `contextmenu` 精准拦截

- 在终端挂载宿主容器（`.terminal-host`）上，于事件到达 `xterm.js` 内部右键处理器之前拦截触控来源的 `contextmenu`：
  - 判定本次 `contextmenu` 属于触控来源时，阻止默认行为并终止传播，确保绝不触发 `xterm.js` 的 `rightClickHandler`；
  - 判定属于鼠标右键或键盘调出的上下文菜单时，**完全放行**。
- **按本次手势窗口精确判定来源（防兼容事件覆盖与陈旧状态污染）**：
  1. 若 `contextmenu` 事件自身携带非空 `pointerType`：`'touch'` 或 `'pen'` 判定拦截，`'mouse'` 直接放行；
  2. 若 `contextmenu` 事件缺失 `pointerType` 或为空字符串，则依据本次手势窗口内终端宿主收到的最近一次指针按下来源（`pointerdown`）判定：**绝不**让触摸手势末尾浏览器补发的兼容 `mousedown` 覆盖该次触摸记录；同时任何键盘按键操作（`keydown`）均清除先前的触控手势标记，确保陈旧触摸记录不误伤随后键盘触发的上下文菜单；
  3. 若既无事件 `pointerType` 又无未失效的先验手势记录，仅在纯触控环境（`(pointer: coarse)` 且非 `(any-pointer: fine)`）下拦截。
- 在 `@media (pointer: coarse)` 下，仅对终端画布宿主施加 `-webkit-touch-callout: none`；**严禁**对实时同步输入框、多行草稿输入条、只读文本选择层或回滚设置输入框施加 `-webkit-touch-callout: none` 或 `user-select: none`。

## 二、移动端底部常驻实时同步输入框与多行草稿模式（方案 A）

### 2.1 底部栏布局与双模式互斥

- **可见性与入口**：沿用既有 `.terminal-keys` 可见性规则（在宽度 `≥ 768px` 且主指针为 `fine` 的桌面端隐藏；其余窄屏或粗指针设备可见）。
- 底部快捷键栏（`.terminal-footer.terminal-keys`）右侧固定操作区（不随左侧可横滑快捷键滚走）并排保留「选择文本」（`aria-label="选择文本"`、`title="选择文本"`、`:aria-pressed="selectionOpen"`）与「输入条」（`aria-label="输入条"`、`title="输入条"`、`:aria-expanded="composerOpen"`）两个按钮（均满足粗指针 `≥44×44` CSS px 热区与 `360px` / `375px` 零页面横向溢出）。
- **默认常驻单行实时同步输入栏**：
  - 当 `!composerOpen && !selectionOpen` 时，在快捷键栏下方常驻单行实时同步输入栏：
    - 使用独立可访问名 `aria-label="实时输入"`（绝不与多行草稿框 `终端输入` 冲突）；
    - 关闭自动纠错、首字母大写与拼写检查（`autocorrect="off"`、`autocapitalize="off"`、`spellcheck="false"`、`enterkeyhint="send"`），右侧可配紧凑发送回车按钮（`aria-label="发送回车"`，发送 `\r` 并清空镜像）；
    - 当 `status !== 'connected'` 时（或仅作为只读禁发状态）禁止向后端发送并及时重置本地同步镜像，绝不在非连接态缓冲误发。
- **切换多行草稿模式**：
  - 点击「输入条」打开既有多行草稿输入条时，隐藏单行实时输入栏（若当时实时输入栏内尚有未同步的组合态外文本则按规则同步/清空，避免串台），完整保留 Spec 007 / 008 及 S9 全部多行草稿契约（「发送」带 `\r`、「仅发字」不带 `\r`、发送失败与重连中保草稿、IME 组合安全拦截 `Enter`、`Shift+Enter` 换行）；
  - 打开只读选择层时，同时隐藏实时输入栏与多行草稿输入条（保留草稿 `draft`）。

### 2.2 实时同步输入协议（单向增量镜像）

- **连接态闸门**：仅在 `status === 'connected'` 时向 PTY 发送字节；未连接或断线重连期间拒绝发送并清空本地同步镜像（需要断线编辑/保草稿由多行草稿模式承接）。
- **IME 组合安全与幂等同步**：
  - `compositionstart` 至 `compositionend` 组合过程中仅在本地输入框显示拼音/候选文字，**绝不**向 PTY 发送半成品字母；
  - 组合提交与常规输入统一走基于**完整 Unicode 码点数组（`Array.from`）**的最长公共前缀（LCP）diff 算法，确保 `input` 与 `compositionend` 以同一幂等基线计算，绝不双发：
    - 设已同步至 PTY 的逻辑码点序列为 `synced`，当前逻辑码点序列为 `next`，公共前缀长度为 `lcp`：
    - 先向 PTY 发送 `synced.length - lcp` 个退格字节 `\x7f`（按 `UTF-16` 代理对安全的码点计数，保证中文/Emoji 单次退格准确发 `1` 个 `\x7f`）；
    - 再向 PTY 发送 `next.slice(lcp).join('')` 的 UTF-8 字节（支持连续输入、中文选词、语音输入、整词替换与输入法自动纠错）；
    - 发送成功后立即将 `synced` 更新为 `next`。
- **空框持续退格（零宽哨兵 `\u200B` + `beforeinput` 兜底）**：
  - 当实时输入框处于**聚焦状态且逻辑内容为空**时，在输入框内维持前导零宽空格哨兵字符 `\u200B`（并将光标置于哨兵之后），使移动输入法始终可感知有可删字符；
  - 一旦输入事件导致哨兵被删除（或触发 `beforeinput` `deleteContentBackward` 时逻辑内容已为空），立即向 PTY 发送 `\x7f`，并恢复哨兵字符；
  - 当实时输入框**失焦且逻辑内容为空**时清空原生值，确保占位提示正常显示；所有 LCP diff 计算与发送前一律先剥离哨兵字符。
- **粘贴分流**：
  - 单行粘贴：正常落入输入框并通过 LCP diff 实时同步至 PTY（用户随后仍可直接按退格修改或回车提交）；
  - 含 `\r` 或 `\n` 的多行粘贴：拦截浏览器单行输入框默认的换行压平行为，经终端标准粘贴路径（遵守 `terminal.modes.bracketedPasteMode`、将换行符规范化为 `\r`）直接发送至 PTY 并重置本地同步镜像。
- **回车、粘性 `Ctrl` 与镜像复位**：
  - 按非 IME `Enter`：先将任何未同步增量刷到 PTY，再发送 `\r`（已实证 `agy` / `codex` 会话下非组合态纯 `Shift+Enter` 保持发送 `\x1b[13;2u]`）并清空本地镜像；
  - 粘性 `Ctrl` 组合：当点亮 `ctrlSticky` 后在实时输入框内新增单个可组合 ASCII 控制目标字符（`code` 经大小写归一落在 `64..95`）时，不发送原字符，而是按与 `onData` 一致的规则发送 `Uint8Array.of(code & 0x1f)`、自动熄灭 `ctrlSticky` 并清空本地镜像；
  - 镜像复位与已知边界：点击底部快捷键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter`）、使用外接键盘在输入框内按下控制/导航键（如方向键、`Escape`、`Tab`、`Home`、`End`），或连接断开/重连/切换会话时，清空本地同步镜像。**已知边界**：通用 PTY 不向客户端反向回传远端命令行草稿，远端经 `Tab` 补全或 `↑` 调出历史命令后本地输入框保持清空待命（可使用多条退格继续删远端字符），与 Orca 等终端客户端一致。

### 2.3 移动端焦点策略

- 在 `(pointer: coarse)` 下：
  - 首次连接、重连 `ready`、点击/滑动/长按终端画布、退出选择层、以及收起多行草稿模式时，**均不主动聚焦终端画布**，彻底杜绝虚拟键盘误弹；
  - 在软键盘未展开时点按底部普通快捷键（`Esc`、`Ctrl+C`、`Tab`、方向键、`Enter`），仅发送对应字节而**不**主动弹起软键盘；若用户当时已聚焦在实时同步输入框内打字，点按普通快捷键时应保留当前输入焦点（不因点击按钮导致虚拟键盘收起闪退）；
  - 点击底部粘性 `Ctrl` 按钮点亮 `Ctrl` 时（若 `!composerOpen && !selectionOpen`），将焦点移至实时同步输入框以便直接键盘输入组合字母；再次点击熄灭 `Ctrl` 时保持当前焦点不丢失（保证 S9 在连点两次 `Ctrl` 后继续键盘输入可直接命中实时同步输入框并送达 Shell）；
  - 点击实时同步输入框弹起虚拟键盘；点击「输入条」按钮打开并聚焦草稿输入框（`composerInput`）。

## 三、双指缩放更改终端字号与 `8–22px` 统一范围

### 3.1 字号范围统一为 `8–22px`

- 全前端终端字号允许范围统一调整为 **`8px–22px`**（整数步长 `1px`；未设置时的默认字号仍为 `<768px` `11px`、`≥768px` `13px`）：
  - `localStorage['limpet.font-size']` 读取校验范围放宽至 `8–22`；
  - 顶栏「终端工具」弹出面板中的减小/增大字号按钮禁用边界同步调整为 `fontSize <= 8` 与 `fontSize >= 22`；
  - 只读选择层正文字号同步跟随当前终端 `fontSize`（`8–22px`）。

### 3.2 双指缩放手势契约

- **手势捕获与浏览器默认缩放屏蔽**：
  - 在终端画布容器（`.terminal-host` / `.terminal-frame`）上处理双指触摸（初始两指距离 `>= 20px`）：进入双指缩放态后立即中止单指触摸纵滚状态，并在缩放过程中阻止默认行为（兼顾 Android `touchmove` non-passive `preventDefault()` 与 iOS Safari `gesturestart` / `gesturechange` `preventDefault()`），防止浏览器触发整页缩放；
  - 双指缩放一旦触发，直至本轮所有触摸点完全离开屏幕前，**禁止**退化回单指触摸历史纵滚，防止松开一根手指瞬间的残余滑移误滚动页面/历史。
- **字号计算、死区防抖与防 `resize` 风暴**：
  - 以缩放手势起始两指欧氏距离 `startDist` 与起始字号 `startFontSize` 为基准，计算目标整数字号 `clamp(8, 22, Math.round(startFontSize * (currentDist / startDist)))`；仅当两指距离相对起始/上次换算基准变化达到 **`8px` 死区阈值** 且目标整数字号实际变化时，才更新前端 `fontSize`；
  - **拖动过程中绝不向后端发送 `resize`**：仅实时更新 `term.options.fontSize`（并在终端视图角展示极简只读字号悬浮指示如 `14px`，松手后短时淡出；锁定原宽模式下同步刷新内层画布尺寸）；
  - **松手收敛**：双指结束时若字号相对手势开始前发生变化，统一持久化至 `localStorage['limpet.font-size']`，并在自适应模式下仅触发**单次** `FitAddon.fit()` 向后端上报新 `cols×rows`（锁定原宽模式下严禁向后端发送任何 `resize`）。

## 四、移动端只读文本选择层

### 4.1 入口、禁用分离与状态互斥

- **入口与禁用边界**：底部快捷键栏右侧「选择文本」按钮沿用 §2.1 布局；
  - **选择层未打开时**：仅当尚无可用 `Terminal` 实例（首次接入 `ready` 前）或已进入 `fatalError` 时呈 `disabled`；会话 `ended` 或 `authExpired` 终态只要页面仍保留本地 `Terminal` 画面均允许打开选择层；自适应与锁定原宽模式均可用；
  - **选择层已打开时**：底部「选择文本」关闭按钮与顶栏「滚到底部」按钮**始终保持可用**，绝不因后台自动重连短暂销毁/重建 `Terminal` 实例而被禁用。
- **打开/退出互斥与联动**：
  - 打开选择层时主动使底层终端与任意输入框失焦（收起软键盘），若草稿输入条处于打开状态则直接收起（**保留 `draft` 草稿**，且收起不走回焦终端分支）；同时隐藏实时同步输入栏；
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
- 在本地实时同步输入框反向同步远端 PTY 命令行内容（如远端 `Tab` 补全或 `↑` 历史回显）；
- 重构 `SessionList.vue`、`App.vue` 会话路由或 PWA Service Worker；
- 未获用户明确指示前执行 `deploy/install.sh` 上线或 `git push`。

## 六、验收标准

### 6.1 构建与后端零变动基线

1. **后端零改动**：`server/`、`go.mod`、`go.sum` 无任何修改。
2. **前端构建与单测**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过；使用 `PKG_CONFIG_PATH="$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}" go build -tags limpet_embed ./server` 内嵌编译成功。

### 6.2 纯逻辑单元测试（`web/tests/`）

3. **选择层与触控判定单测**（保留既定覆盖）：
   - `isWrapped` 合并、宽字符折行、`translateToString(true)`、`\u00a0` 转 `' '`、第 `0` 行为续行、尾空行裁剪与锚点落在已裁空行区、全空态；
   - 半开区间冻结硬边界（`10,000` / `2,000` / `200`）与超 `2,000` 行单逻辑行在硬边界截断及展开至少推进 `1` 条协同；
   - 首屏分窗、前后展开与边界标志；
   - 触控 vs 鼠标 `contextmenu` 判定（含 `pointerdown(touch)` → 兼容 `mousedown` → 无 `pointerType` `contextmenu`、陈旧触摸后 `keydown` 复位、同页随后鼠标右键）。
4. **移动端实时输入与双指缩放单测**：
   - 基于 Unicode 码点的 LCP diff：连续 ASCII、中文选词、Emoji 删字（发 `1` 个 `\x7f` 而非按 UTF-16 长度发 `2` 个）、输入法替换纠错、IME 组合期间不发字节与提交后幂等同步不双发；
   - 零宽哨兵 `\u200B` 剥离、空框退格发送 `\x7f` 与恢复哨兵、失焦清空、非 `connected` 态拒绝发送并清空镜像；
   - 多行粘贴识别 `\r`/`\n` 分流至标准粘贴路径、粘性 `Ctrl` 组合控制码转换与熄灭、按 `Enter` 刷尾差后发 `\r`；
   - 双指缩放比例换算、起始最小距离门槛（`<20px` 忽略）、`8px` 死区防抖与 `8–22px` 夹逼。

### 6.3 自动化浏览器验收与既有回归（`LIMPET_HOME=~/.limpet-dev`）

5. **专项 Playwright 端到端验证（移动触控、混合指针与桌面场景）**：
   - **粗指针画布禁弹键盘、查询/鼠标保留与触控 `contextmenu` 拦截**：在移动视口（`hasTouch: true`）验证 `.xterm-helper-textarea` 为 `readOnly = true`、`inputMode = 'none'`、`tabIndex = -1`，接入与重连 `ready`、触控 tap、滑动及长按 `contextmenu`（覆盖显式 `pointerType: 'touch'` 及 `pointerdown(touch)` + 兼容 `mousedown` + 无 `pointerType` `contextmenu`）均**不**使 `.xterm-helper-textarea` 获焦或重定位；同时验证终端自动查询回包与 TUI 鼠标报告仍正常工作（未受 `disableStdin` 影响）；在 `(pointer: fine)` 窄窗与鼠标右键下恢复可直敲且放行右键菜单；
   - **底部常驻实时同步输入条与多行草稿切换（方案 A）**：在 `375px` 窄屏零横向溢出下验证单行「实时输入」框逐字同步到达 Shell、中文 IME 组合途中不发字节、提交后准确同步、退格（含空框哨兵退格）删掉远端字符、多行粘贴走 bracketed paste、点击回车发送 `\r` 清空、点亮粘性 `Ctrl` + 输入发控制字节、按 `Shift+Enter` 在真实/mock harness 行为一致；点击「输入条」切至多行草稿框（「终端输入」）验证完整保稿/发送流程并可切回实时输入；
   - **双指缩放 `8–22px` 字号与防 `resize` 风暴**：在移动视口模拟双指手势放大/缩小终端字号（边界覆盖 `8px` 与 `22px`），验证拖动期间终端字号实时变化但**不**向后端发送 WebSocket `resize` 帧，松手后持久化到 `localStorage['limpet.font-size']` 并在自适应模式仅发送单次 `resize`（锁定原宽模式零 `resize`）；验证松开一根手指不误触单指历史纵滚；验证「终端工具」面板字号加减按钮上下限为 `8` 与 `22`；
   - **底部「选择文本」只读层完整验收**：覆盖跨屏长文原生 `Selection` 选中、默认 `10,000` scrollback 下 `2,500` 行历史回看对齐与「加载更早」位置补偿（含末次替换顶部条）、贴底滚底、互斥保草稿、左滑快捷键禁用、`popover` `Escape` 优先、两条重叠重连时序（保持打开到 `ready` / 途中退出后 `ready` 到达）不抢焦与保留快照、重连期按钮可用且无 `inert`、后台刷屏不破坏快照、退出不聚焦输入框或终端、`ended` 末行落屏与 `authExpired` 仍可打开复制，以及暗/浅双主题与自适应/锁定原宽双模式。
6. **既有浏览器回归全绿**：使用同轮内嵌二进制运行 `tests/limet-reconnect-browser-test.mjs` 全部场景（S1–S10）通过。

### 6.4 真机手工验收边界（自动化通过后交由用户确认）

7. 自动化环境仅验证通路、DOM 契约与事件隔离，以下依赖手机操作系统、输入法与触摸驱动原生的体验由用户真机实测拍板：
   - iOS Safari 与 Android Chrome 下点击/滑动/长按终端画布不再弹出虚拟键盘、系统 callout 与空「粘贴」菜单；
   - 多种中文输入法（Gboard、微信输入法、搜狗、iOS 原生九宫格/语音）在底部实时同步输入框内的连打、选词、纠错、空框退格与粘贴手感；
   - 双指捏合/张开缩放字号的跟手度与不闪烁表现；
   - 进入「选择文本」层后原生长按选词、拖动蓝色水滴手柄跨多屏边缘自动滚屏与系统「复制」手感。

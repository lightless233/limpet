# Plan 013：移动端输入托管（实时同步输入框 + 禁弹键盘）、双指缩放字号与只读文本选择层

- 日期：2026-11-30
- 对应 Spec：[Spec 013](../specs/013-2026-11-30-mobile-text-selection-and-contextmenu.md)（待复审，纳入方案 A 实时同步输入框与 8–22px 双指缩放）
- 执行方式：DELEGATED（按 `U1 → U2 → U3` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：U3 端到端测试严格遵循根 `AGENTS.md`，一律显式使用 `LIMPET_HOME=~/.limpet-dev` 与绝对路径 `SERVER_BIN`、独立空闲端口；两段浏览器测试服务（本轮专项与 `tests/limet-reconnect-browser-test.mjs`）**必须严格串行启停**（前一段在 `try/finally` 中关闭本轮会话、等待对应 worker socket 消失并用普通 `kill` 停服释放 `server.lock` 后，再启动下一段）；**严禁**修改 `~/.limpet-dev/settings.json` 等全局持久化设置，**严禁**触碰 `~/.limpet`、`/opt/limpet` 与 `deploy/install.sh`；不引入仅服务于测试的生产后门。
  - **工具链环境变量**：编译内嵌二进制需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式采用 `[x]yz` 形式；测试收尾仅清理本轮会话（及其产生的归档）、`.runtime/limpet-server-013` 与临时脚本/截图/profile，保留 `~/.limpet-dev` 目录本身及既有其他 `.runtime` 文件或会话。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（纯逻辑模块与单测：选择层快照/分窗/手势判定 + 实时输入码点 diff/哨兵/粘贴/Ctrl + 双指缩放换算）
  └──▶ U2（TerminalView 终端禁弹键盘与触控隔离 + 底部常驻实时同步/草稿双模 + 双指缩放 8–22px + 只读选择层与 CSS）
         └──▶ U3（复用 U2 前端产物编译内嵌二进制 + LIMPET_HOME=~/.limpet-dev 串行专项与 S1–S10 回归 + 清理）
```

## 实施单元

### U1：选择层快照、移动端实时同步输入与双指缩放纯逻辑模块

- **目标**：将缓冲区冻结快照/分窗/手势判定、Unicode 码点 LCP 增量同步/零宽哨兵空框退格/粘贴分流、以及双指缩放字号换算抽离为无 DOM 依赖的纯 TypeScript 模块，并在 `node --test` 下以完整边界用例验证通过。
- **涉及文件**：新增 `web/src/terminal-selection.ts`、`web/src/mobile-input.ts`，新增单测 `web/tests/terminal-selection.test.mjs`、`web/tests/mobile-input.test.mjs`。
- **关键改动与防坑点**：
  1. **只读选择层快照、分窗与手势来源判定（`web/src/terminal-selection.ts`）**：
     - 面向 `IBuffer` / `IBufferLine` 最小结构子集接口：围绕 `[viewportY, min(length, viewportY + rows))` 按 `10,000` / `2,000` 基础范围与单侧 `200` 物理行对齐硬上限提取冻结逻辑行（`translateToString(true)`、`isWrapped` 合并、`\u00a0` → `' '`、第 `0` 行续行安全、裁剪末尾空行、尾空行锚点回退、全空态标识、`truncatedBefore`）；
     - 首屏窗口（目标前 `1,500` / 后 `500`）与前后展开（目标 `2,000`）按已冻结逻辑行整条优先推进（超长单行至少推进 `1` 条），严格按实际冻结区间计算剩余行数与边界提示；
     - 触控 `contextmenu` 判定纯函数：优先事件非空 `pointerType`，缺省按手势窗口内最近 `pointerdown` 且 `keydown` 清除触控状态（不被兼容 `mousedown` 覆盖），无先验记录时仅纯粗指针（`pointerCoarse && !anyPointerFine`）拦截。
  2. **实时同步输入与双指缩放换算（`web/src/mobile-input.ts`）**：
     - **码点级 LCP diff**：把前后逻辑文本（剥离 `\u200B`）转为 Unicode 码点数组计算公共前缀，输出 `{ backspaces, appendText }`（确保 Emoji 等非 BMP 字符删 `1` 字只发 `1` 个 `\x7f`）；
     - **哨兵与 `beforeinput` 退格协同**：提供空框哨兵插入/剥离与退格意图判定纯函数，确保正常输入、IME 组合提交、删到空、空框连续退格均幂等、不重复发送；
     - **粘性 `Ctrl` 与粘贴分流**：纯函数判定单字符控制码映射（`code & 0x1f`）与多行粘贴（含 `\r`/`\n`）识别；
     - **双指缩放字号换算**：统一导出字号边界常量（`MIN_FONT_SIZE = 8`, `MAX_FONT_SIZE = 22`），实现起始距离门槛（`>= 20px`）、`8px` 死区防抖、比例换算与 `8–22px` 夹逼纯函数。
- **完成证据**：`cd web && pnpm test` 与 `cd web && pnpm build` 全部通过。

### U2：终端禁弹键盘、实时同步/草稿双模、双指缩放与只读选择层集成

- **目标**：在 `TerminalView.vue` 中统一落地终端画布禁弹键盘与触控拦截、底部方案 A（常驻实时同步输入框 + 既有多行草稿模式）、`8–22px` 双指缩放及工具栏联动、以及按钮触发只读文本选择层。
- **涉及文件**：`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css`。
- **关键改动与防坑点**：
  1. **粗指针终端画布禁弹软键盘与触控 `contextmenu` 隔离（`TerminalView.vue`、`style.css`）**：
     - 监听 `matchMedia('(pointer: coarse)')` 变化动态切换 `.xterm-helper-textarea` 的 `readOnly`、`inputMode = 'none'`、`tabIndex = -1`（**严禁**使用 `disableStdin: true`，保留自动查询与 TUI 鼠标）；切回精确指针时立即恢复可直敲；
     - 在 `openTerminal` `ready` 自动聚焦与所有恢复聚焦处加入 `!isCoarsePointer()` 守卫；
     - 在 `observeLayout` 对 `host`（`.terminal-host`）仅注册 `pointerdown`、`keydown` 与 `{ capture: true }` `contextmenu`（绝不监听兼容 `mousedown`）；在 `@media (pointer: coarse)` 下仅为 `.terminal-host` 设置 `-webkit-touch-callout: none`。
  2. **方案 A 底部常驻实时同步输入栏、多行草稿切换与 S9 兼容（`TerminalView.vue`、`style.css`）**：
     - 保留 `.terminal-keys` 右侧固定「选择文本」与「输入条」按钮；`!composerOpen && !selectionOpen` 时渲染底部单行实时同步输入栏（`<input type="text" aria-label="实时输入" ...>` + 可选发送回车按钮）；
     - 实现完整实时同步路径：仅 `status === 'connected'` 可发（非连接态清零镜像）、`compositionstart`/`compositionend` 门控与 LCP diff 同步、聚焦空框 `\u200B` 哨兵 + `beforeinput` 空框退格、多行粘贴调用 `paste` 语义发给 PTY 并清空镜像、非 IME `Enter` 刷尾差发 `\r`（已实证 harness 下保持 `Shift+Enter` 发 `\x1b[13;2u]`）、粘性 `Ctrl` 组合控制码并熄灭、导航键/快捷键/断线重连清镜像；
     - **S9 兼容与焦点守卫**：在快捷键按钮上使用 `@pointerdown.prevent` 防止已聚焦输入框在按快捷键时失去焦点；点亮粘性 `Ctrl` 且 `!composerOpen && !selectionOpen` 时聚焦实时同步输入框，熄灭 `Ctrl` 时保持当前焦点（确保 S9 连续点击两次 `Ctrl` 后直接 `page.keyboard.type(...)` 命中使用中的输入通道送达 Shell）；在粗指针下收起草稿输入框时置 `composerOpen = false` 而不回焦终端画布；完整保留 `输入条` 与 `终端输入` 原有可访问名及全部草稿契约。
  3. **双指缩放 `8–22px` 与单指滚屏手势统一调度（`TerminalView.vue`）**：
     - 在 `observeLayout` 中与单指历史纵滚共用同一组 `touchstart` / `touchmove` / `touchend` / `touchcancel`（`passive: false`）并补充 Safari `gesturestart` / `gesturechange` `preventDefault()`；
     - 检测到 `touches.length === 2` 且满足最小初始间距后切换至缩放态（锁定至所有手指抬起后才复位，防残余单指误滚）；拖动期间仅调用 `term.options.fontSize`（+ 角落瞬时字号提示）而不触发 `scheduleFit` / 远端 `resize`；松手时若字号变更则持久化 `localStorage['limpet.font-size']` 并仅执行一次 `scheduleFit`（锁定原宽模式绝不发 `resize`）；
     - 同步更新 `localStorage` 读取校验、顶栏「终端工具」减小/增大字号边界（`8–22`）及选择层字号。
  4. **只读文本选择层集成（`TerminalView.vue`、`AppIcon.vue`、`style.css`）**：
     - 不在 `disposeConnection()` 中关闭选择层，仅切会话、`toggleLockWidth()`、`submitScrollback()` 重建或 `failTerminal()` 显式关闭；在连接周期内标记是否与打开的选择层重叠过，防止重叠重连 `ready` 抢焦；
     - `.terminal-viewport` 中将 `:inert="status === 'connecting' || status === 'reconnecting' || selectionOpen"` 与 `:aria-hidden` 下沉到仅包裹 `terminalFrame` 与 `rail` 的内层终端容器，选择层作为同级兄弟覆盖其上；
     - 分离禁用条件：底部「选择文本」为 `!selectionOpen && (!term || Boolean(fatalError))`，顶栏「滚到底部」为 `!term && !selectionOpen`；`Escape` 监听先判断 `!document.querySelector('.terminal-popover:popover-open')`；
     - 正文使用 `<pre>` + `<span ref="viewportAnchor">` 配合 `getBoundingClientRect()` 对齐逻辑行顶部，滚动容器设 `overflow-anchor: none` 并以单一 `scrollHeight` 增量补偿「加载更早」（含最后一次替换为提示条的高度变化）；配置双主题高对比与 `::selection` 高亮（`#60a5fa66` / `#bfd8f2`），模式条 chrome 设 `user-select: none`。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过。

### U3：内嵌编译、`LIMPET_HOME=~/.limpet-dev` 串行端到端验收与清理

- **目标**：复用 U2 已验证的 `web/dist` 构建内嵌二进制，在真实服务与浏览器下验证 Spec §6.3 全部新旧场景并串行跑通既有重连回归，最后仅清理本轮临时产物。
- **关键步骤与范围**：
  1. 确认 `server/`、`go.mod`、`go.sum` 零改动且前端自 U2 后未再变更，直接复用 U2 `web/dist` 执行 `go build -tags limpet_embed -o .runtime/limpet-server-013 ./server`（若修改了前端须先重跑 `pnpm build` 与 `pnpm test`）；
  2. 确认 `~/.limpet-dev` 当前无占锁进程后，以 `LIMPET_HOME="$HOME/.limpet-dev"` 与独立空闲端口启动第一段临时测试服务，运行带唯一 `runToken` 隔离与 `try/finally` 收尾的临时 Playwright 脚本，覆盖 Spec §6.3 第 5 条全部场景：
     - **终端禁弹键盘、查询/TUI 鼠标与触控拦截**：移动视口验证 `.xterm-helper-textarea` 为 `readOnly`/`inputMode="none"`/`tabIndex=-1` 且接入/重连/tap/长按均不聚焦弹键盘、长按不重定位 textarea，同时验证自动查询回包与 TUI 鼠标上报正常；验证桌面/精确指针下恢复可直敲且右键菜单正常；
     - **底部常驻实时同步输入与多行草稿切换**：验证 `375px` 窄屏零溢出下「实时输入」框逐字同步、IME 组合隔离提交、退格与空框退格、多行粘贴 bracketed paste、回车清空、粘性 `Ctrl` + 输入组合控制字节、切换到「输入条」多行草稿模式保稿/发送后再切回实时输入；
     - **双指缩放 `8–22px` 与工具栏同步**：在移动视口派发双指触控缩放至上下边界（`8` 与 `22`），验证拖动期间不发 WebSocket `resize` 帧、松手后持久化并触发单次自适应 `resize`（锁宽模式零 `resize`）、松开一指不误触历史纵滚，以及「终端工具」面板字号按钮边界同步为 `8–22`；
     - **只读文本选择层全套契约**：覆盖跨屏长文原生 `Selection`、默认 `10,000` scrollback 下 `2,500` 行对齐与「加载更早」位置补偿（含末次替换顶部按钮）、贴底滚底、互斥保草稿、左侧快捷键禁用、`popover` `Escape` 优先、两条重叠重连不抢焦与保留快照、重连期按钮可用且无 `inert`、后台刷屏不破坏快照、退出不聚焦、`ended`（等末行落屏）/`authExpired` 可复制，以及暗/浅双主题与自适应/锁定原宽双模式。
  3. **串行收尾与既有重连回归**：第一段脚本在 `finally` 中关闭本轮测试会话、等待对应 worker socket 消失、普通 `kill` 停服并确认释放 `server.lock`，再以 `LIMPET_HOME="$HOME/.limpet-dev"`、`SERVER_BIN="$PWD/.runtime/limpet-server-013"` 与独立空闲 `PORT` / `PORT+2` 运行 `tests/limet-reconnect-browser-test.mjs` 确认 S1–S10 全量通过；
  4. **本轮产物清理**：确认无残留测试 server，删除 `.runtime/limpet-server-013`、临时 Playwright 脚本/截图/profile 以及本轮 `runToken` 在开发目录下产生的归档（保留 `~/.limpet-dev` 目录本身、其他既有会话与 `.runtime` 中非本轮文件），确认未触碰 `~/.limpet` 与 `deploy/install.sh`。
- **完成证据**：U2 `cd web && pnpm test` / `pnpm build`、Spec §6.3 专项 Playwright 实测及 `tests/limet-reconnect-browser-test.mjs` S1–S10 全部通过，且本轮临时产物清理完毕。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（英文 Conventional Commits + 实际执行 agent / 模型 `Co-authored-by` 尾注，**不主动 push**）；一律使用 `LIMPET_HOME=~/.limpet-dev`（严禁改全局 `settings.json`），严禁执行 `deploy/install.sh` 或触碰 `~/.limpet`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警、跳过或异常计数时必须附带总量分母，并区分既有边界与新增问题；先给明确通过/阻塞结论与变更清单，再列验证明细；真机手工验收项明确保留给用户拍板，不得用 Playwright 模拟冒充真机手感实测。
3. **测试隔离、清理与会话交接**：浏览器端到端验证期间禁止后台并行 `go test` / `pnpm build` 争抢资源；测完清理本轮 `.runtime/`、归档与 `/tmp` 临时文件；在完成本独立 Spec 的全部实施、回归与提交闭环后，主动提醒用户开启新的 Codex 会话，避免超长会话多次压缩导致上下文腐化。

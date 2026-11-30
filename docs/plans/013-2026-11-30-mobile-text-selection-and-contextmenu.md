# Plan 013：移动端输入托管（实时同步输入框 + 禁弹键盘）、双指缩放字号与只读文本选择层

- 日期：2026-11-30
- 对应 Spec：[Spec 013](../specs/013-2026-11-30-mobile-text-selection-and-contextmenu.md)（待复审，已完成第二轮审计 7 项阻断与 4 项建议收口）
- 执行方式：DELEGATED（按 `U1 → U2 → U3` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：U3 端到端测试严格遵循根 `AGENTS.md`，一律显式使用 `LIMPET_HOME=~/.limpet-dev` 与绝对路径 `SERVER_BIN`、独立空闲端口；两段浏览器测试服务（本轮专项与 `tests/limet-reconnect-browser-test.mjs`）**必须严格串行启停**（前一段在 `try/finally` 中记录并关闭本轮创建的所有会话 UUID、等待对应 worker socket 消失、删除这些会话 UUID 对应的归档并用普通 `kill` 停服释放 `server.lock` 后，再启动下一段）；**严禁**修改 `~/.limpet-dev/settings.json` 等全局持久化设置，**严禁**触碰 `~/.limpet`、`/opt/limpet` 与 `deploy/install.sh`；不引入仅服务于测试的生产后门。
  - **工具链环境变量**：编译内嵌二进制需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式采用 `[x]yz` 形式；两段测试收尾均按各自记录的本轮会话 UUID 清理归档，并删除 `.runtime/limpet-server-013` 与临时脚本/截图/profile，保留 `~/.limpet-dev` 目录本身及既有其他 `.runtime` 文件或会话。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（纯逻辑模块与单测：选择层快照/分窗/手势来源判定 + 实时输入码点单次提交/前导哨兵/粘贴编码/导航键 + 统一字号与双指换算）
  └──▶ U2（TerminalView 压制软键盘与鼠标保留 + 唯一时点实时同步/草稿双模 + 门控 fit 的双指缩放 8–22px + 只读选择层与 CSS）
         └──▶ U3（复用 U2 前端产物编译内嵌二进制 + 开发配置预检 + LIMPET_HOME=~/.limpet-dev 串行专项与 S1–S10 回归 + UUID 清理）
```

## 实施单元

### U1：选择层快照、移动端实时同步输入与双指缩放纯逻辑模块

- **目标**：将缓冲区冻结快照/分窗/手势来源判定、Unicode 码点 LCP 单次合并提交/精准前导哨兵/导航键/bracketed paste 编码，以及统一字号校验和双指缩放换算沉淀为无 DOM 依赖的纯 TypeScript 模块，并在 `node --test` 下以完整边界用例验证通过。
- **涉及文件**：新增 `web/src/terminal-selection.ts`、`web/src/mobile-input.ts`，新增单测 `web/tests/terminal-selection.test.mjs`、`web/tests/mobile-input.test.mjs`。
- **关键改动与防坑点**：
  1. **只读选择层快照、分窗与手势来源判定（`web/src/terminal-selection.ts`）**：
     - 面向 `IBuffer` / `IBufferLine` 最小结构子集接口：围绕 `[viewportY, min(length, viewportY + rows))` 按 `10,000` / `2,000` 基础范围与单侧 `200` 物理行对齐硬上限提取冻结逻辑行（`translateToString(true)`、`isWrapped` 合并、`\u00a0` → `' '`、第 `0` 行续行安全、裁剪末尾空行、尾空行锚点回退、全空态标识、`truncatedBefore`）；
     - 首屏窗口（目标前 `1,500` / 后 `500`）与前后展开（目标 `2,000`）按已冻结逻辑行整条优先推进（超长单行至少推进 `1` 条），严格按实际冻结区间计算剩余行数与边界提示；
     - 触控 `contextmenu` 判定纯函数：区分 `'touch'`/`'pen'`、`'mouse'`、`'keyboard'`（`keydown` 设置的独立放行状态）与 `null`（失效或无先验记录）；`pointerId === -1 && pointerType === ''` 或最近手势为 `'keyboard'` 时直接放行；缺省 `pointerType` 时采信未超出手势窗口（如 `1500ms`）且未失效的最近 `pointerdown` 来源（不被兼容 `mousedown` 覆写）；仅对真正未知来源应用纯粗指针（`pointerCoarse && !anyPointerFine`）兜底拦截。
  2. **实时同步输入与统一字号/双指缩放换算（`web/src/mobile-input.ts`）**：
     - **单次提交 LCP diff**：将前后逻辑文本转换为 Unicode 码点数组计算公共前缀，直接返回单次合并串 `'\x7f'.repeat(backspaces) + appendText`（供上层单次 `sendInput()` 提交；仅发送成功才推进基线）；
     - **精准前导哨兵管理**：仅当哨兵激活标记为真且文本首字符为 `\u200B` 时剥离这 `1` 个前导哨兵，保留用户文本中的任何 `U+200B`；
     - **导航键、粘贴编码与粘性 `Ctrl`**：提供外部导航键（`Escape`/`Tab`/`Arrow*`/`Home`/`End`）转终端控制序列映射、多行文本识别与按 `bracketedPasteMode` 编码纯函数、以及单字符粘性 `Ctrl` 控制码转换纯函数；
     - **统一字号与双指缩放换算**：导出 `MIN_FONT_SIZE = 8`、`MAX_FONT_SIZE = 22`、`clampFontSize` 与 `readStoredFontSize` 公共入口，并实现相对起手距离 `startDist` 的 `8px` 死区、`<20px` 起手阈值与比例换算纯函数。
- **完成证据**：`cd web && pnpm test` 与 `cd web && pnpm build` 全部通过。

### U2：终端压制软键盘、唯一写入实时同步输入、门控双指缩放与只读选择层集成

- **目标**：在 `TerminalView.vue` 中统一落地粗指针软键盘压制（保留查询与鼠标上报）、唯一写入时点实时同步/草稿双模、全路径门控 `fit` 的 `8–22px` 双指缩放、以及按钮触发只读文本选择层。
- **涉及文件**：`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css`。
- **关键改动与防坑点**：
  1. **粗指针终端画布压制软键盘与 `contextmenu` 隔离（`TerminalView.vue`、`style.css`）**：
     - 监听 `matchMedia('(pointer: coarse)')` 动态更新 `.xterm-helper-textarea` 的 `readOnly`、`inputMode = 'none'`、`tabIndex = -1`（**严禁**使用 `disableStdin: true`，也**绝不**拦截普通 `mousedown`，完整保住自动查询与 `DEFAULT`/`SGR` 鼠标上报）；切回精确指针时恢复；
     - `openTerminal` `ready` 及所有恢复聚焦处加入 `!isCoarsePointer()` 守卫，退出选择层或收起草稿时不主动 `terminal.focus()`；
     - 在 `observeLayout` 对 `host`（`.terminal-host`）仅注册 `pointerdown`、`keydown`（置手势为 `'keyboard'`）与 `{ capture: true }` `contextmenu`（绝不监听兼容 `mousedown`）；在 `@media (pointer: coarse)` 下仅为 `.terminal-host` 设置 `-webkit-touch-callout: none`。
  2. **方案 A 实时同步输入框唯一写入入口与 S9 兼容（`TerminalView.vue`、`style.css`）**：
     - `.terminal-keys` 右侧固定「选择文本」与「输入条」按钮；`!composerOpen && !selectionOpen` 时展示单行 `<input type="text" aria-label="实时输入">`（字体固定 `1rem`，非 `connected` 态禁发且清零基线）；
     - **唯一写入与退格防双发**：组合期屏蔽 `input`、仅在组合完成唯一出口读取最终值做 LCP diff；逻辑为空时维持前导 `\u200B` 哨兵并在可取消 `beforeinput(deleteContentBackward)` 中 `preventDefault()` 单发 `\x7f`，仅当 `beforeinput` 未消费导致前导哨兵被删时由 `input` 兜底单发 `\x7f` 并恢复哨兵；
     - **单次原子提交与多行粘贴直读**：`DEL + append` 合并为单次 `sendInput()`，仅返回 `true` 时更新基线，失败或换代直接作废基线；在 `paste` 事件直读 `clipboardData`——多行文本 `preventDefault()` 后按 `bracketedPasteMode` 编码经同一 `sendInput()` 发送并清镜像/清 `ctrlSticky`/清选区（不用无返回值的 `term.paste()`），单行在 `ctrlSticky` 点亮时不误作 Ctrl 组合；
     - **独立 `Enter`/`Shift+Enter` 与导航键**：实时框 `keydown` 非组合态对 `Escape`/`Tab`/`Arrow*`/`Home`/`End` 阻止默认、发终端序列并清镜像；`Shift+Enter` 在已实证 `agy`/`codex` 独立发 `\x1b[13;2u]`，普通 `Enter` 刷尾差发 `\r` 并清镜像；草稿框保持原生 `Shift+Enter` 换行；
     - **S9 与快捷键保焦**：快捷键主按钮 `@pointerdown.prevent` 仅用于当实时框已获焦时保住焦点（保留普通按钮键盘激活与聚焦）；点亮 `Ctrl` 且 `!composerOpen && !selectionOpen` 时聚焦实时框，熄灭 `Ctrl` 时保持当前焦点（兼容 S9 连点两次 `Ctrl` + 输入 `MARK-9`）。
  3. **统一字号入口、手势完整收口与门控 `fit`（`TerminalView.vue`、`style.css`）**：
     - 使用 U1 统一字号入口重构 `fontSize` 初始化、`setFontSize()` 与「终端工具」减小/增大禁用边界（`8–22`）；
     - 在 `.terminal-frame` 声明 `touch-action: pan-x pan-y`，并在 `observeLayout` 统一管理双指入场（两指在宿主内且 `startDist >= 20px`）、双指 `identifier` 追踪、第三指加入/`touchcancel`/`disposeConnection` 立即收口不回跳、直至 `touches.length === 0` 前禁单指历史纵滚；同时配合 Safari `gesturestart`/`gesturechange` `preventDefault()`；
     - 增加 `pinching` 与 `pendingFitAfterPinch` 门控：`scheduleFit()` 与 `drain()` 消费 `'fit'` 遇 `pinching === true` 时挂起合并，缩放中仅更新 `term.options.fontSize`（+ 角落瞬时字号提示），缩放结束解除门控后统一持久化并仅执行一次收敛（若行列未变 `FitAddon` 零发送，变化时仅发 `1` 帧；锁宽不发 `resize`）。
  4. **只读文本选择层集成（`TerminalView.vue`、`AppIcon.vue`、`style.css`）**：
     - 保持首轮审计闭环方案：不在 `disposeConnection()` 关闭选择层、连接周期内标记重叠重连防抢焦、`.terminal-viewport` 中将 `inert` 下沉至内层终端容器、新开 vs 已打开分离禁用、`Escape` 由打开的 `popover` 优先消费、`<pre>` + `<span ref="viewportAnchor">` 经 `getBoundingClientRect()` 对齐、滚动容器 `overflow-anchor: none` 单一 `scrollHeight` 补偿、双主题 `::selection` 高亮与模式条 `user-select: none`。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过。

### U3：开发配置预检、内嵌编译、`LIMPET_HOME=~/.limpet-dev` 串行端到端验收与清理

- **目标**：复用 U2 已验证的 `web/dist` 构建内嵌二进制，在真实服务与浏览器下验证 Spec §6.3 全部新旧场景并串行跑通既有重连回归，最后按记录的 UUID 清理本轮产物与归档。
- **关键步骤与范围**：
  1. 确认 `server/`、`go.mod`、`go.sum` 零改动且前端自 U2 后未再变更，直接复用 U2 `web/dist` 执行 `go build -tags limpet_embed -o .runtime/limpet-server-013 ./server`（若改动前端须重跑 `pnpm build` 与 `pnpm test`）；
  2. 确认 `~/.limpet-dev` 无占锁进程后，以 `LIMPET_HOME="$HOME/.limpet-dev"` 与独立空闲端口启动第一段临时测试服务，运行带唯一 `runToken` 隔离与 `try/finally` 收尾的临时 Playwright 脚本：
     - **前置配置预检**：请求 `/api/settings` 确认当前开发目录 scrollback 足以容纳 `2,500` 行测试输出（不足直接阻断上报，不写 `settings.json`）；
     - **画布压制软键盘、鼠标/查询保留与拦截**：移动视口验证 `.xterm-helper-textarea` 为 `readOnly`/`inputMode="none"`/`tabIndex=-1` 且 `ready`/重连/退出选择层/收起草稿应用不主动聚焦、触控 `contextmenu` 取消且不重定位、纯粗指针非指针/键盘菜单（`pointerId: -1` 与先 `keydown`）放行、自动查询回包及 `DEFAULT`（`onBinary`）/SGR（`onData`）鼠标上报均正常；桌面/精确指针下恢复可直敲且放行右键；
     - **实时同步输入框完整时序**：验证组合期零发送与提交不双发、可取消 `beforeinput` 与兜底 `input` 退格各只发 `1` 次 `\x7f`、中段编辑重写尾段、导航键清镜像、单行与多行 `paste` 事件走统一 `sendInput()`（验证 bracketed paste 且仅一份）、断线作废基线不重发、连点两次 `Ctrl` 保焦且键入 `MARK-9` 恰好执行一次、`Shift+Enter` 发 `\x1b[13;2u]`、切至「输入条」草稿模式与切回正常；
     - **双指缩放与 `fit` 门控**：验证手势前预先入队 `'fit'` 及 `ResizeObserver` 在 `pinching` 期间均不产生 `resize` 帧、松手按行列变化发 `1` 帧或 `0` 帧 `resize`（锁宽仅 `0×0`）并持久化 `8–22`；覆盖「一指滚动再加二指」「第三指/`touchcancel` 立即收口不回跳」「缩放剩一指移动至全抬不误滚」序列；验证工具栏边界 `8–22` 与实时框 `1rem`；
     - **选择层完整验收**：复用全部既有场景（跨屏原生 `Selection`、`2,500` 行位置补偿含末次替换顶部条、贴底滚底、互斥保草稿、左滑禁键、`popover` `Escape` 优先、两条重叠重连不抢焦、重连期按钮可用无 `inert`、后台刷屏不破坏快照、退出不聚焦、`ended` 末行落屏与 `authExpired` 可复制、暗浅双主题与自适应/锁宽双模式）。
  3. **串行收尾与既有重连回归**：第一段脚本在 `finally` 中按记录的本轮会话 UUID 关闭会话、等待 worker socket 消失、删除本轮 UUID 对应的历史归档并用普通 `kill` 停服确认释放 `server.lock`；随后显式传递 `LIMPET_HOME="$HOME/.limpet-dev"`、`SERVER_BIN="$PWD/.runtime/limpet-server-013"` 与独立空闲 `PORT` / `PORT+2` 运行 `tests/limet-reconnect-browser-test.mjs` 确认 S1–S10 全量通过，并在收尾清理 `limet-reconnect-browser-test.mjs` 本轮创建会话 UUID 对应的归档（若脚本自身未删归档则按该次创建的会话 UUID 补删）；
  4. **本轮产物清理**：确认无残留测试 server，删除 `.runtime/limpet-server-013` 及临时脚本/截图/profile（保留 `~/.limpet-dev` 目录本身、其他既有会话与 `.runtime` 中非本轮文件），确认未触碰 `~/.limpet` 与 `deploy/install.sh`。
- **完成证据**：U2 `cd web && pnpm test` / `pnpm build`、Spec §6.3 专项 Playwright 实测及 `tests/limet-reconnect-browser-test.mjs` S1–S10 全部通过，且本轮临时产物与本轮 UUID 归档清理完毕。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（英文 Conventional Commits + 实际执行 agent / 模型 `Co-authored-by` 尾注，**不主动 push**）；一律使用 `LIMPET_HOME=~/.limpet-dev`（严禁改全局 `settings.json`），严禁执行 `deploy/install.sh` 或触碰 `~/.limpet`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警、跳过或异常计数时必须附带总量分母，并区分既有边界与新增问题；先给明确通过/阻塞结论与变更清单，再列验证明细；真机手工验收项明确保留给用户拍板，不得用 Playwright 模拟冒充真机手感实测。
3. **测试隔离、清理与会话交接**：浏览器端到端验证期间禁止后台并行 `go test` / `pnpm build` 争抢资源；测完清理本轮 `.runtime/`、本轮 UUID 归档与 `/tmp` 临时文件；在完成本独立 Spec 的全部实施、回归与提交闭环后，主动提醒用户开启新的 Codex 会话，避免超长会话多次压缩导致上下文腐化。

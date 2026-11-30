# Plan 013：移动端长按误弹键盘隔离与只读文本选择层

- 日期：2026-11-30
- 对应 Spec：[Spec 013](../specs/013-2026-11-30-mobile-text-selection-and-contextmenu.md)（待复审，已按首轮审计修订）
- 执行方式：DELEGATED（按 `U1 → U2 → U3` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：U3 端到端测试严格遵循根 `AGENTS.md`，一律显式使用 `LIMPET_HOME=~/.limpet-dev` 与绝对路径 `SERVER_BIN`、独立空闲端口；两段浏览器测试服务（本轮专项与 `tests/limet-reconnect-browser-test.mjs`）**必须严格串行启停**（前一段在 `try/finally` 中关闭本轮会话、等待对应 worker socket 消失并用普通 `kill` 停服释放 `server.lock` 后，再启动下一段）；**严禁**修改 `~/.limpet-dev/settings.json` 等全局持久化设置，**严禁**触碰 `~/.limpet`、`/opt/limpet` 与 `deploy/install.sh`；不引入仅服务于测试的生产后门。
  - **工具链环境变量**：编译内嵌二进制需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式采用 `[x]yz` 形式；测试收尾仅清理本轮会话（及其产生的归档）、`.runtime/limpet-server-013` 与临时脚本/截图/profile，保留 `~/.limpet-dev` 目录本身及既有其他 `.runtime` 文件或会话。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（纯逻辑模块：半开区间硬边界冻结快照、软换行合并、整行优先分窗展开与手势判定 + 单元测试）
  └──▶ U2（TerminalView 指针捕获隔离、重连保留与防抢焦、选择层锚点定位/补偿、CSS 样式与构建）
         └──▶ U3（复用 U2 前端产物编译内嵌二进制 + LIMPET_HOME=~/.limpet-dev 串行专项与 S1–S10 回归 + 清理）
```

## 实施单元

### U1：缓冲区快照提取、分窗展开与手势来源判定纯逻辑模块

- **目标**：将与 DOM 无关的缓冲区文本提取、半开区间硬边界冻结快照、视口前后分窗定位与触控 `contextmenu` 判定沉淀为纯 TypeScript 模块，并在 `node --test` 下以完整边界用例验证通过。
- **涉及文件**：新增 `web/src/terminal-selection.ts`、新增 `web/tests/terminal-selection.test.mjs`。
- **关键改动与防坑点**：
  1. **最小读取接口解耦**：使用 `@xterm/xterm` `IBuffer` / `IBufferLine` 的最小只读结构子集接口，以便在 Node 单测中零浏览器依赖地覆盖各类缓冲区边界，同时可直接接收 `terminal.buffer.active`。
  2. **半开区间冻结快照（硬边界优先）**：
     - 以打开瞬间的 `viewportY` 与 `viewportEnd = min(length, viewportY + rows)` 为基准，向回最多 `10,000` 物理行、自 `viewportEnd` 起向后最多 `2,000` 物理行确立基础区间；
     - 沿 `isWrapped` 向外尝试对齐完整逻辑行，但单侧额外延伸严格限制在 `200` 物理行内，超限按硬边界截断；第 `0` 行若为 `isWrapped === true` 续行照常作为首条逻辑行起点；
     - 对物理行调用 `translateToString(true)` 并按 `isWrapped` 无分隔合并、把 `\u00a0` 转为 `' '`、裁剪末尾连续空白行，记录每条逻辑行的原始物理行范围、锚点物理行对应的逻辑行索引（锚点落在已裁空行区或 `viewportY >= baseY` 时标记滚到底部；全空快照返回空态标记）以及 `truncatedBefore`。
  3. **首屏分窗与前后展开（整行优先）**：
     - 首屏窗口从锚点物理行起向回目标 `1,500`、向后目标 `500` 物理行，按已冻结逻辑行边界取整；返回「锚点行前文本」与「自锚点行起文本」以配合精确锚点元素定位；
     - 每次前后展开以 `2,000` 物理行为软目标向对应方向扩展已冻结逻辑行，且当单条已冻结逻辑行超长时至少完整推进 `1` 条，并按实际冻结区间计算剩余行与边界标志。
  4. **手势来源状态与触控 `contextmenu` 判定纯函数**：
     - 维护基于最近 `pointerdown` 来源与 `keydown` 复位（清除触控状态）的判定逻辑：优先采信 `contextmenu` 自身非空 `pointerType`（`'touch'`/`'pen'` 拦截，`'mouse'` 放行）；缺省时采信未因 `keydown` 失效的最近 `pointerdown` 来源（不被浏览器在触摸末尾补发的兼容 `mousedown` 覆写）；无手势记录时仅在 `(pointer: coarse)` 且非 `(any-pointer: fine)` 且非键盘触发时拦截。
     - 单测覆盖：宽字符折行、0 行续行、尾空行锚点、全空态、超 2,000 行单逻辑行在硬边界截断与展开推进协同、以及全套 `pointerdown` / `mousedown` / `keydown` / `pointerType` 组合用例。
- **完成证据**：`cd web && pnpm test` 与 `cd web && pnpm build` 全部通过。

### U2：终端宿主拦截、选择层 UI/互斥/滚动补偿与样式集成

- **目标**：在 `TerminalView.vue` 中接入捕获阶段触控 `contextmenu` 拦截、底部快捷键栏「选择文本」入口及只读纯文本选择层，确保重连保留快照与防抢焦、禁用状态、`popover` 优先级与滚动定位均无竞态死角。
- **涉及文件**：`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css`。
- **关键改动与防坑点**：
  1. **捕获阶段事件与纯指针来源追踪（`TerminalView.vue`）**：
     - 在 `observeLayout`（随 `AbortController` 生命周期自动卸载）中，对 `host`（`.terminal-host`）仅注册 `pointerdown`、`keydown`（以及 `{ capture: true }` 的 `contextmenu`）；**严禁**监听兼容 `mousedown` 覆写手势来源；
     - 判定为触控来源时在捕获阶段 `event.preventDefault()` + `event.stopPropagation()` 阻断 `xterm.js` 的 `rightClickHandler`；鼠标右键完全放行。
  2. **重连保留快照、防抢焦与 `inert` 范围拆离（`TerminalView.vue`）**：
     - **不在 `disposeConnection()` 中关闭选择层**；仅在会话切换/组件卸载、`toggleLockWidth()`、`submitScrollback()` 引发重连重建或 `failTerminal()` 时显式关闭选择层；
     - 为连接实例增加重连防抢焦标记（或在组件级追踪该连接生成周期内是否与打开的选择层重叠过）：只要重连开始至 `ready` 之间选择层曾处于打开状态（无论 `ready` 到达时选择层是否仍在开启或刚刚关闭），该轮 `ready` 均跳过 `terminal.focus()`；
     - 在 `.terminal-viewport` 中将 `:inert="status === 'connecting' || status === 'reconnecting' || selectionOpen"` 与 `:aria-hidden="selectionOpen || undefined"` 收窄到仅包裹 `terminalFrame` 与 `rail` 的内层终端容器，选择层作为同级兄弟覆盖在其上方，确保重连期间选择层始终可交互。
  3. **底部快捷栏入口、禁用分离、互斥与弹窗 `Escape` 优先（`TerminalView.vue`、`AppIcon.vue`）**：
     - 在 `AppIcon.vue` 添加简洁的选择文本图标；在 `.terminal-keys` 右侧固定区（紧邻「输入条」）新增 `<button type="button" aria-label="选择文本" title="选择文本" :aria-pressed="selectionOpen" :disabled="!selectionOpen && (!term || Boolean(fatalError))">`；
     - 顶栏「滚到底部」按钮禁用条件改为 `:disabled="!term && !selectionOpen"`，选择层打开时点击将选择层滚至当前已展示内容底部；
     - 打开选择层时调用 `term.value?.blur()`（不再重复查询并 blur 同一 textarea）；若输入条开启直接置 `composerOpen = false` 保留 `draft`（不复用 `toggleComposer()` 防止回焦分支）；退出选择层时绝不调用 `terminal.focus()`；
     - 点击「输入条」时若选择层开启则先关闭选择层，再打开并聚焦 `composerInput`；选择层打开期间左侧 `KEY_DEFS` 与粘性 `Ctrl` 按钮均禁用；
     - 监听 `Escape` 关闭选择层前先检查 `!document.querySelector('.terminal-popover:popover-open')`，确保原生弹窗打开时由弹窗优先消费 `Escape`。
  4. **锚点元素定位、单一滚动补偿与双主题样式（`TerminalView.vue`、`style.css`）**：
     - 文本区使用 `<pre class="terminal-selection-content">`，在锚点前文本节点与自锚点起文本节点之间放置空锚点元素 `<span ref="viewportAnchor">`；打开时按 `viewportAnchor` 与滚动容器的 `getBoundingClientRect().top` 差值对齐顶部（在最大可滚动范围内尽量靠顶），贴底/尾空行锚点直接置 `scrollTop = scrollHeight`；
     - 滚动容器设置 `overflow-anchor: none`，向上展开「加载更早」前记录 `scrollHeight` 与 `scrollTop`，在 `nextTick` 后以 `scrollHeight` 增量补偿 `scrollTop`（覆盖最后一次加载将顶部按钮替换为提示条的高度变化），由单一补偿控制避免叠加错位；
     - 为 `.terminal-selection-bar` 设置 `user-select: none`；为正文容器设置 `user-select: text; -webkit-user-select: text`、`white-space: pre-wrap; overflow-wrap: anywhere`、`font-family: var(--limpet-mono)` 与同步 `fontSize`，配置暗/浅双主题 `::selection` 高亮（`#60a5fa66` / `#bfd8f2`），在 `@media (pointer: coarse)` 下仅为 `.terminal-host` 设置 `-webkit-touch-callout: none`。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过。

### U3：内嵌编译、`LIMPET_HOME=~/.limpet-dev` 串行端到端验收与清理

- **目标**：复用 U2 已验证的 `web/dist` 构建内嵌二进制，在真实服务与浏览器下验证 Spec §5.3 全部触控/桌面/选择层场景并串行跑通既有重连回归，最后仅清理本轮临时产物。
- **关键步骤与范围**：
  1. 确认 `server/`、`go.mod`、`go.sum` 零改动且前端自 U2 后未再变更，直接复用 U2 `web/dist` 执行 `go build -tags limpet_embed -o .runtime/limpet-server-013 ./server`（若修改了前端须先重跑 `pnpm build` 与 `pnpm test`）；
  2. 确认 `~/.limpet-dev` 当前无占锁进程后，以 `LIMPET_HOME="$HOME/.limpet-dev"` 与独立空闲端口启动第一段临时测试服务，运行带唯一 `runToken` 隔离与 `try/finally` 收尾的临时 Playwright 脚本，覆盖 Spec §5.3 第 4 条全部场景：
     - **失焦基线 + 触控拦截 + 轻点输入 + 混合指针 + 桌面右键**：先使终端失焦并记录 textarea 初始坐标，验证显式 `pointerType: 'touch'` 及「`touchstart`/`pointerdown(touch)` + 兼容 `mousedown` + 无 `pointerType` `contextmenu`」均被取消、未重定位且未获焦；覆盖主指针 `fine` + `hasTouch: true` 设备触控拦截；验证 Playwright 触控 tap 仍可聚焦输入与鼠标右键正常放行；
     - **窄屏选择层、跨屏文本与默认 scrollback 下真实加载补偿**：在 `375×812`（零页面横向溢出）及默认 `10,000` scrollback 下刷入约 `2,500` 行输出（包含跨多屏内容、窄屏软换行长行及中文；不修改全局 `settings.json`），验证只读 `<pre>` DOM `Selection` 跨屏选中连续完整文本、历史回看位置对齐、点击「加载更早」（含最后一次展开替换顶部按钮）后阅读位置坐标稳定、以及贴底滚底行为；
     - **互斥、两条重连时序、按钮可用、`popover` 与终态**：验证输入条互斥保草稿、左侧快捷键禁用、弹窗打开按 `Escape` 优先关弹窗；分别覆盖「重连期间保持打开直到 `ready`」和「重连中先关闭、随后 `ready` 到达」均不抢焦、重连途中按钮可用且无 `inert`；验证后台刷屏不破坏已冻结文本、退出后不聚焦 textarea、确认 `ended` 末行落屏后与 `authExpired` 保留本地 `term` 时仍可选中复制，以及暗/浅双主题与自适应/锁定原宽双模式。
  3. **串行收尾与既有重连回归**：第一段脚本在 `finally` 中关闭本轮创建的测试会话、等待对应 worker socket 消失、普通 `kill` 停服并确认释放 `server.lock`，再以 `LIMPET_HOME="$HOME/.limpet-dev"`、`SERVER_BIN="$PWD/.runtime/limpet-server-013"` 与独立空闲 `PORT` / `PORT+2` 运行 `tests/limet-reconnect-browser-test.mjs` 确认 S1–S10 全量通过；
  4. **本轮产物清理**：确认无残留测试 server，删除 `.runtime/limpet-server-013`、临时 Playwright 脚本/截图/profile 以及本轮 `runToken` 在开发目录下产生的归档（保留 `~/.limpet-dev` 目录本身、其他既有会话与 `.runtime` 中非本轮文件），确认未触碰 `~/.limpet` 与 `deploy/install.sh`。
- **完成证据**：U2 `cd web && pnpm test` / `pnpm build`、Spec §5.3 专项 Playwright 实测及 `tests/limet-reconnect-browser-test.mjs` S1–S10 全部通过，且本轮临时产物清理完毕。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（英文 Conventional Commits + 实际执行 agent / 模型 `Co-authored-by` 尾注，**不主动 push**）；一律使用 `LIMPET_HOME=~/.limpet-dev`（严禁改全局 `settings.json`），严禁执行 `deploy/install.sh` 或触碰 `~/.limpet`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警、跳过或异常计数时必须附带总量分母，并区分既有边界与新增问题；先给明确通过/阻塞结论与变更清单，再列验证明细；真机手工验收项明确保留给用户拍板，不得用 Playwright 模拟冒充真机手感实测。
3. **测试隔离、清理与会话交接**：浏览器端到端验证期间禁止后台并行 `go test` / `pnpm build` 争抢资源；测完清理本轮 `.runtime/`、归档与 `/tmp` 临时文件；在完成本独立 Spec 的全部实施、回归与提交闭环后，主动提醒用户开启新的 Codex 会话，避免超长会话多次压缩导致上下文腐化。

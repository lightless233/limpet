# Plan 013：移动端长按误弹键盘隔离与只读文本选择层

- 日期：2026-11-30
- 对应 Spec：[Spec 013](../specs/013-2026-11-30-mobile-text-selection-and-contextmenu.md)（待审计）
- 执行方式：DELEGATED（按 `U1 → U2 → U3` 顺序推进，供后续交付执行方实施与验收）
- 约束基线：
  - **环境隔离与上线红线**：U3 端到端测试严格遵循根 `AGENTS.md`，一律显式使用 `LIMPET_HOME=~/.limpet-dev` 与绝对路径 `SERVER_BIN`、独立空闲端口；两段浏览器测试服务（本轮移动/桌面专项与 `tests/limet-reconnect-browser-test.mjs`）**必须严格串行启停**（前一段关闭全部测试会话并普通 `kill` 停服释放 `server.lock` 后再启动下一段）；**严禁**触碰 `~/.limpet`、`/opt/limpet` 与 `deploy/install.sh`；不引入仅服务于测试的生产后门。
  - **工具链环境变量**：编译内嵌二进制需确保 `pkg-config` 可定位 `libghostty-vt`（例如导出 `PKG_CONFIG_PATH="${LIMPET_PKG_CONFIG:-$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig}${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`）。
  - **进程与临时产物清理**：停自启临时 server 只用普通 `kill`（禁止按进程树整棵清理）；`pgrep -f` / `pkill -f` 模式采用 `[x]yz` 形式；测完关闭本轮创建的测试会话，删除 `.runtime/limpet-server-013` 以及在 `/tmp` 或仓库内生成的临时脚本、截图或浏览器 profile（**保留 `~/.limpet-dev` 目录本身**）。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（纯逻辑模块：缓冲区冻结快照提取、软换行合并、分窗与触控 contextmenu 判定 + 单元测试）
  └──▶ U2（TerminalView 捕获阶段拦截、选择层 UI/互斥/滚动补偿、inert 隔离、CSS 样式与构建）
         └──▶ U3（limpet_embed 内嵌编译 + LIMPET_HOME=~/.limpet-dev 串行浏览器专项与 S1–S10 回归 + 清理）
```

## 实施单元

### U1：缓冲区快照提取、分窗展开与触控来源判定纯逻辑模块

- **目标**：将与 DOM 无关的缓冲区文本提取、有界一次性冻结快照、视口前后分窗定位与触控 `contextmenu` 判定沉淀为纯 TypeScript 模块，并在 `node --test` 下以完整边界用例验证通过。
- **涉及文件**：新增 `web/src/terminal-selection.ts`、新增 `web/tests/terminal-selection.test.mjs`。
- **关键改动与防坑点**：
  1. **最小读取接口解耦**：面向 `IBuffer` / `IBufferLine` 的结构化只读子集接口（不直接绑定 `@xterm/xterm` 运行时实例），以便在 Node 单测中零浏览器依赖地覆盖各类真实缓冲区边界；同时确认可从 `Terminal.buffer.active` 直接传入，无需额外适配包装。
  2. **有界一次性冻结快照**：
     - 以打开瞬间的 `viewportY` 与 `rows` 为基准，计算原始冻结区间：向回最多 `10,000` 物理行、向后最多 `2,000` 物理行；
     - 起点与终点按 `isWrapped` 向外对齐至完整逻辑行，但单侧边界对齐最多额外延伸 `200` 物理行，避免极端无换行长输出拖垮预算；
     - 对物理行调用 `translateToString(true)` 后按 `isWrapped` 无分隔拼接为逻辑行，统一把 `\u00a0` 规范化为 `' '`，并裁剪快照末尾连续空白行；记录每条逻辑行对应的 `[startRow, endRow]` 物理行范围，并记录是否在快照起点之前仍有未冻结的历史行（`truncatedBefore`）与原始锚点所在逻辑行索引。
  3. **首屏分窗与前后展开**：
     - 首屏窗口从锚点物理行起，向回取最多 `1,500` 物理行、向后取最多 `500` 物理行（按逻辑行边界对齐），同时返回「锚点行之前文本」与「自锚点行起文本」或等效定位分界，支持上层将视口精准滚动到原 `viewportY` 对应行（贴底打开则滚到底部）；
     - 前后展开仅在已冻结逻辑行数组内推进索引（每次最多 `2,000` 物理行对应的逻辑行），杜绝后台持续输出或 `trim` 引起的行号偏移与内容重复/缺失。
  4. **触控 `contextmenu` 判定纯函数**：
     - 统一处理三层来源优先级：事件自身非空 `pointerType`（`'touch'` / `'pen'` 拦截，`'mouse'` 放行）→ 终端宿主内记录的最近指针来源（`'touch'` vs `'mouse'`）→ 无先验记录时结合 `(pointer: coarse)` 与 `(any-pointer: fine)` 能力标记决定是否拦截。
- **完成证据**：`cd web && pnpm test` 与 `cd web && pnpm build` 全部通过。

### U2：终端宿主拦截、选择层 UI/互斥/滚动补偿与样式集成

- **目标**：在 `TerminalView.vue` 中接入捕获阶段触控 `contextmenu` 拦截、底部快捷键栏「选择文本」入口及只读纯文本选择层，保证焦距、互斥、`inert` 隔离与跨屏拖拽选区表现完全符合 Spec 013。
- **涉及文件**：`web/src/components/TerminalView.vue`、`web/src/components/AppIcon.vue`、`web/src/style.css`。
- **关键改动与防坑点**：
  1. **捕获阶段事件与指针来源追踪（`TerminalView.vue`）**：
     - 在 `observeLayout`（或终端挂载生命周期内且随 `AbortController` 自动摘除）中，对 `host`（`.terminal-host`）同时注册 `pointerdown` / `touchstart` / `mousedown`（被动监听记录最近一次输入指针是触控还是鼠标）以及 `{ capture: true }` 的 `contextmenu` 监听器；
     - 经 U1 判定为触控来源时调用 `event.preventDefault()` 与 `event.stopPropagation()` 阻断 `xterm.js` 的 `rightClickHandler`；鼠标右键完全放行；确保组件卸载或重建连接时监听器无残留。
  2. **`.terminal-viewport` 中 `inert` 范围拆离（防断线误锁选择层）**：
     - 当前 `.terminal-viewport` 整体绑定了 `:inert="status === 'connecting' || status === 'reconnecting'"`；必须将 `inert` 下沉到仅包裹底层 `terminalFrame` 与 `rail` 的内层容器，而将只读选择层覆盖层放在 `.terminal-viewport` 内同级兄弟位；
     - 选择层开启时：对底层终端内层容器附加 `inert` 与 `aria-hidden="true"`，而选择层自身**绝不受 `connecting`/`reconnecting` 的 `inert` 影响**。
  3. **底部快捷栏入口、互斥与防误弹键盘**：
     - 在 `AppIcon.vue` 添加简洁的文本框选择图标（如 `selectText`），在 `TerminalView.vue` `.terminal-keys` 右侧固定区（紧邻「输入条」按钮）新增「选择文本」按钮（`type="button"`、`aria-label="选择文本"`、`title="选择文本"`、`:aria-pressed="selectionOpen"`、`:disabled="!term || Boolean(fatalError)"`）；
     - 打开选择层时调用 `term.value?.blur()` 并 blur 当前激活的 `.xterm-helper-textarea`，若 `composerOpen` 为真则收起输入条（**保留 `draft`**）；
     - 退出选择层时**严禁**调用 `terminal.focus()`；点击「输入条」时自动关闭选择层并打开聚焦 `composerInput`；选择层打开期间左侧 `KEY_DEFS` 与粘性 `Ctrl` 按钮统一禁用；顶栏「滚到底部」在选择层打开时改为将选择层容器滚至底部；`disposeConnection` / 切换「锁定原宽」 / `fatalError` 时复位关闭选择层；
     - 在 `openTerminal` `ready` 后的 `nextTick` 自动聚焦条件中新增 `!selectionOpen` 守卫，重连期间绝不抢焦。
  4. **极简 DOM 渲染、精准定位与滚动补偿**：
     - 仅在文本正文区使用 `<pre class="terminal-selection-content">`，内部最多保留「锚点前文本」与「自锚点起文本」两个纯文本节点（或锚点元素），以便在打开于历史中段时通过锚点节点的 `offsetTop`（相对滚动容器）一次性把该逻辑行对齐到视口顶部，而在贴底打开时直接置 `scrollTop = scrollHeight`；
     - 向顶部「加载更早」追加文本前记录 `prevScrollHeight = el.scrollHeight` 与 `prevScrollTop = el.scrollTop`，在 `nextTick` DOM 更新后立即补偿 `el.scrollTop = prevScrollTop + (el.scrollHeight - prevScrollHeight)`，保持当前视觉行静止不动；
     - 支持 `Escape` 快捷键退出选择层（当选择层打开且按键未在输入框内发生时）。
  5. **双主题样式与防误选 chrome（`style.css`）**：
     - 为 `.terminal-selection-bar`（顶部模式条）设置 `user-select: none`；为 `.terminal-selection-scroll` 与 `.terminal-selection-content` 设置 `user-select: text; -webkit-user-select: text`、`white-space: pre-wrap; overflow-wrap: anywhere`、`font-family: var(--limpet-mono)`、`overscroll-behavior: contain` 及与终端一致的 `fontSize`；
     - 定义 `.terminal-selection-content::selection` 在深/浅双主题下的高亮色（`#60a5fa66` / `#bfd8f2`）；在 `@media (pointer: coarse)` 下仅为 `.terminal-host` 添加 `-webkit-touch-callout: none`。
- **完成证据**：`cd web && pnpm build`（`vue-tsc -b` + `vite build`）与 `cd web && pnpm test` 全部通过。

### U3：内嵌编译、`LIMPET_HOME=~/.limpet-dev` 串行端到端验收与清理

- **目标**：验证内嵌编译产物在真实服务、移动触控模拟与桌面场景下的全链路行为，并串行跑通既有重连回归，最后彻底清理临时构建与测试产物。
- **关键步骤与范围**：
  1. 确认 `server/`、`go.mod`、`go.sum` 零改动；先编译前端 `cd web && pnpm build`，再编译测试用内嵌二进制 `.runtime/limpet-server-013`（`go build -tags limpet_embed -o .runtime/limpet-server-013 ./server`）；
  2. 确认 `~/.limpet-dev` 当前无占锁进程后，以 `LIMPET_HOME="$HOME/.limpet-dev"` 与独立空闲端口启动第一段临时测试服务，运行临时 Playwright 脚本（验证完即删）覆盖 Spec §5.3 第 4 条全部场景：
     - 移动视口（`375×812`、`hasTouch: true`）触控 `contextmenu`（显式 `pointerType: 'touch'` 与先 `touchstart` 后缺省 `pointerType`）被拦截且 `.xterm-helper-textarea` 未聚焦、位置未移至点击处；轻点终端仍可正常聚焦打字；
     - 桌面视口鼠标右键 `contextmenu` 不被拦截，仍按原生逻辑把 `.xterm-helper-textarea` 移至右键点；
     - 底部「选择文本」入口在 375px 窄屏无横向溢出，打开后可对跨越多个屏幕高度与包含窄屏折行长段落的内容执行原生 DOM `Selection` 跨屏选取并读出完整连续文本；验证贴底定位、历史中段定位、「加载更早」后阅读位置补偿不变、超过 10,000 行时展示冻结边界提示；
     - 验证与「输入条」互斥（保留草稿）、左滑快捷键禁用、网络断线重连期间选择层无 `inert` 且重连完成不抢焦不重置快照、后台持续输出不破坏当前选择层文本、退出后不聚焦 `.xterm-helper-textarea`、会话 `ended` 后仍可选中复制；覆盖暗/浅双主题及自适应/锁定原宽双模式。
  3. **串行运行既有重连回归**：关闭本轮全部测试会话并以普通 `kill` 停服、确认释放 `server.lock` 后，显式传递 `LIMPET_HOME="$HOME/.limpet-dev"`、`SERVER_BIN="$PWD/.runtime/limpet-server-013"` 与独立空闲 `PORT` / `PORT+2` 运行 `tests/limet-reconnect-browser-test.mjs` 确认 S1–S10 全量通过；
  4. **收尾清理**：确保本轮创建的全部测试会话已关闭、无残留测试 server，删除 `.runtime/limpet-server-013` 及全部临时脚本/截图/profile（保留 `~/.limpet-dev` 目录本身），确认未触碰 `~/.limpet` 与 `deploy/install.sh`。
- **完成证据**：`cd web && pnpm test`、`cd web && pnpm build`、Spec §5.3 专项 Playwright 实测及 `tests/limet-reconnect-browser-test.mjs` S1–S10 全部通过，且临时产物清理归零。

---

## 面向执行方的质量与汇报要求

1. **Git 提交与安全红线**：遵循 `AGENTS.md`，每完成一个可提交单元自动 `commit`（英文 Conventional Commits + 实际执行 agent / 模型 `Co-authored-by` 尾注，**不主动 push**）；一律使用 `LIMPET_HOME=~/.limpet-dev`，严禁执行 `deploy/install.sh` 或触碰 `~/.limpet`；停自启 server 仅用普通 `kill`。
2. **数据与结论纪律**：汇报任何告警、跳过或异常计数时必须附带总量分母，并区分既有边界与新增问题；先给明确通过/阻塞结论与变更清单，再列验证明细；真机手工验收项明确保留给用户拍板，不得用 Playwright 模拟冒充真机手感实测。
3. **测试隔离、清理与会话交接**：浏览器端到端验证期间禁止后台并行 `go test` / `pnpm build` 争抢资源；测完清理 `.runtime/` 与 `/tmp` 下临时文件；在完成本独立 Spec 的全部实施、回归与提交闭环后，主动提醒用户开启新的 Codex 会话，避免超长会话多次压缩导致上下文腐化。

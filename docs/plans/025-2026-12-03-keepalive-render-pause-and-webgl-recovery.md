# Plan 025：后台保活槽零行重建空转与 WebGL 上下文丢失自动恢复

- 对应 Spec：[Spec 025](../specs/025-2026-12-03-keepalive-render-pause-and-webgl-recovery.md)
- 日期：2026-12-03
- 范围：纯前端改动（`web/src/style.css`、`web/src/terminal-pool.ts`、`web/src/components/TerminalView.vue`、`web/tests/terminal-pool.test.mjs`）；零后端/SQLite 变更，不改动 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2` 顺序推进：先在前端样式、`web/src/terminal-pool.ts` 与 `web/src/components/TerminalView.vue` 落地后台离屏暂停行渲染与 WebGL `onContextLoss` 有界自动恢复，并跑通单元测试与生产前端构建（单元 1）；再构建内嵌二进制，在独立临时 `LIMPET_HOME` 完成 Playwright 专项（后台稳态零行重建与 CDP 增量量测、每会话单调标记推进、后台 `\x1b[6n` 自动查询、后台晚到 `ready`、滚动保持与移动 `visualViewport` 偏移/零溢出/popover、OSC 52 隔离、WebGL 可见/隐藏恢复、第 10 秒前丢失竞态、切走切回守预算、终态取消恢复）与既有 `S1–S10` 全量回归并严格清理（单元 2）。

---

### 单元 1：后台离屏暂停行渲染与 WebGL 有界自动恢复实现

- **目标**：
  1. 在 `web/src/style.css` 通过 `.terminal-stage { overflow: clip; }` 与 `.terminal-page[data-terminal-active="false"] { transform: translateX(calc(-100vw - 100%)); }` 触发 `@xterm/xterm` 原生 `IntersectionObserver` 暂停行渲染（保持布局盒、滚动偏移与后台 ANSI 解析/自动查询回复）；
  2. 在 `web/src/terminal-pool.ts` 新增纯状态机 `WebglRecovery`（退避 `[500, 1500, 4000]ms`、稳定重置窗口 `10_000ms`、显式 `stopped` 与 `hasAttempts` 状态）并在 `web/tests/terminal-pool.test.mjs` 补齐确定性单测；
  3. 在 `web/src/components/TerminalView.vue` 拆分 `probeRenderer()` 与按需重探逻辑，接入 `contextLost` 宽限期丢失识别、原生 `webglcontextlost`/`webglcontextrestored` 稳定计时保护、`handleWebglContextLoss()`、组件级 `visibilitychange` 恢复监听、`reconcileActive()` 预算分流与含活跃终态在内的全路径定时器清理。
- **涉及模块**：`web/src/style.css`、`web/src/terminal-pool.ts`、`web/src/components/TerminalView.vue`、`web/tests/terminal-pool.test.mjs`。
- **关键边界与防错点**：
  - **不使用 `display: none` / `content-visibility: hidden`**，且活跃态 `.terminal-page[data-terminal-active="true"]` 不加 `transform`，确保 `terminal.open(host)` 测量、`.terminal-frame` 滚动保持与 Top Layer `[popover]` 均零回归；
  - **唯一重探清除规则与探测清理**：自然 `onContextLoss`（及宽限期内失活/销毁识别到的自然丢失）置 `webglReprobeNeeded = true`；此后每次获准 `attachWebgl()` 只调用一次 `probeRenderer()`（其临时 `OffscreenCanvas` GL 走 `finally` 释放），仅在实际捕获到可用渲染 GL（`!gl.isContextLost()`）并赋值 `current.webgl` 后才清 `webglReprobeNeeded = false`；探测返回 `'dom'` 或挂载失败均保留标记且不覆写 `rendererProbe = 'dom'`，挂载失败沿用 Spec 016 新增 canvas/GL 清理；
  - **严格区分主动释放与自然丢失（含 3 秒宽限期切走）**：`releaseWebgl()` 先清定时器、解绑该 addon 的 canvas 原生监听、清 `current.webgl` 并 `addon.dispose()`，再调 `loseContext()`；`handleWebglContextLoss()` 先验 `current.webgl?.addon === addon`；`deactivate()` 在 `releaseWebgl()` 前若检测到 `current.webgl.contextLost || current.webgl.gl.isContextLost()`，须记入 `current.webglRecovery.onLoss()` 并置 `webglReprobeNeeded = true`（不启后台定时器）；
  - **防 `reconcileActive()` 绕过预算且不误杀第 3 次成功后的健康切回**：`stopped` 仅在第 3 次尝试失败或第 3 次成功恢复的上下文未满 `10s` 再次自然丢失时置 `true`；`deactivate()` 仅清定时器（保留未恢复的 `pending`）；`reconcileActive()` 对 `stopped` 保持 DOM，对 `pending` 按当前退避档位从切回时重新计时，对健康主动释放（含第 3 次成功后的健康切回）直调 `attachWebgl()` 并在 `hasAttempts` 时重启 `10s` 稳定计时；
  - **防 10 秒稳定计时与上游 3 秒宽限竞态**：在捕获的渲染 canvas 上监听原生 `webglcontextlost` 置 `contextLost = true` 并立即取消稳定计时、原生 `webglcontextrestored` 清 `contextLost = false` 并重启稳定计时，到期复核同一 addon 且 `!contextLost && !gl.isContextLost()`；
  - **活跃终态同步清理与组件级监听**：`visibilitychange` 随 `onMounted`/`onBeforeUnmount` 注册解绑（切会话与重连不漏绑）；同步 watcher（`flush: 'sync'`）在本地 `status` 进入 `ended`/`authExpired`/`error`/`reconnecting` 或父级 `props.ended`/`props.authExpired` 为真时同步清除两只定时器（终态同时 `cancel()`，保留活跃终端尾输出）。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全部通过。

---

### 单元 2：内嵌构建、隔离环境 Playwright 专项与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端二进制，在独立临时 `LIMPET_HOME` 完成 Spec 025 §4.2 全部端到端验证、既有 `S1–S10` 回归及严格清理。
- **涉及模块**：无产品代码变更（验证后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离预检**：复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-025" ./server`；使用独立绝对路径临时 `LIMPET_HOME`、`127.0.0.1` loopback 与两个空闲端口 `PORT` / `PORT+2`。
  2. **Playwright 专项验证**：
     - **后台稳态零行重建**：3 个固定尺寸/固定缓冲区 20Hz 真彩色 TUI 后台会话（各自输出单调递增标记）+ 1 个前台空闲会话；离屏生效后的 3 秒稳态窗口内验证 WS 持续收帧（`>= 100` 帧）、3 个后台会话各自标记均推进、各后台槽 `.xterm-rows` `MutationObserver` 行重建次数 `=== 0`、CDP 计数**增量** `ΔRecalcStyleCount <= 2` 且 `ΔLayoutCount <= 2`；切回任一后台会话零新增 WS，用 `.terminal-frame` 布局盒与 `.xterm-screen` 非零尺寸及网格 `cols`/`rows`（不依赖 WebGL 下消失的 `.xterm-rows`）核对完整渲染与最新输出；
     - **后台契约与移动视口**：验证后台 `\x1b[6n` 自动查询回复、后台晚到 `ready` 切回正常显示、桌面 `viewportY` 与锁宽/移动 `.terminal-frame` 滚动保持、移动 `visualViewport.height` 缩小且 `offsetTop` 非零场景下滚动偏移与 Spec 024 快捷栏无裁切、桌面与移动（含列表态）零横向溢出、`[popover]` 不被 `overflow: clip` 裁切、后台 OSC 52 不在后台或切回时触发剪贴板；
     - **WebGL `onContextLoss` 自动恢复**：在启用 WebGL2 上下文中先断言活跃终端确实持有 WebGL2，分别覆盖可见态丢失（含上游 `3s` 宽限后从 `onContextLoss` 起算退避）自动恢复、第 `10s` 前原生丢失取消稳定计时且通知晚于 `10s` 不误清预算、隐藏态暂缓至恢复可见后重挂、原生丢失后 `3s` 宽限期内切走再切回记入自然丢失并重探、退避期切走再切回沿用当前退避档位从切回时重新计时、第 `3` 次恢复成功后未满 `10s` 健康切回仍可正常挂载并重启稳定计时、进入 `stopped` 后切走切回保持 DOM（且同页其他会话在探测返回软件渲染时不误挂软件 WebGL）、以及退避期内进入 `ended`/`authExpired` 或切走后台同步取消恢复（保留尾输出、后台/终态 0 新建 WebGL2、同页非 lost 上下文始终 `<= 1`）。
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（不修改脚本），传入独立临时 `LIMPET_HOME`、绝对 `SERVER_BIN` 与空闲 `PORT`（预留 `PORT+2`），验证 `S1–S10` 全绿。
  4. **严格清理顺序**：先按本轮会话 ID 经 `POST /api/term/:id/close` 关闭全部测试会话并确认 0 残留 worker → 普通 `kill`（SIGTERM）停测试 server → 清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-025`（保留原有交接文档），核对正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰，按 `AGENTS.md` 提交（不 push、不部署）。

---

## 跨单元关键不变量

1. **后台稳态零行重建且不阻塞 PTY 查询**：离屏判定生效后，固定尺寸、固定缓冲区下的后台输出不触发 DOM 行重建与线性 Layout 增长，同时保持 `terminal.write()` 实时解析与 `\x1b[6n`/`\x1b[c` 自动查询回复，切回零重连秒出最新画面。
2. **单 WebGL 上下文与不可绕过的有界恢复**：任何时刻同页非 lost 终端 WebGL2 上下文 `<= 1`；自然丢失仅在前台可见活跃连接上按 `[500, 1500, 4000]ms` 最多恢复 3 次，切走切回不绕过退避与预算，原生丢失事件同步取消稳定计时以防上游 3s 宽限竞态，每次重挂至多探测一次且仅捕获可用渲染 GL 后清重探标记，主动释放与活跃终态绝不触发恢复。
3. **既有契约零回归**：Spec 016 秒切与滚动保持、Spec 023 OSC 52 边界、Spec 024 移动快捷栏与 `S1–S10` 全部零回归。

# Plan 025：后台保活槽零渲染空转与 WebGL 上下文丢失自动恢复

- 对应 Spec：[Spec 025](../specs/025-2026-12-03-keepalive-render-pause-and-webgl-recovery.md)
- 日期：2026-12-03
- 范围：纯前端改动（`web/src/style.css`、`web/src/terminal-pool.ts`、`web/src/components/TerminalView.vue`、`web/tests/terminal-pool.test.mjs`）；零后端/SQLite 变更，不改动 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2` 顺序推进：先在前端样式、`web/src/terminal-pool.ts` 与 `web/src/components/TerminalView.vue` 落地后台离屏渲染暂停与 WebGL `onContextLoss` 有界自动恢复，并跑通单元测试与生产前端构建（单元 1）；再构建内嵌二进制，在独立临时 `LIMPET_HOME` 完成 Playwright 专项（后台零布局重算量化、后台 `\x1b[6n` 自动查询、后台晚到 `ready`、滚动保持/零溢出/popover 不裁切、OSC 52 隔离、WebGL 可见/隐藏恢复与 3 次上限/切走取消）与既有 `S1–S10` 全量回归并严格清理（单元 2）。

---

### 单元 1：后台离屏渲染暂停与 WebGL 有界自动恢复实现

- **目标**：
  1. 在 `web/src/style.css` 通过 `.terminal-stage { overflow: clip; }` 与 `.terminal-page[data-terminal-active="false"] { transform: translateX(calc(-100vw - 100%)); }` 触发 `@xterm/xterm` 原生 `IntersectionObserver` 渲染暂停（保持布局盒、滚动偏移与后台 ANSI 解析/自动查询回复）；
  2. 在 `web/src/terminal-pool.ts` 新增纯状态机 `WebglRecovery`（退避 `[500, 1500, 4000]ms`、稳定重置窗口 `10_000ms`）并在 `web/tests/terminal-pool.test.mjs` 补齐确定性单测；
  3. 在 `web/src/components/TerminalView.vue` 拆分 `probeRenderer()` 与缓存 `detectRenderer()`，接入 `handleWebglContextLoss()`、可见性恢复监听与全路径定时器清理。
- **涉及模块**：`web/src/style.css`、`web/src/terminal-pool.ts`、`web/src/components/TerminalView.vue`、`web/tests/terminal-pool.test.mjs`。
- **关键边界与防错点**：
  - **不使用 `display: none` / `content-visibility: hidden`**，且活跃态 `.terminal-page[data-terminal-active="true"]` 不加 `transform`，确保 `terminal.open(host)` 测量、`.terminal-frame` 滚动保持与 Top Layer `[popover]` 均零回归；
  - **严格区分主动释放与自然丢失**：`releaseWebgl()` 先清 `current.webgl`、清恢复/稳定定时器并 `addon.dispose()` 再调 `loseContext()`；`handleWebglContextLoss()` 先验 `current.webgl?.addon === addon`，杜绝主动切换触发恢复；
  - **按需重探且防误挂软件 WebGL**：自然 `onContextLoss` 置模块级 `webglReprobeNeeded = true`；恢复路径与后续切会话 `attachWebgl()` 在该标记为真时执行 `probeRenderer()`，返回 `'webgl'` 才清标记并挂载，返回 `'dom'` 时跳过挂载且不永久覆写 `rendererProbe = 'dom'`，正常无丢失时保持零额外探测；
  - **防死循环与隐态不耗次数**：`document.visibilityState !== 'visible'` 时只挂 `pending` 不启动定时器、不递增 `attempts`；恢复成功不立即清零 `attempts`，满 `10s` 稳定窗口由 `webglStableTimer` 清零；连续 3 次失败/丢失后停止重试停留在 DOM 渲染器；
  - **单 WebGL 上下文不变量**：`deactivate()`、`disposeConnection()` 与 `onBeforeUnmount()` 同步清理 `webglRecoveryTimer`、`webglStableTimer` 并 `cancel()` 恢复标记；每次恢复尝试前复核 `!unmounted && props.active && !props.ended && !props.authExpired && status === 'connected' && visibilityState === 'visible' && connection === current && current.generation === gen && term.value === terminal && !current.webgl`。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全部通过。

---

### 单元 2：内嵌构建、隔离环境 Playwright 专项与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端二进制，在独立临时 `LIMPET_HOME` 完成 Spec 025 §4.2 全部端到端验证、既有 `S1–S10` 回归及严格清理。
- **涉及模块**：无产品代码变更（验证后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离预检**：复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-025" ./server`；使用独立绝对路径临时 `LIMPET_HOME`、`127.0.0.1` loopback 与两个空闲端口 `PORT` / `PORT+2`。
  2. **Playwright 专项验证**：
     - **后台零渲染空转**：3 个 20Hz 真彩色 TUI 后台会话 + 1 个前台空闲会话，CDP `Performance.getMetrics` 验证 3 秒窗口内 WS 持续收帧（`>= 100` 帧）且 `RecalcStyleCount <= 2`、`LayoutCount <= 2`；切回任一后台会话零新增 WS 且最新帧立即可见、几何尺寸正常；
     - **后台契约不回归**：验证后台会话 `\x1b[6n` 自动查询回复、后台晚到 `ready` 切回正常显示、桌面 `viewportY` 与锁宽/移动 `.terminal-frame` 滚动保持、桌面与移动（含列表态）零横向溢出、`[popover]` 正常弹出不被 `overflow: clip` 裁切、后台 OSC 52 不在后台或切回时触发剪贴板；
     - **WebGL `onContextLoss` 自动恢复**：在启用 WebGL2 上下文中先断言活跃终端确实持有 WebGL2，分别覆盖可见态丢失自动恢复（`<= 1` 非 lost 上下文且可继续输入）、隐藏态暂缓至恢复可见后重挂、3 次连续丢失/软件探测降级后停止重试停留 DOM、以及丢失后退避期内切走或终态取消恢复（后台/终态 0 新建 WebGL2）。
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（不修改脚本），传入独立临时 `LIMPET_HOME`、绝对 `SERVER_BIN` 与空闲 `PORT`（预留 `PORT+2`），验证 `S1–S10` 全绿。
  4. **严格清理顺序**：先按本轮会话 ID 经 `POST /api/term/:id/close` 关闭全部测试会话并确认 0 残留 worker → 普通 `kill`（SIGTERM）停测试 server → 清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-025`（保留原有交接文档），核对正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰，按 `AGENTS.md` 提交（不 push、不部署）。

---

## 跨单元关键不变量

1. **后台零布局重算且不阻塞 PTY 查询**：后台会话通过离屏位移触发 xterm 原生 `IntersectionObserver` 渲染暂停，保持 `terminal.write()` 实时解析与 `\x1b[6n`/`\x1b[c` 自动查询回复，切回零重连秒出最新画面。
2. **单 WebGL 上下文与有界恢复**：任何时刻同页非 lost 终端 WebGL2 上下文 `<= 1`；自然丢失仅在前台可见活跃连接上按 `[500, 1500, 4000]ms` 最多恢复 3 次，每次重挂前重新探测硬件加速，稳定满 `10s` 复位计数，主动失活/销毁绝不触发恢复。
3. **既有契约零回归**：Spec 016 秒切与滚动保持、Spec 023 OSC 52 边界、Spec 024 移动快捷栏与 `S1–S10` 全部零回归。

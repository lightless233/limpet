# Spec 025：后台保活槽零行重建空转与 WebGL 上下文丢失自动恢复

- 日期：2026-12-03
- 状态：已实施并上线验收通过（`7f5abc5`）
- 关联与范围：
  - **纯前端改动**（`web/src/style.css`、`web/src/terminal-pool.ts`、`web/src/components/TerminalView.vue` 及对应单测 `web/tests/terminal-pool.test.mjs`），零后端与 SQLite 变更（`user_version` 保持 `2`）；
  - 完整延续 [Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) WebGL 硬件探测与 FIFO 保序、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与 `fitPaused()`、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 6 会话 LRU 保活池（秒切、单 WebGL 上下文不变量、滚动位置保持、后台自动查询回复与后台断线淘汰）、[Spec 023](023-2026-12-03-osc52-remote-clipboard.md) OSC 52 剪贴板边界与 [Spec 024](024-2026-12-03-mobile-paste-and-keybar-layout.md) 移动端快捷粘贴契约；
  - **保留 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部回归断言**，不修改 `tests/limet-reconnect-browser-test.mjs`、`server/`、`go.mod`、`go.sum` 与 `deploy/install.sh`；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 背景与目标

基于生产版本 `29b7a9f` 的实测诊断，当前前端存在两处已实锤的性能与稳定性隐患：

1. **后台保活槽持续 DOM 行重建空转（PC 与移动端均受影响）**：
   - [Spec 016](016-2026-12-01-session-keepalive-pool.md#L122) 切走会话时会卸载 WebGL（恢复 xterm 内置 DOM 渲染器），但非活跃 `.terminal-page` 仅设置了 `visibility: hidden` 且仍位于视口几何范围内。
   - `@xterm/xterm@6.0.0` 的 `RenderService` 通过 `IntersectionObserver` 的 `isIntersecting` 判断是否暂停 `refreshRows()`（`_isPaused`）；在 `visibility: hidden` 下 `isIntersecting` 始终为 `true`，导致后台每个持续输出的会话都在主线程上反复执行 DOM 行构筑（`createRow` / `replaceChildren`）与 Blink `RecalcStyle + Layout`（无头实测 3 个 20Hz 后台会话即可在 1× CPU 吃掉 `37%–53%` 主线程、4× CPU 直接顶死 `100%`）。
   - 同时需要注意：`server/session.go` 在 `hasLiveViewer() === true` 时将 `\x1b[6n` / `\x1b[c` 等终端自动查询交由浏览器应答，因此**不能**通过暂停 `terminal.write()` 来回避渲染，否则后台启动或运行中的 CLI 程序会因收不到查询回包而阻塞。
2. **WebGL `onContextLoss` 后永久退回 DOM 渲染器**：
   - `@xterm/addon-webgl@0.19.0` 收到原生 `webglcontextlost` 后会先等待 `3s` 观察浏览器是否自动触发 `webglcontextrestored`；若 `3s` 内未恢复才派发 `addon.onContextLoss`。
   - `TerminalView.vue` 当前在 `addon.onContextLoss` 中仅调用 `releaseWebgl()`，未在恢复窗口尝试重挂 WebGL。在 Windows 远程桌面（RDP）断开重连、锁屏解锁或 GPU 进程重置超过 `3s` 时，当前活跃会话会悄悄永久停留在 DOM 渲染器（直到手动切换会话或刷新页面），在高频 TUI 输出下显著拉高主线程负载。

本 Spec 目标：
1. 在**不暂停 `terminal.write()`、保留后台自动查询回复、保持秒切与滚动位置**的前提下，利用 xterm 原生 `IntersectionObserver` 渲染暂停机制消除离屏生效后稳态输出触发的后台 DOM 行重建与布局空转；
2. 为活跃终端补齐**有界、可见性感知、按需重探硬件加速、防切回绕过预算与防 3 秒宽限竞态**的 WebGL `onContextLoss` 自动恢复机制，杜绝 RDP 重连或锁屏后永久滞留 DOM 渲染器，同时严格守住同页单 WebGL 上下文与故障 GPU 防死循环不变量。

---

## 一、后台保活槽离屏暂停行渲染

### 1.1 布局与离屏隐藏契约（`web/src/style.css`）
- **舞台裁切**：为 `.terminal-stage` 添加 `overflow: clip;`（全断点生效）：
  - 阻止离屏隐藏的后台 `.terminal-page` 撑大页面横向/纵向滚动区域（桌面与移动端均满足 `document.documentElement.scrollWidth <= document.documentElement.clientWidth`）；
  - 不影响 HTML Top Layer 弹层（`[popover]` 与 `<dialog>`）显示，也不改变 `.terminal-stage` 的定位包含块与尺寸。
- **非活跃终端离屏位移**：在 `.terminal-page[data-terminal-active="false"]` 中，保留既有 `visibility: hidden`、`pointer-events: none`、`z-index: 0`（及模板上的 `inert`、`aria-hidden="true"`），新增：
  ```css
  transform: translateX(calc(-100vw - 100%));
  ```
  - **数学边界保证**：对任意未变换左边缘 `left < 100vw`、宽度为 `w` 的 `.terminal-page`，变换后右边缘 `right' = left + w - (100vw + w) = left - 100vw < 0`，严格落在视口与 `.terminal-stage` 裁切框之外；
  - 移动端列表态（`< 64rem` 且 `!activeId`）下，保活池内全部 `<TerminalView>` 的 `active` 均为 `false`，自动命中 `.terminal-page[data-terminal-active="false"]`，无需额外媒体查询分支；
  - **不使用 `display: none` 或 `content-visibility: hidden`**：保持布局盒与滚动容器不塌缩，兼容旧版 Safari/iOS，完整保留：
    1. 后台 `ready` 到达时 `terminal.open(host)` 正常完成字符尺寸测量；
    2. 切走再切回后，桌面 `terminal.buffer.active.viewportY`、移动端与锁宽模式 `.terminal-frame.scrollTop` / `scrollLeft` 均保持原位；
    3. `getBoundingClientRect().width` / `.height` 与既有 `fitLayout` / `syncLockedLayout` 读数不变。
- **活跃终端无变换**：`.terminal-page[data-terminal-active="true"]` **不得**附加 `transform`，避免引入多余层叠上下文或影响活跃态渲染与弹层定位。

### 1.2 后台行为与切回秒刷契约
- **离屏生效后停止稳态 DOM 行重建、解析不断**：
  - 切走会话后，`IntersectionObserver` 异步交付 `isIntersecting === false`，触发 `@xterm/xterm` 原生 `RenderService._isPaused = true`；
  - **稳态收敛承诺**：离屏判定生效后，固定尺寸、固定缓冲区下的持续输出不再触发 DOM 行重建（`RenderService.refreshRows()` 直接短路返回），显著消除随输出帧线性增长的 `RecalcStyle` 与 `Layout` 开销；
  - **保留实时解析与查询**：后台期间 `drain()` 与 `terminal.write()` 保持原样运行——ANSI 字节流实时解析入 buffer、WebSocket 心跳 `pong` 与 `\x1b[6n` / `\x1b[c` 等自动查询回复立即可用、Spec 023 的 OSC 52 `clipboardEpoch` 隔离语义不变；
  - **明确上游已知边界**：`@xterm/xterm` 中不经 `refreshRows()` 的少数路径（例如主/备用缓冲区切换触发 `renderer.clear()`，以及滚屏输出经 `Viewport._sync()` 更新滚动条位置）仍按上游原生逻辑执行，本 Spec 不对其进行魔改。
- **切回秒切**：
  - 切回池内会话（`active: false -> true`）时，移除 `transform` 使终端回到视口内，`IntersectionObserver` 交付 `isIntersecting === true` 并自动执行一次 `_fullRefresh()`，结合 `reconcileActive()` 挂载 WebGL，后台期间新增输出立即可见，零新增 WebSocket 建连。

---

## 二、WebGL 上下文丢失自动恢复

### 2.1 纯状态机抽离（`web/src/terminal-pool.ts`）
将有界重试与稳定窗口逻辑抽为无 DOM 依赖的纯模块（便于单元测试覆盖全部边界）：
- 常量：
  - `WEBGL_RECOVERY_DELAYS_MS = [500, 1500, 4000] as const`（同一连接单次突发最多 `3` 次有界恢复尝试）；
  - `WEBGL_STABLE_WINDOW_MS = 10_000`（恢复后的 WebGL 上下文连续稳定存活且未丢失满 `10s` 后重置尝试计数）。
- 状态与转换规则（`WebglRecovery`）：
  - 内部状态：`attempts`（初始 `0`）、`pending`（初始 `false`）、`stopped`（初始 `false`，仅表示同一连接已彻底停止恢复）。
  - 只读状态：`hasAttempts`（`attempts > 0`）。
  - `onLoss()`：若 `attempts >= WEBGL_RECOVERY_DELAYS_MS.length`（例如第 3 次成功恢复的上下文在稳定满 `10s` 前再次自然丢失），置 `pending = false`、`stopped = true` 并返回 `null`（进入停止恢复态，停留在 DOM 渲染器不再重试）；否则置 `pending = true` 并返回 `WEBGL_RECOVERY_DELAYS_MS[attempts]`。
  - `nextDelay()`：若 `!stopped && pending && attempts < WEBGL_RECOVERY_DELAYS_MS.length` 返回 `WEBGL_RECOVERY_DELAYS_MS[attempts]`，否则返回 `null`（供切回或恢复可见时读取当前退避档位，不消耗次数）。
  - `consumeAttempt()`：递增 `attempts`（仅在实际执行恢复尝试时调用；页面隐藏或后台期间不消耗次数）。
  - `onAttached()`：置 `pending = false`（保持 `stopped = false` 且**不**立即清零 `attempts`，须等待稳定窗口到期且未发生丢失后由 `onStable()` 清零；因此第 3 次恢复成功后在未满 `10s` 前的健康切走再切回不会误判为停止恢复）。
  - `onFailedAttempt()`：若 `attempts < WEBGL_RECOVERY_DELAYS_MS.length`，保持 `pending = true` 并返回 `WEBGL_RECOVERY_DELAYS_MS[attempts]`；否则置 `pending = false`、`stopped = true` 并返回 `null`。
  - `onStable()`：置 `attempts = 0`。
  - `cancel()`：置 `pending = false`（用于终态或连接销毁时终止后续恢复；失活切走 `deactivate()` **不得**调用 `cancel()`，仅清除定时器，以保留未完成的自然丢失状态）。

### 2.2 硬件按需重探、3 秒宽限防竞态与宿主接入（`web/src/components/TerminalView.vue`）
- **探测函数拆分与唯一重探清除规则**：
  - 将 `detectRenderer()` 中的单次 `OffscreenCanvas(1, 1)` WebGL2 硬件探测拆为独立 `probeRenderer(): 'dom' | 'webgl'`（沿用 `failIfMajorPerformanceCaveat: true`、`SOFTWARE_RENDERER_PATTERNS` 过滤，且探测建立的 `OffscreenCanvas` GL 必须在 `finally` 中调用 `loseContext()` 释放）；
  - 模块级维护 `rendererProbe: 'dom' | 'webgl' | null` 与 `webglReprobeNeeded = false`：
    - 常规路径（`webglReprobeNeeded === false`）：`attachWebgl()` 使用会话级缓存 `rendererProbe ??= probeRenderer()`，普通会话切换零额外探测开销；
    - 发生自然 `onContextLoss` 时置 `webglReprobeNeeded = true`：此后每次获准执行 `attachWebgl()`（无论来自恢复定时器还是同页其他会话切入）**有且仅有一次**调用 `probeRenderer()`——
      - 若 `probeRenderer()` 返回 `'dom'`，直接返回不挂载，保持 `webglReprobeNeeded = true`（不覆写 `rendererProbe = 'dom'`）；
      - 若 `probeRenderer()` 返回 `'webgl'`，继续创建 `WebglAddon` 并捕获新增 `<canvas>` 及其 `WebGL2RenderingContext`；**仅在成功捕获可用渲染 GL（`!gl.isContextLost()`）并赋值 `current.webgl` 后**，才置 `rendererProbe = 'webgl'` 并清除 `webglReprobeNeeded = false`；
      - 若 `WebglAddon` 创建抛错、未捕获到可用 GL 或 GL 已丢失，保留 `webglReprobeNeeded = true`，并沿用 Spec 016 既有的新增 canvas/GL 失败清理逻辑。
- **区分主动释放与自然上下文丢失**：
  - `releaseWebgl(current, addon)` 统一清理该 addon 对应的定时器（`webglRecoveryTimer`、`webglStableTimer`）和原生 canvas 监听（`AbortController.abort()`），先清 `current.webgl = undefined` 并 `addon.dispose()`，再在 `finally` 中 `loseWebglContext(renderer.gl)`；因此 `deactivate()` 与 `disposeConnection()` 的主动释放**严禁**触发恢复流程；
  - `addon.onContextLoss` 回调统一路由至 `handleWebglContextLoss(current, addon)`：
    1. 身份校验：`if (current.webgl?.addon !== addon) return`；
    2. 立即调用 `releaseWebgl(current, addon)` 释放失效上下文并回退 DOM 渲染器，同时置模块级 `webglReprobeNeeded = true`；
    3. 资格校验 `canRecoverWebgl(current)`：`!unmounted && props.active && !props.ended && !props.authExpired && connection === current && current.generation === gen && status.value === 'connected' && Boolean(term.value)`；不满足则直接返回；
    4. 调用 `delay = current.webglRecovery.onLoss()`；若 `delay === null`（预算耗尽）直接返回；
    5. **可见性感知**：若 `document.visibilityState !== 'visible'`，**不**启动定时器、**不**消耗尝试次数，保留 `pending = true` 等待回到可见；若当前可见，按 `delay` 启动单一 `webglRecoveryTimer`。
- **防止 10 秒稳定计时与上游 3 秒宽限竞态（含宽限期内切走识别）**：
  - 在 `current.webgl` 上记录 `contextLost: boolean`（初始 `false`），并在 `attachWebgl()` 捕获到新增渲染 `<canvas>` 后，使用绑定到该次挂载的 `AbortController` 监听该 `<canvas>` 的原生 `webglcontextlost` 与 `webglcontextrestored`（随 `releaseWebgl()` 自动解绑）：
    - 原生 `webglcontextlost` 到达且 `current.webgl?.addon === addon` 时，立即置 `current.webgl.contextLost = true` 并**取消 `webglStableTimer`**（防止第 `9.5s` 丢失、上游 `3s` 后第 `12.5s` 才发 `onContextLoss` 期间，第 `10s` 稳定计时误清预算）；
    - 原生 `webglcontextrestored` 到达且 `current.webgl?.addon === addon` 时，清除 `current.webgl.contextLost = false`，若此时满足 `canRecoverWebgl(current) && !renderer.gl.isContextLost() && current.webglRecovery.hasAttempts`，重新启动 `webglStableTimer`（`WEBGL_STABLE_WINDOW_MS`）；
  - **宽限期内主动切走不漏记自然丢失**：`deactivate()` 在调用 `releaseWebgl()` 之前，须先检查当前 `current.webgl` 是否已自然丢失且尚未恢复（`current.webgl.contextLost || current.webgl.gl.isContextLost()`）：若是，先释放并清定时器，同时置模块级 `webglReprobeNeeded = true` 并调用 `current.webglRecovery.onLoss()` 记入本连接的待恢复或停止恢复状态（不启动后台定时器），确保切回后仍按原预算退避或停留在 DOM，而非当作健康主动释放直接挂载；`disposeConnection()` 释放前若检测到同一自然丢失态，同样置 `webglReprobeNeeded = true`；
  - `webglStableTimer` 到期时必须复核 `canRecoverWebgl(current) && current.webgl?.addon === addon && !current.webgl.contextLost && !current.webgl.gl.isContextLost()` 后才调用 `current.webglRecovery.onStable()`。
- **激活入口（`reconcileActive()`）与可见性恢复统一守住预算**：
  - `document` 的 `visibilitychange` 恢复监听（`resumeWebglRecovery`）**随组件生命周期在 `onMounted` 注册、仅在 `onBeforeUnmount` 解绑**（与既有 `reconnectNow` / `syncClipboardTimer` 一致，切会话或重连绝不漏绑）；触发时若 `document.visibilityState === 'visible' && canRecoverWebgl(current) && !current.webgl && !current.webglRecoveryTimer`，取 `delay = current.webglRecovery.nextDelay()`，非空时按 `delay` 调度 `webglRecoveryTimer`；
  - `reconcileActive()` 激活当前连接时，严格区分「健康主动释放」与「自然丢失未恢复 / 已停止恢复」：
    - 若 `current.webglRecovery.stopped`：保持 DOM 渲染器，**严禁**调用 `attachWebgl()`（同一连接不得经切走切回绕过停止恢复态）；
    - 否则若 `current.webglRecovery.pending`：不直接调用 `attachWebgl()`，统一走 `scheduleWebglRecovery(current)`（若当前可见按 `nextDelay()` 沿用当前退避档位从切回时重新计时，不可见则留待 `visibilitychange`）；
    - 否则（健康 addon 主动释放或首次激活，含第 3 次恢复成功后在未满 `10s` 前的健康切走再切回）：直接调用 `attachWebgl(current, terminal)`；若挂载成功且 `current.webglRecovery.hasAttempts`，重新启动 `webglStableTimer` 使其连续稳定满 `10s` 后复位计数。
  - `webglRecoveryTimer` 到期时：先清零定时器句柄；若 `!canRecoverWebgl(current) || current.webgl` 直接返回；若 `document.visibilityState !== 'visible'`，不消耗次数且保留 `pending = true` 等待回到可见；否则调用 `current.webglRecovery.consumeAttempt()` 并调用 `attachWebgl(current, terminal)`：
    - 若 `Boolean(current.webgl)`（成功）：调用 `current.webglRecovery.onAttached()` 并启动 `webglStableTimer`；
    - 否则（探测返回 `'dom'` 或挂载失败）：调用 `next = current.webglRecovery.onFailedAttempt()`，若 `next !== null` 且仍在可见活跃态则按 `next` 调度下一次尝试，否则停止重试停留在 DOM 渲染器。
- **全路径定时器清理与活跃终态守卫**：
  - 定义统一清理辅助 `clearWebglTimers(current)`，清零 `webglRecoveryTimer` 与 `webglStableTimer`；
  - `deactivate()` 调用 `clearWebglTimers(current)`（保留 `pending` 以便切回续走退避，绝不后台调度）；
  - `disposeConnection()` 与 `onBeforeUnmount()` 调用 `clearWebglTimers(current)` 与 `current.webglRecovery.cancel()`；
  - **活跃终态与重连同步清理**：通过同步 watcher（`flush: 'sync'`）监听 `[() => props.ended, () => props.authExpired, status]`——
    - 一旦本地 `status` 进入 `'ended'` / `'authExpired'` / `'error'` 或父级 `props.ended` / `props.authExpired` 为真，立即调用 `clearWebglTimers(current)` 与 `current.webglRecovery.cancel()`（保留活跃终端 DOM 与尾输出，不触发 `disposeConnection()`）；
    - 本地 `status` 进入 `'reconnecting'` 时同步调用 `clearWebglTimers(current)`；
  - 严格维持 Spec 016 §3 单 WebGL 上下文不变量：后台、终态、重连中、已卸载或旧代际连接绝不创建 WebGL2 上下文。

---

## 三、非目标与边界

- 不修改 Go 后端（`server/`、`go.mod`、`go.sum`）、SQLite schema 或任何 HTTP/WS 协议；
- 不新增 24 位真彩色量化、不魔改 `@xterm/addon-webgl` 图集实现、不新增前端写入节流（真机 90s 实测已证明前台正常 WebGL 跑 `agy` 长任务全程 `65+ fps`、`0` Long Tasks）；
- 不修改 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`；
- 已知边界：
  1. `IntersectionObserver` 为异步交付，离屏暂停在交付生效后才拦截 `refreshRows()`；上游 xterm 的缓冲区切换 `clear()` 与滚动条 `Viewport._sync()` 仍按原生执行；
  2. `@xterm/addon-webgl@0.19.0` 在原生 `webglcontextlost` 后保留 `3s` 浏览器自动恢复宽限，Limpet 的 `[500, 1500, 4000]ms` 退避自 `addon.onContextLoss` 触发起计算；
  3. 物理 Windows RDP 断连恢复仍以桌面 Chrome 实机体验为准，Playwright 专项通过真实 `WEBGL_lose_context` 触发丢失、模拟探测失败与模拟可见性切换覆盖完整状态机与上下文生命周期。

---

## 四、验收标准

### 4.1 单元测试与构建
1. `web/tests/terminal-pool.test.mjs` 新增 `WebglRecovery` 确定性单测，覆盖：
   - 连续丢失/失败 3 次退避序列 `[500, 1500, 4000]` 及第 3 次失败或第 3 次成功后再次丢失进入停止恢复态（`stopped === true`、`onLoss()`/`onFailedAttempt()` 返回 `null`）；
   - 第 3 次恢复成功后（`attempts === 3`、`onAttached()`）`stopped === false`、`pending === false`，健康切走再切回仍允许挂载并经 `onStable()` 复位 `attempts = 0`；
   - 隐藏态延迟调度（`nextDelay()` 不消耗次数）；
   - 挂上后未满稳定期即再次丢失，不重置 `attempts` 并在第 3 次后终止；
   - `deactivate` 仅停计时保留 `pending`（切回沿用当前退避档位重新计时）、`cancel()` 清除 `pending`（终态/销毁停止恢复且不重置未稳定计数）。
2. `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-025" ./server` 全部通过。

### 4.2 自动化浏览器专项验收（独立临时 `LIMPET_HOME`）
使用 `$PWD/.runtime/limpet-server-025` 在桌面（`1440×900`）与移动（`375×812`，`hasTouch: true`）下验证：
1. **后台保活离屏暂停量化验证**：
   - 打开 3 个固定尺寸、固定缓冲区持续 20Hz 真彩色 TUI 输出（每个会话输出各自单调递增帧号标记）的后台会话 + 1 个前台静止会话，待离屏判定生效后，在 3 秒稳态窗口内同时断言：
     - WebSocket 持续收帧（`>= 100` 帧）且切回核验时 **3 个后台会话各自的单调输出标记均真实推进**；
     - 在每个后台槽的 `.xterm-rows` 上用 `MutationObserver` 记录行重建次数为 **`0`**；
     - 经 CDP `Performance.getMetrics` 计算 3 秒稳态窗口计数**增量**：`ΔRecalcStyleCount <= 2`、`ΔLayoutCount <= 2`；
   - 切回任一后台输出会话，零新增 WebSocket 建连，用 DOM 与 WebGL 共用的 `.terminal-frame` 核对布局盒几何、用 `.xterm-screen` 非零尺寸及网格 `cols`/`rows`（或可读内容）核对终端完整渲染，并验证最新输出标记已更新。
2. **后台契约与移动视口零回归**：
   - 后台自动查询回复：后台会话中发送 `\x1b[6n`（DSR 光标位置查询），验证 PTY 无需切回前台即可收到浏览器回传的 `\x1b[...R` 应答；
   - 后台晚到 `ready`：新建会话在 `ready` 到达前立即切走，待后台收到 `ready` 与初始输出后再切回，验证 `.terminal-frame` / `.xterm-screen` 尺寸正常、最新内容可见、不抢焦点；
   - 滚动位置保持、移动软键盘视口与零横向溢出：验证桌面 `viewportY`、锁宽与移动 `.terminal-frame.scrollTop/scrollLeft` 切走切回保持不变；在移动视口下额外模拟 `visualViewport.height` 缩小且 `offsetTop` 非零，验证切回滚动偏移与 Spec 024 快捷栏不被裁切；验证桌面与移动（含移动列表态）整页 `document.documentElement.scrollWidth <= document.documentElement.clientWidth`，且活跃态 `[popover]` 正常弹出不被 `.terminal-stage { overflow: clip }` 裁切；
   - Spec 023 边界：后台会话输出 OSC 52 不在后台也不在切回前台时触发剪贴板写入。
3. **WebGL `onContextLoss` 自动恢复专项**（在启用 WebGL2 的浏览器上下文中，先断言活跃终端确实持有 WebGL2 上下文）：
   - **可见态自然丢失恢复**：通过捕获的渲染 GL 调用 `WEBGL_lose_context.loseContext()` 触发真实 `webglcontextlost`（覆盖上游 `3s` 宽限后派发 `onContextLoss`），断言立即回退 DOM（终端可读），随后从 `onContextLoss` 起在 Limpet 退避窗口内自动重挂 WebGL2（同页非 lost 终端 WebGL2 上下文 `=== 1`）且可继续输入输出；
   - **第 10 秒前丢失、通知晚于第 10 秒竞态**：在稳定计时到期前（如接近到期窗口）触发原生 `webglcontextlost`，断言原生监听立即取消稳定计时，通知晚于稳定窗口到达时 `attempts` 未被误清零；
   - **隐藏态延迟恢复**：切隐藏态后触发 `webglcontextlost`，断言隐藏期间 0 新建 WebGL2 且不消耗尝试次数；恢复 `'visible'` 后自动重挂 WebGL2；
   - **宽限期内与退避期切走再切回不绕过预算**：
     - 在原生 `webglcontextlost` 后的上游 `3s` 宽限期内（`onContextLoss` 尚未派发前）切到会话 B 再切回 A，断言 A 已记入待恢复并置 `webglReprobeNeeded`，切回后按当前档位从切回时重新计时，不按健康释放直接挂载；
     - 自然丢失进入退避后切到会话 B 再切回 A，断言 A 沿用当前退避档位从切回时重新计时而非立即抢跑挂载；
     - 第 3 次恢复成功后在满 `10s` 前健康切走 B 再切回 A，断言 A 仍可正常挂载 WebGL2 并重启 `10s` 稳定计时（稳定期满复位预算）；若第 3 次尝试失败或第 3 次恢复的上下文未满 `10s` 再次自然丢失进入 `stopped`，再切走切回同一连接 A 保持 DOM 渲染器，无死循环、无上下文泄漏，且同页其他会话在 GPU 恢复前亦不误挂软件 WebGL；
   - **活跃终态/后台取消恢复**：自然丢失后在退避窗口内进入 `ended` / `authExpired` 或切走后台，断言定时器同步取消、终态尾输出保留、后台/终态 0 新建 WebGL2，且同页非 lost 终端 WebGL2 上下文始终 `<= 1`。
4. **既有回归与清理**：
   - 原样运行 `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全部通过；
   - 专项会话经 `POST /api/term/:id/close` 全部关闭并确认 0 残留 worker，普通 `kill` 停服，清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-025`，正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰。

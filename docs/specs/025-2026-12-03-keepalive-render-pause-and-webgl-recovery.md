# Spec 025：后台保活槽零渲染空转与 WebGL 上下文丢失自动恢复

- 日期：2026-12-03
- 状态：待评审
- 关联与范围：
  - **纯前端改动**（`web/src/style.css`、`web/src/terminal-pool.ts`、`web/src/components/TerminalView.vue` 及对应单测 `web/tests/terminal-pool.test.mjs`），零后端与 SQLite 变更（`user_version` 保持 `2`）；
  - 完整延续 [Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) WebGL 硬件探测与 FIFO 保序、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与 `fitPaused()`、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 6 会话 LRU 保活池（秒切、单 WebGL 上下文不变量、滚动位置保持、后台自动查询回复与后台断线淘汰）、[Spec 023](023-2026-12-03-osc52-remote-clipboard.md) OSC 52 剪贴板边界与 [Spec 024](024-2026-12-03-mobile-paste-and-keybar-layout.md) 移动端快捷粘贴契约；
  - **保留 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部回归断言**，不修改 `tests/limet-reconnect-browser-test.mjs`、`server/`、`go.mod`、`go.sum` 与 `deploy/install.sh`；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 背景与目标

基于生产版本 `29b7a9f` 的实测诊断，当前前端存在两处已实锤的性能与稳定性隐患：

1. **后台保活槽持续 DOM 渲染空转（PC 与移动端均受影响）**：
   - [Spec 016](016-2026-12-01-session-keepalive-pool.md#L122) 切走会话时会卸载 WebGL（恢复 xterm 内置 DOM 渲染器），但非活跃 `.terminal-page` 仅设置了 `visibility: hidden` 且仍位于视口几何范围内。
   - `@xterm/xterm@6.0.0` 的 `RenderService` 通过 `IntersectionObserver` 的 `isIntersecting` 判断是否暂停行渲染（`_isPaused`）；在 `visibility: hidden` 下 `isIntersecting` 始终为 `true`，导致后台每个活跃输出的会话都在主线程上持续执行 DOM 行构筑（`createRow` / `replaceChildren`）与 Blink `RecalcStyle + Layout`（无头实测 3 个 20Hz 后台会话即可在 1× CPU 吃掉 `37%–53%` 主线程、4× CPU 直接顶死 `100%`）。
   - 同时需要注意：`server/session.go` 在 `hasLiveViewer() === true` 时将 `\x1b[6n` / `\x1b[c` 等终端自动查询交由浏览器应答，因此**不能**通过暂停 `terminal.write()` 来回避渲染，否则后台启动或运行中的 CLI 程序会因收不到查询回包而阻塞。
2. **WebGL `onContextLoss` 后永久退回 DOM 渲染器**：
   - `TerminalView.vue` 当前在 `addon.onContextLoss` 中仅调用 `releaseWebgl()`，未在恢复窗口尝试重挂 WebGL。
   - 在 Windows 远程桌面（RDP）断开重连、锁屏解锁或 GPU 进程重置时，浏览器触发 `webglcontextlost` 后，当前活跃会话会悄悄永久停留在 DOM 渲染器（直到手动切换会话或刷新页面），在高频 TUI 输出下显著拉高主线程负载。

本 Spec 目标：
1. 在**不暂停 `terminal.write()`、不破坏后台自动查询回复、不破坏秒切与滚动位置保持**的前提下，利用 xterm 原生 `IntersectionObserver` 渲染暂停机制彻底消除后台保活槽的 DOM 渲染与布局空转；
2. 为活跃终端补齐**有界、可见性感知、重新探测硬件加速**的 WebGL `onContextLoss` 自动恢复机制，杜绝 RDP 重连或锁屏后永久滞留 DOM 渲染器，同时严格守住同页单 WebGL 上下文与故障 GPU 防死循环不变量。

---

## 一、后台保活槽零渲染空转（原生渲染暂停）

### 1.1 布局与离屏隐藏契约（`web/src/style.css`）
- **舞台裁切**：为 `.terminal-stage` 添加 `overflow: clip;`（全断点生效，取代无裁切默认行为）：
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
- **后台零渲染、解析不断**：
  - 切走会话后，`IntersectionObserver` 报告后台终端 `isIntersecting === false`，触发 `@xterm/xterm` 原生 `RenderService._isPaused = true`；
  - 后台期间 `drain()` 与 `terminal.write()` 保持原样运行：ANSI 字节流实时解析入 buffer、WebSocket 心跳 `pong` 与 `\x1b[6n` / `\x1b[c` 等自动查询回复立即可用、Spec 023 的 OSC 52 `clipboardEpoch` 隔离语义不变，同时 `RenderService.refreshRows()` 直接短路返回（零 DOM 行重建、零 Blink `RecalcStyle` / `Layout`）。
- **切回秒切**：
  - 切回池内会话（`active: false -> true`）时，移除 `transform` 使终端回到视口内，`IntersectionObserver` 报告 `isIntersecting === true` 并自动执行一次 `_fullRefresh()`，结合 `reconcileActive()` 挂载 WebGL，后台期间新增输出立即可见，零新增 WebSocket 建连。

---

## 二、WebGL 上下文丢失自动恢复

### 2.1 纯状态机抽离（`web/src/terminal-pool.ts`）
将有界重试与稳定窗口逻辑抽为无 DOM 依赖的纯模块（便于单元测试覆盖全部边界）：
- 常量：
  - `WEBGL_RECOVERY_DELAYS_MS = [500, 1500, 4000] as const`（单次突发最多 `3` 次有界恢复尝试）；
  - `WEBGL_STABLE_WINDOW_MS = 10_000`（恢复后的 WebGL 上下文连续稳定存活 `10s` 后重置尝试计数）。
- 状态与转换规则（`WebglRecovery`）：
  - 内部状态：`attempts`（初始 `0`）、`pending`（初始 `false`）。
  - `onLoss()`：若 `attempts >= WEBGL_RECOVERY_DELAYS_MS.length`，置 `pending = false` 并返回 `null`（耗尽预算，停留在 DOM 渲染器不再重试）；否则置 `pending = true` 并返回 `WEBGL_RECOVERY_DELAYS_MS[attempts]`。
  - `nextDelay()`：若 `pending && attempts < WEBGL_RECOVERY_DELAYS_MS.length` 返回 `WEBGL_RECOVERY_DELAYS_MS[attempts]`，否则返回 `null`（供 `visibilitychange` 恢复可见时读取退避时长，不消耗次数）。
  - `consumeAttempt()`：递增 `attempts`（仅在实际执行探测与重挂时调用；页面隐藏时不消耗次数）。
  - `onAttached()`：置 `pending = false`（**不**立即清零 `attempts`，须等待稳定窗口到期后由 `onStable()` 清零，防止故障 GPU“挂上即丢”形成无限循环）。
  - `onFailedAttempt()`：若 `attempts < WEBGL_RECOVERY_DELAYS_MS.length`，保持 `pending = true` 并返回 `WEBGL_RECOVERY_DELAYS_MS[attempts]`；否则置 `pending = false` 并返回 `null`。
  - `onStable()`：置 `attempts = 0`。
  - `cancel()`：置 `pending = false`（失活/销毁时撤销待恢复标记；不篡改尚未稳定的 `attempts`，防止快速切走切回绕过故障 GPU 限流）。

### 2.2 硬件探测隔离与宿主接入（`web/src/components/TerminalView.vue`）
- **探测函数拆分与按需重探**：
  - 将 `detectRenderer()` 中的单次 `OffscreenCanvas(1, 1)` WebGL2 硬件探测拆为独立 `probeRenderer(): 'dom' | 'webgl'`（沿用 `failIfMajorPerformanceCaveat: true`、`SOFTWARE_RENDERER_PATTERNS` 过滤及立即 `loseContext()` 释放）；
  - 模块级维护 `rendererProbe: 'dom' | 'webgl' | null` 与 `webglReprobeNeeded = false`：
    - 常规路径（未发生过自然上下文丢失，`webglReprobeNeeded === false`）：`detectRenderer()` 继续命中会话级缓存（`rendererProbe ??= probeRenderer()`），普通会话切换零额外探测开销；
    - 发生自然 `onContextLoss` 时置 `webglReprobeNeeded = true`：后续无论是当前会话的恢复尝试，还是用户切换到同页其他会话触发 `attachWebgl()`，均先执行一次新鲜的 `probeRenderer()`——若返回 `'webgl'`，清除 `webglReprobeNeeded = false` 并恢复零额外探测；若返回 `'dom'`（GPU 进程尚在重启或已永久降级软件渲染），本次不挂载 WebGL 且保持 `webglReprobeNeeded = true`（不永久覆写 `rendererProbe = 'dom'`），既避免任何会话误挂 SwiftShader，又允许 GPU 稍后恢复时经切换会话自然重挂。
- **区分主动释放与自然上下文丢失**：
  - `deactivate()` 与 `disposeConnection()` 主动调用 `releaseWebgl()` 时，先清除 `current.webgl`、取消 `webglRecoveryTimer` 与 `webglStableTimer` 并调用 `addon.dispose()`，再调用 `loseWebglContext(gl)`，**严禁**触发恢复流程；
  - `addon.onContextLoss` 回调统一路由至 `handleWebglContextLoss(current, addon)`：
    1. 身份校验：`if (current.webgl?.addon !== addon) return`；
    2. 立即调用 `releaseWebgl(current, addon)` 释放失效上下文并无缝回退 DOM 渲染器，同时置模块级 `webglReprobeNeeded = true`；
    3. 资格校验 `canRecoverWebgl(current)`：`!unmounted && props.active && !props.ended && !props.authExpired && connection === current && current.generation === gen && status.value === 'connected' && Boolean(term.value)`；不满足则直接返回；
    4. 调用 `delay = current.webglRecovery.onLoss()`；若 `delay === null`（预算耗尽）直接返回；
    5. **可见性感知**：若 `document.visibilityState !== 'visible'`（如锁屏、最小化、后台标签页），**不**启动定时器、**不**消耗尝试次数，保留 `pending = true` 等待 `visibilitychange` 回到 `'visible'`；若当前可见，按 `delay` 启动单一 `webglRecoveryTimer`。
- **定时器到期与可见性恢复**：
  - `document` 的 `visibilitychange` 监听在 `document.visibilityState === 'visible'` 时检查当前连接：若 `canRecoverWebgl(current) && !current.webgl && !current.webglRecoveryTimer`，取 `delay = current.webglRecovery.nextDelay()`，非空时按 `delay` 调度 `webglRecoveryTimer`；
  - `webglRecoveryTimer` 到期时：先清零定时器句柄；若 `!canRecoverWebgl(current) || current.webgl` 直接返回；若此刻 `document.visibilityState !== 'visible'`，不消耗尝试次数且保留 `pending = true`，交由下次回到可见时重新调度；
  - 执行恢复：调用 `current.webglRecovery.consumeAttempt()`，再经统一入口 `attachWebgl(current, terminal)`（内部 `detectRenderer()` 因 `webglReprobeNeeded === true` 执行且仅执行一次 `probeRenderer()`；仅在硬件探测为 `'webgl'` 且成功建立 `current.webgl` 时清除 `webglReprobeNeeded = false`）：
    - **成功**：调用 `current.webglRecovery.onAttached()`，并启动单一 `webglStableTimer`（`WEBGL_STABLE_WINDOW_MS`），到期且 `connection === current && current.generation === gen && Boolean(current.webgl)` 时调用 `current.webglRecovery.onStable()`；
    - **失败**（硬件探测返回 `'dom'` 或 `attachWebgl` 未能建立上下文）：调用 `next = current.webglRecovery.onFailedAttempt()`，若 `next !== null` 且仍在可见活跃态则按 `next` 调度下一次尝试，否则停止重试停留在 DOM 渲染器。
- **全局不变量与清理**：
  - `deactivate()`、`disposeConnection()` 与 `onBeforeUnmount()` 必须清理 `webglRecoveryTimer`、`webglStableTimer`，调用 `current.webglRecovery.cancel()`，并解绑 `visibilitychange` 监听；
  - 严格维持 Spec 016 §3 单 WebGL 上下文不变量：后台、终态、重连中、已卸载或旧代际连接绝不创建 WebGL2 上下文；
  - 常规切回 `reconcileActive()` 若在恢复稳定期内重新激活本会话，无需特殊分支：按既有流程 `attachWebgl()`，若 `current.webglRecovery` 已有未归零的 `attempts`（如刚恢复不久又被切走再切回），在 `attachWebgl()` 成功后同样挂接 `webglStableTimer` 使其稳定满 `10s` 后归零。

---

## 三、非目标与边界

- 不修改 Go 后端（`server/`、`go.mod`、`go.sum`）、SQLite schema 或任何 HTTP/WS 协议；
- 不新增 24 位真彩色量化、不魔改 `@xterm/addon-webgl` 图集实现、不新增前端写入节流（真机 90s 实测已证明前台正常 WebGL 跑 `agy` 长任务全程 `65+ fps`、`0` Long Tasks）；
- 不修改 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`；
- 已知浏览器边界：`IntersectionObserver` 回调在下一帧异步触发，失活瞬间最多产生 1 帧过渡渲染，随后后台全程保持 `_isPaused = true` 零渲染开销；真实 Windows RDP 断连恢复仍以本机/桌面 Chrome 实测表现为最终体验验证，Playwright 通过合成 `webglcontextlost` 与模拟探测状态覆盖完整状态机与上下文生命周期。

---

## 四、验收标准

### 4.1 单元测试与构建
1. `web/tests/terminal-pool.test.mjs` 新增 `WebglRecovery` 确定性单测，覆盖：
   - 连续丢失 3 次退避序列 `[500, 1500, 4000]` 及第 4 次耗尽返回 `null`；
   - 隐藏态延迟调度（`nextDelay()` 不消耗次数）；
   - 挂上后未满稳定期即再次丢失，不重置 `attempts` 并在第 3 次后终止；
   - 稳定期满调用 `onStable()` 后重置 `attempts = 0`，允许新一轮恢复；
   - `cancel()` 清除 `pending` 阻止后台恢复且不绕过未稳定故障计数。
2. `npm --prefix web test`、`npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-025" ./server` 全部通过。

### 4.2 自动化浏览器专项验收（独立临时 `LIMPET_HOME`）
使用 `$PWD/.runtime/limpet-server-025` 在桌面（`1440×900`）与移动（`375×812`，`hasTouch: true`）下验证：
1. **后台保活零渲染空转量化验证**：
   - 打开 3 个持续 20Hz 真彩色 TUI 输出的后台会话 + 1 个前台静止会话，经 CDP `Performance.getMetrics` 在 3 秒稳态窗口内断言：WS 帧持续到达（`>= 100` 帧，确认输出真实发生），同时 `RecalcStyleCount <= 2`、`LayoutCount <= 2`（消除随输出帧线性增长的 ~180 次布局与样式重算）；
   - 切回任一后台输出会话，零新增 WebSocket 建连，画面立即显示后台期间推进的最新帧内容，`.xterm-rows` 宽度/高度非零且与活跃态一致。
2. **后台契约零回归**：
   - 后台自动查询回复：后台会话中发送 `\x1b[6n`（DSR 光标位置查询），验证 PTY 无需切回前台即可收到浏览器回传的 `\x1b[...R` 应答；
   - 后台晚到 `ready`：新建会话在 `ready` 到达前立即切走，待后台收到 `ready` 与初始输出后再切回，验证尺寸正常、内容完整可见、不抢焦点；
   - 滚动位置保持与零横向溢出：验证桌面 `viewportY`、锁宽与移动 `.terminal-frame.scrollTop/scrollLeft` 切走切回保持不变；验证桌面与移动（含移动列表态）整页 `document.documentElement.scrollWidth <= document.documentElement.clientWidth`，且活跃态 `[popover]` 正常弹出不被 `.terminal-stage { overflow: clip }` 裁切；
   - Spec 023 边界：后台会话输出 OSC 52 不在后台也不在切回前台时触发剪贴板写入。
3. **WebGL `onContextLoss` 自动恢复专项**（在启用 WebGL2 的浏览器上下文中，先断言活跃终端确实持有 WebGL2 上下文）：
   - **可见态自然丢失恢复**：通过该终端捕获的 `WEBGL_lose_context.loseContext()` 触发真实 `webglcontextlost`，断言立即回退 DOM（终端内容可读），随后在退避窗口内自动重挂 WebGL2（同页非 lost 终端 WebGL2 上下文 `=== 1`）且可继续输入输出；
   - **隐藏态延迟恢复**：切隐藏态（`visibilityState === 'hidden'`）后触发 `webglcontextlost`，断言隐藏期间不重建 WebGL2；恢复 `'visible'` 后自动重挂 WebGL2；
   - **硬件探测降级/连续丢失上限**：模拟 `probeRenderer()` 持续返回软件渲染或连续 3 次丢失，断言最多尝试 3 次后停止重试并稳定留在 DOM 渲染器，无死循环、无上下文泄漏；
   - **后台/终态隔离**：丢失后在退避窗口内立即切走会话（或会话进入 `ended`），断言退避定时器被取消、后台/终态槽 0 新建 WebGL2 上下文，且同页非 lost 终端 WebGL2 上下文始终 `<= 1`。
4. **既有回归与清理**：
   - 原样运行 `tests/limet-reconnect-browser-test.mjs`（`S1–S10`）全部通过；
   - 专项会话经 `POST /api/term/:id/close` 全部关闭并确认 0 残留 worker，普通 `kill` 停服，清理临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-025`，正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰。

# Spec 026：全宽显示（替代锁定原宽）

- **日期**：2026-12-04
- **状态**：已实施，待复核与真机终验
- **关联与范围**：
  - 取代 [Spec 007](007-2026-11-26-web-ui-pwa-and-lock-width.md) 与 [Spec 018](018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md) 中的「锁定原宽」交互与控制协议；
  - 涉及 `server/`（协议帧、Bridge 中继、Worker 尺寸决策）与 `web/`（顶栏按钮、轻提示、偏好与视口状态机）；不修改 SQLite schema、`deploy/install.sh` 或正式服配置；
  - 完整保留 [Spec 006](006-2026-11-26-local-cli-attach.md) CLI viewer 所有权（除本文 §3.2 第 3 项明示的「用户主动点击取消全宽」显式例外）、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) xterm.js FIFO 保序、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与 `fitPaused()`、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 保活池、[Spec 025](025-2026-12-03-keepalive-render-pause-and-webgl-recovery.md) 离屏暂停与 WebGL 恢复，以及 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部既有回归断言。

---

## 一、背景与目标

现有终端顶栏的「锁定原宽」（锁图标）存在三处核心体验问题：
1. **桌面/最宽端点击无意义**：当当前浏览器本身就是最宽接入点时，点击锁定后远端尺寸不变，页面只白白重连一次并关掉窗口自适应；
2. **移动端默认关闭易忘点**：用户打开宽屏会话前记不住先点锁，敲下第一个键即把远端及在线电脑端压窄，事后补救无法还原已发生的折行与跳动；
3. **语义错位**：纯锁图标容易被误解为只读/防误触/安全锁，难以联想到终端列宽视图切换。

本 Spec 将其重新定义为直观的视图模式开关 **「全宽显示」**：
- **开启全宽**：按「在线更宽接入点 / 当前更宽 PTY → 历史宽屏记忆（有上限）→ 单端 120 列兜底」计算目标宽度，若目标严格宽于当前窗口，则以该宽屏尺寸完整重放渲染并启用横向滚动，同时本端退出 PTY 宽度争夺（不压窄远端、也不冻结其他在线端调宽）；若当前窗口本身已是最宽，不切换状态、不断线重连，直接弹轻提示「当前已是最宽终端」；
- **取消全宽**：再次点击立即按当前浏览器窗口尺寸 `resize` PTY 并重绘回自适应视图；
- **防忘点默认策略**：窄屏（可用列数 `< 80`）首次默认开启全宽，宽屏（`>= 80`）默认关闭，按浏览器持久化用户主动选择；窗口物理拉宽至覆盖全宽列数时，经 Worker 实时校验无更宽端后自动退出全宽生效态，避免右侧黑边且绝不压窄在线更宽端。

---

## 二、核心阈值与目标宽度规则

### 2.1 统一常量
- `NARROW_THRESHOLD = 80`：首次无本地显式偏好时的窄屏默认阈值（与 Worker 默认 `gridCols = 80` 一致）；
- `FULL_WIDTH_MIN_COLS = 120`：单端场景下的全宽兜底最小列数；
- `FULL_WIDTH_MAX_COLS = 160`：从会话离线历史宽屏记忆 `wideDims` 恢复时的列数上限（防止离线超宽屏在手机上横滑过宽）。

### 2.2 Worker 全宽目标判定（单一真相）
Worker 在持有 `inputMu` 与 `gridMu` 的原子临界区内（扫描 `viewers` 时短暂加锁 `viewersMu` 并在调 `resizeLocked` 前释放），根据请求方上报的当前浏览器可用视口尺寸 `fitDims = (fitCols, fitRows)` 与会话实时状态计算目标尺寸（仅在线、未锁定且 `dims.valid()` 的其他 viewer 参与候选与窄端判定，未申报尺寸的 `0×0` viewer 不计入）：

1. **存在其他在线未锁定宽屏接入点（`dims.Cols >= 80`）**：
   - 取列数最宽者 `onlineWide`（同列取行数较大者）；
   - 将 `onlineWide` 与当前 PTY `(curCols, curRows)` 取较宽者作为目标 `target`（若 `curCols > onlineWide.Cols` 则保留 `(curCols, curRows)`，保证不漏掉尚未被压窄的更宽当前 PTY，且**不施加 `160` 列上限**，绝不缩小当前 PTY 或压窄在线超宽端）。
2. **不存在其他在线未锁定宽屏接入点（`dims.Cols >= 80`）**：
   - 计算历史宽屏候选 `hist`：若会话 `wideDims` 有效且 `wideDims.Cols >= 80`，取 `Cols = min(wideDims.Cols, 160)`、`Rows = wideDims.Rows`；
   - **单端情形**（除请求方外无其他在线未锁定且 `dims.valid()` 的 viewer）：允许 `120` 列兜底 `fallback = (120, min(200, max(curRows, fitRows)))`，在 `cur`、`hist`、`fallback` 三者中取列数最大者（列数相同时优先保留 `hist` 或 `cur` 的真实行数，仅 `fallback` 严格胜出时采用其行数公式）；
   - **存在其他在线未锁定窄屏端**（`dims.valid() && dims.Cols < 80`，例如在线 70 列物理窄分屏 CLI）：
     - 若 `hist` 有效（会话曾有 `>= 80` 宽屏历史）：该窄端保护**仅禁用 `120` 列兜底**，仍在 `cur` 与 `hist` 中取列数最大者；
     - 若 `hist` 无效（会话全生命周期从未达到 80 列）：禁用 `120` 列兜底，仅在在线窄屏端最宽者与 `cur` 中取较宽者，避免撑爆在线物理窄终端。
3. **生效或拒绝判定**：
   - 若无候选或最终 `target.Cols <= fitCols`：**拒绝进入全宽**——保持请求方未锁定状态、不修改 PTY、不改变 `s.owner`，向该 viewer 回报 `already_widest`；
   - 若 `target.Cols > fitCols`：
     - 若 `target.Cols > curCols`，先执行 `resizeLocked(target.Cols, target.Rows)` 调整 PTY 并向全部活跃 viewer 广播 `ftSize`；
     - **以调尺后的实际 `s.curCols` 复核**（防止 PTY `ioctl` 失败或退出期 `gridFrozen` 导致实际未变宽）：仅当实际 `s.curCols > fitCols` 时将请求方置为锁定态（`v.locked = true`、清空 `v.dims`、若 `s.owner == v` 则释放 `s.owner`），并向该 viewer 回报 `enabled`；否则保持未锁定并回报 `already_widest`（会话正在结束时走既有关闭出口）。

> 注：`wideDims` 继续仅在 Worker 会话生命周期内存维护，沿用 Spec 018 更新规则（`cols >= 80 || cols >= wideDims.Cols` 时更新）。实时尺寸变更**唯一**通过既有 `ftSize` 广播承载，`ftFullWidth` 仅结算模式状态、不携带冗余尺寸字段。

### 2.3 Worker 自动退出校验（`expandOnly: true`）与立即调宽（`immediate: true`）
- **自动退出校验（`expandOnly: true`）**：仅作用于当前已处于 `v.locked == true` 的 viewer（未锁定 viewer 收到 `expandOnly: true` 按普通被动申报处理、不回 `ftFullWidth`）。Worker 在 `inputMu` + `gridMu` 临界区内实时核对当前 `s.curCols` 及除请求方外全部在线未锁定有效 viewer 的最大列数 `maxOtherCols`：
  - **允许退出（`cols >= max(s.curCols, maxOtherCols)`）**：解锁该 viewer（`v.locked = false`、`v.dims = dims`），**严格保留既有 `s.owner`（不夺取 CLI owner）**；若 `cols > s.curCols` 则尝试调用 `resizeLocked(cols, rows)` 立刻扩宽 PTY 并广播 `ftSize`（即使罕见 `ioctl` 失败导致未扩宽，viewer 仍完成解锁）；向该 viewer 回报 `exited`；
  - **拒绝退出（`cols < max(s.curCols, maxOtherCols)`，例如在线 CLI 刚把 PTY 拉宽到 200 列而 `ftSize` 尚在途，或存在 200 列在线非 owner 申报）**：原样保留该 viewer 的 `v.locked = true`、`v.dims` 与 `s.owner`，绝不缩窄 PTY，向该 viewer 回报 `enabled`。
- **主动取消立即调宽（`immediate: true`）**：适用于任何有效非零尺寸申报（含尚未锁定的新连接 viewer）：立即置 `v.locked = false`、更新 `v.dims = dims`、若 `s.cli` 则将 `s.owner = v` 并立即执行 `s.resize(cols, rows)`。

---

## 三、前端状态机、默认策略与交互契约

### 3.1 偏好持久化与首次默认值
- 使用独立 `localStorage` 键 **`limpet.full-width`**（取值 `'true'` | `'false'`；未设置时按视口自动判定），不再读写旧键 `limpet.lock-width`。**迁移语义明确**：旧键上的 `'true'` 与 `'false'` 均不继承，统一按新键缺失处理（`< 80` 列默认开启、`>= 80` 列默认关闭；桌面端原先误开旧锁的用户自然回到自适应默认）。
- 区分 **用户偏好（preference）**、**当前连接已挂载模式（`mountedLocked`）** 与 **Worker 已知锁定态（`serverLocked`）**：
  - 每次被动打开测得外层视口 `(fitCols, fitRows)` 后，计算 `wantsFullWidth = (pref === 'true') || (pref === null && fitCols < 80)`；
  - 仅用户**主动点击**「全宽显示」按钮并确认生效（或点击取消）时，才写入 `localStorage['limpet.full-width']`。

### 3.2 连接启动意图与四种状态转换契约
采用 **「同连接预检/应答 + 实际跨模式切换按显式一次性启动意图（`launchMode`）干净重建连接」** 策略，同时实现最宽端零闪烁、静止备用屏 TUI 右侧列完整恢复、单连接 `observeLayout` 不可变与零重连循环：

- **`launchMode` 枚举（单次建连生效）**：
  - `'auto'`：常规打开、保活池偏好对齐、Spec 005 断线重连；按 `wantsFullWidth` 决策；
  - `'locked'`（可选 `persistOnConfirm: true`）：主动点击开启收到 `enabled` 后的纯锁定重连；
  - `'adaptive'`：被动 `already_widest` 回退、自动退出 `exited` 或 `'locked'` 复核不达标后的一次性自适应连接；**本连接周期内压住偏好自动回弹**（除非用户主动点击、在其他会话改写 `limpet.full-width`、或发生断线重连）；
  - `'adaptiveImmediate'`：用户主动点击取消全宽后的自适应连接，在首次 `fit` 时发送**唯一一次** `immediate: true`（旧连接绝不发送 `immediate: true`）。

四类转换如下：
1. **被动打开 / Spec 005 重连（`launchMode = 'auto'`）**：
   - 若 `wantsFullWidth === false`：以自适应挂载（`mountedLocked = false, serverLocked = false`），走常规被动尺寸申报（不带 `immediate: true`），遵守 Spec 006；
   - 若 `wantsFullWidth === true`（且 `ready.fullWidth === true`）：连接直接以锁定态挂载（`mountedLocked = true`，不执行窄屏 `fit()`，允许接收 `ftSize` 进前端 FIFO `deliver()` 屏障），在开放用户输入前测得外层视口 `(fitCols, fitRows)` 并立即发送 `fullWidth: true`：
     - 收到 `enabled`：`serverLocked = true`，**零二次重连**（若 Worker 扩宽了 PTY，对应的 `ftSize` 已同序经 FIFO `deliver()` 屏障更新 xterm）；
     - 收到 `already_widest`：`serverLocked = false`，静默触发 `connect('adaptive')`（**不弹提示、不写偏好、不再循环**）。
2. **用户主动点击开启（`mountedLocked === false`）**：
   - 在现有已连 WebSocket 上发送 `fullWidth: true`（附带实测 `fitCols, fitRows`）；
   - 收到 `already_widest`：`serverLocked = false`，**原 WebSocket 不断开、不重建终端、不改按钮态、不写偏好**，显示轻提示 **「当前已是最宽终端」**；
   - 收到 `enabled`：`serverLocked = true`；暂不写偏好，立即触发 `connect('locked', { persistOnConfirm: true })`（新连接 `onopen` 发送纯锁定 `{"type":"resize","cols":0,"rows":0}`，由 Worker `rebuildFor()` 重放完整宽屏双网格快照，恢复静止备用屏右侧全部列）：
     - 新连接 `ready` 到达后，以实测 `fitCols` **复核 `ready.cols > fitCols`**（防止换连间隙在线 CLI 缩窄导致锁在比本窗还窄的列数）：
       - 成立：确认全宽生效，若 `persistOnConfirm` 为真则写入 `limpet.full-width = 'true'`；
       - 不成立（`ready.cols <= fitCols`）：不写 `'true'`，静默收敛到 `connect('adaptive')`（不再循环），若 `persistOnConfirm` 为真则弹出「当前已是最宽终端」。
3. **用户主动点击取消（`mountedLocked === true`）**：
   - 写入 `limpet.full-width = 'false'`，直接触发 `connect('adaptiveImmediate')`（**仅在新连接单发一次** `{"type":"resize","cols":fitCols,"rows":fitRows,"immediate":true}`，绝不在旧连接双发，彻底避免旧连接抢回 `owner` 再退出清零的竞态）；
   - Worker 保持既有 `attach` 握手顺序（`ready` → 重放 → `live` → 启动入站读取），在新连接处理该单次 `immediate: true` 时立刻解锁、更新 `v.dims`、在 `s.cli` 下设 `s.owner = v` 并执行 `s.resize(fitCols, fitRows)`，无需用户键入即触发子进程重绘回窄屏。
   - **显式产品权衡（Spec 006 例外）**：用户主动点击取消全宽会立即将共享 PTY 收缩到当前屏宽（CLI 会话中同时夺取 `s.owner`），若此刻电脑端同时在线，电脑端会同步变窄直至电脑端再次输入。
4. **窗口物理拉宽自动收敛（`mountedLocked === true` 且视口物理变宽）**：
   - 进入全宽时记录外层 `.terminal-frame` 的 **边框盒宽度基线** `frame.getBoundingClientRect().width`（独立于外层纵向滚动条显隐，避免字号变化或软键盘收起引起 `clientWidth` 跳变误判）；
   - 当 `!fitPaused()`（含侧栏拖动松手 `props.sidebarResizing: true → false` 后的复核与 `reconcileActive()`）、无在途请求、外层边框盒宽度严格大于基线（`> baseline + 1px`）且可用列数 `viewportFitCols >= terminal.cols` 时，记录本次请求时的边框盒宽 `reqBorderWidth` 并在当前已连 WS 发送 `{"type":"resize","cols":viewportFitCols,"rows":viewportFitRows,"expandOnly":true}`：
     - 收到 `exited`：`serverLocked = false`，触发 `connect('adaptive')` 填满新宽窗，**不覆写 `localStorage['limpet.full-width']`**（本连接周期内即使再拖窄也不抖动回弹）；
     - 收到 `enabled`：`serverLocked = true`，保持全宽不断连，**用发请求时的 `reqBorderWidth` 更新基线**（防止等待期间用户继续把窗口拖过更宽目标而被吞掉）；若结算瞬间当前边框盒宽已严格大于 `reqBorderWidth + 1px` 且仍满足 `viewportFitCols >= terminal.cols`，复核一次（同一宽度绝不重复重试）。
   - **测量与触发约束**：
     - 全宽态测算 `viewportFitCols` 必须用 `.terminal-frame` 扣除左右 padding 与垂直滚动条占位后的净宽除以单字符宽并归一化至 `[2, 500]`（行数沿用桌面/移动可见高度既有口径归一化至 `[2, 200]`），禁止使用 `.terminal-locked .terminal-host` 的 `max-content` 宽；
     - 单纯缩小字号（双指缩放或字号菜单）不增大 `.terminal-frame` 边框盒宽，绝不触发自动退出或发送 `resize`，守住 Spec 008「调字号不改远端 PTY 尺寸」契约。

### 3.3 实时尺寸单一入口、在途请求与保活槽失活对账
- **唯一实时改尺入口**：`ftSize` 是运行期间改写 xterm 网格的**唯一**实时入口，经前端 `deliver()` 写屏障与前序 VT 字节严格保序（且仅在 `mountedLocked === true` 时应用到 xterm）；`ftFullWidth` 仅结算连接状态，绝不直接调用 `terminal.resize()`。
- **单在途请求与失活状态保全**：
  - 每条 WebSocket 连接同一时刻至多保留一个在途 `fullWidth` / `expandOnly` 请求直至收到对应 `ftFullWidth` 应答；
  - `deactivate()` 仅撤销该在途请求的 UI 与重连副作用（禁止后台弹提示、写 `localStorage` 或触发重连），**不丢弃**应答消费——后台收到 `enabled` / `exited` / `already_widest` 时仍更新 `current.serverLocked` 并清除在途标记；
  - 切回激活（`reconcileActive()`）时：若仍有在途请求则待其结算后立即触发对账；结算后同时核对 **三者**（`mountedLocked`、`serverLocked`、当前偏好 `pref` 相对连接建立时的偏好快照）：
    1. 若 `serverLocked !== mountedLocked`（例如后台期间 `enabled` 已将 Worker 锁定而前端仍挂载自适应 xterm，或后台 `exited` 已解锁而前端仍挂载锁定 xterm）：按期望触发一次干净重建对齐两端状态；
    2. 否则若用户偏好已相对本连接快照变化（如在其他会话切换过开关），且与当前 `mountedLocked` 不一致：触发 `connect('auto')`（转全宽）或 `connect('adaptive')`（被动退出，不带 `immediate: true`）对齐。

### 3.4 UI 与无障碍契约
- 顶栏按钮位于既有位置，替换原「锁定原宽」按钮：
  - `aria-label="全宽显示"`，`:aria-pressed="fullWidthActive"`；
  - 图标替换为表达横向展开/全宽视图语义的图标（移除 `Lock`/`LockOpen`）；
  - `title`：旧版无尺寸 worker 提示「旧版 worker 不支持全宽显示」；正常态未激活提示「全宽显示」，激活态提示「退出全宽显示」。
- 「当前已是最宽终端」轻提示复用现有终端浮动状态提示组件与 `role="status"`（同复制反馈样式，短暂自动消失，不遮挡操作与输入）。
- 工具弹层中针对旧版无尺寸 worker 的状态文案同步更新为「旧版 worker 不支持全宽显示」。
- 保留 `tests/limet-reconnect-browser-test.mjs` 全部既有回归断言锚点（`heading "Limpet"`、`"新建会话"`、`<aside aria-label="会话列表">`、`"刷新页面"`）。

---

## 四、跨层协议契约（WS ↔ Bridge ↔ Worker）

### 4.1 Worker 能力通告（`ftReady` → WS `ready`）
- 新版 Worker 在 `ftReady` JSON 载荷增加可选布尔字段 `"fullWidth": true`，Bridge 透传为 WS 控制帧：
  `{"type":"ready","cols":<c>,"rows":<r>,"fullWidth":true}`。

### 4.2 入站控制帧统一判定表（WS → Bridge → Worker `ftResize`）
Bridge 与 Worker 共用同一套入站 `decodeResize` 判定规则（出站 `ftReady`/`ftSize` 的尺寸解析独立于入站命令分类）。约束：`cols` 与 `rows` 必须显式存在且非 `null` 整数；可选布尔字段（`restore`、`fullWidth`、`immediate`、`expandOnly`）若存在须为合法布尔值，其中显式 `false` 等同于省略；`fitCols`/`fitRows` 若存在须为合法无符号整数；否则一律**整帧丢弃**。

| `(cols, rows)` | 允许为 `true` 的附加标志与字段 | 冲突/非法组合（一律整帧丢弃） | 规范化动作 |
|---|---|---|---|
| `(0, 0)` | 无（`restore:false` 等同无） | 含 `immediate:true`、`expandOnly:true` 或非零 `fitCols`/`fitRows` | 纯锁定（Spec 007，转发 `{"cols":0,"rows":0}`） |
| `(0, 0)` | 仅 `restore:true` | 同时含 `fullWidth:true`、`immediate:true`、`expandOnly:true` 或非零 `fitCols`/`fitRows` | 旧版 Spec 018 锁定恢复 |
| `(0, 0)` | 仅 `fullWidth:true` + 合法 `fitCols ∈ [2,500]`、`fitRows ∈ [2,200]` | 缺/越界 `fitCols`/`fitRows`，或含 `restore:true`/`immediate:true`/`expandOnly:true` | 全宽请求（Spec 026） |
| 合法非零 `[2,500]×[2,200]` | 无新标志（既有 `restore` 无论真假均剥离，保留 Spec 018 `bridge_test.go` 兼容） | 含 `fullWidth:true` 或非零 `fitCols`/`fitRows` | 常规被动尺寸申报（Spec 006） |
| 合法非零 `[2,500]×[2,200]` | 仅 `immediate:true`（既有 `restore` 剥离） | 同时含 `expandOnly:true`、`fullWidth:true` 或非零 `fitCols`/`fitRows` | 主动取消全宽立刻 `resize` |
| 合法非零 `[2,500]×[2,200]` | 仅 `expandOnly:true`（既有 `restore` 剥离） | 同时含 `immediate:true`、`fullWidth:true` 或非零 `fitCols`/`fitRows` | 窗口拉宽自动退出校验 |
| 其余非零越界（如 `(0, 20)`） | 任意 | 一律整帧丢弃 | 忽略 |

### 4.3 出站应答帧（Worker `ftFullWidth` → Bridge → WS）
- 新增私有帧类型 `ftFullWidth`（`0x09`），经 viewer 事件队列（`v.queue`）与 `ftOutput` / `ftSize` 严格 FIFO 保序投递（保持单写者不变量，入队受 `viewersMu` 与 `s.end.Reason` 保护）；
- Bridge 透传为 WS 文本控制帧（**仅承载模式结算状态，不携带尺寸**）：
  - `{"type":"fullWidth","status":"enabled"}`
  - `{"type":"fullWidth","status":"already_widest"}`
  - `{"type":"fullWidth","status":"exited"}`

### 4.4 旧版 Worker 降级契约（尽力兼容边界）
前端在每条连接上用 `ready` 与所有合法 `size` 帧持续更新 `current.remoteSize`（注意：仅 `mountedLocked === true` 时才将 `size` 经 FIFO 应用到 xterm，自适应态只更新记录不覆盖本地排版），并按能力位分流：
1. **无尺寸旧 Worker**（`ready` 无合法 `cols/rows`）：禁用「全宽显示」按钮并提示「旧版 worker 不支持全宽显示」。
2. **有尺寸但无 `ready.fullWidth` 的旧 Worker（Spec 007–018）**：严禁发送 `fullWidth:true`、`immediate:true` 或 `expandOnly:true`，按已知 `remoteSize` 做尽力降级（明示边界：无法得知旧 Worker 是否存在未广播的历史宽屏，更早 Spec 007 Worker 忽略 `restore` 时仅表现为纯锁定，且旧 Worker 不支持无输入立刻改尺）：
   - **被动打开 / 保活切回（`wantsFullWidth === true`）**：仅当 `remoteSize.cols > fitCols` 时走纯锁定重连（`cols:0, rows:0`），否则静默维持自适应；
   - **主动点击开启（`mountedLocked === false`）**：若 `fitCols >= 80 && remoteSize.cols <= fitCols`，不断连直接弹「当前已是最宽终端」；否则写入 `'true'` 并走 Spec 018 `restore:true` 锁宽重连；
   - **主动点击取消（`mountedLocked === true`）**：写入 `'false'` 并走常规自适应重连（按旧契约于首次输入改尺）；
   - **窗口物理拉宽自动收敛**：若边框盒变宽且 `viewportFitCols >= terminal.cols`，不覆写偏好，走 `connect('adaptive')`。

---

## 五、非目标（Non-goals）

- 不改变多 viewer 共享单个 PTY 尺寸的底层终端模型；
- 不提供用户手动输入固定列数的设置项；
- 不将 `wideDims` 持久化到 SQLite 或修改数据库 schema；
- 不修改在线电脑端在全宽会话中自由调整窗口尺寸的既有能力；
- 不在本 Spec 范围内修改正式服部署脚本（`deploy/install.sh`）。

---

## 六、验收标准

1. **后端单测（`go test -race -count=1 ./server`）**：
   - 全宽目标判定全分支：
     - 在线 `>= 80` 宽端（含 `200 > 160`）优先且不被 160 截断；
     - 在线 `100` 宽端与未压窄 `cur = 200` 并存、请求端 `fitCols = 160` 时，仍选 `cur = 200` 进入全宽；
     - 离线 `wideDims = 240` 被截断至 `160`；但 `cur = 240` 未被压窄时保持 `240` 不缩小 PTY；
     - 单端窄屏（手机新建 `80×24`、压窄 `42×30`、桌面分屏 `100×35`）均触发 `120` 列兜底（行数 `min(200, max(curRows, fitRows))`），未申报 `0×0` viewer 不阻止兜底；
     - 在线 70 列物理窄分屏 CLI：无宽屏历史时不触发 `120` 兜底（保持 70 列）；有 `140` 列历史时仍可恢复至 `140` 列；
     - 目标 `<= fitCols` 时回报 `already_widest`、保持未锁定、不改 PTY、不改 `s.owner`；
     - `immediate: true`（含新接入未锁定 viewer）立刻解锁并 `resize` PTY（含 `s.cli` 下夺取 `s.owner`）；常规无标志申报保持 Spec 006 被动语义（`TestCLIWorkerActiveSize` 通过）；
     - `expandOnly: true`：
       - 无更宽端时解锁、扩宽 PTY（发 `ftSize`）、保留 CLI `s.owner` 并回报 `exited`；
       - 拒绝场景 1（`cur = 200`，请求 `150`）与拒绝场景 2（`cur = 120` 且在线非 owner 申报 `200`，请求 `150`）：均原样保留 `v.locked`/`v.dims`/`s.owner`、不缩 PTY、回报 `enabled`（实际 PTY 分别维持 `200` 与 `120`）；
       - 未锁定 viewer 收到 `expandOnly: true` 按普通被动申报处理、不回 `ftFullWidth`；
     - `decodeResize` / `bridge.go` 按 §4.2 判定表校验所有合法、显式 `false`、冲突组合与旧 `restore` 兼容（同步更新 `bridge_test.go` 新 Worker `ready.fullWidth` 期望，保留旧 Worker `ready` 断言）及 `ftFullWidth` 透传；验证 `ftOutput`/`ftSize`/`ftFullWidth` 队列保序与关停期无 channel panic。
2. **前端单测（`npm --prefix web test`）**：
   - 覆盖 `limpet.full-width` 默认判定（旧键 `'true'`/`'false'` 均重算）、`launchMode` 四模式防循环与 `'locked'` `ready` 复核失败回退、`serverLocked !== mountedLocked` 失活槽三态对账、基于 `.terminal-frame` 边框盒宽与净宽的物理拉宽/列数测算（含 `reqBorderWidth` 拒绝基线更新、排除字号缩小与滚动条显隐误判）、侧栏松手复核，以及旧版无 `ready.fullWidth` Worker 四路径降级。
3. **隔离环境真实浏览器端到端验收**（独立临时 `LIMPET_HOME`，显式传绝对 `SERVER_BIN`，严禁触碰 `~/.limpet` 与 `~/.limpet-dev`）：
   - **桌面最宽端点击**：160 列单开点击「全宽显示」，断言「当前已是最宽终端」提示可见、**原 WebSocket 未关闭且零新增 WebSocket 连接**、按钮 `aria-pressed="false"`；
   - **桌面窄分屏 + 字号隔离 + 侧栏/窗口拉宽自动收敛**：100 列单开点击「全宽显示」展开至 120 列出现横向滚动；在 100 列内调小字号确认不退出且不发 `resize`；拖动侧栏或拉宽窗口至 150 列后自动退出填满视口无黑边、不覆写 `limpet.full-width`，且同连接内再拖窄回 100 列不抖动回环；
   - **手机首次默认开启 + 120 列兜底**：移动端（`< 80` 列）清库首次进入新建会话，默认激活 120 列全宽横滑；
   - **静止备用屏 TUI 右侧列恢复**：200 列 PTY 中运行静止备用屏 TUI 在第 150 列输出标记；手机以 42 列自适应进入（未输入，PTY 保持 200），点击「全宽显示」后在不触发 TUI 任何新输出的前提下横向滚动至第 150 列确认标记立即可见；
   - **离线 160 上限 vs 在线 200 恢复**：独立 PTY 探针验证离线 240 列压窄后点全宽恢复为 160 列；在线 200 列 CLI 保持申报、先经另一端将 PTY 压窄后，手机点全宽恢复到 200 列且 CLI 仍保留原 `owner` 语义；
   - **取消全宽立刻 `resize`**（仅限通告 `ready.fullWidth` 的新 Worker）：手机从全宽点取消，独立 PTY 探针确认未敲任何键即收到 `SIGWINCH` 并收缩至手机窄列数；再点全宽恢复宽屏；
   - **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（显式传绝对 `SERVER_BIN` 与隔离 `LIMPET_HOME`），验证 `S1–S10` 全绿。
4. **人工真机终验**（后续上线后由用户确认）：
   - 手机真机（含 Safari 软键盘收放）验证默认开启全宽横滑、点击取消立刻适配竖屏、再点恢复宽屏；桌面端验证最宽窗口点击弹轻提示无闪烁。

# Spec 023：OSC 52 远端终端剪贴板写入与统一会话信号

- 日期：2026-12-03
- 状态：已实施并上线验收通过（`b9fdf4b`）
- 关联与范围：
  - **前后端轻量联动**（`server/proto.go`、`server/session.go`、`server/workerapp.go`、`server/bridge.go`、`web/src/osc52.ts`、`web/src/components/TerminalView.vue`、`web/src/style.css` 及对应单测）；
  - **最小协议增量、零 SQLite schema 变更**：仅在 worker ↔ server ↔ WebSocket 链路新增一条 `ftLive` / `{"type":"live"}` 实时流起始边界帧（不改 HTTP `/api/term` 字段、不改 SQLite `PRAGMA user_version = 2`、不改 `libghostty-vt` 快照录制格式）；
  - **严格保留既有契约**：保留 [Spec 006](006-2026-11-26-local-cli-attach.md) 的本地环境变量继承（不删除 `DISPLAY`、`WAYLAND_DISPLAY`、`WSL_DISTRO_NAME`、`WSL_INTEROP`、Windows `PATH` 等）、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) 的桌面框选 `Ctrl/Cmd+C`、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 的触控选区复制、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 的后台保活池隔离、OSC 7501 续接查询，以及 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 背景、实查结论与目标

在另一台电脑通过 Limpet PC Web（主要为 Chrome / Edge）操作 WSL2 宿主机上的 CLI 工具执行复制（如 `codex /copy`）时，当前存在两层叠加缺口：

1. **前端未实现 OSC 52 剪贴板写入**：[TerminalView.vue](../../web/src/components/TerminalView.vue) 未注册 OSC 52 处理器，终端发出的 `\x1b]52;c;<base64>\x07` 会被 xterm.js 直接吞掉。
2. **后端新建会话缺少远程终端标识**：经核对本机实际安装的 4 个工具源码/二进制：
   - **`codex 0.172.0`**（核对 `rust-v0.172.0` `clipboard_copy.rs`、`terminal_capabilities.rs`、`clipboard_copy/wsl.rs`、`clipboard_paste/text.rs`）：通过 `SSH_TTY` 或 `SSH_CONNECTION` 判定 SSH 远程会话。在缺少该标识且不在 `tmux` 复用器内的 WSL2 环境下，它落入 `FallbackOsc52` 分支，优先走 Windows 剪贴板写入成功后**不发送 OSC 52**。当同时存在 `SSH_TTY` 与非空 `DISPLAY`（含 `DISPLAY=:0`）时，在非复用器的独立终端路径下，`codex` 将其判为 `forwarded_x11`，复制路径改为先尝试 `arboard`（WSL 原生初始化有 1 秒上限，可能带来路径变化和轻微延迟，并非永久卡死），随后发起终端 OSC 52 转发尝试（若会话继承了外层 `TMUX` / `TMUX_PANE`，仍遵循 `codex` 既有 tmux 复制路由）；同时，`codex` 内部主动读取剪贴板文本（`clipboard_paste/text.rs`）会因 SSH 判定直接返回不可用。**不受影响**：浏览器/终端的标准粘贴注入（含大段粘贴触发 `[+xxx lines]` 的 bracketed paste）以及 WSL 图片粘贴（独立图片读取路径）。
   - **`claude 2.1.288`**：通过 `SSH_CONNECTION || SSH_CLIENT || SSH_TTY` 判定 `isSSH`，为真时主动发出 OSC 52（`\x1b]52;c;...`）。
   - **`opencode 2.3.0`**：通过 OpenTUI `copyToClipboardOSC52` 写 OSC 52，透传 `SSH_TTY` 参与终端能力检测。
   - **`agy 1.5.21`**：内置 BubbleTea OSC 52 写入（其发出的 `?` 查询会被本 Spec 的只写不读红线安全拦截）。
   - 上述 4 个工具的大段文本粘贴折叠（`[+xxx lines]`）均走终端 bracketed paste，不受 `SSH_TTY` 影响。

本 Spec 目标（已确认采用 **方案 A1**，并明确接受本地 CLI 会话中 Codex 主动读文本剪贴板回退失效这一取舍）：

1. **全部新建 Limpet 会话统一暴露真实 `SSH_TTY`**（含 Web 新建与本地 `limpet` CLI 新建），使运行其中的 `codex`、`claude`、`opencode`、`agy`、`vim` 等程序在执行复制命令时主动发出 OSC 52；
2. **建立精确的实时流边界**：确保重连快照、半截 `cont` 续接序列、老版本 worker 与后台保活池会话均不会误触发浏览器剪贴板写入，且不破坏 OSC 7501 续接；
3. **Web 前端安全接管 OSC 52 剪贴板写入**：仅在当前激活且实时有效的前台会话中，安全只写不读、串行防竞态地写入当前浏览器所在设备的系统剪贴板；当页面失焦、隐藏、非 HTTPS 或浏览器拒绝静默写入时，提供不抢焦、不丢内容的一键「点击复制」兜底。

---

## 一、后端契约：`SSH_TTY` 注入与实时流边界

### 1.1 `SSH_TTY` 注入规则（方案 A1）

- 在 `server/session.go` 启动会话 PTY（`startSessionPTY`）时，在 `pty.Open()` 获得从端设备 `slave` 之后、`cmd.Start()` 之前，统一规范化 `cmd.Env` 中的 `SSH_TTY`：
  - 若 `cmd.Env == nil`，先通过 `cmd.Environ()` 获取完整继承环境（保留 Go 基于 `cmd.Dir` 生成的 `PWD` 等变量）；
  - 扫描 `cmd.Env` 中全部 `SSH_TTY=` 条目（兼容 POSIX/Go 重复键“末项生效”规则）：
    - 若存在至少一个**非空** `SSH_TTY=<value>`，保留**最后一个非空**条目，移除其余重复或空的 `SSH_TTY=` 条目；
    - 若不存在任何非空 `SSH_TTY`，移除所有空的 `SSH_TTY=` 条目并追加 `SSH_TTY=<slave.Name()>`（真实 PTY 从端设备路径，如 `/dev/pts/3`）；
  - 最终传给子进程的环境中**有且仅有一个**非空 `SSH_TTY=` 条目。
- 覆盖范围：**全部新建 Limpet 会话**（Web 启动的直启/`systemd-run` 路径与本地 CLI 启动路径均汇聚于 `startSessionPTY`）。既有运行中的老版本 worker 不受影响，新行为仅对升级后新建会话生效。
- **既有变量保真**：不删除 `DISPLAY`、`WAYLAND_DISPLAY`、`WSL_DISTRO_NAME`、`WSL_INTEROP`、`PULSE_SERVER`、`PATH`、`TERM` 等既有变量；不额外注入 `SSH_CONNECTION` 或 `SSH_CLIENT`。

### 1.2 实时流边界（`ftLive`）与 `cont` 半截 OSC 52 防护

- **背景边界**：`libghostty-vt` 的 `formatVT` 不会重建已结束的历史 OSC 52，但若 viewer 重连切点恰好落在一条正在输出的 OSC 52 中间，`s.grid.Continuation()` 会将该未完成前缀放入 `cont` 随 `ftOutput` 补发，随后的实时尾部会补完序列并误触发剪贴板写入。
- **实时流起始边界帧（`ftLive`）**：
  - 在 `server/proto.go` 新增帧类型 `ftLive`（`0x08`，空载荷）；
  - **仅在 `replay=true` 的接入路径（`attach`，涵盖全部 Web 接入与重连）发送 `ftLive`**：`serveViewer` 依次发送 `ftReady` → `out` 快照分片 → `cont`（若有）→ `ftLive`，随后进入实时输出循环；
  - 首个 CLI 启动 viewer（`start`，`replay=false`）**不发送 `ftLive`**，严格保留 [Spec 006](006-2026-11-26-local-cli-attach.md) 约定的 `ftReady → 原始 PTY 输出` 固定帧序；
  - `server/bridge.go` 将 `ftLive` 转发为 WebSocket 文本控制帧 `{"type":"live"}`；
  - `server/terminal.go`（本地 `limpet attach`）安全忽略 `ftLive`。
- **不得全局丢弃 `cont`**：现有 OSC 7501 查询等续接依赖 `cont`，必须完整保留。
- **服务端中和 `cont` 中已明确的半截 OSC 52（无跨帧缓冲）**：
  - 若 `rebuildFor` / `serveViewer` 产出的 `cont` 已以 `\x1b]52;`（或 UTF-8 C1 `\xc2\x9d52;`）开头，仅就地将其前缀改写为无害的未分配私有 OSC 编号（如 `\x1b]7599;`）后再发送给 viewer：外层终端（含本地 `limpet attach`）与 xterm.js 会无声吞掉后续尾部载荷（不在屏幕上打印乱码），且绝不触发剪贴板写入；非 OSC 52 的 `cont`（如 `\x1b]7501;`、CSI）原样保留。
  - **已知边界（拒绝在 `serveViewer` 引入跨切点流式缓冲解析器）**：若切点恰好落在 1–4 字节极短引导符内（如 `\x1b]`、`\x1b]5`、`\x1b]52`，尚未出现 `;`），**Web 端**由 `{"type":"live"}` 边界与 §3.1 脏序列抑制完整拦截；**本地 `limpet attach`**（及老版本 worker）按 Spec 006 既有透传契约原样转发，不在 worker 主输出路径叠加跨帧挂起缓冲，避免引入延迟或干扰 OSC 7501/CSI。
- **老版本 worker 兼容契约**：老版本 worker 既未注入 `SSH_TTY`，也不会发送 `ftLive`；Web 端在未收到 `{"type":"live"}` 前始终保持 OSC 52 禁用，从根源消除老 worker 重连误写。
- **传输限额**：保持既有分片与限额不变（`wsChunk = 64 KiB`、worker 帧上限 `8 MiB`、WS 读限 `1 MiB`、前端高水位 `16 MiB`、continuation `1 MiB`、xterm OSC 缓冲 `10,000,000` 字符），不因本 Spec 放大任何传输限额。

---

## 二、前端契约：OSC 52 解析、校验与信任边界

### 2.1 信任边界（只写不读）

- worker 向所有已接入 viewer 广播实时 PTY 输出；任何进入前台有效会话 PTY 的合法 OSC 52 序列均可请求写入剪贴板（Limpet 无法仅从该转义序列区分其是否源自 `/copy`）。
- **只写不读红线**：Web 端永久拒绝 OSC 52 剪贴板读取查询（`?`），绝不调用 `navigator.clipboard.readText()`，绝不向 PTY 回发任何 OSC 52 应答；worker 也不注册任何剪贴板读取回调。本地 `limpet attach` 的读取权限策略由外层终端自行控制。

### 2.2 解析与校验规则（作用于 xterm.js 归一化后的 OSC 52 数据）

在 `TerminalView.vue` 初始化 xterm.js 时注册 `terminal.parser.registerOscHandler(52, ...)`，处理器始终返回 `true`（消费该序列）。

- **校验对象说明**：规则作用于 `xterm.js` 6.0.0 `EscapeSequenceParser` 归一化并投递给回调的字符串 `<Pc>;<Pd>`（xterm.js 在投递前会按标准跳过部分 C0 控制字符，并在遇到 `BEL` 或 `ESC` 时结束 OSC；本 Spec 不在回调前额外复写完整终端解析器来拒绝异常 ST 尾字节）。
- **拆分与目标过滤（`Pc`）**：
  1. 按**首个** `;` 拆分为 `selection`（`Pc`）与 `payload`（`Pd`）；不含 `;` 直接忽略。
  2. `selection` 仅接受空字符串 `""`，或满足 `/^[cps0-7]+$/` 且包含 `'c'`（如 `c`、`cp`、`pc`）；拒绝仅针对 `p` / `0`–`7` 或含非法字符的目标（如 `foo_c`）。
- **载荷校验（`Pd`）**：
  3. 若 `payload.trim() === '?'`，直接忽略（只写不读）。
  4. 剥离 `payload` 中的 ASCII 空白字符（`[ \t\r\n]`）；结果为空串时忽略（绝不清空用户现有剪贴板）。
  5. 若原始 `payload` 中含后续 `;` 或其他非 Base64 字符，由下列严格 Base64 校验拒绝：
     - 仅允许字符 `[A-Za-z0-9+/]` 与末尾至多 2 个 `=`（禁止中间出现 `=`）；
     - 剥离空白后的总长度 `n` 不得满足 `n % 4 === 1`；
     - 含 `=` 填充时，总长度 `n` **必须**满足 `n % 4 === 0`（拒绝如 `Zg=`、`AA=` 等错误填充）；不含 `=` 填充时允许 `n % 4 ∈ {0, 2, 3}` 并在解码前补齐至 4 的倍数。
  6. **精确解码字节上限（`512 KiB = 524,288` 字节）**：
     - 在调用解码与分配缓冲区**之前**，按有效长度 `n` 与末尾 `=` 数量 `p` 精确计算解码后字节数：
       - 无填充（`p = 0`）：`n % 4 === 0` 为 `(n / 4) * 3`；`n % 4 === 2` 为 `Math.floor(n / 4) * 3 + 1`；`n % 4 === 3` 为 `Math.floor(n / 4) * 3 + 2`；
       - 有填充（`n % 4 === 0, p ∈ {1, 2}`）：`(n / 4) * 3 - p`；
     - 严格拒绝 `bytes === 0 || bytes > 524_288`（`524,288` 通过，`524,289` 拒绝；需注意这是**解码上限**，xterm.js 此前仍按自身 `10,000,000` 字符上限缓冲 OSC）。
  7. **严格 UTF-8 与 BOM 策略**：
     - 解码为 `Uint8Array` 后使用 `new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes)`：
     - 非法 UTF-8 字节序列直接拒绝（不以 `U+FFFD` 静默替换损坏内容）；
     - 开头 UTF-8 BOM（`\uFEFF`）按原样保留，不静默吞掉；
     - 解码得到空字符串时忽略。

---

## 三、前端生命周期门控、串行防竞态与兜底交互

### 3.1 跨队列/跨分片的前台实时门控

由于 WebSocket 到达（`ws.onmessage`）、Limpet 输出 FIFO（`deliver`/`drain`）与 xterm.js 异步解析彼此异步，仅在 `registerOscHandler(52)` 回调瞬间检查 `props.active` 无法防止「后台入队、切回前台才解析」或「跨切换/跨 `live` 分片」污染。门控必须满足以下可观测不变量：

1. **实时且全程前台有效**：一条 OSC 52 仅在其**起始字节至终止字节全程**均在收到 `{"type":"live"}` 之后、且收到各分片时满足 `props.active && !props.authExpired && !props.ended && status.value === 'connected'`，且在回调触发及提交写入瞬间同样满足上述条件时，才允许进入写入流程。
2. **后台与切换零污染（与 xterm 6.0.0 实际解析边界一致）**：
   - 在 `{"type":"live"}` 之前到达的任何前缀（含 `cont` 中 1–4 字节极短前缀），即使尾部在 `live` 之后到达，也必须被抑制；
   - 在后台保活会话（`!props.active`）到达的完整序列或序列前缀，即使在切回前台后才完成 xterm 异步解析或收到尾部，也必须被抑制，绝不触发剪贴板写入或兜底条；
   - **同帧裸 `ESC` 边界与原始输出保真**：与 xterm.js 6.0.0 一致，`ESC`（`0x1b`）既可结束上一条 OSC 又同时开启下一条转义序列；当不合格的旧 OSC 尾部在同帧内以 `BEL`、`ST` 或裸 `ESC` 结束并紧接一条全新的前台实时 `\x1b]52;...` 时，旧序列必须被抑制、紧随其后的新完整序列必须正常生效，同时绝不增删传给终端的原始字节、不破坏 `drain()` 的 `16 MiB` 高水位背压释放。
3. **即时失效与清理**：
   - 以下任一事件发生时，立即置为不可用、递增失效代际、清空待提交队列与待点击兜底条目并清理全部相关定时器：
     - `deactivate()`（切换会话离开当前终端）；
     - `disposeConnection()` 或组件卸载；
     - `finishConnection()` 进入 `reconnecting` / `ended` / `authExpired` / `error`；
     - `props.authExpired` 或 `props.ended` 变为 `true`（**不依赖** `reconnectTimer` 是否存在——即使全局先探测到登录失效而终端 WS 尚未关闭，也必须立刻生效并拒绝新写入与手动点击）。

### 3.2 串行写入、条目绑定与焦点归属

- **失效保证边界**：明确将保护定义在**提交前**与**回调更新**两个时点——承认已提交给浏览器的 `navigator.clipboard.writeText()` 无法被取消且仍可能完成写入；但系统通过以下约束防止并发乱序覆写与旧回调污染：
  1. **页面级 OSC 52 串行提交（跨保活会话共享）**：由于 `App.vue` 会同时挂载多个保活 `TerminalView` 实例，全页面在途最多只允许 **1 次** OSC 52 `writeText()`（含自动写入与手动点击触发的异步写入）；等待期间若当前活跃会话（含切换后的新会话）收到更新的合法自动 OSC 52，**不**并发调用 `writeText()`，只合并保留最新一条待写候选，待在途调用结束后（若对应会话与连接仍有效）再顺序提交最新一条；
  2. **忙时手动点击保护**：若用户点击「点击复制」时全页面恰有另一笔在途异步 `writeText()` 尚未结算，**不**并发提交、**不**将其静默排队至异步结束后执行（防止丢失 WebKit 等浏览器同步用户手势），而是保持当前兜底条目不变，待在途写入完成后由用户再次点击触发；
  3. **条目 ID 绑定**：每个待点击兜底条目分配唯一递增 `entryId`；手动点击复制、点击关闭 `×`、`15s` 超时均严格校验 `entryId` 与当前会话/连接状态，旧回调绝不触发降级写、绝不清理新条目、绝不覆写新提示、绝不恢复焦点；
  4. **统一反馈定时器归属**：OSC 52 的「已复制 / 复制失败」提示与既有触控选区复制共用 `.terminal-copy-feedback` 展示位及统一的反馈定时器归属，后发起的反馈清理前一个定时器，避免互相提前熄灭；
  5. **焦点归属保护**：仅当桌面端（`!coarsePointer.matches`）、无 `<dialog open>` 或非 tooltip `[popover]:popover-open` 打开，且当前 `document.activeElement` 仍属于兜底条内控件（或点击导致按钮刚卸载后焦点落回 `document.body`）时，才将焦点还给 `term.value?.focus()`；若用户期间已将焦点移至 `realtimeInput`、`composerInput`、侧栏或其他控件，绝不抢回焦点。

### 3.3 自动写入、15 秒可见窗口与手势兜底契约

1. **自动写入门控**：
   - 仅当 `document.visibilityState === 'visible'`、`document.hasFocus()` 为真，且 `navigator.clipboard?.writeText` 可用时，尝试自动调用 `navigator.clipboard.writeText(text)`：
     - 成功：清除当前兜底条目，展示「已复制」（`1.2s`，`pointer-events: none` 不抢焦）；
     - 失败（如 `NotAllowedError` / 权限拒绝）：**绝不**在异步回调中调用 `textarea.select()` 抢焦或打断 IME，转入待点击兜底状态。
   - 若页面不可见（`visibilityState !== 'visible'`）、窗口失焦（`!document.hasFocus()`），或 `navigator.clipboard?.writeText` 不可用（例如普通局域网 HTTP 非安全上下文），不尝试静默抢焦，直接转入待点击兜底状态。
2. **待点击兜底条与精确 15 秒可见计时**：
   - 仅在待点击兜底状态存在时渲染，位于 `.terminal-viewport` 顶部居中（与 `.terminal-copy-feedback` 互斥显示），复用现有 `--limpet-control` / `--limpet-line` / `.control` 视觉语言；
   - 文案简洁（不暴露协议/报错术语）：「点击复制」按钮 + 关闭按钮（`×`，`aria-label="关闭复制提示"`），单行紧凑，`360px` 窄屏无横向溢出；
   - **同屏浮层优先级**：当 `<dialog open>` 或非 tooltip `[popover]:popover-open` 打开时隐藏；当触控选区工具条（`.terminal-canvas-toolbar`）激活或双指缩放提示（`.terminal-pinch-size`）显示时保持视觉避让或不重叠遮挡；
   - **精确 15 秒可见窗口**：
     - 页面隐藏期间收到 OSC 52 保留最新条目且**不扣减计时**（隐藏超过 15 秒切回时用户仍能看到完整兜底条）；
     - 首次处于 `visible` 状态时开始 `15s` 倒计时；期间若再次切至 `hidden` 则**暂停计时**，切回 `visible` 时继续走完剩余可见时长；
     - 收到新的合法 OSC 52 替换待复制内容时，重置完整 `15s` 预算。
3. **手动点击「点击复制」手势契约**：
   - 捕获当前 `entryId` 与文本，且立即检查会话有效（`props.active && !props.authExpired && !props.ended && status.value === 'connected'`）：
   - **无 `navigator.clipboard?.writeText`（如非 HTTPS 局域网 HTTP）**：在同步点击调用栈内（不经过任何 `await`）直接调用离屏只读 `<textarea readonly tabindex="-1" inputmode="none">` + `document.execCommand('copy')`（`finally` 移除节点），确保同步用户手势有效；
   - **有 `navigator.clipboard?.writeText`（HTTPS / localhost，含 Chrome、Edge、Safari）**：在点击调用栈内直接调用 `navigator.clipboard.writeText(text)`；若该异步 Promise 仍被拒绝，**不再**在 `await` 之后盲目执行依赖原始手势的 `document.execCommand('copy')`，直接判定失败（校验 `entryId` 仍有效后清除该条目并展示「复制失败」`1.2s`）；
   - 写入成功（校验 `entryId` 与会话仍有效后）：清除兜底条目，展示「已复制」`1.2s`，按 §3.2 焦点归属规则按需恢复桌面终端焦点（移动端不唤起虚拟键盘）。

---

## 四、非目标

- 不支持 OSC 52 **剪贴板读取**（`?` 查询），出于安全红线永久拒绝；
- 不监听宿主机 Windows 剪贴板向浏览器推送；
- 不修改现有 `Ctrl/Cmd+C` 框选复制、触控选区复制与侧栏复制按钮行为；
- 不新增独立设置项或改动 `deploy/install.sh` 的 WSLg 环境变量；
- 不为本 Spec 调大任何 worker/WS/xterm 传输限额。

---

## 五、验收标准

1. **后端单测与 WSL 实测**：
   - `go test -race ./server/...` 全部通过，覆盖：
     - `startSessionPTY` 经直接子进程（非登录 shell）验证：无 `SSH_TTY`、空 `SSH_TTY=`、单个非空 `SSH_TTY`、多条含空/非空重复 `SSH_TTY`（保留最后一个非空且仅留一条）、`cmd.Env == nil`（保留 `PWD` 等继承环境）五种场景；
     - `serveViewer` 与 `bridge.go` 帧序验证：`attach`（`replay=true`）发送 `ftReady` → `out` → `cont` → `ftLive` → 实时 `ftOutput`，`bridge` 对新版 worker 转发 `{"type":"live"}`、对不发 `ftLive` 的旧版 worker 不发 `live`；首个 CLI viewer（`start`，`replay=false`）**不发送 `ftLive`**，既有 CLI 与 OSC 7501 续接回归（`workerapp_test.go`）全部通过；
     - `formatVT` 快照不含历史 OSC 52；`cont` 以 `\x1b]52;` 开头时被就地中和改写（Web 与本地 `attach` 均不触发复制且尾部不污染画面），非 OSC 52 续接原样保留；大载荷（`~100 KB`）OSC 52 经实时输出帧直通完整无截断。
   - 本机 WSL2（`DISPLAY=:0` + `WAYLAND_DISPLAY=wayland-0`，明确标明是否在 `tmux` 复用器外执行）实测：分别走 Web 新建与本地 CLI 启动路径（非复用器独立终端），验证 `codex 0.172.0` 的 `/copy` 能经 OSC 52 送出、大段终端粘贴（bracketed paste）与 WSL 图片粘贴路径不受破坏、核实本地主动文本读取按预期受 SSH 判定约束，并记录本机 `claude`、`opencode`、`agy` 版本与 OSC 52 触发实测结果；验证 `limpet attach` 在支持 OSC 52 的 PTY/外层终端下原始序列透传正常。
2. **前端单测**：
   - `npm --prefix web test` 覆盖 `web/src/osc52.ts` 全边界：目标 `""`/`c`/`cp`（通过）与 `p`/`0`/`foo_c`（拒绝）；`?` 读取查询（拒绝）；空载荷（拒绝）；`Zg=` / 中间 `=` / 含第二 `;` / 长度 `4n+1`（拒绝）；同长度 `699,052` 字符正负对照（带一个 `=` 解码为 `524,288` 字节通过，无填充解码为 `524,289` 字节拒绝）及带填充超限（`699,056` 字符带 `==` 解码为 `524,290` 字节拒绝）；坏 UTF-8 字节（拒绝）；开头 UTF-8 BOM（原样保留）；中文、Emoji、折行 Base64；以及实际 `xterm.js` 分片 `write()` 与裸 `ESC` 结束旧 OSC 并紧接新 OSC 52 的集成测试。
3. **隔离环境端到端 Playwright 专项与 `S1–S10` 回归**：
   - 新建会话进程内 `SSH_TTY` 为非空 `/dev/pts/...`；
   - **实时写入**：激活且聚焦会话输出中文/Emoji 与 `~100 KB` 大载荷 OSC 52（BEL 与 ST 两种形态），验证剪贴板逐字一致且显示「已复制」；
   - **重连半截 `cont` 防误写（Web + 本地 `attach`）**：
     - Web 路径分别测试：① 切点前发 `\x1b]52;c;SGVs` → 刷新页面并**重新点开该会话**触发真实接入 → 发尾部 `bG8=\x07`；② 切点前发极短前缀 `\x1b]` → 刷新并重新点开该会话 → 发真实完整尾部 `52;c;SGVsbG8=\x07`；两组均断言 **0 次写入、0 次兜底条**，随后各自再发一条完整实时序列 `\x1b]52;c;T0s=\x07` 正对照断言写入 `"OK"`；
     - 本地 `attach` / Go 协议测试覆盖切点前 `\x1b]52;c;SGVs` 接回后发 `bG8=\x07` 断言输出流不含有效 OSC 52，随后发完整实时 OSC 52 断言原样透传；
   - **后台、积压、跨切换与同帧裸 `ESC` 门控**：后台保活会话在积压或后台收到完整 OSC 52 / 未终止前缀，切回前台后发尾部并在**同一帧内**以裸 `ESC` 结束旧序列并紧接新 `\x1b]52;c;T0s=\x07`，断言旧序列 0 次写入、新序列成功写入 `"OK"`；全局先进入 `authExpired` 而终端 WS 尚未关闭时收到 OSC 52 断言 **0 次写入、已有兜底条立即消失**；
   - **页面级跨会话串行与忙时点击、焦点归属**：控制异步 `writeText` 完成顺序：① 会话 A 自动写入在途时切到会话 B 并收到 B 的 OSC 52，验证不并发提交且最终剪贴板为 B；② 在途写入期间点击另一兜底条「点击复制」，验证条目保持不丢失且不排队在异步后丢手势，空闲后再次点击成功；③ 手动点击 A 在途时到达 B，旧回调不降级不覆写，且焦点在输入框时不被抢回终端；
   - **15 秒隐藏保活与四种兜底路径**：① 隐藏态收到 OSC 52 且隐藏超 `15s` 后切回可见，兜底条仍在且完整保留 `15s` 并可点复制；② 自动 `writeText` 拒绝后点击「点击复制」成功；③ 删除 `navigator.clipboard` 模拟非 HTTPS 局域网 HTTP，自动路径不抢焦弹兜底条、点击同步经 textarea 成功复制；④ 手动点击 `writeText` 仍拒绝时显示「复制失败」且不触发 `execCommand`；
   - **安全红线**：发送 `\x1b]52;c;?\x07`，断言 `clipboard.readText` 零调用且 PTY 零回包；
   - **双主题 × 多视口与同屏浮层冲突实拍**：深/浅主题 × 桌面 `1280×800` 与窄屏移动 `360×800`，包含顶部行选区工具条同屏与打开弹层隐藏兜底条场景，量化断言零横向溢出；
   - `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全绿回归。

# Spec 023：OSC 52 远端终端剪贴板写入与统一会话信号

- 日期：2026-12-03
- 状态：草稿（待静态工程审计）
- 关联与范围：
  - **前后端轻量联动**（`server/session.go`、`web/src/osc52.ts`、`web/src/components/TerminalView.vue`、`web/src/style.css` 及对应单测）；
  - **零协议变更、零 SQLite schema 变更**：不新增 HTTP/WS 字段或控制帧，SQLite 保持 `PRAGMA user_version = 2`，不改动 `libghostty-vt` 快照录制格式；
  - **严格保留既有契约**：保留 [Spec 006](006-2026-11-26-local-cli-attach.md) 的本地环境变量继承（不删除 `DISPLAY`、`WAYLAND_DISPLAY`、`WSL_DISTRO_NAME`、`WSL_INTEROP`、Windows `PATH` 等）、[Spec 008](008-2026-11-28-xtermjs-webgl-frontend.md) 的桌面框选 `Ctrl/Cmd+C`、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 的触控选区复制、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 的后台保活池隔离，以及 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 背景与目标

在另一台电脑通过 Limpet PC Web（主要为 Chrome / Edge）操作 WSL2 宿主机上的 `codex`（及 `claude`、`agy` 等 CLI）执行 `/copy` 时，当前存在两层叠加缺口：

1. **后端会话缺少远程终端标识**：`codex 0.172.0`（及 `claude`、`agy`）依赖 `SSH_TTY` / `SSH_CONNECTION` 判定是否需要向终端发送 OSC 52；在缺少该标识的 WSL2 环境下，`codex` 落入 `FallbackOsc52` 分支，写入宿主机 Windows 剪贴板成功后**根本不发送 OSC 52**。
2. **前端未实现 OSC 52 剪贴板写入**：[TerminalView.vue](../../web/src/components/TerminalView.vue) 未注册 OSC 52 处理器，终端发出的 `\x1b]52;c;<base64>\x07` 会被 xterm.js 直接忽略。

本 Spec 目标：

1. **全部新建 Limpet 会话统一暴露 `SSH_TTY`**（含 Web 新建与本地 `limpet` CLI 新建），使运行其中的 `codex`、`claude`、`agy`、`vim` 等程序在执行复制命令时主动发出标准 OSC 52 序列；
2. **Web 前端安全接管 OSC 52 剪贴板写入**：在当前激活的终端会话收到有效 OSC 52 写入请求时，直接写入当前浏览器所在设备的系统剪贴板并给出轻反馈；当浏览器因失焦、非 HTTPS 上下文或用户激活过期拒绝静默写入时，提供不抢焦、不丢内容的一键「点击复制」兜底；
3. **跨客户端兼容**：在另一台 PC 的 Chrome/Edge、宿主机本地浏览器、手机浏览器及宿主机支持 OSC 52 的本地终端（如 Windows Terminal 经 `limpet attach`）下，均能稳定将 `/copy` 结果送到当前操作设备的剪贴板。

---

## 一、后端契约：新建会话注入 `SSH_TTY`

### 1.1 注入时机与取值

- 在 `server/session.go` 启动会话 PTY（`startSessionPTY`）时，在 `pty.Open()` 获得从端设备 `slave` 之后、`cmd.Start()` 之前，检查 `cmd.Env` 中的 `SSH_TTY`：
  - 若 `cmd.Env` 为 `nil`，先复制 `os.Environ()`，绝不丢失既有进程环境；
  - 若 `cmd.Env` 中**已存在非空** `SSH_TTY=<value>`（例如用户本身已在外部 SSH 会话里执行 `limpet`），**原样保留**，不覆盖；
  - 若 `SSH_TTY` **缺失或为空字符串**（`SSH_TTY=`），将其设置为当前 PTY 从端设备路径 `SSH_TTY=<slave.Name()>`（如 `/dev/pts/3`，若原存在空的 `SSH_TTY=` 条目则原地替换或去除重复空项，保证子进程 `os.Getenv("SSH_TTY")` 返回真实设备路径）。
- 覆盖范围（已确认采用方案 A1）：**全部新建 Limpet 会话**统一生效，包括：
  - Web 新建会话（`POST /api/term`）；
  - 本地 CLI 新建会话（`limpet` / `limpet <cmd>`）。
- **既有运行中的老版本 worker**：环境变量在进程启动时固定，升级重启 server 后不重启老 worker；新行为仅对升级后新建会话生效。

### 1.2 既有环境变量与快照不变量

- **不移除任何既有环境变量**：`DISPLAY`、`WAYLAND_DISPLAY`、`WSL_DISTRO_NAME`、`WSL_INTEROP`、`PULSE_SERVER`、`PATH`、`TERM` 等保持现状，不破坏 WSLg、图片粘贴与 Windows 互操作命令。
- **不新增 `SSH_CONNECTION` / `SSH_CLIENT`**：仅注入真实对应的 `SSH_TTY=<slave.Name()>`（已核对 `codex`、`claude`、`agy` 均识别 `SSH_TTY`）。
- **重连快照不回放历史 OSC 52**：须由单元测试锁定 `libghostty-vt` 的 `formatVT` 输出不包含历史喂入的 OSC 52 序列，确保刷新页面或断线重连不会将历史剪贴板内容重新写入用户剪贴板。
- **实时流透传不截断**：PTY 输出流与 `altFilter` 保持 OSC 字符串体完整透传（BEL `\x07` 与 ST `\x1b\\` 均支持），不新增截断或改写。

---

## 二、前端契约：OSC 52 解析与安全边界

### 2.1 解析与校验规则（纯函数模块）

在 `TerminalView.vue` 的 xterm.js 实例初始化时注册 `terminal.parser.registerOscHandler(52, ...)`，处理器始终返回 `true`（消费该序列，避免泄漏到默认处理）。对传入的 `<Pc>;<Pd>` 数据按以下规则解析：

1. **格式拆分**：按**首个** `;` 拆分为选择目标 `selection`（`Pc`）与载荷 `payload`（`Pd`）；不含 `;` 时静默忽略。
2. **目标过滤（仅系统剪贴板）**：仅接受 `selection === ''` 或 `selection.includes('c')`（如 `c`、`cp`、`pc`）；仅针对 `p`（X11 primary）或 `0`–`7`（cut buffer）的请求静默忽略，避免鼠标划选类序列误覆写系统剪贴板。
3. **只写不读（安全红线）**：若 `payload.trim() === '?'`（剪贴板读取查询），**必须直接忽略**——绝不读取 `navigator.clipboard.readText()`，绝不向 PTY 回发任何 OSC 52 应答。
4. **空白载荷保护**：剥离载荷中的 ASCII 空白字符（`\r`、`\n`、空格、`\t`）后若为空串，静默忽略——**绝不**因空写或探测清空用户现有剪贴板。
5. **载荷体积上限**：
   - 在 Base64 解码前先做长度上限拦截，解码后的 UTF-8 原始字节数上限为 **512 KiB（`524,288` 字节）**（覆盖 `codex` `100,000` 字节上限并保留充足余量，同时防止恶意超大 OSC 52 触发前端内存峰值）；超限载荷静默忽略。
6. **Base64 与 UTF-8 解码**：
   - 校验剥离空白后的字符串仅含合法 Base64 字符（`^[A-Za-z0-9+/]*={0,2}$`）且长度不为 `4n + 1`；对合法无 `=` 填充的 `4n + 2` / `4n + 3` 载荷补齐 `=` 后解码；非法 Base64 静默忽略；
   - 必须转为字节数组后通过 `TextDecoder('utf-8')` 解码，保证中文、Emoji 等多字节 UTF-8 文本无损还原（严禁直接把 `atob()` 的 Latin-1 字符串写入剪贴板）；
   - 解码结果为空串时静默忽略。

---

## 三、前端执行、生命周期与浏览器兜底交互

### 3.1 触发门控与并发序保护

- **仅当前激活且已连接的实时会话生效**：
  - 当 `!props.active`（[Spec 016](016-2026-12-01-session-keepalive-pool.md) 后台保活池中的非活跃会话）、组件已卸载、连接已替换（`connection !== current || current.generation !== gen`）或 `status.value !== 'connected'` 时，**直接忽略 OSC 52**，绝不让后台会话改写剪贴板或挂出提示。
- **单调序号防旧回调覆写**：
  - 每次接纳有效 OSC 52 写入时递增单调序号 `seq`；异步剪贴板写入完成或失败回调必须校验序号仍为最新且当前会话仍处于激活与同一连接，否则丢弃回调结果。
- **状态清理**：
  - 在 `deactivate()`、`disposeConnection()`、组件卸载、以及会话进入 `ended` / `authExpired` 时，立即递增失效序号并清除任何待点击的兜底文本、隐藏兜底条、清理定时器。

### 3.2 自动写入与一键兜底

1. **自动写入路径（页面可见时）**：
   - 当 `document.visibilityState === 'visible'` 且 `navigator.clipboard?.writeText` 可用时，异步调用 `navigator.clipboard.writeText(text)`：
     - **写入成功**：清除已有兜底条，复用既有 `.terminal-copy-feedback` 展示轻提示「已复制」（约 `1.2s` 后自动消退，保持 `pointer-events: none` 不抢焦）。
     - **写入被拒绝**（例如 `NotAllowedError`：窗口短暂失焦、用户激活超时、权限被拒）或 `navigator.clipboard?.writeText` 不可用（例如局域网非 HTTPS 上下文）：**绝不**在异步回调中擅自创建离屏 `<textarea>` 抢占焦点或打断 IME，而是进入**待点击兜底状态**。
2. **页面隐藏时的兜底**：
   - 若收到 OSC 52 时 `props.active` 为真但 `document.visibilityState !== 'visible'`（例如刚敲完 `/copy` 回车就切走了浏览器标签页），不调用 `writeText`，直接进入**待点击兜底状态**，等用户切回标签页时可一键完成复制。
3. **待点击兜底条（仅在自动写入未完成时出现）**：
   - 位于 `.terminal-viewport` 顶部居中浮层位置（与 `.terminal-copy-feedback` 互斥显示，同处视觉层级，复现现有 `--limpet-control` / `--limpet-line` / `.control` 设计语言）；
   - 文案简洁，不暴露任何协议/报错术语：含「点击复制」按钮与关闭按钮（`×`，`aria-label="关闭复制提示"`），单行紧凑、在 `360px` 窄屏下无横向溢出；
   - 当任意 `<dialog open>` 或非 tooltip 的 `[popover]:popover-open` 打开时自动隐藏（与 `.terminal-canvas-toolbar` 一致）；
   - **自动消退**：默认 `15s` 无操作后自动清除待复制文本并隐藏（页面在隐藏态挂起兜底时，待回到可见态后至少保留完整兜底窗口或自挂起起 `15s` 内有效；若再次收到新的 OSC 52，则以最新文本替换并重置计时）；
   - **点击「点击复制」**：在同步用户手势内优先调用 `navigator.clipboard?.writeText(text)`，不可用或失败时降级使用离屏只读 `<textarea>`（`readOnly`、`tabIndex=-1`、`inputMode="none"`，`finally` 移除）执行 `document.execCommand('copy')`；
     - 成功后立即清除兜底条、展示「已复制」（`1.2s`），桌面端在无弹层打开时将焦点还给终端（`term.value?.focus()`），移动端不额外唤起虚拟键盘；
     - 若手动点击仍失败，清除兜底条并展示「复制失败」（`1.2s`）。

---

## 四、非目标

- 不支持 OSC 52 **剪贴板读取**（`?` 查询），出于安全边界永久拒绝；
- 不监听宿主机 Windows 剪贴板向浏览器推送；
- 不修改现有 `Ctrl/Cmd+C` 框选复制、触控选区复制与侧栏复制按钮的行为；
- 不新增独立设置项或修改 `deploy/install.sh` 的 WSLg 环境变量。

---

## 五、验收标准

1. **后端与 WSL 实证**：
   - `go test -race ./server/...` 全部通过，新增测试覆盖：
     - `startSessionPTY` 在无 `SSH_TTY` 和空 `SSH_TTY=` 时均向子进程注入真实从端路径（`/dev/pts/...`），且保留已存在的非空 `SSH_TTY` 与其他环境变量（含 `cmd.Env == nil` 场景）；
     - `libghostty-vt` `formatVT` 快照不回放历史喂入的 OSC 52；
     - `altFilter` 与实时流完整透传跨分片的大尺寸 OSC 52（BEL 与 ST 两种终止符）。
   - 在本机 WSL2（`DISPLAY=:0` + `WAYLAND_DISPLAY=wayland-0`）环境下验证带 `SSH_TTY` 启动的新会话不破坏既有 shell / WSLg 能力，且确认 `codex` 在该环境下执行复制链路不卡死并能发出 OSC 52（若发现 `DISPLAY=:0` 导致 `codex` X11 `arboard` 阻塞，须立即上报而非静默绕过）。
2. **前端单测**：
   - 覆盖 OSC 52 纯解析函数全边界：标准 `c;` / 空目标 `;` / `cp;`、多字节 UTF-8（中文与 Emoji）、含换行折行的 Base64、无 `=` 填充 Base64、跨分片大文本（如 `100 KB`）；拒绝 `?` 读取查询、拒绝 `p;` / `0;` 非剪贴板目标、拒绝空载荷、拒绝超 `512 KiB` 载荷、拒绝非法 Base64。
3. **隔离环境端到端 Playwright 验证与双主题实拍**：
   - 在独立临时 `LIMPET_HOME` 与内嵌构建二进制下，模拟真实终端输出 OSC 52（含中文多行与 `~100 KB` 大载荷）：
     - 激活会话在剪贴板权限允许时自动写入浏览器剪贴板并展示「已复制」，确认粘贴内容与原文逐字一致；
     - 注入 `navigator.clipboard.writeText` 拒绝（模拟失焦 / 权限拦截）后，验证不抢焦、不静默丢弃、弹出兜底条，点击「点击复制」成功写入剪贴板并恢复「已复制」；点击 `×` 可关闭；
     - 发送 `\x1b]52;c;?\x07` 读取查询，验证既不调用 `clipboard.readText()` 也不向 PTY 发送任何回包；
     - 在保活池切到另一会话后向后台会话发送 OSC 52，验证后台会话**不**改写剪贴板也不弹兜底条；
     - 刷新页面重连后，验证历史已发过的 OSC 52 不会被重复写入剪贴板；
     - 覆盖深/浅双主题 × 桌面（`1280×800`）与窄屏移动（`360×800`）的兜底条与「已复制」轻提示实拍截图，确认无溢出、无遮挡、对比度清晰；
   - 跑通 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全绿回归。

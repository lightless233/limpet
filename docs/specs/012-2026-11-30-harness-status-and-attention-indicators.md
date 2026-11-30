# Spec 012：AI Harness（agy / codex）状态识别、侧边栏显眼动效与标签页未读提醒

- 日期：2026-11-30
- 状态：已修订（按首轮 GPT 评审收口，待复审）
- 来源与前置实证：基于本轮只读实机探测、依赖源码核查与评审复核，各外部契约的实证边界如下：
  - **已实证（`codex` 0.172.0）**：在剥离 `TERM_PROGRAM`、`GHOSTTY_RESOURCES_DIR` 等环境变量、仅保留 `TERM=xterm-256color` 的纯 PTY 下默认发出 OSC 7501 完整生命周期：`state=idle:app=codex` → 启动初始化约 20ms 的 `working → idle` 短暂抖动 → 提交任务后 `state=working:app=codex` → 本轮正常完成后 `state=done:app=codex`（`Ctrl+C` 中断回 `idle` 而非 `done`）；发送 Focus-In `\x1b[I` 不清 `done`，用户按键后切回 `idle`；正常退出发 `\x1b]7501;state=clear\x1b\`。实测在 `TERM=xterm-256color` 下 `\x1b[13;2u` 与 `\x1b\r` 均能插入换行而不提交（`\x1b[27;2;13~` 与 `\n` 被忽略）。
  - **已实证（`agy` 1.5.20）**：启动时发 `\x1b]7501;?\x07` 主动探测终端能力，收到 `libghostty` 协议应答后立刻开始上报 OSC 7501（`app=antigravity`，BEL `\x07` 结尾，如 `state=blocked:kind=auth:app=antigravity:msg=...`），但部分退出路径（如登录屏 `Ctrl+C`）仅发 `state=idle:app=antigravity` 而非 `state=clear`；启动发送 `\x1b[>4m\x1b[>4;2m\x1b[>5u`，内置键位支持 `shift+enter`（`\x1b[13;2u`）与 `alt+enter`（`\x1b\r`）换行。
  - **已实证（Shell 内手动启动进程识别）**：在交互式 Shell（`bash`）PTY 内手动启动 `agy` 或 `codex` 时，通过 PTY 前台进程组（`TIOCGPGRP`）与 `/proc/<pid>/comm` 可稳定识别 `agy` 与 `codex`。
  - **已实证（`libghostty` 与 Vim / xterm.js 行为边界）**：
    - `go.mitchellh.com/libghostty@v0.0.0-20261123035439-5bbe1d0d0990` 已内置 `WithProgramStatus`（兼容 BEL 与 ST 结尾、自动 base64 解码 `msg`、自动经 `WritePty` 回复 `7501;?` 查询）与 `WithSemanticPrompt`（OSC 133）；
    - 本机 `libghostty` 的 `FormatterExtraKittyKeyboard` 在重连重建时只输出非零栈顶（`CSI = flags ; 1 u`）而不还原完整栈，且其 `CSI ! p`（DECSTR 软复位）保留 Kitty 栈；
    - 独立 PTY 实测确认：在 Vim 插入模式下发送 `\x1b\r` 会退回普通模式并吞掉后续字符；因此本 Spec **不**在前端模拟 Kitty 键盘栈，也不对全局终端启用 `Shift + Enter` 改写，而是基于已识别的前台 `harness` 精确注入 `\x1b[13;2u`。
  - **已实证（静默刷新误触发旋转动画）**：[sessions.ts](file:///home/lightless/program/limpet/web/src/sessions.ts) 将防并发标与刷新按钮视觉态耦合在同一个 `refreshing` 上，导致每 5 秒静默轮询与切会话自动拉取触发手动刷新按钮旋转与禁用。
  - **未实证外部契约（须在隔离实机验收阶段核实）**：
    - 受限于沙盒断网且未复用用户真实登录态，`agy` 登录后完整对话轮次的 `working → done`、真实 `error`、正常退出 OSC 7501 序列及真实 `agy` 内 `Shift + Enter` 换行尚未现场实测，须在 U4 隔离开发环境中以真实登录态实测补验（缺失登录态时须显式标为未完成）；
    - 本期按协议实现裸 `?`（如 `\x1b]7501;?\x07`）与拆帧 ST 查询应答剥离，针对非 `agy` 已知变体（如程序紧跟 `CSI c` 探测等）在 U1 单测覆盖；
    - U4 中对 `codex` 的 `Shift + Enter` 需分别验证「前端发出 `\x1b[13;2u` 字节」与「真实 `codex` CLI 多行插入行为」。
- 关联：
  - 不修改既有 `/api/ws/term/{id}` 终端数据帧协议（[Spec 003](003-2026-11-23-libghostty-worker-host.md)、[Spec 004](004-2026-11-23-multi-view-session.md)、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md)）；
  - 不修改 [Spec 011](011-2026-11-28-snapshot-history-recording.md) 的稳态快照历史录制格式与调度契约；
  - 保持旧版 `worker` 升级过渡期兼容：未携带新字段的旧版 `worker` 在升级期间仍被正常列表、连接与使用，前端按普通无状态会话平滑降级。

## 目标

1. **准确识别 Harness 身份**：识别任意会话当前正在运行 `agy` 还是 `codex`，既覆盖预设或 CLI 直接启动，也覆盖在普通 Shell 内手动启动与退出后恢复。
2. **精准感知四类状态**：基于原生 OSC 7501 协议结合低频前台进程检查，识别并同步展示 `working`（工作中）、`done`（已完成）、`blocked`（待处理：等审批 / 等回复 / 等登录）与 `error`（出错），以及平静待命的 `idle`。
3. **实时推送与侧边栏显眼动效**：突破现有 5 秒可见期轮询延迟，通过全局事件流实时同步状态与自然退出；在侧边栏会话行与移动端快速切换器中提供清晰醒目、明暗主题一致且尊重 `prefers-reduced-motion` 的视觉动效与状态标识。
4. **标签页全局未读提醒与消退**：任一会话进入未查看的关注态（`done` / `blocked` / `error`）时，在浏览器标签页标题开头显示 `(x) Limpet` 并在 favicon 叠加小红点；用户点进对应会话、正在前台查看或切回正在查看的前台会话后，对应数字与红点立即消退。
5. **关联交互体验修复**：修复侧边栏后台静默刷新误触手动刷新按钮旋转与禁用，以及修复网页端在 `agy` / `codex` 会话中按 `Shift + Enter` 换行（不误伤普通 Shell、Vim 与 IME 组合输入）。

## 一、Harness 识别与 OSC 7501 协议契约（Worker 侧）

### 1.1 Harness 规范化映射与展示边界

- 保留会话既有 `cmd` 字段原义（始终代表会话启动命令，如 `zsh`、`codex`、`agy`）。
- OSC 7501 上报的 `app` 字段仅作为展示提示（allowlist 本身不证明宿主机进程真实身份），按以下规则归一化 `harness`：
  - `app` 为 `"antigravity"` 或 `"agy"`（忽略大小写及首尾空白），或经前台进程确认 `comm` 为 `"agy"` → `harness = "agy"`；
  - `app` 为 `"codex"`（忽略大小写及首尾空白），或经前台进程确认 `comm` 为 `"codex"` → `harness = "codex"`；
  - 其他未知 `app` 值**不得**写入 `harness` 字段（防止不可信终端输出伪造或劫持 `agy` / `codex` 徽标）；若普通程序（非 `agy` / `codex`）主动发送合规 OSC 7501 序列，允许解析其结构化状态用于展示，并在退出回到 Shell 时自动清空。

### 1.2 OSC 7501 探测应答与去重契约

- 仅对主网格 `grid` 注册 `libghostty.WithProgramStatus` 与 `libghostty.WithSemanticPrompt`；`shadow` 影子网格**不**注册上述回调，避免备用屏/主屏切换时重复触发或重复应答。
- **Worker 独立高优代答 `7501;?`**：
  - 当 `WritePty` 回调产出以 `\x1b]7501;` 开头的能力探测应答（`\x1b]7501;?:states=...`）时，**无论是否存在活跃 viewer，worker 均须通过独立高优写队列/通道直接写回 PTY**，不得与既有的 64 槽普通查询队列（`queryQueue`）争槽而被丢包，也不得被 `hasLiveViewer()` 抑制（浏览器端 `@xterm/xterm` 不认识 OSC 7501）；
  - **不**拦截、**不**重排既有 `CSI c`（DA）查询及应答。
- **Viewer 输入路径精准去重与防误抢占**：
  - 每次向 viewer 下发数据（含实时流，或经 `rebuildFor` 后首次进入实时阶段）若包含 OSC 7501 查询（如 `\x1b]7501;?` 伴随 BEL `\x07` 或 ST `\x1b\\`），为该会话开启一个短效能力回包期待窗口（如 `2s`）；
  - 在 `readViewer` 写入 PTY 前，仅在该期待窗口内对**能力探测回包格式 `\x1b]7501;?...`（BEL `\x07` 或 ST `\x1b\\` 结尾，兼容裸 `?` 及 `?:...` 变体）**执行有界候选缓冲剥离（每 viewer 独立维护上限 `128B` 的候选缓冲，允许同一条应答跨多次 `Read` 甚至在 `ESC` 与 `\` 之间拆帧；一旦失配或溢出立即按原字节序完整释放并透传，非窗口期不缓冲也不做宽泛 `7501;` 匹配，避免误伤粘贴或命令回显）；
  - **先执行剥离，再对剥离后剩余字节调用 `isTerminalReportOnly` 判定是否晋升 `owner` / 触发 `resize`**：仅含能力回包（或加上其余终端自动报告）的输入不得晋升 `owner`，回包中夹带真实按键时剥掉回包、仅保留按键入 PTY 并正常触发输入者逻辑；
  - worker 仍将程序输出流中的 `\x1b]7501;state=...` 状态上报序列原样透传给所有已接入的 viewer，保留本地原生终端的原生标签页状态指示体验。

### 1.3 OSC 7501 记录表与状态聚合

- worker 的状态协程遵循 OSC 7501 规范维护按 `ID` 索引的记录表：
  - 上限 `256` 条记录；超出上限时淘汰最近最少更新（LRU）的记录；
  - `ID == ""` 表示根记录；收到同一 `ID` 的新上报时**整条替换**该记录（新上报未携带的字段一律清空，不沿用旧值）；
  - 子记录（如 `"build/test"`）若 `App` 为空，在聚合计算时向上动态继承最近父级记录（含根记录）的 `App`；
  - 收到 `state=clear` 时，清除目标 `ID` 及所有 `<ID>/...` 嵌套子记录；`ID == ""` 时清空整张记录表；终端执行全复位（`ESC c`）时由 `libghostty` 触发空 `ID` clear。
- **会话级对外状态聚合**：从当前存活记录中按优先级 **`blocked > working > error > done > idle`** 选出代表状态（同优先级取更新序号最新者）：
  - 若记录表非空，对外输出该聚合状态；
  - 若记录表为空，但检测到当前前台 harness 为 `"agy"` 或 `"codex"`（含启动预设为 `agy`/`codex` 或 Shell 内手启尚未发出首次 OSC 7501），对外输出 `harness = "agy" | "codex"` 且 `status = { state: "idle" }`；
  - 若记录表为空且无前台 harness，对外输出 `harness = ""`、`status = nil`。
- **出站快照字段规则**：
  - `Title` 字段**不**写入对外公开载荷；
  - `progress` 在 Go 结构中使用 `*int` 表示（仅 `0..100` 有效时携带，`nil` 表示未上报，从而严格区分 `0%` 与缺省）；
  - `updatedAt`（Unix 毫秒时间戳）在对外快照实际发生变更并生效时赋值，**不**参与内容等值比较。

### 1.4 不可信文本安全净化

- `ProgramStatus` 中的 `Message` 来自子进程输出，属于不可信输入：
  - 服务端在存入对外状态前须剥离所有不可见格式字符与双向文本控制字符（Unicode `Cf` 类别，含 `U+061C`、`U+200E..U+200F`、`U+202A..U+202E`、`U+2066..U+2069` 等）及残余控制符；
  - 将换行、制表与连续空白折叠为单个空格并去首尾空白，按 Unicode 码点（rune）截断至最多 `120` 字符（超出附加 `…`）；
  - 前端仅允许通过文本插值或元素属性（如 `title`）纯文本渲染，禁止 HTML 注入（`v-html`），且**禁止**将 `message` / `title` 拼接到 `document.title` 中。

### 1.5 `working` 短抖动防抖、快轮次与终态直通

- **原始轮次号 `turnGen`**：每当原始（未防抖）聚合状态进入 `working` 时递增内部 `turnGen`。即使上一轮已发布 `done`，新一轮 `working` 在 `200ms` 防抖窗口内立刻变成内容完全相同的 `done`，状态协程也因 `turnGen` 已推进而识别为新一轮完成，照常推进未读提醒序号。
- **`working` 启动防抖（默认 `200ms`，可注入单测）**：
  - 当对外状态非 `working` 而原始聚合进入 `working` 时，启动 `200ms` 防抖定时器；
  - 若在 `200ms` 窗口内回到 `idle` 或状态被清空，取消定时器，**不**对外发布该次短暂 `working`（滤除 `codex` 启动期 ~20ms 抖动）；
  - 若在 `200ms` 窗口内跃迁为 `done`、`blocked` 或 `error`，立即取消 `working` 定时器并**跳过防抖直接提交**出站快照；
  - `done`、`blocked`、`error` 以及从已发布 `working` 回到 `idle` / 清空均不经过 `working` 防抖直接提交（注：跨进程 `server.sock` 上报为异步单飞合并发送，只承诺不人为加防抖延迟，并发更新会合并为最新快照）。

### 1.6 前台进程组识别与脏状态兜底清理

- 为支持无 OSC 133 集成的普通 Shell 内手动启停 `agy` / `codex`，并兜底处理 `agy` 退出仅发 `idle` 不发 `clear` 或子进程被 `SIGKILL` 强杀的情况：
  - **独立低频驱动**：当会话主进程是交互式 Shell（`zsh` / `bash` / `sh` / `dash` / `ksh` / `fish`）且满足任一活跃条件（当前存在 `harness`、存在非空状态记录、存在待识别包装进程、或近期刚产生过 PTY 输出）时，由状态协程按低频周期（默认 `1s`，可注入单测）主动执行一次 `TIOCGPGRP` 前台进程组检查，不依赖浏览器 HTTP 轮询或 OSC 133；纯空闲无 harness 的 Shell 会话不启周期检查，CPU 开销为零；
  - **按条件增量查 `/proc`**：仅当以下任一条件满足时才读取 `/proc`：
    1. `pgrp` 发生变化；
    2. 当前已识别出的追踪 PID（如同 PGID 内的 `codex` 子进程）存活检查失败（单次 `os.Stat("/proc/<pid>")`）或进程已替换；
    3. 当前 `pgrp` 主进程属于需二次解析的包装器（如 `node`）且尚未确认或待复核子进程。
  - 查询时同时检查 `/proc/<pgrp>/comm` 与同进程组成员，覆盖如 `node` 与 `codex` 共享 PGID 时子进程晚启动或先退出的场景；若状态协程在处理异步检查结果前发现更晚的 PTY/OSC 事件或前台切走，**丢弃已过时的检查结果**；
  - **有意裁剪 OSC 7501 跨提示符保留建议**：OSC 7501 规范允许短命命令行工具在退回 Shell 提示符后保留 `done`/`error` 记录，但 Limpet 面向长驻 coding agent（`agy` / `codex`），退回交互式 Shell 提示符代表用户已退出该 agent 会话。因此，当经 `TIOCGPGRP` + `/proc` 复核确认前台已回到交互式 Shell（包括在 `SemanticPromptStart` 时触发一次立即复核）时，**一律清空当前 `harness`、取消待发布 `working` 定时器并清空全部状态记录（含 `done` / `error` / `idle`）**，干净恢复为普通 Shell 会话。

### 1.7 双单调序号与严格无阻塞并发边界

- 每个 worker 维护两个严格单调递增序号（初始 `0`）：
  1. **`statusSeq uint64`（同步版本号）**：每次对外可见快照（`harness`、`state`、`kind`、节流后的 `progress`、`message` 或清空为 `nil`）发生变化，或新一轮完成发生时递增。用于 Worker → Server → Web 全链路防乱序合并；
  2. **`attentionSeq uint64`（提醒版本号）**：仅在产生**新待关注事件**时递增——即：
     - 新的 `done`（含因 `turnGen` 推进产生的同内容快轮次 `done`）；
     - 新的 `blocked`，或 `blocked` 状态下 `kind` / 净化后 `message` 发生变化；
     - 新的 `error`（含 `message` 变化）。
     - 同一 `working` 期间的 `progress` 步进（Worker 侧做如 ≥5% 或 ≥500ms 的节流以免刷爆 `server.sock`）以及相同稳态重复上报**只更新展示、绝不递增 `attentionSeq`**。
- **回调交接与锁边界**：
  - `WithProgramStatus`、`WithSemanticPrompt` 与 `WritePty` 均在 `s.gridMu` 临界区内同步触发；
  - 状态回调只允许在独立轻互斥锁保护下，将有序事件追加进有界事件队列（如容量 `256`，满时丢弃最旧的非致命状态事件以保最新且防阻塞，绝不在持有 `s.gridMu` 时等待队列、`inputMu`、`/proc`、网络或协程退出）并发出非阻塞唤醒；
  - `WithWritePty` 中对 `\x1b]7501;` 的应答通过独立有界优先通道异步写入 `s.ptmx`（与 `queryQueue` 隔离），同样不在 `gridMu` 内等待 `inputMu`；
  - **状态协程 vs 发送协程解耦**：状态协程仅做纯内存记录表维护、防抖定时器与低频前台检查，将最新有效快照写入已发布槽位；`probe` 直接无阻塞读取该已发布快照；独立的**单飞发送协程**（1 槽唤醒）负责以 `300ms` 超时向 `server.sock` 推送最新已发布快照，发送期间若有更新则在本次结束后补发最新快照、合并跳过过时中间态；`session.finish` 收尾时先发完最后一帧 `ended`（见 §2.2）或按有界超时退出，不拖慢 worker 回收。

## 二、跨进程与前后端实时同步契约（Worker ↔ Server ↔ Web）

### 2.1 状态数据结构与既有接口兼容

- 统一状态载荷结构（JSON）：

  ```json
  {
    "state": "working | idle | done | blocked | error",
    "kind": "permission | question | auth",
    "progress": 42,
    "message": "Apply changes?",
    "updatedAt": 1764470000000
  }
  ```

  - `kind` 仅在 `state == "blocked"` 且非空时输出；
  - `progress` 使用 `*int`（`omitempty`），仅在 `0..100` 有效范围内输出（`0%` 正常序列化为 `0`，未上报为 `nil` 并省略）；
  - `message` 为经过 §1.4 净化后的单行文本，空串省略（不输出 `Title`）；
  - `updatedAt` 为该对外状态生效时的 Unix 毫秒时间戳。

- **Worker `probe` 握手响应（`handshakeAck`）**：新增可选字段 `harness`（`string, omitempty`）、`status`（`*harnessStatus, omitempty`）、`statusSeq`（`uint64, omitempty`）、`attentionSeq`（`uint64, omitempty`）。
- **`GET /api/term` 列表接口（`manager.list()` 投影）**：`listedSession` 及 `manager.list()` 投影出的每条会话对象新增可选字段 `harness`、`status`、`statusSeq`、`attentionSeq`；保留原有 `cmd` 字段含义不变，不修改 `sessions.json` 持久化结构，并**原样保留 `limpet ls` 现有列输出**。
- **旧版 worker 兼容与明确清空**：旧版 worker 握手未返回上述字段（`statusSeq == 0` 且 `status == nil`、`harness == ""`）视为无状态普通会话；较新 `statusSeq > 0` 携带 `status: null` 视为明确清空状态。

### 2.2 Worker → Server 生命周期、控制通道与防乱序

- **消除启动恢复空窗**：[main.go](file:///home/lightless/program/limpet/server/main.go) 中应先就绪并启动 `listenControl` + `serveControl`，或在 `server.sock` 可接收后再执行一次有序状态对账（补读各活会话的最新 `probe`），确保恢复期间 worker 发出的状态不被丢在空窗里。
- **统一状态合并入口（`applyStatus`）**：
  - 无论来自 `server.sock` 控制请求、Web `create` 就绪 `probeWorker`、CLI `register`、`recoverWorkers` 还是 `listSessions` 探测，均走同一个合并方法；
  - 严格校验：**已被标记结束或已从活会话移除的 `uuid` 拒绝晚到 `status`（不得复活会话）**；
  - 对存活会话仅当 `incoming.statusSeq > cached.statusSeq`（或新接管会话首次登记）时更新内存缓存；仅当有效内容或序号推进时才触发前端广播，杜绝慢 `probe` 覆盖新状态或 `clear`。
- **控制通道新增 `op: "status"` 与 `op: "ended"`**：
  - `op: "status"`：携带 `uuid`、`harness`、`status`、`statusSeq`、`attentionSeq`，由 `server.sock` 异步交付合并后立即返回短确认；
  - `op: "ended"`：worker 在 `session.finish` 收尾销毁前（不阻塞 PTY，短超时 `300ms` best-effort）经 `server.sock` 通知 server 该会话已自然结束；server 收到后立即标记结束、移除会话并向事件流广播 `session_ended`，彻底消除“所有标签页切后台停轮询后自然退出红点不消”的缺口；`SIGKILL` 等极端强杀来不及发送时仍由 `dropStale` 兜底清理。

### 2.3 Server → Web 全局事件流（`GET /api/ws/events`）

- 新增只读 WebSocket 端点 `GET /api/ws/events`：
  - **跨源防护说明**：Go 标准库 `http.NewCrossOriginProtection()` 默认放行 `GET` 请求，因此 `/api/ws/events` 的同源/跨源拦截由 `github.com/coder/websocket` 的 `websocket.Accept(w, r, nil)`（校验 `Origin` 与 `Host` 一致性）直接负责；外部访问继续沿用前置 Cloudflare Access / 反向代理鉴权边界；
  - 复用 Spec 005 心跳契约：服务端每 `20s` 下发 `{"type":"ping"}`，客户端回发 `{"type":"pong"}`，超过 `60s` 未收到对端任何消息以 `4002` 关闭。
- **原子快照切点、单写入协程与慢消费者隔离**：
  - 在 hub 锁内**原子地**截取当前所有活会话状态快照并登记新订阅者，保证切点前后既不漏中间 `status`/`session_ended` 也不乱序；
  - 每条连接只由**单一写入协程**独占写：建连后**先写完初始快照**：

    ```json
    {
      "type": "snapshot",
      "items": [
        { "id": "...", "harness": "codex", "status": { ... }, "statusSeq": 3, "attentionSeq": 1 }
      ]
    }
    ```

    再顺序排空其有界事件队列（如容量 `64`）；
  - 向订阅者队列入队永不阻塞：一旦某订阅者队列满，立即将该订阅者从 hub 摘除并触发关闭（尽力发送 `4001` 关闭码；且配合 `coder/websocket` 写超时直接关闭传输），绝不阻塞 `handleControl` 或其他在线客户端；
  - 运行期广播消息：
    - `{"type":"status","id":"...","harness":"agy","status":{...}|null,"statusSeq":5,"attentionSeq":2}`
    - `{"type":"session_ended","id":"..."}`（来自 `op: "ended"`、`handleClose` 或 `dropStale`）。
- **前端后台标签页保活、无声断线收敛与认证失效**：
  - 用户切到其他标签页时（页面仍在运行 JS），`/api/ws/events` **保持连接不断开**；若浏览器进入冻结（frozen）或丢弃（discarded）状态，在恢复可见或重连后通过新快照完成完整对账（不做超出浏览器生命周期上限的承诺）；
  - 前端复用 `TerminalView.vue` 的无声失联检测思路：记录最后入站时刻 `lastMsgAt`，超过 `60s` 未听到任何消息（包含 `ping`）主动关闭重连；在 `online` / `visibilitychange` 回到可见时若连接已断或超时立即重连；
  - 无论收到 `4001` 还是非 `authExpired` 异常断线均按有上限指数退避重连；一旦 WS 握手失败或异常关闭，发起一次带短超时（如 `5s`）的 `fetch('/api/term', { redirect: 'manual' })` 探测认证态，识别到 `opaqueredirect` 立即置 `authExpired = true`，**同时取消在途探测与已排队的重连定时器**，停止盲目重连。

## 三、前端状态合并、侧边栏动效与标签页未读提醒契约

### 3.1 会话行徽标、四态显眼动效与移动切换器

- **命令/Harness 徽标**：侧边栏会话行徽标显示 `s.harness || s.cmd`，保留并复用已有 `codex` 紫色与 `agy` 琥珀色明暗双主题配色；在普通 Shell 中启动或退出 `agy` / `codex` 时，徽标动态随之切换与恢复。
- **状态指示与显眼动效（[SessionList.vue](file:///home/lightless/program/limpet/web/src/components/SessionList.vue)）**：
  - 所有视觉增强必须兼容暗色（默认）与浅色（`[data-theme="light"]`）主题，保持 `288px` 桌面侧栏宽度下不发生高度抖动或水平溢出；
  - 当 `@media (prefers-reduced-motion: reduce)` 生效时，连续动画退化为静态高对比色条、色点与清晰状态标签。

  | 状态 | 侧边栏行显眼视觉表现 | 短标签 / 提示 | 消除 / 恢复时机 |
  | --- | --- | --- | --- |
  | `working` | `3px` 蓝色/主强调色左侧条 + 整行柔和水平微流光扫描动画 + 旋转指示器 | `工作中`（若有 `progress` 可显示如 `42%`） | 状态迁移至其他态或清空 |
  | `done`（新完成瞬间） | 触发一次持续约 `1.2s` 的明显完成高亮动画（绿色光泽扫过整行 + 勾选图标弹性出现） | `已完成` | 若属未读态转入下方「未读挂起态」；若当时已前台聚焦查看则播完动画自然消退 |
  | `done`（未读挂起态） | 清晰绿色 `3px` 左侧色条 + 柔和绿色底色高亮 + 静态勾选标识 | `已完成` | 用户点进/聚焦查看该会话，或开始下一轮 `working` / 回 `idle` |
  | `blocked` | 醒目琥珀色（`--limpet-warn`）`3px` 左侧色条 + 柔和呼吸底色高亮 + 脉冲圆点 | 按 `kind` 显示 `待审批` / `待回复` / `待登录` / `待确认`；`title` 展示净化后 `message` | 用户操作后离开 `blocked`（点进仅清标签页未读计数，若仍阻塞则侧边栏继续保留阻塞态提示） |
  | `error` | 醒目红色（`--limpet-danger`）`3px` 左侧色条 + 柔和红色底色 + 异常标识 | `出错`；`title` 展示净化后 `message` | 下一轮开始或清空 |
  | `idle` / 无状态 | 维持原有干净行样式与 `attached` 在线圆点 | 无额外标签 | — |

- **移动端快速切换器（`#quick-switch`）联动**：在 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 的 `#quick-switch` 列表中，将原有单一 `attached` 圆点扩展为按状态着色的指示点与紧凑状态标识（优先展示 `blocked` / `working` / `error` / 未读 `done`）。

### 3.2 HTTP / WS 防乱序合并与标签页未读提醒契约

- **前端 HTTP 与 WS 统一状态合并**：
  - 前端按会话 `id` 维护当前已知最高 `(statusSeq, attentionSeq, harness, status)` 及短 TTL（如 `15s`）的已结束墓碑集合（tombstones）；
  - 无论是 `GET /api/term` 列表结果、WS `snapshot` 还是 WS `status` 增量，统一按 `incoming.statusSeq >= local.statusSeq` 合并（对同一会话，旧 HTTP 响应绝不允许覆盖较新的 WS 状态，也不会在 `session_ended` 后立刻复活刚结束的会话）；
  - 当 WS `status` 到达时若本地 `sessions` 尚未包含该 `id`，暂存该最新状态并在 `refresh` 在途时合并标记 `pendingRefetch`，待本轮拉取结束后再静默补拉一次完整会话元数据，补齐后原样保留较高 `statusSeq` 的暂存状态。
- **未读会话集合定义（以会话去重计数 `x`）**：
  - 一个会话 `s` 被计入当前标签页未读集合，当且仅当同时满足：
    1. `s.status?.state` 属于关注态集合 `{"done", "blocked", "error"}`；
    2. `(s.attentionSeq ?? 0) > (seenSeq[s.id] ?? 0)`；
    3. 用户此刻**并未**在前台聚焦查看该会话。
  - **前台看到即写入已读（防切走复亮）**：当用户当前正聚焦查看会话 `id`（`activeId === id && document.visibilityState === "visible" && document.hasFocus()`）而该会话收到新的关注态时，**立即同步更新 `seenSeq[id] = s.attentionSeq`**（并持久化至 `sessionStorage`），确保之后用户切换到其他会话或失焦时不会对已经看过的完成/阻塞再次亮起红点（`done` 仍可播放一次短暂完成动画后自然消退）。
  - `working` 与 `idle` 以及纯 `progress` 变更均**不**递增 `attentionSeq`，不触发未读计数；同一会话多次变更在未查看前仍只算 `1` 个未读会话。
- **唯一首帧基线、同页刷新与自清理**：
  - 已读序号映射 `seenSeq` 与初始化标记按标签页存放在 `sessionStorage`（key：`limpet.seen-status`），随列表同步清理已不存在的会话 ID；
  - **唯一首帧基线切点**：仅以**首个 WS `snapshot`**（即使 `items` 为空也立刻标记该标签页已完成基线初始化）作为全新标签页的历史基线，把当时已存在的关注态 `attentionSeq` 记入 `seenSeq`；HTTP `/api/term` 不充当基线，避免 WS 建连空窗内刚完成的任务被当成历史误吞；
  - 同标签页刷新重载时因 `sessionStorage` 已有初始化标记，保留尚未查看的未读状态；
  - 若未读会话自行转为 `working`、`idle`、`status == null`，或收到 `session_ended` / 从列表消失，自动移出未读集合，`x` 立即减 `1`。
- **Title 与 Favicon 实时渲染（含异步竞态防护）**：
  - 离线 Canvas 一次性合成 `64×64` 带右上角高对比度描边红点的 PNG data URL 后缓存复用（Canvas 不可用时降级为内联 `data:image/svg+xml`）；
  - 异步合成/加载回调结束时，**必须按当前最新 `unreadCount` 重新判定**要应用的图标，严禁在 `0 → 1 → 0` 快速切换后把过时的红点 PNG 写回 DOM；
  - `x > 0` 时：`document.title` 设为 `(${x}) Limpet`，`<link rel="icon">` 的 `href` 切换为红点图标，且同步设置对应的 `type`（PNG 为 `image/png`，SVG fallback 为 `image/svg+xml`）；
  - `x === 0` 时：`document.title` 还原为 `"Limpet"`，`<link rel="icon">` 的 `href` 还原为 `"/limpet.svg"` 且 `type` 同步还原为 `"image/svg+xml"`。

### 3.3 关联交互修复契约（静默刷新解耦与网页端 `Shift + Enter` 换行）

- **静默刷新不触发按钮动画**：
  - 将内部防并发标志 `inFlight` 与用户手动刷新视觉态 `refreshing` 彻底分离；
  - **显式手动刷新（置 `refreshing = true`，旋转并禁用按钮）**仅包含：侧边栏顶栏「刷新列表」按钮、侧边栏错误提示区「重试」按钮、终端快速切换器 `#quick-switch` 错误区「重试」按钮；
  - **静默自动同步（置 `inFlight = true`，不置 `refreshing`，不旋转、不禁用按钮）**包含：5s 定时轮询、`visibilitychange`/`focus`/`online` 恢复同步、WS 未知 ID 补拉、`TerminalView.vue` 连接成功/断线结束/打开 `#quick-switch` 触发的 `refreshSessions`、`App.vue` 挂载/返回/`popstate`、以及 `SessionList.vue` 创建/重命名/关闭成功后的列表刷新；
  - 若静默刷新在途期间用户点击手动刷新，手动刷新通过递增 `refreshVersion` 覆写结果，且无论静默请求与手动请求谁先结束，均确保各自标志正确复位而不提前关掉旋转态或锁死 `inFlight`。
- **网页端终端 `Shift + Enter` 换行（严格限定于已识别 Harness）**：
  - 不在前端模拟 Kitty keyboard 协议栈，也不应答 `CSI ? u`；
  - 在 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 的 `attachCustomKeyEventHandler` 中，仅当当前会话实时识别到的 `activeHarness === 'agy' || activeHarness === 'codex'`，且按键为纯 `Shift + Enter`（`event.key === 'Enter' && event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey && !event.isComposing && event.keyCode !== 229`）时生效：
    - `keydown`：调用 `event.preventDefault()`，通过 `sendInput` 发送 `\x1b[13;2u`，返回 `false`；
    - `keypress`：仅返回 `false`（不重复发送），防止 xterm.js 吐出多余 `\r` 误提交；
    - `keyup`：直接放行返回 `true`，不绕过 xterm 内部按键状态清理。
  - 所有非 Harness 会话（普通 `zsh`/`bash`、直接运行的 `vim`，以及 `agy`/`codex` 临时拉起编辑器退出到非 harness 前台时）完全走未改动的 xterm.js 原生键盘及 IME 组合路径；移动端输入条 `composerEnter` 保持原行为不变。

## 四、非目标

- **暂不实现完成音效（Web Audio）与系统通知（Web Notifications / Web Push）**：本轮按明确需求 hold；所建设的 `/api/ws/events` 与 `attentionSeq` 机制已天然兼容后续挂接。
- **不在前端实现 Kitty 键盘协议栈模拟或 `CSI ? u` 查询应答**。
- 不修改 `/api/ws/term/{id}` 终端数据帧协议与 Spec 011 稳态快照历史录制；
- 不扩展支持 `agy` / `codex` 之外的第三方 CLI 专用规则，不修改 `limpet ls` 列输出；
- 不修改 `deploy/install.sh` 或部署生产服务，不引入新的外部 Go/npm 依赖或数据库。

## 五、验收标准

1. **后端单测（`go test -race -count=1 ./server` 全通过）**：
   - 回调有序队列（同批 `VTWrite` 连续 `working → done → idle` 与 `clear → 新记录` 不丢事件，队列满不阻塞 `gridMu`）、独立单飞发送器合并、`probe` 无阻塞读取；
   - OSC 7501 解析（BEL/ST、同 ID 整条替换、父级 App 动态继承、多 `ID` 子树 `state=clear`、`ESC c` 复位清空、`blocked > working > error > done > idle`、256 条 LRU、`progress *int` 区分 `0%` 与 `nil`、`Title` 排除、`updatedAt` 不进等值比较、`Message` BiDi 剥离与 120-rune 截断）；
   - `WritePty` 对 `\x1b]7501;?` 的优先放行（满 64 槽 `queryQueue` 与有活跃 viewer 时均不丢、不动 `CSI c`）；`readViewer` 期待窗口内 BEL/裸 `?`/跨帧拆包 ST（含在 `ESC` 与 `\` 断开）的精确剥离、失配/溢出原样释放、剥离后夹带按键正确写入与晋升 `owner`、仅回包不晋升 `owner`、`rebuildFor` 切点后查询正常触发剥离；
   - `200ms` 防抖滤除瞬态 `working → idle`、同内容 `<200ms` 快轮次 `done → working → done` 仍递增 `attentionSeq`、`blocked` 仅 `progress` 变更不递增 `attentionSeq`；
   - 无 OSC 133 的普通 Shell 中 `1s` 低频检查覆盖：`agy` 仅发 `idle` 后退出、`SIGKILL` 强杀、`node` 包装器同 PGID 成员晚启动/先退出，以及回到 Shell 时清空 `done`/`error`/`idle` 残留；
   - `server.sock` 先就绪再对账、`applyStatus` 统一合并（Web create / CLI register / recover / probe / `control`）、已结束会话拒绝晚到 `status` 不复活、`op: "ended"` 自然退出即时通知、旧版 worker 缺字段平滑降级、`status: null` 明确清空；
   - `/api/ws/events` 原子切点防漏事件、单写者先发快照再发增量、满队列慢消费者踢出隔离、`websocket.Accept` 同源检查。
2. **前端构建与逻辑验证**：
   - `cd web && pnpm build`（含 `vue-tsc -b`）通过零报错；
   - 前端单元测试覆盖：`attention` 状态机（`attentionSeq` 去重、首帧空/非空 WS `snapshot` 唯一基线、同页刷新保留未读、前台聚焦收信即写 `seenSeq` 再切走/失焦不复亮、后台收到后切回获焦消退、`session_ended` 减数）、HTTP vs WS 乱序防覆盖（含 `session_ended` 后旧 HTTP 不复活、未知 ID 缓冲合并补拉）、手动与静默刷新并发双向完成顺序、`favicon` `0 → 1 → 0` 异步竞态与 `type` 属性同步恢复，以及 `Shift + Enter` 按 `harness` 开关、修饰键、`isComposing`、`keydown`/`keypress`/`keyup` 分发逻辑。
3. **隔离环境真实端到端验收**：
   - 在隔离目录与空闲端口编译并运行带 `-tags limpet_embed` 的 `limpet-server`，通过 Playwright 真实浏览器验证：
     - **纯 WS 后台事件链路**（关闭/不依赖 5s 轮询，仅靠 `/api/ws/events`）：覆盖恢复空窗补齐、后台会话 mock `codex` 完成 `working → done` / `blocked` / `error`、自然退出（`op: "ended"`）后红点与 `(x)` 自动消除；
     - **HTTP vs WS 竞态 & 刷新按钮**：受控构造旧 HTTP 晚于 WS `clear` / `session_ended` 不回滚；静默轮询与切会话期间刷新按钮不旋转、不禁用，点击手动刷新正常旋转并完成复位；
     - **键盘与提示**：在模拟及真实 `codex` 会话中按 `Shift + Enter`，分别验证前端发出 `\x1b[13;2u` 字节与真实 `codex` CLI 插入换行不提交，验证普通 Shell、Vim 与 IME 输入保持原行为；
     - 暗色/浅色主题、移动端 `#quick-switch`、以及独立空闲端口对下的 `tests/limet-reconnect-browser-test.mjs` 全量通过。
   - **未实证外部契约现场补验（U4 必检）**：在隔离开发环境中拉起已登录的真实联网 `agy`，完成一轮真实对话与正常退出（如条件允许并触发一次 `error`），并实测 `Shift + Enter` 换行与侧边栏/红点/消退全链路；若因外部登录态或网络条件受限，须在验收报告中显式保留为未完成项，不得静默跳过。

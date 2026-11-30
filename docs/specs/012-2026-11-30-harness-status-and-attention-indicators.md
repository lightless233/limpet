# Spec 012：AI Harness（agy / codex）状态识别、侧边栏显眼动效与标签页未读提醒

- 日期：2026-11-30
- 状态：已修订（按五轮 GPT 评审收口，待最终核验）
- 来源与前置实证：基于本轮只读实机探测、依赖源码核查与评审复核，各外部契约的实证边界如下：
  - **已实证（`codex` 0.172.0）**：在剥离 `TERM_PROGRAM`、`GHOSTTY_RESOURCES_DIR` 等环境变量、仅保留 `TERM=xterm-256color` 的纯 PTY 下默认发出 OSC 7501 完整生命周期：`state=idle:app=codex` → 启动初始化约 20ms 的 `working → idle` 短暂抖动 → 提交任务后 `state=working:app=codex` → 本轮正常完成后 `state=done:app=codex`（`Ctrl+C` 中断回 `idle` 而非 `done`）；发送 Focus-In `\x1b[I` 不清 `done`，用户按键后切回 `idle`；正常退出发 `\x1b]7501;state=clear\x1b\`。实测在 `TERM=xterm-256color` 下 `\x1b[13;2u` 与 `\x1b\r` 均能插入换行而不提交（`\x1b[27;2;13~` 与 `\n` 被忽略）。上游源码核实：`codex` 0.172.0 直接拉起继承 stdin 的 `$VISUAL`/`$EDITOR` 子进程（未新建进程组，保持同一 PGID），并在交接前发送 OSC 7501 根 `clear`。
  - **已实证（`agy` 1.5.20）**：启动时发 `\x1b]7501;?\x07` 主动探测终端能力，收到 `libghostty` 协议应答后立刻开始上报 OSC 7501（`app=antigravity`，BEL `\x07` 结尾，如 `state=blocked:kind=auth:app=antigravity:msg=...`），但部分退出路径（如登录屏 `Ctrl+C`）仅发 `state=idle:app=antigravity` 而非 `state=clear`；启动发送 `\x1b[>4m\x1b[>4;2m\x1b[>5u`，内置键位支持 `shift+enter`（`\x1b[13;2u`）与 `alt+enter`（`\x1b\r`）换行。
  - **已实证（Shell 内手动启动进程识别）**：在交互式 Shell（`bash`）PTY 内手动启动 `agy` 或 `codex` 时，通过 PTY 前台进程组（`TIOCGPGRP`）与 `/proc/<pid>/comm` 可稳定识别 `agy` 与 `codex`。
  - **已实证（`libghostty` 与 Vim / xterm.js 行为边界）**：
    - `go.mitchellh.com/libghostty@v0.0.0-20261123035439-5bbe1d0d0990` 已内置 `WithProgramStatus`（兼容 BEL 与 ST 结尾、自动 base64 解码 `msg`、自动经 `WritePty` 回复 `7501;?` 查询）与 `WithSemanticPrompt`（OSC 133）；
    - 本机 `libghostty` 的 `FormatterExtraKittyKeyboard` 在重连重建时只输出非零栈顶（`CSI = flags ; 1 u`）而不还原完整栈，且其 `CSI ! p`（DECSTR 软复位）保留 Kitty 栈；
    - 独立 PTY 实测确认：在 Vim 插入模式下发送 `\x1b\r` 会退回普通模式并吞掉后续字符；因此本 Spec **不**在前端模拟 Kitty 键盘栈，也不对全局终端启用 `Shift + Enter` 改写，而是仅在经前台进程实证确认且未发生同 PGID 外部交接的 `agy` / `codex` 会话中精确注入 `\x1b[13;2u`。
    - xterm.js 6.0.0 源码核实：`CompositionHelper` 使用 `setTimeout(0)` 宏任务延迟刷新组合提交文本，自定义键盘处理器早于其运行，因此必须用不早于该宏任务的代次门控保护 `compositionend` 过渡期。
  - **已实证（静默刷新误触发旋转动画）**：[sessions.ts](file:///home/lightless/program/limpet/web/src/sessions.ts) 将防并发标与刷新按钮视觉态耦合在同一个 `refreshing` 上，导致每 5 秒静默轮询与切会话自动拉取触发手动刷新按钮旋转与禁用。
  - **未实证外部契约（须在隔离实机验收阶段核实）**：
    - 受限于沙盒断网且未复用用户真实登录态，`agy` 登录后完整对话轮次的 `working → done`、真实 `error`、正常退出 OSC 7501 序列及真实 `agy` 内 `Shift + Enter` 换行尚未现场实测，须在 U4 测试环境中以真实登录态实测补验（缺失登录态时须显式标为未完成）；
    - 本期按协议实现裸 `?`（如 `\x1b]7501;?\x07`）与拆帧 ST 查询应答剥离，针对非 `agy` 已知变体（如程序紧跟 `CSI c` 探测等）在 U1 单测覆盖；
    - U4 中对 `codex` 的 `Shift + Enter` 需分别验证「前端发出 `\x1b[13;2u` 字节」与「真实 `codex` CLI 多行插入行为」。
- 关联：
  - 不修改既有 `/api/ws/term/{id}` 终端数据帧协议（[Spec 003](003-2026-11-23-libghostty-worker-host.md)、[Spec 004](004-2026-11-23-multi-view-session.md)、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md)）；
  - 不修改 [Spec 011](011-2026-11-28-snapshot-history-recording.md) 的稳态快照历史录制格式与调度契约；
  - 保持旧版 `worker` 升级过渡期兼容：未携带新字段的旧版 `worker` 在升级期间仍被正常列表、连接与使用，前端按普通无状态会话平滑降级。

## 目标

1. **准确识别 Harness 身份**：以 PTY 前台进程组实证识别任意会话当前前台运行的是 `agy` 还是 `codex`，既覆盖预设或 CLI 直接启动，也覆盖在普通 Shell 内手动启停及直接启动后临时让出前台（如拉起 Vim）。
2. **精准感知四类状态**：基于原生 OSC 7501 协议结合低频前台进程检查，识别并同步展示 `working`（工作中）、`done`（已完成）、`blocked`（待处理：等审批 / 等回复 / 等登录）与 `error`（出错），以及平静待命的 `idle`。
3. **实时推送与侧边栏显眼动效**：突破现有 5 秒可见期轮询延迟，通过全局事件流实时同步状态与自然退出（含后台 15 秒兜底失效巡检）；在侧边栏会话行与移动端快速切换器中提供清晰醒目、明暗主题一致且尊重 `prefers-reduced-motion` 的视觉动效与状态标识。
4. **标签页全局未读提醒与消退**：任一会话进入未查看的关注态（`done` / `blocked` / `error`）时，在浏览器标签页标题开头显示 `(x) Limpet` 并在 favicon 叠加小红点；用户点进对应会话、正在前台查看或切回正在查看的前台会话后，立即持久化已读序号，对应数字与红点消退且不再复亮。
5. **关联交互体验修复**：修复侧边栏后台静默刷新误触手动刷新按钮旋转与禁用，以及修复网页端在经前台实证的 `agy` / `codex` 会话中按 `Shift + Enter` 换行（不误伤普通 Shell、Vim 与 IME 组合/待提交输入）。

## 一、Harness 识别与 OSC 7501 协议契约（Worker 侧）

### 1.1 Harness 实证门控与展示边界

- 保留会话既有 `cmd` 字段原义（始终代表会话启动命令，如 `zsh`、`codex`、`agy`）。
- **`harness` 字段以 PTY 前台进程组实证为准**：
  - 仅当经 `TIOCGPGRP` + `/proc` 实证确认当前 PTY 前台进程确为 `agy` 或 `codex` 时，对外 `harness` 才置为 `"agy"` 或 `"codex"`；当确认前台不是二者（如普通 Shell、或 `codex`/`agy` 临时将前台交给 Vim 等外部编辑器）时，`harness = ""`；
  - OSC 7501 上报的 `app` 字段（`"antigravity"` / `"agy"` / `"codex"`）仅作展示/状态辅助提示，**allowlist 本身不能证明宿主机进程真实身份，更不得单独作为网页端 `Shift + Enter` 快捷键开关**；
  - 若普通程序（非 `agy` / `codex`）主动发送合规 OSC 7501 序列，允许解析其结构化 `status` 用于展示，但 `harness` 保持 `""`（不可信终端输出不得伪造或劫持 `agy` / `codex` 徽标或快捷键开关）。

### 1.2 OSC 7501 探测应答与 Per-Viewer 去重契约

- 仅对主网格 `grid` 注册 `libghostty.WithProgramStatus` 与 `libghostty.WithSemanticPrompt`；`shadow` 影子网格**不**注册上述回调，避免备用屏/主屏切换时重复触发或重复应答。
- **Worker 独立高优代答 `7501;?`**：
  - 当 `WritePty` 回调产出以 `\x1b]7501;` 开头的能力探测应答（`\x1b]7501;?:states=...`）时，**无论是否存在活跃 viewer，worker 均须通过独立高优写队列直接写回 PTY**（有界容量 `16` 槽，满载时丢弃最旧条目保留最新——能力应答幂等，绝不阻塞 `gridMu`），不得与既有的 64 槽普通查询队列（`queryQueue`）争槽而被丢包，也不得被 `hasLiveViewer()` 抑制；
  - **不**拦截、**不**重排既有 `CSI c`（DA）查询及应答。
- **Per-Viewer 下行开窗与输入路径精确去重**：
  - 针对**每个 viewer 独立**追踪实际下发的字节流（覆盖 `rebuildFor` 重建输出、`continuation` 以及实时流，使用跨帧尾缀匹配识别 `\x1b]7501;?` 伴随 BEL `\x07` 或 ST `\x1b\\`）：在回复可能到达该 viewer 之前，即为**该 viewer**打开一个短效能力回包期待窗口（`2s`）；
  - 在 `readViewer` 写入 PTY 前，仅在该 viewer 的期待窗口内对**能力探测回包格式 `\x1b]7501;?...`（BEL `\x07` 或 ST `\x1b\\` 结尾，兼容裸 `?` 及 `?:...` 变体）**执行有界候选缓冲剥离：
    - **单一有序输入路径（严禁以 `SetReadDeadline` 打断 `readFrame()` 的 `io.ReadFull`）**：为每个 viewer 设立一条有序输入处理路径，将解帧后的 `ftInput` 数据帧与 `50ms` 前缀超时释放事件串行汇总到同一输入状态机后依次写入 `s.ptmx`（既不破坏私有帧协议读帧边界，又保证超时释放的 `Esc` 与紧随其后的下一帧普通按键绝对不发生乱序）；
    - 每 viewer 独立维护上限 `128B` 的候选缓冲，允许同一条在候选超时前完成接收的应答跨多次 `Read` 甚至在 `ESC` 与 `\` 之间拆帧；
    - **前缀超时释放**：在期待窗口内一旦暂存了可能是回包前缀的残片（例如用户单独按了一下 `Esc` `\x1b`），若在 **`50ms`** 内未收到后续匹配字节，同一有序路径在到期时立即将暂存字节按原序释放给 PTY（并按常规流程走 `isTerminalReportOnly` / `owner` 判定），彻底避免吞掉用户 `Esc`；
    - 一旦失配、超 `50ms` 未完成或超出 `128B` 上限，立即按原字节序完整释放并透传；非期待窗口期不缓冲，也不做宽泛 `7501;` 匹配（避免误伤粘贴或命令回显）；
  - **先执行剥离，再对剥离后剩余字节调用 `isTerminalReportOnly` 判定是否晋升 `owner` / 触发 `resize`**：仅含能力回包（或加上其余终端自动报告）的输入不得晋升 `owner`；回包中夹带真实按键时剥掉回包、仅保留按键入 PTY 并正常触发输入者逻辑；
  - worker 仍将程序输出流中的 `\x1b]7501;state=...` 状态上报序列原样透传给所有已接入的 viewer，保留本地原生终端的原生标签页状态指示体验。

### 1.3 OSC 7501 记录表、更新排序 `recordRev` 与每记录提醒序号 `alertSeq`

- worker 的状态协程遵循 OSC 7501 规范维护按 `ID` 索引的记录表：
  - 上限 `256` 条记录；超出上限时淘汰最近最少更新（LRU）的记录；
  - `ID == ""` 表示根记录；收到同一 `ID` 的新上报时**整条替换**该记录（新上报未携带的字段一律清空，不沿用旧值），并分配单调递增的更新顺序号 `recordRev`（**`recordRev` 仅用于同优先级比较新旧及 LRU 淘汰，不再充当提醒身份**）；
  - **每记录独立提醒序号 `alertSeq` 与 `working` 履历**：
    - 每条记录各自保存 `alertSeq uint64` 与布尔标记 `sawWorkingSinceDone`；
    - 每次上报 `working` 时置该记录 `sawWorkingSinceDone = true`（不递增 `alertSeq`）；
    - 仅当该记录**实际产生新的待关注态**时才从全局提醒计数器分配并更新该记录的 `alertSeq`（`sawWorkingSinceDone` 随 `done` 复位为 `false`）：
      1. 新上报 `done`，且该记录之前并非无间断的同一 `done`（包括 `sawWorkingSinceDone == true`，哪怕内容完全一致）；
      2. 新上报 `blocked`，且相较该 `ID` 上一次状态属于新进入 `blocked` 或 `kind` / 净化后 `message` 发生实质变化（**`blocked` 仅 `progress` 变更时沿用该记录原 `alertSeq`，绝不分配新提醒序号**）；
      3. 新上报 `error`，且相较该 `ID` 上一次状态属于新进入 `error` 或净化后 `message` 发生实质变化；
    - 当 `record` 为 `working` 或 `idle` 时，其 `alertSeq = 0`（或不被选作未读）。
  - 子记录（如 `"build/test"`）若 `App` 为空，在聚合计算时向上动态继承最近父级记录（含根记录）的 `App`；
  - 收到 `state=clear` 时，清除目标 `ID` 及所有 `<ID>/...` 嵌套子记录；`ID == ""` 时清空整张记录表；终端执行全复位（`ESC c`）时由 `libghostty` 触发空 `ID` clear。
- **会话级对外状态聚合**：从当前存活记录中按优先级 **`blocked > working > error > done > idle`** 选出代表状态（同优先级取 `recordRev` 最新者）：
  - 若记录表非空，对外输出该聚合状态，且快照的 `attentionSeq` 直接取**当前代表记录自身持有的 `alertSeq`**；
  - 若记录表为空，但前台实证 `harness` 为 `"agy"` 或 `"codex"`（含启动预设为 `agy`/`codex` 或 Shell 内手启尚未发出首次 OSC 7501），对外输出 `harness = "agy" | "codex"`、`status = { state: "idle" }` 且 `attentionSeq = 0`；
  - 若记录表为空且前台实证 `harness == ""`，对外输出 `harness = ""`、`status = nil`、`attentionSeq = 0`。
- **出站快照字段规则**：
  - `Title` 字段**不**写入对外公开载荷；
  - `progress` 在 Go 结构中使用 `*int` 表示（仅 `0..100` 有效时携带，`nil` 表示未上报，严格区分 `0%` 与缺省）；
  - `updatedAt`（Unix 毫秒时间戳）在对外快照实际发生变更并生效时赋值，**不**参与内容等值比较。

### 1.4 不可信文本安全净化

- `ProgramStatus` 中的 `Message` 来自子进程输出，属于不可信输入：
  - 服务端在存入对外状态前须剥离所有不可见格式字符与双向文本控制字符（Unicode `Cf` 类别，含 `U+061C`、`U+200E..U+200F`、`U+202A..U+202E`、`U+2066..U+2069` 等）及残余控制符；
  - 将换行、制表与连续空白折叠为单个空格并去首尾空白，按 Unicode 码点（rune）截断至最多 `120` 字符（超出附加 `…`）；
  - 前端仅允许通过文本插值或元素属性（如 `title`）纯文本渲染，禁止 HTML 注入（`v-html`），且**禁止**将 `message` / `title` 拼接到 `document.title` 中。

### 1.5 `working` 短抖动防抖、多 ID 快轮次与终态直通

- **`working` 启动防抖（默认 `200ms`，可注入单测）**：
  - 当对外状态非 `working` 而原始聚合进入 `working` 时，启动 `200ms` 防抖定时器；
  - 若在 `200ms` 窗口内回到 `idle` 或状态被清空，取消定时器，**不**对外发布该次短暂 `working`（滤除 `codex` 启动期 ~20ms 抖动）；
  - 若在 `200ms` 窗口内跃迁为 `done`、`blocked` 或 `error`，立即取消 `working` 定时器并跳过防抖直接提交出站快照；
  - `done`、`blocked`、`error` 以及从已发布 `working` 回到 `idle` / 清空均不经过 `working` 防抖直接提交（注：跨进程 `server.sock` 上报为异步单飞合并发送，并发更新会合并为最新快照）。
- **多 `ID` 遮挡与同 `ID` 快轮次精确区分**：
  - 因每条记录自带独立 `alertSeq` 且快照携带当前代表记录自己的 `alertSeq`：
  - **禁止旧完成复报**：例如用户已读 A（`done`, `alertSeq=1`），随后子记录 B 产生新 `blocked`（`alertSeq=2`）盖住并提醒后，B 被 `clear` 重新露出旧根记录 A——此时快照代表切回 A，携带 A 原有的 `attentionSeq=1`（`<= seenSeq`），前端**绝不**再次亮起红点（与 `statusSeq` 推进供快照更新互不冲突）；
  - **快轮次必报**：在队列容量及安全合并边界内，若同一 `ID` 在 `200ms` 防抖窗口内经历 `done(alertSeq=1) → working → done`，因期间记录到该 `ID` 的 `sawWorkingSinceDone = true`，第二个 `done` 必分配新 `alertSeq=3` 并对外发布新完成。

### 1.6 前台进程组实证、同 PGID 外部交接与脏状态清理

- 为同时覆盖「普通 Shell 手动启停 `agy` / `codex`」「直接启动 `codex` / `agy` 临时将前台交给外部编辑器（含同 PGID 子进程拉起 Vim）」「无 OSC 133 Shell 中 `agy` 退出仅发 `idle` 或进程被 `SIGKILL` 强杀」四类场景：
  - **独立低频驱动**：当满足任一条件——（a）会话主进程为交互式 Shell（`zsh` / `bash` / `sh` / `dash` / `ksh` / `fish`）且存在活跃 `harness`、非空状态记录、待识别包装器或近期 PTY 输出；或（b）直接启动的 `agy` / `codex` 会话存在非空 `harness`、已交给外部进程、收到根 `clear` 或近期存在输入/输出活动——状态协程按低频周期（默认 `1s`，可注入单测）主动执行一次 `TIOCGPGRP` 前台进程组检查，不依赖浏览器轮询或 OSC 133；纯空闲无活动的普通 Shell 不启定时器，零额外开销；
  - **按条件增量查 `/proc`**：仅当以下任一条件满足时才读取 `/proc`：
    1. `pgrp` 发生变化；
    2. 当前已识别出的追踪 PID（如同 PGID 内的 `codex` 子进程）存活检查失败（单次 `os.Stat("/proc/<pid>")`）；
    3. 当前 `pgrp` 主进程属于需二次解析的包装器（如 `node`）且尚未确认子进程，或直接启动的 `agy`/`codex` 出现非自身子进程组接管。
  - 查询时同时检查 `/proc/<pgrp>/comm` 与同进程组成员，覆盖 `node` 与 `codex` 共享 PGID 时子进程晚启动或先退出的场景；若状态协程在处理前发现更晚的变更，丢弃已过时的检查结果；
  - **直接启动交接（含同 PGID 拉起 Vim）与根 `clear` 门控**：
    - 当直接启动的 `codex` / `agy` 将 PTY 前台让出给独立进程组时，前台实证立即把 `harness` 置空；
    - 当 `codex` 等在同一 PGID 下直接启动 `$VISUAL`/`$EDITOR`（如 Vim）时（组长 `comm` 仍为 `codex`），`codex` 在交接前发送 OSC 7501 根 `clear`（`ID == ""` 且 `state == clear`）。**约定：已实证的 Harness 一旦发出 OSC 7501 根 `clear`，立即关闭 `harness`（停用网页端 `Shift + Enter` 改写）**，直到收到新的有效恢复证据（如前台仍为该 Harness 时后续出现非 `clear` 的 OSC 7501 上报，或前台 PGID 发生切换后重新回到该 Harness）才重新置回 `harness`。显式声明：Shell 手启刚启动、直接启动未发 `clear` 切出外部进程、以及根 `clear` 到前端的推送期间存在短暂收敛窗口，在实证开启前网页端一律保持原生键盘路径；
  - **有意裁剪 OSC 7501 跨提示符保留建议**：OSC 7501 规范允许短命命令行工具在退回 Shell 提示符后保留 `done`/`error` 记录，但 Limpet 面向长驻 coding agent（`agy` / `codex`），退回交互式 Shell 提示符代表用户已退出该 agent 会话。因此，当经 `TIOCGPGRP` + `/proc` 复核确认交互式 Shell 已回到前台（含在 `SemanticPromptStart` 时触发一次立即复核）时，**一律清空当前 `harness`、取消待发布 `working` 定时器并清空全部状态记录（含 `done` / `error` / `idle`）**，干净恢复为普通 Shell 会话。

### 1.7 双单调序号与严格无阻塞队列契约

- 每个 worker 维护同步版本号与代表提醒版本号（初始 `0`）：
  1. **`statusSeq uint64`（同步版本号）**：每次对外可见快照（`harness`、`state`、`kind`、节流后的 `progress`、`message`、当前代表 `attentionSeq` 或清空为 `nil`）发生变化时严格单调递增，用于 Worker → Server → Web 全链路新旧判断与合并；
  2. **`attentionSeq uint64`（出站快照携带的提醒序号）**：直接取自 §1.3 中**当前代表记录自身的 `alertSeq`**（非关注态或无记录时为 `0`），用于前端 `seenSeq` 判定是否需要未读提醒。同一 `working` 期间的 `progress` 步进（Worker 侧做如 ≥5% 或 ≥500ms 的节流以免刷爆 `server.sock`）、`blocked` 仅 `progress` 变化以及遮挡复露旧记录**绝不**分配更高 `alertSeq`。
- **回调有序队列与超载有损降级契约（容量 `256`）**：
  - `WithProgramStatus`、`WithSemanticPrompt` 与 `WritePty` 均在 `s.gridMu` 临界区内同步触发；
  - 状态回调只允许在独立轻互斥锁保护下向 `256` 槽有序队列追加事件并唤醒状态协程，**绝不在持有 `s.gridMu` 时等待队列、`inputMu`、`/proc`、网络或协程退出**；
  - **队列保序与超载降级语义**：
    1. 在 `256` 槽容量内严格按回调到达顺序保序处理（保证“快轮次必报”与“多 `ID` 精确清理”）；
    2. 队列满载时，**仅允许在同一 `ID` 且同一 `clear`/全复位边界内**合并队列中可被覆盖的冗余瞬态 `working` 更新（同时在被合并或同边界保留的条目上携带 `sawWorking` 标记，**严禁跨越 `clear`/全复位合并，严禁丢弃 `clear`/全复位事件**）；
    3. 若安全合并后仍无空闲槽位（无法合并的极端爆发），**明确进入有损降级**：清空队列内不可信的积压片段、使内存中所有现有状态记录失效清空，仅保留最新一条降级/重置事件（若最新为 `clear`/复位则保留清空态，否则置恢复起点并待后续上报重新建立），从而确保极端压力下不阻塞 `gridMu`/PTY 且绝不残留过期旧状态。
- **状态协程 vs 发送协程解耦**：
  - 状态协程纯内存运行（记录表 + 防抖 timer + 低频前台核对），将最新快照写入已发布槽位；`probe` 直接无阻塞读取该已发布快照；
  - 独立的**单飞发送协程**（1 槽唤醒）以 `300ms` 超时向 `server.sock` 推送最新已发布快照，合并跳过过时中间态；`session.finish` 收尾时先停状态协程并尽力（`300ms`）发送 `op: "ended"`。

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

### 2.2 Worker → Server 启动对账、登记切点、控制通道与后台失效兜底

- **分离「逻辑结束」与「残留 socket 清理」**：
  - **逻辑结束（`markEnded`，不删 socket）**：在 §2.3 同一串行序锁下幂等执行——仅当会话仍在 `m.sessions`（且句柄匹配）时从 `m.sessions` 摘除、调用 `m.registryEndLocked(id)` 写入 `EndedAt`、拒绝后续新接入与晚到 `status`、记录 `(id, socketPath)` 到 `m.drainingSockets`、且**仅首次结束广播一次 `session_ended`**；**严禁调用 `os.Remove(h.socketPath)`**。`worker` 在收到 `kill` 置 `stopping` 后会立刻对 `probe` 返回 `ready: false`，但其子进程回收与 Spec 011 最终快照落盘仍在进行中，必须由 `worker` 自行在收尾完成后撤掉 socket；否则提前删掉 socket 会让并发在途的 `closeSession` / `stopWorkerAndWait` 误判收尾完成而提前返回成功。
  - **保留已逻辑结束会话的关闭重试入口（`closeSession`）**：`discover` / `m.get(id)` 继续对 `m.registry[id].EndedAt != nil` 直接返回 `errNotFound`（不阻塞拨号、不复活会话，满足 `handleWS` / `rename` / `control register` 与现有 `TestDiscoverCannotReviveEndedSession` 契约）；但 `closeSession(id)` 在 `m.get(id) == nil` 时，若 `uuid` 合法、`id` 不在 `m.pendingIDs`、`m.registry[id].EndedAt != nil` 且 `workers/<id>.sock` 仍以 `os.ModeSocket` 存在，**仍继续对其执行 `stopWorkerAndWait(sockPath, id)`**（`worker` 对重复 `kill` 已幂等返回 `ok: true`；若 socket 已 `ENOENT` 则移出 `m.drainingSockets` 并返回 `errNotFound`）。无论走活会话分支还是已逻辑结束重试分支，**仅当 `stopWorkerAndWait` 返回 `nil`**（socket 已由 worker 自撤或拨号确认 `staleSocket`）后，才在锁下补齐尚未提交的逻辑结束（活会话分支），并**无条件复核 `!pending && m.sessions[id] == nil` 后对仍存在的 socket 文件执行幂等 `os.Remove`（忽略 `os.ErrNotExist`）并移出 `m.drainingSockets`**（不重复广播 `session_ended`）；若 `stopWorkerAndWait` 超时失败，保持 socket 不动返回 503，允许继续重试。
  - **已逻辑结束残留 socket 清理（复用注册表与 `workersDir` 扫描 + `15s` 巡检）**：
    - `dropStale(id, h)` 仍仅在活会话确认 `staleSocket` 时调用（锁下原子完成逻辑结束 + 仅首次广播 `session_ended` + `os.Remove` + 清理 `m.drainingSockets`）；
    - `scanWorkers`（覆盖启动 `recoverWorkers()`、`listSessions()`、`settings` 同步）扫描 `m.workersDir` 遇到不在 `m.sessions` / `m.pendingIDs` 但 `m.registry[id].EndedAt != nil` 的 `<uuid>.sock` 时，**不走 `discover` 复活**，而是直接 `probeWorker(path, id)`：仅当返回 `staleSocket` 时，在锁下复核 `!pending && m.sessions[id] == nil && m.registry[id].EndedAt != nil` 且 `os.Lstat` 为 `os.ModeSocket` 后执行 `os.Remove(path)`、清理 `m.drainingSockets` 并从 `present` 摘除；若仍返回 `ready: false`（例如跨 server 重启仍在收尾）或瞬态错误，保留 socket 不动并将 `(id, path)` 登记进 `m.drainingSockets`（绝不重新加入 `m.sessions`，绝不重复广播 `session_ended`）；
    - `15s` 后台巡检的运行条件扩展为：「存在在线 `/api/ws/events` 订阅者」或「存在未清关注态的活会话」或「`m.drainingSockets` 非空」。每次巡检除探测活会话外，同步巡检 `m.drainingSockets`：`os.Lstat` 已 `ENOENT` 直接移出；否则 `probeWorker`——仅确认 `staleSocket` 时在锁下复核并 `os.Remove` 后移出（不重复广播 `session_ended`），仍返回 `ready: false` 或瞬态错误则保留待下轮；待 `m.drainingSockets` 清空且无其他条件后巡检自动休眠。
  - 凡在 `reconcileWorkers()`、Web `create` 登记后对账、`listSessions` 或 `15s` 巡检中遇到身份匹配的 `Ready != nil && !*ack.Ready`（`ready: false`），或收到控制通道 `op: "ended"`，均**只执行 `markEnded`，不删除 socket 文件**。
- **启动顺序与空窗消除**：[main.go](file:///home/lightless/program/limpet/server/main.go) 保持 `newManager()`（内含单线程 `recoverWorkers()`）先行完成，再启动 `listenControl` + `serveControl`；**控制监听就绪后立刻执行一次有序对账 `reconcileWorkers()`**，逐一 `probeWorker` 活会话：对 `staleSocket` 执行 `dropStale`，对 `ready: false` 仅执行 `markEnded`，其余有效响应经 `applyStatus` 补齐恢复空窗期内的状态，避免让 `recoverWorkers` 与控制请求并发读写 `m.registry`。
- **Web `create` 登记切点对账与统一 `applyStatus`**：
  - Web `create` 在获取 `m.mu` 完成 `m.sessions[id] = h` 与 `delete(m.pendingIDs, id)` 登记并释放锁后，**立刻补一次有界 `probeWorker` 对账**：若探测返回 `staleSocket` 则执行 `dropStale`（含逻辑结束与广播 `session_ended`）；若对已就绪过的同一 `worker` 返回身份匹配的 `Ready != nil && !*ack.Ready`（`ready: false`），则**仅执行 `markEnded` 广播 `session_ended`（不删 socket）**；若返回有效状态则经 `applyStatus` 合并；**在返回 HTTP 200 前必须再次复核句柄仍处于存活状态（`m.get(id) != nil`）**，若在对账期间已结束则返回失败而非返回一个不可接入的会话 ID；CLI `register` 同理在登记后经 `applyStatus` 收敛（保留旧 worker `Ready == nil` 兼容语义）；
  - `applyStatus` 统一合并来自 `control` `status`、`reconcileWorkers`、Web `create` 对账、CLI `register`、`listSessions` 与 `15s` 巡检的状态：已被标记结束或已移除的 `uuid` 拒绝晚到 `status`（不得复活）；存活会话仅当 `incoming.statusSeq > cached.statusSeq`（或首次登记）才提交并广播。
- **控制通道新增 `op: "status"` 与 `op: "ended"`**：
  - `op: "status"`：携带 `uuid`、`harness`、`status`、`statusSeq`、`attentionSeq`，校验 `UUID` 合法后经 `applyStatus` 合并返回短确认；
  - `op: "ended"`：worker 在 `session.finish` 收尾销毁前（不阻塞 PTY，短超时 `300ms` best-effort）经 `server.sock` 通知 server 该会话已自然结束；server 收到后仅执行 `markEnded`（从活跃会话摘除、写入 `EndedAt`、拒绝新接入与晚到状态、记录 `m.drainingSockets` 并仅首次广播 `session_ended`），由 worker 自己随后撤掉 socket（若 worker 意外残死导致 socket 残留，由后续 `m.drainingSockets` 巡检与 `scanWorkers` 在确认 `staleSocket` 后清理）。
- **独立于浏览器轮询的后台失效巡检（兜底 `SIGKILL` / `op: "ended"`、已逻辑结束残留清理与丢包恢复）**：
  - 当且仅当「存在在线 `/api/ws/events` 订阅者」或「内存缓存中存在未清关注态（`done`/`blocked`/`error`）的活会话」或「`m.drainingSockets` 非空」时，server 运行一个低频（`15s`）失效巡检：对活会话逐一 `probeWorker`——对 `staleSocket` 执行 `dropStale`，对匹配 `UUID` 的 `ready: false` **仅执行 `markEnded`（广播 `session_ended`、登记 `m.drainingSockets` 并拒绝新接入，不删除 socket）**，**对成功的 `probe` 响应直接喂给 `applyStatus`** 修复丢失的最后一次 `clear` / `done`；同时巡检 `m.drainingSockets`，确认 `staleSocket` 或 `ENOENT` 后清理残留并移出。

### 2.3 Server → Web 全局事件流（`GET /api/ws/events`）

- 新增只读 WebSocket 端点 `GET /api/ws/events`：
  - **跨源防护说明**：Go 标准库 `http.NewCrossOriginProtection()` 默认放行 `GET` 请求，因此 `/api/ws/events` 的同源/跨源拦截由 `github.com/coder/websocket` 的 `websocket.Accept(w, r, nil)`（校验 `Origin` 与 `Host` 一致性）直接负责；外部访问继续沿用前置 Cloudflare Access / 反向代理鉴权边界；
  - 复用 Spec 005 心跳契约：服务端每 `20s` 下发 `{"type":"ping"}`，客户端回发 `{"type":"pong"}`，超过 `60s` 未收到对端任何消息以 `4002` 关闭。
- **同序原子切点、单写入协程与慢消费者隔离**：
  - **同一串行序锁保护**：将「活会话状态写入 / 标记结束」「hub 订阅登记与截取当前全量状态快照」「向在线订阅者有界队列入队（`status` / `session_ended`）」纳入**同一个内存串行序**（网络写入始终在锁外由各连接自己的写入协程执行），彻底杜绝 `session_ended` 先于较早 `status` 入队或快照切点漏事件；
  - 每条连接只由**单一写入协程**独占写：建连后**先写完初始快照**：

    ```json
    {
      "type": "snapshot",
      "items": [
        { "id": "...", "harness": "codex", "status": { ... }, "statusSeq": 3, "attentionSeq": 1 }
      ]
    }
    ```

    再顺序排空其有界事件队列（容量 `64`）；
  - 向订阅者队列入队永不阻塞：一旦某订阅者队列满，立即将该订阅者从 hub 摘除并触发关闭（尽力发送 `4001` 关闭码；且配合 `coder/websocket` 写超时直接关闭传输），绝不阻塞 `handleControl` 或其他在线客户端；
  - 运行期广播消息：
    - `{"type":"status","id":"...","harness":"agy","status":{...}|null,"statusSeq":5,"attentionSeq":2}`
    - `{"type":"session_ended","id":"..."}`。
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

- **前端 HTTP 与 WS 统一状态合并（`endedVersion` 替代固定 TTL）**：
  - 前端为 `GET /api/term` 每次请求分配单调 `refreshVersion`，并按会话 `id` 维护当前已知最高 `(statusSeq, attentionSeq, harness, status)` 与 `endedVersion: Map<string, number>`；
  - **严格按请求代数防复活**：每当收到 WS `session_ended(id)`、WS `snapshot` 中缺席某之前已知的 `id`、或用户手动关闭某会话成功时，记录 `endedVersion.set(id, currentRefreshVersion)` 并立刻从当前会话列表/状态缓存中移除该 `id`；任何在途的旧 HTTP 响应（其 `version <= endedVersion.get(id)`）返回时一律滤除该 `id`，直到所有不大于该 `endedVersion` 的在途请求均已完结后才释放记录（彻底消除任意慢 HTTP 复活已结束会话或覆盖较新 WS 状态的可能，不依赖固定秒数 TTL）；
  - 对存活会话，无论是 `GET /api/term`、WS `snapshot` 还是 WS `status`，统一按 `incoming.statusSeq >= local.statusSeq` 合并；
  - **WS `snapshot` 成员对账（限定为建连发起前已知 ID）**：每次发起 `/api/ws/events` 连接时，先记录该时刻本地已知的会话 ID 集合 `knownAtConnect`。收到该连接的 `snapshot` 时，仅把**属于 `knownAtConnect` 且缺席 `snapshot.items`** 的会话 ID 视为在断线期间已结束并移出清理；**保留连接握手在途期间通过 HTTP 列表或新建会话新加入本地的活 ID**（若 `snapshot` 后仍发现存在未知/未对齐 ID，则合并触发一次静默补拉 `pendingRefetch`）。
  - 当 WS `status` 到达时若本地 `sessions` 尚未包含该 `id`，暂存该最新状态并置 `pendingRefetch = true`（若当前 `inFlight` 正在跑，等本轮结束再自动静默补拉一次完整会话元数据），补齐后原样保留较高 `statusSeq` 的暂存状态。
- **未读会话集合与统一 `markSeen(id)` 持久化**：
  - 一个会话 `s` 被计入当前标签页未读集合，当且仅当同时满足：
    1. `s.status?.state` 属于关注态集合 `{"done", "blocked", "error"}`；
    2. `(s.attentionSeq ?? 0) > (seenSeq[s.id] ?? 0)`；
    3. 用户此刻**并未**在前台聚焦查看该会话。
  - **共用单调写入 `markSeen(id)`**：无论以下哪一种情形发生，均调用同一个 `markSeen(id)` 将 `seenSeq[id] = Math.max(seenSeq[id] ?? 0, s.attentionSeq)` 立即写入并持久化至 `sessionStorage['limpet.seen-status']`：
    1. 用户点击打开某个已有未读会话（且页面可见且聚焦，或用户主动在列表点击切换到该会话时）；
    2. 用户正在打开的 `activeId` 会话在后台收到关注态后，页面/窗口经 `visibilitychange`（变 `visible`）或 `focus` 恢复聚焦（**即使期间无任何新状态消息到达**）；
    3. 用户当前正聚焦查看 `activeId`（`activeId === id && document.visibilityState === "visible" && document.hasFocus()`）期间收到新的关注态（`done` 仍可触发一次侧边栏完成过渡动画后自然消退）。
  - `working` 与 `idle` 以及纯 `progress` 变更均**不**递增 `attentionSeq`，不触发未读计数；同一会话多次变更在未查看前仍只算 `1` 个未读会话。
- **唯一首帧基线、同页刷新与自清理**：
  - 已读序号映射 `seenSeq` 与初始化标记按标签页存放在 `sessionStorage`（key：`limpet.seen-status`），随列表同步清理已不存在的会话 ID；
  - **唯一首帧基线切点**：仅以**首个 WS `snapshot`**（即使 `items` 为空也立刻标记该标签页已完成基线初始化）作为全新标签页的历史基线，把当时已存在的关注态 `attentionSeq` 记入 `seenSeq`；HTTP `/api/term` 不充当基线；
  - 同标签页刷新重载时因 `sessionStorage` 已有初始化标记，保留尚未查看的未读状态；
  - 若未读会话自行转为 `working`、`idle`、`status == null`，或收到 `session_ended` / 在 WS `snapshot` 中缺席消失，自动移出未读集合，`x` 立即减 `1`。
- **Title 与 Favicon 实时渲染（含异步竞态防护）**：
  - 离线 Canvas 一次性合成 `64×64` 带右上角高对比度描边红点的 PNG data URL 后缓存复用（Canvas 不可用时降级为内联 `data:image/svg+xml`）；
  - 异步合成/加载回调结束时，**必须按当前最新 `unreadCount` 重新判定**要应用的图标，严禁在 `0 → 1 → 0` 快速切换后把过时的红点 PNG 写回 DOM；
  - `x > 0` 时：`document.title` 设为 `(${x}) Limpet`，`<link rel="icon">` 的 `href` 切换为红点图标，且同步设置对应的 `type`（PNG 为 `image/png`，SVG fallback 为 `image/svg+xml`）；
  - `x === 0` 时：`document.title` 还原为 `"Limpet"`，`<link rel="icon">` 还原为 `"/limpet.svg"` 且 `type` 同步还原为 `"image/svg+xml"`。

### 3.3 关联交互修复契约（静默刷新解耦与网页端 `Shift + Enter` 换行）

- **静默刷新不触发按钮动画**：
  - 将内部防并发标志 `inFlight` 与用户手动刷新视觉态 `refreshing` 彻底分离；
  - **显式手动刷新（置 `refreshing = true`，旋转并禁用按钮）**仅包含：侧边栏顶栏「刷新列表」按钮、侧边栏错误提示区「重试」按钮、终端快速切换器 `#quick-switch` 错误区「重试」按钮；
  - **静默自动同步（置 `inFlight = true`，不置 `refreshing`，不旋转、不禁用按钮）**包含：5s 定时轮询、`visibilitychange`/`focus`/`online` 恢复同步、WS 未知 ID 补拉、`TerminalView.vue` 连接成功/断线结束/打开 `#quick-switch` 触发的 `refreshSessions`、`App.vue` 挂载/返回/`popstate`、以及 `SessionList.vue` 创建/重命名/关闭成功后的列表刷新；
  - 若静默刷新在途期间用户点击手动刷新，手动刷新通过递增 `refreshVersion` 覆写结果，且无论静默请求与手动请求谁先结束，均确保各自标志正确复位而不提前关掉旋转态或锁死 `inFlight`。
- **网页端终端 `Shift + Enter` 换行（严格限定于前台实证 Harness + 完整 IME 保护）**：
  - 不在前端模拟 Kitty keyboard 协议栈，也不应答 `CSI ? u`；
  - 在 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 中，待 `terminal.open(host)` 挂载完成后再对 xterm 辅助输入节点（`.xterm-helper-textarea`）显式注册 `compositionstart` / `compositionend` 监听，并维护单调计数器 `compositionGen`：
    - `compositionstart`：递增 `compositionGen` 并置 `composing = true`；
    - `compositionend`：捕获当前 `gen = compositionGen`，并调度一个**排在 xterm 6.0.0 `CompositionHelper` 的 `setTimeout(0)` 宏任务之后**的宏任务（例如在 `setTimeout(0)` 内再排定下一轮或同等后序 `setTimeout(..., 0)` 宏任务，而非 `Promise` 微任务或不可保序的 `rAF`），仅当 `gen === compositionGen` 时才将 `composing` 清为 `false`（防止旧回调清掉新一轮已开始的组合态）；
  - 在 `attachCustomKeyEventHandler` 中，**仅当**同时满足：
    1. worker 经前台进程实证且未因根 `clear` 停用的当前会话 `activeHarness === 'agy' || activeHarness === 'codex'`（纯 OSC `app` 或历史启动 `cmd` 不单独开启）；
    2. 按键为纯 `Shift + Enter`（`event.key === 'Enter' && event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey`）；
    3. 非 IME 组合与待提交宏任务阶段（`!composing && !event.isComposing && event.keyCode !== 229`）；
  - 执行分支：
    - `keydown`：调用 `event.preventDefault()`，通过 `sendInput` 发送 `\x1b[13;2u`，返回 `false`；
    - `keypress`：仅返回 `false`（不重复发送），防止 xterm.js 吐出多余 `\r` 误提交；
    - `keyup`：直接放行返回 `true`，不绕过 xterm 内部按键状态清理。
  - 所有非 Harness 会话（普通 `zsh`/`bash`、直接运行的 `vim`，以及 `codex`/`agy` 将前台让给外部编辑器时）以及所有 IME 组合/待发送阶段，完全走未改动的 xterm.js 原生键盘处理路径；移动端输入条 `composerEnter` 保持原行为不变。

## 四、非目标

- **暂不实现完成音效（Web Audio）与系统通知（Web Notifications / Web Push）**：本轮按明确需求 hold；所建设的 `/api/ws/events` 与 `attentionSeq` 机制已天然兼容后续挂接。
- **不在前端实现 Kitty 键盘协议栈模拟或 `CSI ? u` 查询应答**。
- 不修改 `/api/ws/term/{id}` 终端数据帧协议与 Spec 011 稳态快照历史录制；
- 不扩展支持 `agy` / `codex` 之外的第三方 CLI 专用规则，不修改 `limpet ls` 列输出；
- 不修改 `deploy/install.sh` 或部署生产服务，不引入新的外部 Go/npm 依赖或数据库。

## 五、验收标准

1. **后端单测（`go test -race -count=1 ./server` 全通过）**：
   - 回调有序队列：容量 `256` 内严格保序 `working → done → idle` 与 `clear → 新记录`（保证快轮次必报与多 ID 精确清理）；安全合并路径下合并同边界瞬态 `working` 且不丢失 `sawWorkingSinceDone`；**另有无法合并的满队列测试**验证进入有损降级后不阻塞 `gridMu`/PTY 且绝不残留过期旧状态；独立单飞发送器合并、`probe` 无阻塞读取；
   - OSC 7501 解析（BEL/ST、同 ID 整条替换、父级 App 动态继承、多 `ID` 子树 `state=clear`、`ESC c` 复位清空、`blocked > working > error > done > idle`、256 条 LRU、`progress *int` 区分 `0%` 与 `nil`、`Title` 排除、`updatedAt` 不进等值比较、`Message` BiDi 剥离与 120-rune 截断）；
   - 每记录独立 `alertSeq` 语义：已读 A（`done`）→ 未读 B（`blocked`）→ `clear` B 重新露出 A 时不复亮、`blocked` 仅 `progress` 变更不分配新 `alertSeq`、容量内同 `ID` `<200ms` 快轮次 `done → working → done` 必推进 `alertSeq`；
   - `WritePty` 对 `\x1b]7501;?` 的 `16` 槽独立高优队列放行（满 64 槽 `queryQueue`、有活跃 viewer 时不被挤丢；自身满 16 槽丢旧保新不阻塞 `gridMu`；不动 `CSI c`）；per-viewer 期待窗口识别跨输出帧/重建 `continuation` 中的 `\x1b]7501;?` 查询，精确剥离 `50ms` 内完成的 BEL / 裸 `?` / 拆帧 ST（含在 `ESC` 与 `\` 断开），`50ms` 窗口内单按 `Esc` 后静默正常释放给 PTY、**`50ms` 超时与下一帧普通按键同时就绪时严格保序**，失配/溢出原样释放，剥离后夹带按键正确写入与晋升 `owner`，仅回包不晋升 `owner`；
   - 无 OSC 133 的普通 Shell 中 `1s` 低频检查覆盖：`agy` 仅发 `idle` 后退出、`SIGKILL` 强杀、`node` 包装器同 PGID 成员晚启动/先退出、回到 Shell 清空 `done`/`error`/`idle` 残留；以及直接启动 `codex`/`agy` 交出前台给外部进程或发出 OSC 7501 根 `clear`（覆盖同 PGID 拉起 Vim）时立即清空 `harness`、有效恢复后重新开启；
   - 启动序先 `listenControl`/`serveControl` 就绪再 `reconcileWorkers()`、Web `create` 登记切点后有界 `probeWorker` 对账（含 `ready: false` 逻辑结束不删 socket 且不返回不可接入 ID，保留旧 worker `Ready == nil` 兼容）、统一 `applyStatus`（已结束会话拒绝晚到 `status` 不复活）、`op: "ended"` 自然退出即时逻辑结束、`status: null` 明确清空；
   - 同一串行序锁保护的状态提交/结束与 `/api/ws/events` 原子切点/入队、单写者先发快照再发增量、满队列慢消费者踢出隔离、后台 `15s` 失效巡检（复用 `applyStatus` 修复丢失的最后一次 `clear`，`staleSocket` 执行 `dropStale`，`ready: false` 仅 `markEnded`，并同步巡检清理 `m.drainingSockets`）、`websocket.Accept` 同源检查；**另有延迟收尾并发验收（覆盖三种结果）**：故意延迟 worker 收尾，让巡检先收到 `ready: false` 并提交 `markEnded`（确保 `session_ended` 严格仅广播一次且会话不经 `discover` 复活），验证：
     1. 正常慢收尾：已经在途的 `closeSession` / `stopWorkerAndWait` 仍等到 worker 自行撤掉 socket 后才返回成功；
     2. 收尾超时后重试：首次 `closeSession` 超时返回 503 后，再次调用 `closeSession` 仍经「已逻辑结束但 `.sock` 尚存」路径继续 `stopWorkerAndWait` 并等到 worker 收尾完成后返回成功（不误返 404）；
     3. 逻辑结束后强杀：worker 在 `markEnded` 后被 `SIGKILL` 未自撤 socket 时，后台 `15s` 巡检（即使无在线 WS 订阅者）与重启/列表 `scanWorkers` 扫描均可在确认 `staleSocket` 后清理残留 `.sock` 文件，且不复活会话、不重复广播 `session_ended`。
2. **前端构建与逻辑验证**：
   - `cd web && pnpm build`（含 `vue-tsc -b`）通过零报错；
   - 前端单元测试覆盖：`attention` 状态机（`attentionSeq` 去重、首帧空/非空 WS `snapshot` 唯一基线、同页刷新保留未读、**后台收到 `done` → 聚焦切回无新消息 → 再失焦不复亮**、打开已有未读会话再失焦不复亮、前台收信即写 `seenSeq` 再切走不复亮、`session_ended` 及重连 `snapshot` 缺席 `knownAtConnect` ID 减数清理）、**建连在途期由 HTTP 新建的普通 Shell 不被紧随而来的旧 WS `snapshot` 误删**、HTTP vs WS 逆序合并与 `endedVersion` 挡住任意慢 HTTP（含未知 ID 缓冲与 `pendingRefetch`）、手动与静默刷新并发双向完成顺序、`favicon` `0 → 1 → 0` 异步竞态与 `type` 属性同步恢复，以及 `Shift + Enter` 按前台实证 `harness` 开关、修饰键、`isComposing` / **`compositionend` 宏任务延迟清标志且旧 `compositionGen` 不覆写新一轮组合态**、`keydown`/`keypress`/`keyup` 分发逻辑。
3. **隔离环境真实端到端验收（遵循 `AGENTS.md` 使用 `LIMPET_HOME=~/.limpet-dev`，两段测试服务严格串行启停）**：
   - 使用绝对路径 `.runtime/limpet-server-012`（`-tags limpet_embed`）与显式 `LIMPET_HOME="$HOME/.limpet-dev"`、空闲端口启动第一段功能验收服务（确保此时 `~/.limpet-dev` 无其他服务占锁），通过 Playwright 真实浏览器验证：
     - **纯 WS 后台事件链路**（不依赖 5s 轮询）：恢复空窗对账、后台会话 mock `codex` 完成 `working → done` / `blocked` / `error`、自然退出（`op: "ended"`）与强杀兜底后红点与 `(x)` 自动消除；
     - **后台切回与多会话未读**：后台收到 `done` → 切回并聚焦该会话（无新消息）→ 再失焦确认不复亮；
     - **HTTP vs WS 竞态 & 刷新按钮**：受控构造超过 15 秒才返回的旧 HTTP 响应不回滚较新 WS `clear` / `session_ended`；静默轮询与切会话期间刷新按钮不旋转、不禁用，点击手动刷新正常旋转并完成复位；
     - **键盘、Vim 与 IME**：在 mock 与真实 `codex` 会话中分别验证 `Shift + Enter` 发出 `\x1b[13;2u` 字节与真实 `codex` CLI 插入换行不提交；**使用真实 `VISUAL=vim` 路径验证 `codex` 同 PGID 拉起 Vim 时退回原生键盘（不误退插入模式）**；在**已开启 Harness 改写的会话中**验证 IME 组合输入与选词回车提交正常；验证普通 Shell 保持原行为；
     - 暗色/浅色主题与移动端 `#quick-switch` 布局无溢出。
   - **未实证外部契约现场补验（在第一段测试服务停服前执行）**：同一 `~/.limpet-dev` 第一段测试服务上拉起已登录的真实联网 `agy`，完成一轮真实对话与正常退出（条件允许并触发一次 `error`），实测 `Shift + Enter` 换行与侧边栏/红点/消退全链路；若因外部登录态或网络条件受限，须在验收报告中显式保留为未完成项，不得静默跳过。
   - **串行运行既有重连回归**：关闭第一段测试服务全部本轮会话并普通 `kill` 停服、确认释放 `server.lock` 后，以显式 `LIMPET_HOME="$HOME/.limpet-dev"`、`SERVER_BIN="$PWD/.runtime/limpet-server-012"` 与独立空闲端口对运行 `tests/limet-reconnect-browser-test.mjs` 全量通过。

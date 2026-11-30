# Spec 012：AI Harness（agy / codex）状态识别、侧边栏显眼动效与标签页未读提醒

- 日期：2026-11-30
- 状态：草稿（待 GPT 审阅）
- 来源与前置实证：基于本轮只读实机探测与仓库源码核查，各外部契约的实证边界如下：
  - **已实证（`codex` 0.172.0）**：在剥离 `TERM_PROGRAM`、`GHOSTTY_RESOURCES_DIR` 等环境变量、仅保留 `TERM=xterm-256color` 的纯 PTY 下默认发出 OSC 7501 完整生命周期：`state=idle:app=codex` → 启动初始化约 20ms 的 `working → idle` 短暂抖动 → 提交任务后 `state=working:app=codex` → 本轮正常完成后 `state=done:app=codex`（`Ctrl+C` 中断回 `idle` 而非 `done`）；发送 Focus-In `\x1b[I` 不清 `done`，用户按键后切回 `idle`；正常退出发 `\x1b]7501;state=clear\x1b\`。
  - **已实证（`agy` 1.5.20）**：启动时发 `\x1b]7501;?\x07` 主动探测终端能力，收到 `libghostty` 协议应答后立刻开始上报 OSC 7501（`app=antigravity`，BEL `\x07` 结尾，如 `state=blocked:kind=auth:app=antigravity:msg=...`），但部分退出路径（如登录屏 `Ctrl+C`）仅发 `state=idle:app=antigravity` 而非 `state=clear`。
  - **已实证（Shell 内手动启动进程识别）**：在交互式 Shell（`bash`）PTY 内手动启动 `agy` 或 `codex` 时，通过 PTY 前台进程组（`TIOCGPGRP`）与 `/proc/<pid>/comm` 可稳定识别 `agy` 与 `codex`。
  - **已实证（`libghostty` Go 绑定）**：`go.mod` 当前锁定的 `go.mitchellh.com/libghostty@v0.0.0-20261123035439-5bbe1d0d0990` 已内置 `WithProgramStatus`（兼容 BEL 与 ST 结尾、自动 base64 解码 `msg`、自动经 `WritePty` 回复 `7501;?` 查询）与 `WithSemanticPrompt`（OSC 133）。
  - **已实证（静默刷新误触发旋转动画）**：[sessions.ts](file:///home/lightless/program/limpet/web/src/sessions.ts) 的 `refresh({ silent: true })`（5s 定时轮询、`visibilitychange`/`focus`/`online`）与 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 连接成功触发的 `refreshSessions` 均复用同一个 `refreshing` 响应式标志，导致侧边栏手动刷新按钮每 5 秒被禁用并触发 `animate-spin`。
  - **已实证（迁移 xterm.js 后网页端 `Shift + Enter` 不能换行）**：`189a3bc` 迁移至 `@xterm/xterm` 6.0.0 后，xterm.js 对 `Enter`（`keyCode === 13`）忽略 `shiftKey` 且不处理 Kitty keyboard protocol（`CSI > / = / < u`），恒发送 `\r` 导致误提交；本地实测验证：`agy` 1.5.20 启动发送 `\x1b[>4m\x1b[>4;2m\x1b[>5u` 且支持 `shift+enter`（`\x1b[13;2u`）与 `alt+enter`（`\x1b\r`）换行；`codex` 0.172.0 在 `TERM=xterm-256color` 下实测 `\x1b[13;2u` 与 `\x1b\r` 均能插入换行（而 `\x1b[27;2;13~` 与 `\n` 被忽略）；在 `zsh` 中 `\x1b\r` 插入多行缓冲换行、在 `bash` 中无乱码，而无 Kitty 协议时发 `\x1b[13;2u` 会在 `bash`/`zsh` 产生 `;2u` 乱码。
  - **未实证外部契约（须在隔离实机验收阶段核实）**：受限于沙盒断网且未复用用户真实登录态，`agy` 登录后完整对话轮次的 `working → done` / `error` / 正常退出 OSC 7501 序列尚未现场实测（目前仅从二进制 `termstatus` 符号与 1.4.0/1.5.x 内嵌 changelog 确认其支持），实施后验收阶段须在隔离开发环境中实际跑一轮联网 `agy` 对话核验。
- 关联：
  - 不修改既有 `/api/ws/term/{id}` 终端数据帧协议（[Spec 003](003-2026-11-23-libghostty-worker-host.md)、[Spec 004](004-2026-11-23-multi-view-session.md)、[Spec 005](005-2026-11-23-heartbeat-auto-reconnect-and-systemd.md)）；
  - 不修改 [Spec 011](011-2026-11-28-snapshot-history-recording.md) 的稳态快照历史录制格式与调度契约；
  - 保持旧版 `worker` 升级过渡期兼容：未携带新字段的旧版 `worker` 在升级期间仍被正常列表、连接与使用，前端按普通无状态会话平滑降级。

## 目标

1. **准确识别 Harness 身份**：识别任意会话当前正在运行 `agy` 还是 `codex`，既覆盖预设或 CLI 直接启动，也覆盖在普通 Shell 内手动启动与退出后恢复。
2. **精准感知四类状态**：基于原生 OSC 7501 协议结合前台进程兜底，识别并同步展示 `working`（工作中）、`done`（已完成）、`blocked`（待处理：等审批 / 等回复 / 等登录）与 `error`（出错），以及平静待命的 `idle`。
3. **实时推送与侧边栏显眼动效**：突破现有 5 秒可见期轮询延迟，通过独立事件通道实时同步状态；在侧边栏会话行与移动端快速切换器中提供清晰醒目、明暗主题一致且尊重 `prefers-reduced-motion` 的视觉动效与状态标识。
4. **标签页全局未读提醒与消退**：任一会话进入未查看的关注态（`done` / `blocked` / `error`）时，在浏览器标签页标题开头显示 `(x) Limpet` 并在 favicon 叠加小红点；用户点进对应会话或切回正在查看的前台会话后，对应数字与红点立即消退。
5. **关联交互体验修复**：修复侧边栏后台静默刷新误触手动刷新按钮旋转与禁用，以及修复网页端终端 `Shift + Enter` 换行。

## 一、Harness 识别与 OSC 7501 协议契约（Worker 侧）

### 1.1 Harness 规范化映射与展示边界

- 收到 OSC 7501 上报或前台进程识别时，按以下规则归一化 `harness` 标识：
  - `app` 为 `"antigravity"` 或 `"agy"`（忽略大小写及首尾空白），或前台进程 `comm` 为 `"agy"` → `harness = "agy"`；
  - `app` 为 `"codex"`（忽略大小写及首尾空白），或前台进程 `comm` 为 `"codex"` → `harness = "codex"`；
  - 其他未知 `app` 值**不得**写入 `harness` 字段（防止不可信终端输出伪造或劫持 `agy` / `codex` 徽标）；若普通程序（非 `agy` / `codex`）主动发送合规 OSC 7501 序列，允许解析其结构化状态用于展示，并在退出回到 Shell 时自动清空。

### 1.2 OSC 7501 探测应答与去重契约

- 仅对主网格 `grid` 注册 `libghostty.WithProgramStatus` 与 `libghostty.WithSemanticPrompt`；`shadow` 影子网格**不**注册上述回调，避免备用屏/主屏切换时重复触发或重复应答。
- **Worker 始终代答探测查询**：当 `WritePty` 回调产出以 `\x1b]7501;` 开头的能力探测应答（`\x1b]7501;?:states=...`）时，无论当前是否存在活跃 viewer，worker 均须直接将其写回 PTY；**不得**被现有的 `hasLiveViewer()` 抑制逻辑丢弃（浏览器端 `@xterm/xterm` 不支持 OSC 7501，若抑制会导致 `agy` 静默放弃上报）。
- **Viewer 输入路径去重与防误抢占**：
  - 在 `readViewer` 接收到的用户输入字节中，将 `\x1b]7501;` 应答序列纳入终端自动报告识别范围（`isTerminalReportOnly` / `consumeOSCReport`），使其**不得**触发 `owner` 晋升或 PTY 窗口尺寸调整；
  - 当支持 OSC 7501 的本地 CLI 终端（如 Ghostty）经 `limpet attach` 接入并自动回复 `\x1b]7501;?:...`（BEL `\x07` 或 ST `\x1b\\` 结尾）时，worker 应在写入 PTY 前剥离该能力查询应答片段（仅剥离 `?` 查询应答，保留正常用户输入），避免与 worker 代答形成双份回包；
  - worker 仍将程序输出流中的 `\x1b]7501;state=...` 序列原样透传给所有已接入的 viewer，保留本地原生终端的原生标签页状态指示体验。

### 1.3 OSC 7501 记录表与状态聚合

- worker 遵循 OSC 7501 规范维护按 `ID` 索引的记录表：
  - 上限 `256` 条记录；超出上限时淘汰最近最少更新（LRU）的记录；
  - `ID == ""` 表示根记录；子记录（如 `"build/test"`）若 `App` 为空，向上继承最近父级记录（含根记录）的 `App`；
  - 收到 `state=clear` 时，清除目标 `ID` 及所有 `<ID>/...` 嵌套子记录；`ID == ""` 时清空整张记录表；终端执行全复位（`ESC c`）时由 `libghostty` 触发空 `ID` clear。
- **会话级对外状态聚合**：从当前存活记录中按严重/活跃优先级 **`blocked > working > error > done > idle`** 选出代表状态（同优先级取最近更新的记录）：
  - 若记录表非空，对外输出该聚合状态；
  - 若记录表为空，但检测到当前前台 harness 为 `"agy"` 或 `"codex"`（含启动预设为 `agy`/`codex` 或 Shell 内手启尚未发出首次 OSC 7501），对外输出 `harness = "agy" | "codex"` 且 `status = { state: "idle" }`；
  - 若记录表为空且无前台 harness，对外输出 `harness = ""`、`status = nil`。

### 1.4 不可信文本安全净化

- `ProgramStatus` 中的 `Title` 与 `Message` 来自子进程输出，属于不可信输入：
  - 服务端在存入对外状态前须剥离所有不可见格式字符与双向文本控制字符（Unicode `Cf` 类别，含 `U+061C`、`U+200E..U+200F`、`U+202A..U+202E`、`U+2066..U+2069` 等）及残余控制符；
  - 将换行、制表与连续空白折叠为单个空格并去首尾空白，按 Unicode 码点（rune）截断至最多 `120` 字符（超出附加 `…`）；
  - 前端仅允许通过文本插值或元素属性（如 `title`）纯文本渲染，禁止 HTML 注入（`v-html`），且**禁止**将 `message` / `title` 拼接到 `document.title` 中。

### 1.5 `working` 短抖动防抖与即时终态

- 为消除 `codex` 启动初始化期间约 20ms 的 `idle → working → idle` 瞬态抖动，worker 对 `working` 状态应用**启动防抖**：
  - 当聚合状态从非 `working` 跃迁为 `working` 时，启动 `200ms` 防抖定时器（生产默认值 `200ms`，允许单测注入短时间参数）；
  - 若在 `200ms` 窗口内回到 `idle` 或状态被清空，取消定时器，**不**对外发布该次短暂 `working`；
  - 若在 `200ms` 窗口内跃迁为 `done`、`blocked` 或 `error`，立即取消 `working` 定时器并零延迟对外发布该终态；
  - `done`、`blocked`、`error` 以及从已发布 `working` 回到 `idle` / 清空均**零延迟**对外发布。

### 1.6 前台进程组识别与脏状态兜底清理

- 为支持普通 Shell 会话内手动启停 `agy` / `codex`，并兜底处理 `agy` 退出仅发 `idle` 不发 `clear` 或子进程被 `SIGKILL` 强杀的情况：
  - worker 利用持有的 PTY 主端描述符，通过 `TIOCGPGRP` 获取当前前台进程组 `pgrp`；
  - **按变更缓存以控制开销**：仅当 `pgrp` 发生变化、收到 `probe` 请求或发生状态迁移校验时才查询 `/proc`，不在稳态下无条件高频全盘扫描 `/proc`；
  - 查询时优先读取 `/proc/<pgrp>/comm`（及同进程组关联进程，兼容如 `node` 包装拉起 `codex` 的短暂过渡期，必要时在短延迟窗口内复检一次）；
  - 当会话主进程为交互式 Shell（`zsh` / `bash` / `sh` / `dash` / `ksh` / `fish`）且前台进程组回到 Shell 主进程本身，或收到 `WithSemanticPrompt` 的 `SemanticPromptStart` 事件且经前台进程组复核确认已回到 Shell 时，自动清空残留 OSC 7501 记录表与 `harness` 归属（防止误杀：仅在复核确认前台已非 `agy`/`codex` 时清空）。

### 1.7 单调修订号 `statusSeq` 与锁边界

- 每个 worker 会话维护严格单调递增的 `statusSeq uint64`（自 `0` 起始）：
  - 每次对外可见快照发生变化（含 `harness` 变更、`state` 迁移、清空为 `nil`，或 `blocked` 状态下 `kind` / 净化后 `message` 发生改变，或 `done` 再次从新轮次产生）时递增 `statusSeq`；
  - 相同的稳态快照重复上报（如重复发送完全一致的 `idle`）不递增 `statusSeq` 也不触发冗余广播；
  - 当状态转回 `working` 并伴随 `progress` 大幅度步进或状态保持不变仅进度微调时：侧边栏进度变更**不得**触发前端未读数增加，也**不应**因进度高频刷屏（如每次 +1% 的无节制控制消息）压垮 `server.sock`；同一 `working` 状态下的连续进度更新应在 worker 侧做合理合并节流（或仅在 `state`/`kind`/`message`/`harness` 变化时实时推送）。
- **锁与阻塞边界**：`WithProgramStatus`、`WithSemanticPrompt` 与 `WritePty` 回调均在 `s.gridMu` 临界区内同步触发，回调内部**严禁**再次请求 `s.gridMu`、访问 `/proc` 或执行任何阻塞 I/O；回调只负责在轻状态保护下更新原始状态并向专用状态协程发送非阻塞唤醒信号，由状态协程在 `s.gridMu` 外完成防抖、进程检查、聚合与 `server.sock` 上报。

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
  - `progress` 仅在 `0..100` 有效范围内输出（`omitempty` 或指针区分未上报 `-1` 与 `0%`）；
  - `message` 为经过 §1.4 净化后的单行文本，空串省略；
  - `updatedAt` 为该对外状态生效时的 Unix 毫秒时间戳。

- **Worker `probe` 握手响应（`handshakeAck`）**：新增可选字段 `harness`（`string, omitempty`）、`status`（`*harnessStatus, omitempty`）、`statusSeq`（`uint64, omitempty`）。
- **`GET /api/term` 列表接口**：每条会话对象新增可选字段 `harness`、`status`、`statusSeq`（语义同上）。保留原有 `cmd` 字段含义不变（始终反映会话初始启动命令，如 `zsh`、`codex`、`agy`），不修改 `sessions.json` 持久化结构与 `limpet ls` 输出契约。

### 2.2 Worker → Server 即时上报与防乱序

- 在本地控制通道（`server.sock`）新增 `op: "status"` 请求，载荷包含 `uuid`、`harness`、`status`、`statusSeq`：
  - worker 状态协程以**单飞合并 + 短超时（如 `300ms`）**模式发送最新快照（发送期间若又有更新，结束后再补发最新一份，跳过过时中间态）；
  - 若 `server.sock` 不存在、连接被拒绝或 `limpet-server` 正在重启，worker 静默忽略（不打印高频错误日志，绝不阻塞 PTY 读循环或影响会话存活）；
  - `limpet-server` 重启恢复阶段通过 `recoverWorkers` / `probeWorker` 自动补齐在途会话的最新 `harness`、`status` 与 `statusSeq`。
- **防乱序与一致性**：
  - server 在内存中按 `uuid` 缓存最近接受的 `(harness, status, statusSeq)`；
  - 无论来自 `server.sock` `status` 推送还是 `probeWorker` 探测，仅当 `incoming.statusSeq > cached.statusSeq`（或该会话此前尚无缓存记录）时才更新缓存；仅当有效内容或 `statusSeq` 推进时才向前端事件流广播，杜绝慢 `probe` 覆盖新 `clear` 的并发乱序。

### 2.3 Server → Web 全局事件流（`GET /api/ws/events`）

- 新增只读 WebSocket 端点 `GET /api/ws/events`：
  - 复用 `github.com/coder/websocket`，受现有的 `http.NewCrossOriginProtection()` 保护，无额外鉴权逻辑（沿用前置 Cloudflare Access / 反向代理边界）；
  - 复用 Spec 005 心跳契约：每 `20s` 下发 `{"type":"ping"}`，前端回发 `{"type":"pong"}`，连续 `60s` 未听到对端消息按 `4002` 关闭；
  - **建连即推送全量状态快照**：

    ```json
    {
      "type": "snapshot",
      "items": [
        { "id": "...", "harness": "codex", "status": { ... }, "statusSeq": 3 }
      ]
    }
    ```

    从而消除前端拉取 `GET /api/term` 与建立 WS 连接之间的时间差事件丢失。

  - **增量广播消息**：
    - 状态变更：`{"type":"status","id":"...","harness":"agy","status":{...}|null,"statusSeq":5}`；
    - 会话结束（主动关闭 `handleClose` 或探测确认 socket 失效 `dropStale`）：`{"type":"session_ended","id":"..."}`。
  - **背压与生命周期隔离**：每个前端订阅者维护有界发送通道（如容量 `64`）与 `5s` 写超时；慢消费者超时直接以 `4001` 踢出，绝不阻塞 `handleControl` 或拖慢其他在线客户端。
- **前端后台标签页保活与重连**：
  - 即使 `document.visibilityState !== 'visible'`（用户切到其他标签页），`/api/ws/events` **保持长连接不断开**，保证标签页标题 `(x)` 与 favicon 红点在后台实时更新（HTTP `5s` 轮询继续保留现有后台暂停策略）；
  - 前端断线后采用有上限的指数退避重连，并在检测到认证失效（复用既有 `authExpired` 信号或前置探测遇 `opaqueredirect`）时立即停止重连并提示重新登录。

## 三、前端侧边栏动效、移动切换器与标签页未读提醒契约

### 3.1 会话行徽标与四态显眼动效

- **命令/Harness 徽标**：侧边栏会话行徽标显示 `s.harness || s.cmd`，保留并复用已有 `codex` 紫色与 `agy` 琥珀色明暗双主题配色；在普通 Shell 中启动或退出 `agy` / `codex` 时，徽标动态随之切换与恢复。
- **状态指示与显眼动效（[SessionList.vue](file:///home/lightless/program/limpet/web/src/components/SessionList.vue)）**：
  - 所有视觉增强必须兼容暗色（默认）与浅色（`[data-theme="light"]`）主题，并保持现有 288px 桌面侧栏宽度下的紧凑单/双行布局不发生高度抖动或水平溢出；
  - 当系统设置 `@media (prefers-reduced-motion: reduce)` 时，连续动画退化为静态高对比色条、色点与清晰状态标签，不强行播放闪烁/位移动画。

  | 状态 | 侧边栏行显眼视觉表现 | 短标签 / 提示 | 消除 / 恢复时机 |
  | --- | --- | --- | --- |
  | `working` | `3px` 蓝色/主强调色左侧条 + 整行柔和水平微流光扫描动画 + 旋转指示器 | `工作中`（若有 `progress` 可显示如 `42%`） | 状态迁移至其他态或清空 |
  | `done`（新完成瞬间） | 触发一次持续约 `1.2s` 的明显完成高亮动画（绿色光泽扫过整行 + 勾选图标弹性出现） | `已完成` | 动画结束后转为「未读已完成」或「已读」态 |
  | `done`（未读挂起态） | 清晰绿色 `3px` 左侧色条 + 柔和绿色底色高亮 + 静态勾选标识 | `已完成` | 用户点进/聚焦查看该会话，或开始下一轮 `working` / 回 `idle` |
  | `blocked` | 醒目琥珀色（`--limpet-warn`）`3px` 左侧色条 + 柔和呼吸底色高亮 + 脉冲圆点 | 按 `kind` 显示 `待审批` / `待回复` / `待登录` / `待确认`；`title` 展示净化后 `message` | 用户操作后离开 `blocked`（点进仅清标签页未读计数，若仍阻塞则侧边栏继续保留阻塞态提示） |
  | `error` | 醒目红色（`--limpet-danger`）`3px` 左侧色条 + 柔和红色底色 + 异常标识 | `出错`；`title` 展示净化后 `message` | 下一轮开始或清空 |
  | `idle` / 无状态 | 维持原有干净行样式与 `attached` 在线圆点 | 无额外标签 | — |

- **移动端快速切换器（`#quick-switch`）联动**：在 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 的 `#quick-switch` 列表中，将原有单一 `attached` 圆点扩展为按状态着色的指示点与紧凑状态标识（优先展示 `blocked` / `working` / `error` / 未读 `done`），使手机端全屏打开终端时也能快速分辨哪个后台会话需要关注。

### 3.2 网页 Favicon 小红点与 Title `(x)` 未读提醒契约

- **未读会话集合定义（以会话去重计数 `x`）**：
  - 一个会话 `s` 被计入当前标签页未读集合，当且仅当同时满足：
    1. `s.status?.state` 属于关注态集合 `{"done", "blocked", "error"}`；
    2. `s.statusSeq > (seenSeq[s.id] ?? 0)`；
    3. 用户此刻**并未**在前台聚焦查看该会话（即不满足 `activeId === s.id && document.visibilityState === "visible" && document.hasFocus()`）。
  - `working` 与 `idle` **不**计入未读集合；同一个会话即使连续产生多次状态变化，在未查看前仍只算 `1` 个未读会话（`x` 为当前未读会话个数）。
- **自动自清理**：
  - 若未读会话随后自行转为 `working`、`idle`、`status == null`，或通过 `session_ended` / 列表刷新退出消失，该会话自动移出未读集合，`x` 立即减 `1`（若清零则立刻恢复标题与图标）。
- **首帧基线与同页刷新语义**：
  - 已读序号映射 `seenSeq` 按浏览器标签页存放在 `sessionStorage`（key：`limpet.seen-status`），并在列表同步时剔除已不存在的会话 ID；
  - 若当前标签页首次打开（`sessionStorage` 中尚无基线记录），首份快照（`snapshot` 或首轮 `/api/term`）中已处于 `done` / `blocked` / `error` 的历史会话作为基线记入 `seenSeq`，避免新开一个标签页瞬间弹出历史遗留红点；
  - 若是同一标签页刷新重载（`sessionStorage` 已有记录），保留未点进会话的未读状态，新发生的后台事件继续累计未读。
- **点进消失（消退）规则**：
  1. 当用户点击打开某个会话 `id`（且页面处于可见状态），或在已打开某会话时页面从后台切回可见并获焦（`visibilitychange` 变 `visible` 或窗口 `focus` 时检查当前 `activeId`），立即将该会话的 `seenSeq[id]` 更新为当前 `statusSeq`；
  2. 一旦该会话被标记为已读：
     - `x` 立即重新计算并同步更新；
     - 若该会话状态为 `done`，侧边栏中该行的「未读高亮底色」随之消退；
     - 若该会话状态仍为 `blocked` 或 `error`（尚未在终端内处理），标签页未读计数与红点**依然消除**（用户已知晓并查看），侧边栏行本身保留清晰的 `待审批`/`出错` 视觉提示直至问题解除。
- **Title 与 Favicon 实时渲染**：
  - `x > 0` 时：
    - `document.title` 设为 `(${x}) Limpet`；
    - 页面 `<link rel="icon">` 的 `href` 切换为「在原 [limpet.svg](file:///home/lightless/program/limpet/web/public/limpet.svg) 基础上于右上角叠加高对比度小红点（带细描边以兼容深浅浏览器标签栏）」的动态图标（优先用离线 Canvas 一次性渲染 `64×64` PNG data URL 并内存复用；若环境不支持 Canvas 2D 则降级为内联 `data:image/svg+xml` 图标，零网络请求）。
  - `x === 0` 时：
    - `document.title` 还原为 `"Limpet"`；
    - `<link rel="icon">` 还原为 `"/limpet.svg"`（`type="image/svg+xml"`，确保切换回 SVG 时 MIME 属性同步恢复，避免部分浏览器缓存失效）。

### 3.3 关联交互修复契约（静默刷新解耦与网页端 `Shift + Enter` 换行）

- **静默刷新不触发按钮动画**：
  - 区分「内部请求在途防重叠（`inFlight`）」与「用户手动刷新视觉态（`refreshing`）」；
  - 仅在显式非静默刷新（如用户点击侧边栏「刷新列表」或错误态「重试」按钮）时将 `refreshing` 置为 `true`（禁用按钮并旋转图标）；
  - 所有后台定时轮询、前后台切回、网络恢复、事件流触发同步、切换/打开终端后的自动 `refreshSessions` 均走 `{ silent: true }`，不旋转、不禁用刷新按钮；若静默请求在途期间用户主动点击手动刷新，手动请求通过递增版本号覆盖前序静默请求，并在手动请求完成时正确复位 `refreshing` 与 `inFlight`。
- **网页端终端 `Shift + Enter` 换行**：
  - 在 [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue) 中通过 `terminal.parser.registerCsiHandler` 被动追踪 Kitty keyboard protocol 栈状态（`CSI > flags u` 压栈、`CSI = flags ; mode u` 设/改栈顶、`CSI < count u` 弹栈，区分主/备用屏或随 `ESC c` 复位 / `CSI ! p` 软复位 / 断连重建重置，支持重连后从 `libghostty` `FormatterExtraKittyKeyboard` 恢复；**不**主动应答 `CSI ? u` 查询，避免诱导 TUI 将其他按键全切入 Kitty 编码）；
  - 在 `attachCustomKeyEventHandler` 中拦截纯 `Shift + Enter`（`event.key === 'Enter' && event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey && !event.isComposing && event.keyCode !== 229`）：
    - `keydown` 时调用 `event.preventDefault()` 并发送序列：当 Kitty keyboard 当前栈顶标志 `> 0` 时发送 `\x1b[13;2u`，否则发送 `\x1b\r`（`ESC + CR`），随后返回 `false`；
    - `keypress` / `keyup` 时同样返回 `false`（不再重复发送），防止 xterm.js 额外吐出 `\r` 造成误提交；
    - 保留现有移动输入条 `composerEnter` 的 `Shift + Enter` 换行行为不受影响。

## 四、非目标

- **暂不实现完成音效（Web Audio）与系统通知（Web Notifications / Web Push）**：本轮按明确需求 hold；所建设的 `/api/ws/events` 与 `statusSeq` 状态机已天然兼容后续挂接音效与通知策略。
- 不修改 `/api/ws/term/{id}` 终端数据帧协议与 Spec 011 稳态快照历史录制；
- 不扩展支持 `agy` / `codex` 之外的第三方 CLI 专用规则（其他程序仅在主动遵循规范发送 OSC 7501 时兼容呈现，不写入 `harness`）；
- 不修改 `deploy/install.sh` 或部署生产服务，不引入新的外部 Go/npm 依赖或数据库。

## 五、验收标准

1. **后端单测（`go test -race -count=1 ./server` 全通过）**：
   - OSC 7501 解析（BEL/ST、多 `ID` 子树继承与 `state=clear`、`ESC c` 复位清空、优先级 `blocked > working > error > done > idle`、256 条 LRU 上限、`Message` BiDi/控制字符剥离与 120 字符截断）；
   - `WritePty` 对 `\x1b]7501;?` 的应答在有活跃 viewer 时不被抑制；viewer 回传的 `\x1b]7501;?:...` 自动应答被识别为终端报告（不触发 `owner` 抢占）且从 PTY 输入中被剥离；
   - `200ms` 防抖准确过滤瞬态 `working → idle`，且 `working → done/blocked/error` 零延迟立即放行；
   - Shell 内前台进程检测识别与返回 Shell 提示符（含仅发 `idle` 无 `clear` 及 `SIGKILL` 强杀子进程）后清空脏状态；
   - `server.sock` `status` 上报单飞防乱序（旧 `statusSeq` 晚到不覆盖新状态）；`/api/ws/events` 快照推送、增量广播、`session_ended` 清理、20s 心跳、慢消费者 `4001` 隔离与旧版 worker 无新字段平滑降级。
2. **前端构建与逻辑验证**：
   - `cd web && pnpm build`（含 `vue-tsc -b`）通过零报错；
   - 前端单元测试（Node 原生测试或轻量逻辑测试）覆盖 `attention` 状态机：未读计数去重、首次基线不误报、`working`/`idle` 不记未读、点进即消、`activeId` 在后台收信后切回获焦即消、`session_ended` 自动减数、动态 title `(x) Limpet` ↔ `Limpet` 与 favicon SVG ↔ 含红点图标切换逻辑；以及 Kitty keyboard 栈追踪状态机单测。
3. **隔离环境真实端到端验收**：
   - 在隔离目录与空闲端口编译并运行带 `-tags limpet_embed` 的 `limpet-server`，通过 Playwright 真实浏览器验证：
     - 多会话并存下，后台会话经 mock `codex` 完成一轮对话（`working → done`）及产生 `blocked` / `error` 时，侧边栏实时呈现对应显眼动效与标签，无需等待 5 秒轮询；
     - 未查看该会话时，网页 `document.title` 变为 `(1) Limpet`（多会话未读显示 `(2) Limpet`），`<link rel="icon">` 切换为带红点的 data URL；
     - 即使当前位于另一个会话或页面切入模拟后台态，事件仍实时送达；点进未读会话后，对应 `(x)` 减 1，全部查看后 `document.title` 恢复 `Limpet`、favicon 恢复 `/limpet.svg`；
     - 在普通 Shell 会话中手动启动与退出 `codex` / `agy`，侧边栏徽标动态切换并在退出回到 Shell 后清零残留状态；
     - 5s 定时静默刷新与切会话自动刷新期间，侧边栏刷新按钮保持不旋转、不禁用；点击刷新按钮时正常旋转并在完成后停止；
     - 网页端终端按下 `Shift + Enter`：在开启 Kitty keyboard 的场景（如 `agy` / 注入 `\x1b[>5u`）发出 `\x1b[13;2u` 且不附带多余 `\r`；在未开启 Kitty 的场景（如 `codex` / `zsh`）发出 `\x1b\r`，实测在 `codex` 中插入换行而不提交，在 `bash`/`zsh` 中不出现 `;2u` 乱码；重连已运行的 Kitty 会话后 `Shift + Enter` 仍生效；
     - 明暗双主题（`dark` / `light`）与窄屏移动端（`#quick-switch`）布局无溢出与明显视觉缺陷，且原有 WebSocket 终端重连/历史回归继续通过。
   - **未实证契约现场补验**：在隔离开发环境中实际启动登录后的 `agy` 并完成一轮真实对话，现场抓包/观测一次 `working → done` 与正常退出，确认侧边栏动效与红点消退完全闭环。

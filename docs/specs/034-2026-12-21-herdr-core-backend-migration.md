# Spec 034 后端迁移至 `herdr-core` 与父子终端视图

- 日期：2026-12-21
- 状态：修订待复审（针对 2026-12-21 审计 B1–B9 及建议 1–5 修订）
- 路线定位：后端迁移 + 手机 Chat 视图三阶段路线中的第 1 阶段（后续为 [Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md) Chat 框架 + `agy`、[Spec 036](036-2026-12-21-codex-chat-adapter.md) `codex` Chat）
- 前置实证基线（2026-12-21 本机实测 `herdr-core 0.1.23`）：
  - **传输协议**：本机默认 socket `${XDG_RUNTIME_DIR}/herdr-core/default.sock` 支持 OpenRPC generation 1 与 `hello(framed: true)` 9 字节帧头 `[channel u32 LE][kind u8][len u32 LE][payload]`（`0=DATA`、`1=CREDIT`、`2=CLOSE`、`3=RESIZE`、`4=FOCUS`、`5=FACTS`、`6=AUTOMATIC_INPUT`、`7=SIZE_CONTROL`）。
  - **事件通道**：`events.subscribe({})` 在响应中返回 `channel` 与全量 `terminals`（含 `live` 与 `finished`），增量事件通过该 `channel` 的 `kind=0` JSON 行推送（`created` / `labels` / `status` / `turn` / `title` / `size` / `lost` / `restarted` / `finished` / `removed`），慢消费触发 `missed` 后由上游在同一通道紧随下发 `fresh snapshot`。
  - **输入、尺寸与恢复行为**：`terminal.send` 受 `draft_wait`（实测人工按键后阻塞 `60s`）与安静等待（实测 `~1s`）约束，不适用于人类交互输入；`observe: true` 丢弃写入；以 `observe: false, resumed: true` 申报远端当前 `cols×rows` 并在远端改尺寸时回跟同尺寸，实测可在不抢占电脑端尺寸（`120×40 → 150×45`，手机输入与 PC 断连后均保持 `150×45`）的前提下实现毫秒级 `DATA` 直输；`keep: true` 终端进程因信号丢失时会关闭当前 `attach` 流（`CLOSE` / `lost`），但终端随后会自动 `restarted` 恢复。
  - **工作目录、已读与无 CAS 边界**：终端当前真实目录在 `foreground.cwd`（`terminal.cwd` 仅为启动目录），`events.subscribe` 无独立 `cwd` 变化事件；`turn` 每次离开 `working` 递增，桌面 Herdr 通过 `labels["herdr.seen"]` 存已读 `turn` 字符串；`terminal.label` 为无条件字符串覆写（无原子 CAS）。
  - **测试隔离硬约束**：在 `hc` 终端内运行的子进程默认继承 `HC_TERMINAL_SOCKET`、`HC_TERMINAL_ID`、`HC_SCOPE` 等上游上下文变量；隔离测试必须显式清除上述继承变量，并设置独立 `HC_SESSION`、`XDG_RUNTIME_DIR`、`XDG_DATA_HOME`、`XDG_CONFIG_HOME` 与隔离 `LIMPET_HERDR_SOCKET`，写操作及停服前必须核对隔离 `core.id`。

## 一、目标与范围

1. **单一终端宿主**：彻底放弃 Limpet 自建的 `worker`、`libghostty-vt`（cgo）、`creack/pty`、`limpet` CLI、`server.sock` 与快照录制，将 `limpet-server` 重构为面向本机 `herdr-core` 的纯 Go 单二进制 Web 网关（继续内嵌 Vue SPA），消除「`herdr-core` 内套娃运行 `limpet`」的双宿主架构。
2. **完整可见与可控**：手机与桌面网页直接看到并操作本机 `herdr-core` 托管的全部活跃终端，包括经 `hc run --bg` 派生的子 Agent 终端（展示父子层级关系），并支持按预设与 `hc` 模板新建终端。
3. **跨端已读同步**：联动 `herdr-core` 原生 OSC 7501 状态、`turn` 与 `labels["herdr.seen"]`，实现桌面 Herdr 与手机 Limpet 双向同步未读状态。
4. **本地 UI 偏好独立管理**：排序、已打开工作区、回滚行数设置与 Limpet 自定义显示名继续保存在 Limpet 自己的本地极简 SQLite 中，不写入 `herdr-core` 的 `doc` 存储，不污染 Herdr 配置。
5. **既有终端体验零退化**：保留现有移动端/桌面端终端交互（锁定原宽、全宽显示、手机直输/草稿/传图、断线重连、OSC 52 剪贴板、OSC 8 文件链接、ProjectPanel 文件树与 Git Diff、屏幕常亮及 Cloudflare Access 失效识别）。

## 二、后端与 `herdr-core` 集成契约

### 2.1 启动配置、进程边界与数据目录

- **纯 Go 单二进制**：移除 `limpet-server worker`、`limpet` CLI 分发入口、cgo 及 `libghostty-vt` / `creack/pty` 依赖；保留 `limpet-server`（默认启动服务）与 `limpet-server version`。
- **环境变量**：
  - `LIMPET_ADDR`：HTTP/WS 监听地址（默认 `127.0.0.1:4040`，`deploy/install.sh` 写入 `127.0.0.1:${LIMPET_PORT:-13000}`）；
  - `LIMPET_HOME`：本地数据目录（默认 `~/.limpet`，开发与测试使用独立目录如 `~/.limpet-dev` 或其子目录，禁止共享生产 `~/.limpet`）；
  - `LIMPET_HERDR_SOCKET`：覆盖 `herdr-core` Unix Socket 路径（开发/测试隔离用）；未设置时按 `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock` 解析；
  - 移除 `LIMPET_WORKER_LAUNCH`。
- **`$LIMPET_HOME` 本地存储**：
  - 保留 `server.lock`（单实例防并发写 DB）、`uploads/`（7 天定期清理）、`limpet.db`；
  - `limpet.db` 保留既有 `settings`、`workspace_order`、`session_order`、`open_workspaces`、`store_meta` 表，新增 schema migration 建立 `session_names(id TEXT PRIMARY KEY, name TEXT NOT NULL, updated_at TEXT NOT NULL)` 存 Limpet 自定义显示名；
  - 停止读写旧 `sessions` 表，更新启动表完整性校验为核对上述 6 张保留/新增表（不再要求 `sessions` 表存在；旧库升级时残留 `sessions` 表不报错，旧 JSON 一次性迁移路径亦不再写入 `sessions`）；
  - 不再创建或依赖 `server.sock`、`workers/`、`history/`。

### 2.2 `herdr-core` 连接监督与故障语义

- `limpet-server` 启动时即使 `herdr-core` 暂未就绪也允许启动并在后台重连，不崩溃退出；重连采用有界指数退避（`1s` 起步，封顶 `15s`）。
- 建连后执行 `hello(framed: true, generation: 1)` 与 `events.subscribe({})`，以 `terminals` 中 `state == "live"` 的本机终端初始化内存视图，持续消费订阅 channel 增量事件（含 `heartbeat` 保活，按实际消费回传 `CREDIT`）。收到 `missed` 时暂停应用残缺增量并直接消费原通道紧随的 `fresh snapshot` 对账，仅在通道关闭或异常时才重新建连订阅。
- **禁止以空列表伪装后端故障**：
  - 当 `herdr-core` 不可达或尚未完成初始快照同步时，所有依赖 `herdr-core` 的接口（`GET /api/term`、`POST /api/term`、`GET /api/templates`、`POST /api/term/{id}/close`、`POST /api/term/{id}/seen`、`POST /api/term/{id}/rename`、`POST /api/workspaces/close`、`GET /api/term/{id}/project*` `/files` `/file*` `/resolve` `/git/*`、`GET /api/ws/term/{id}`）均返回 `503 Service Unavailable` 与明确中文错误 JSON（`{"error":"herdr-core 不可用，请确认 hc server 正在运行"}`），绝不返回 `200 []` 或 `404`；
  - `herdr-core` 断线期间（例如 `hc server restart` 计划重启），`/api/ws/events` **绝不**下发空 `snapshot` 或虚假 `session_ended`（防止前端 `sessions.ts` 按缺席批量终结会话），仅发送 `{"type":"backend","available":false,"error":"..."}`；重连并完成全量对账后再下发最新 `snapshot` 与 `{"type":"backend","available":true}`。

### 2.3 本机终端范围、实时目录与元数据投影

- **范围与 ID 校验**：本期仅纳管本机 `herdr-core` 终端，合法 ID 匹配 `^t[0-9a-z]+$`；`herdr-core` 列表与事件中含 `/` 的跨机器终端（如 `vps/t7`）在本期过滤忽略，HTTP/WS 路径传入非法或跨机器 ID 返回 `400` / `404`（操作 RPC 前核对目标为本机 `address`，避免与同名 `name` 歧义）。
- **实时目录刷新**：因 `events.subscribe` 不推送 Shell 静默 `cd` 产生的 `foreground.cwd` 变化，`GET /api/term`、`POST /api/workspaces/close` 预检及 `ProjectPanel` 系列请求均读取新鲜的 `terminal.list` / `terminal.get` 刷新有效目录，并保持原有目录边界校验。
- **`GET /api/term` 返回字段（保持兼容并扩展）**：
  - `id`：`terminal.address`（如 `"t48"`）；
  - `parent`：`terminal.parent`（存在且非空时输出，如 `"t19"`）；
  - `template`：`terminal.template`（存在且非空时输出，如 `"codex-audit"`）；
  - `name`：有效显示名，按以下优先级选取首条非空值并净化为单行：
    1. 本地 `session_names` 表中用户通过 Limpet 自定义的名称；
    2. `terminal.name`（如 `hc run --name codex-review-049`）；
    3. `labels["herdr.session_title"]` 或 `status.title`；
    4. `labels["where"]`（如 `limpet / 1`），否则 `<cmd> (<id>)`。
  - `cwd`：优先取 `foreground.cwd`，为空时回退 `terminal.cwd`，再按既有规则将 `$HOME` 折叠为 `~`；
  - `cmd`：有效命令名（优先为实证识别的 `harness` 名，其次 `foreground.name` 剥离显式 `sh`/`node` 包装，否则 `argv[0]` 的 basename）；
  - `harness`：`"agy"` | `"codex"` | `""`，沿 `foreground.pid` 经 `/proc` 向下实证确认当前前台进程确为 `agy` 或 `codex`（支持 `sh -c "codex ..."`、`node` 包装及过渡期旧 `limpet` 包装）；不可信 OSC `app` 单独不得开启网页端 `Shift + Enter` 改写；
  - `created`：RFC3339 时间戳（源自 `created_ms`）；
  - `lastActive`：RFC3339 时间戳（源自 `max(status_ms, created_ms)` 及运行期最新活动时间）；
  - `attached`：当前是否有 Limpet Web 终端连接附着在该终端上；
  - `status`：映射 `herdr-core` OSC 7501 根记录（`state`、`kind`、`progress`、经 BiDi/控制符净化并 120-rune 截断的 `msg` → `message`、`updatedAt: status_ms`）；当 `terminal.status == null` 且 `harness != ""` 时输出 `{ "state": "idle", "updatedAt": created_ms }`；
  - `statusSeq`：单次网关进程生命周期内按会话单调递增的同步版本号（覆盖状态、harness、`seenSeq`、标题或关键元数据变更）；网关重启后由新连接权威 `snapshot` 重建前端基线（见 §2.7 与 §3）；
  - `attentionSeq`：当 `status.state` 属于 `{"done", "blocked", "error"}` 且 `turn > 0` 时等于 `terminal.turn`，否则为 `0`；
  - `seenSeq`：解析 `labels["herdr.seen"]` 得到的非负整数（缺失或非法为 `0`）。
- 终端收到权威 `finished` 或 `removed` 时从活会话集合摘除，清理本地 `session_names` 中该 ID 的自定义名记录，并向 `/api/ws/events` 广播 `session_ended`。

### 2.4 跨端已读双向同步契约（`herdr.seen`）

- **事实源与并发边界**：以 `herdr-core` 的 `turn` 与 `labels["herdr.seen"]` 作为桌面 Herdr 与 Limpet 之间的跨端已读事实源。
  - 当 `status.state ∈ {"done", "blocked", "error"}` 且 `attentionSeq > effectiveSeen`（其中 `effectiveSeen = max(localTabSeen, serverSeenSeq)`）时计为未读；
  - 启动后尚未经历 `working`（`turn == 0`）即处于 `blocked`/`error` 时，侧边栏行内直接按 `status.state` 高亮提示，不合成伪造序号写回 `herdr.seen`；
  - **并发语义边界**：因上游 `terminal.label` 为无条件字符串写入（无原子 CAS），本契约承诺**「网关内同终端串行防回退 + 跨写者（桌面 Herdr vs Limpet）尽力单调」**，不自造分布式协调层；极端同毫秒外部并发窗口下最坏仅导致红点再次亮起，不影响数据完整性。
- **桌面 → Limpet**：`herdr-core` 下发 `labels` 事件更新 `herdr.seen` 时，网关递增该会话 `statusSeq` 并经 `/api/ws/events` 广播最新 `seenSeq`；前端更新 `serverSeenSeq` 后对应未读计数与红点立即消退。
- **Limpet → 桌面（新增 `POST /api/term/{id}/seen`）**：
  - 请求体：`{"turn": <uint64>}`（前端传入用户实际查看的 `turn`；省略或为 `0` 时取该终端当前 `turn`）；
  - 行为：对同一终端 ID 串行化写入；校验本机活终端存在（不存在返回 `404`），写前经 `terminal.get` 重读当前 `herdr.seen` 与 `turn`；将目标值钳制为 `min(reqTurn, currentTurn)`，**仅当目标值严格大于刚读到的 `herdr.seen`** 时调用 `terminal.label(id, {"herdr.seen": "<target>"})`；按 RPC 返回与后续事件合并更新内存态；
  - 响应：`200 OK` `{"id": "...", "seenSeq": <uint64>}`；重试幂等，旧值直接忽略返回当前 `seenSeq`。

### 2.5 创建、模板、重命名、关闭与工作区契约

- **`GET /api/templates`（新增）**：调用 `herdr-core` `templates.list()`，返回 `[{"name": "...", "description": "..."}]`；`herdr-core` 不可用返回 `503`。
- **`POST /api/term`**：
  - 请求体兼容既有 `{ "name", "cwd", "preset" }` 并扩展 `{ "template", "task" }`（`preset` 与 `template` 互斥，同时非空返回 `400`；非模板请求携带非空 `task` 返回 `400`）：
    - **预设模式**（避免与同名本地模板冲突，不依赖裸名 `argv[0]` 命中模板规则）：
      - `""` / `"shell"`：省略 `argv` 启动 `herdr-core` 默认交互式 Shell（`keep: true`）；
      - `"agy"`：通过登录 Shell `exec` 或解析后的绝对可执行路径启动 `agy --dangerously-skip-permissions`（`keep: true`）；
      - `"codex"`：通过登录 Shell `exec` 或解析后的绝对可执行路径启动 `codex --no-daemon --yolo`（`keep: true`，强制 `--no-daemon` 以纳入 `hc` 生命周期及后续 Spec 036 精确映射）；
    - **模板模式（`template`）**：
      - 启动前先核对 `template` 存在于当前 `templates.list()`，未知模板直接返回 `400`（明确上游无原子模板创建接口）；
      - 调用 `terminal.run`（`argv = [template]`，若提供非空 `task` 则 `argv = [template, task]`），并核验返回结果的 `template` 字段与请求一致；
      - 透传 `RunResult.first_message` 为响应可选字段 `firstMessage: { "sent": bool, "reason"?: string }`：若终端已建但 `firstMessage.sent == false`，仍返回 `200` 与已建终端 `id` 供前端打开并展示未送达原因，绝不自动重建或自动重发；
  - 统一参数：`cwd` 经既有 `workspaceDir` 校验、`no_parent: true`、`size: { cols: 120, rows: 40 }`；
  - 并发名称预占：若请求包含非空 `name`，按既有 `nameValid` 校验并在等待 `terminal.run` 期间通过轻量 `pendingNames` 预占名称（不持有全局锁），与现有活终端有效显示名及其他在途创建/重命名冲突返回 `409`；创建成功后写入本地 `session_names`，并将非 `/tmp` 工作区登记到 `open_workspaces`；失败释放预占；
  - 响应：`200 OK` `{ "id", "name", "cwd", "cmd", "firstMessage"?: { "sent": bool, "reason"?: string } }`。
- **`POST /api/term/{id}/rename`**：校验 `nameValid`、本机活终端存在（`404`）及有效显示名唯一性（含 `pendingNames`，重名 `409`），写入本地 `session_names`，不修改 `herdr-core` 的 `name` 或 `labels`。
- **`POST /api/term/{id}/close`**：校验本机地址并调用 `herdr-core` `terminal.kill(id)`（对 `not_found` 返回 `404`；对 `finished` 幂等返回 `200`）；保留 `hc ls --all` 历史语义，不额外调用 `terminal.rm`。
- **`POST /api/workspaces/close`（严禁静默跨工作区级联误杀）**：
  - 保持 `{ "key", "expectedSessionIds" }` 请求体与 `workspaceCloseResult` 响应体；
  - 杀前读取新鲜 `terminal.list` 按实时有效 `cwd` 计算落在该工作区的直接目标活终端集合 `targets`：
    1. 若存在 `targets` 不在 `expectedSessionIds` 内（确认后新增会话），返回 `409 Conflict`；
    2. 沿 `parent` 链与 `die_with_parent`（默认 `!outlive_parent`）检查 `targets` 的全部活子孙终端：**若存在任何会随父级联终止但实际 `cwd` 属于其他工作区的活子终端，立即返回 `409 Conflict`**，错误信息列明受影响的跨组子终端名与 ID，拒绝静默跨组误杀（`outlive_parent: true` 的子终端不会随父终止，不触发此拦截）；
  - 通过预检后并发调用 `terminal.kill`（明确上游无原子批量操作，保留部分失败的 `closedIds`/`failedIds` 语义）；全部调用结束后再次读取新鲜 `terminal.list` 复核该工作区已无存活终端，才移除本地 `open_workspaces` 与 `order` 记录（若期间冒出新活终端返回 `409`）。
- **本地设置、工作区历史、上传与项目文件接口**：
  - `GET / PUT /api/settings`：继续持久化 `scrollback`（`0..1000000`，默认 `10000`），保存后返回 `{"scrollback": lines, "applied": 0, "unsupported": 0, "failed": 0}`，新值作用于前端 xterm 缓冲与后续新建 WS 连接的 `terminal.attach(history)`；
  - `GET /api/workspaces`：汇总本地 `open_workspaces` 与 `herdr-core` `terminal.list(all: true)` 中本机终端的有效目录去重按近期排序（与 `GET /api/workspaces/open` 严格区分）；
  - `GET / PUT /api/order`、`GET /api/workspaces/open`、`GET / POST /api/dirs`、`POST /api/uploads` 保持既有接口契约与错误码不变；
  - `GET /api/term/{id}/project`、`/files`、`/file`、`/file/raw`、`/resolve`、`/git/*` 保持全部路径、参数、安全边界与响应不变，每次请求按新鲜 `terminal.get` 取得实时有效 `cwd`。

### 2.6 终端 WebSocket 中继契约（`GET /api/ws/term/{id}`）

- **握手与升级**：校验本机活终端 ID（非法/不存在 → `404`，`herdr-core` 不可用 → `503`），获取当前远端尺寸 `(curCols, curRows)` 后建立与 `herdr-core` 的独立 framed 连接并调用 `terminal.attach(terminal: id, cols: curCols, rows: curRows, history: currentScrollback, observe: false, resumed: true, resize_notifications: true)`；attach 成功后才升级 WebSocket，并以 `AttachResult.terminal` 的实测 `(cols, rows)` 校准初始尺寸。
- **浏览器侧帧协议与流控**：
  - 建连立即下发 `{"type":"ready","cols":attachCols,"rows":attachRows,"fullWidth":true}`；
  - 首帧重绘与 `live` 切点：在 Unit 2 实施前先用隔离 `herdr-core` 实测 `terminal.attach` 首绘分帧及历史 OSC 52 是否进入重绘，据此在首绘交付边界发送 `{"type":"live"}`（不做超出上游协议保证的固定静默计时硬承诺，且避免高速持续刷屏终端永远阻塞 `live`）；
  - 实时 PTY 输出以二进制帧下发，仅在每次 WS 写入完成后向 `herdr-core` 回传对应消费字节数的 `CREDIT`（`kind=1`）帧；单次 WS 写超时预算 `5s`，超时立即中止该连接并释放 `attach` 通道（仅在可写时尽力发 `4001`，不因 `coder/websocket` 写超时先关闭底层连接而强制保证对端必收 `4001`），确保单个慢浏览器绝不拖慢 `herdr-core` 或其他客户端；
  - 沿用 20s `ping` / 60s 无入站消息 `4002` 心跳契约。
- **终态 vs 可重试断连区分（保护 `keep: true` 自动恢复）**：
  - 仅当收到 `herdr-core` 权威 `finished` / `removed` 事件，或断流后核查 `terminal.get` 确认为 `finished` / `not_found` 时，才向浏览器发送关闭码 `1000`（触发前端进入 `"会话已结束"`）；
  - 单纯 `attach` 通道收到 `CLOSE`、`lost`、`herdr-core` 重启或上游传输中断时，均以可重试关闭码（`1011`）结束当前 WS，由前端按既有重连路径核对并在 `restarted` 后重新 attach。
- **宽度模式、单路径尺寸源与 `expandOnly` 必回执**：
  - **单路径尺寸来源**：当 `AttachResult.resize_notifications == true` 时，锁宽同步**仅以当前 attach 通道内收到的 `RESIZE`（`kind=3`）帧**作为远端尺寸更新来源（单路径保序，禁止把独立 `events.subscribe` 通道里迟到的旧 `size` 倒灌覆写 attach 尺寸；不假设未在 `hc schema` 定义的 `SIZE_CONTROL` 载荷）；仅当上游不支持 `resize_notifications` 时才退回按单调事件序追踪；
  - **锁定原宽（`resize` 携带 `cols=0, rows=0` 且非 `fullWidth`）**：置为 `locked`，不向 `herdr-core` 发缩小尺寸；每当 attach 通道通知远端变为 `(newCols, newRows)`，立即在 attach 通道上回发相同 `(newCols, newRows)` 的 `RESIZE` 帧（防止后续手机打字把远端拉回旧尺寸）并向浏览器下发 `{"type":"size","cols":newCols,"rows":newRows}`；
  - **全宽显示（`resize` 携带 `cols=0, rows=0, fullWidth: true, fitCols, fitRows`）**：
    - 若 `fitCols >= 80 && remoteCols <= fitCols`：保持自适应，回发 `{"type":"fullWidth","status":"already_widest"}`；
    - 若 `fitCols < 80 && remoteCols < 120`：经 `RESIZE` 扩宽至 `clamp(120, 160)` × `max(remoteRows, fitRows)`，置为 `locked` 并回发 `{"type":"fullWidth","status":"enabled"}`；
    - 其余情况（远端已宽于当前视口）：置为 `locked` 保持远端原宽，回发 `{"type":"fullWidth","status":"enabled"}`；
  - **`expandOnly` 扩宽探测（`resize` 携带 `cols > 0, rows > 0, expandOnly: true`）**：对齐既有 `TerminalView.vue` `widthRequest` 契约，**每次请求均须回发 `fullWidth` 回执**：
    - 若 `cols >= remoteCols`（含等宽）：解除 `locked`，当 `cols > remoteCols` 时向 `herdr-core` 发 `RESIZE(cols, rows)`，回发 `{"type":"fullWidth","status":"exited"}`；
    - 若 `cols < remoteCols`：保持 `locked` 不变，回发 `{"type":"fullWidth","status":"enabled"}`；
  - **普通自适应（`cols > 0, rows > 0` 且非 `expandOnly`）**：解除 `locked` 并向 `herdr-core` 发 `RESIZE(cols, rows)`。
- **输入分类与防误触 `draft_wait`**：
  - 浏览器上行二进制帧中仅含终端自动应答序列（沿用 `isTerminalReportOnly`）时，经 `herdr-core` **`AUTOMATIC_INPUT`（`kind=6`）** 帧转发，不计入人工活动也不夺取尺寸主导权；
  - 其余真实用户输入经 `DATA`（`kind=0`）帧毫秒级直达 `herdr-core`，绝不经 `terminal.send` 中转。

### 2.7 全局事件流契约（`GET /api/ws/events`）

- 保持既有 `snapshot` / `status` / `session_ended` / `ping` / `pong` 消息结构与心跳语义，扩展如下：
  1. `snapshot.items[]` 与 `status` 消息增加 `seenSeq: uint64` 与 `parent?: string`；
  2. 新增 `{"type":"backend","available":boolean,"error"?:string}` 通知；`herdr-core` 不可用时下发 `available: false` 且不下发空 `snapshot` 或 `session_ended`；
  3. 每次客户端新建立 `/api/ws/events` 连接收到首个权威 `snapshot`（在 `backend.available === true` 状态下）时，可作为该连接的新版本基线用于处理网关重启后的 `statusSeq` 重置。

## 三、前端界面与交互契约

- **壳层与既有回归契约不动**：按现有源码与回归断言保留 `heading "Limpet"`、精确按钮 `"新建会话"`、`<aside aria-label="会话列表">`、`authExpired` 下的 `"刷新页面"` 及 Tailwind v4 `lg: (64rem)` 桌面双栏断点。
- **父子终端层级展示与工作区关闭解耦**：
  - 在 `SessionList.vue`（侧边栏）与 `TerminalView.vue`（移动端 `#quick-switch`）复用统一的防环父子分组逻辑：当某活终端的 `parent` 指向当前列表中另一活终端时，将其作为子节点紧贴父节点下方缩进渲染（带轻量树形连接标识，Icon Rail 与 `#quick-switch` 附紧凑子项标识如 `↳`；多级子孙平铺挂在根活父节点下方并防环；父节点已结束则退化为顶层会话按其 `cwd` 归入工作区）；
  - 手动拖拽排序仅作用于顶层会话，拖动父会话时其子会话整体跟随；子会话禁用独立拖拽；
  - **工作区关闭集合与树形展示解耦**：工作区关闭确认弹窗中的会话数量与请求 `expectedSessionIds` 严格按 `workspaceKey(session.cwd) === key` 统计所有实际落在该工作区的活会话（而非当前展示组的树形切片），防止父子跨目录时与后端 `cwd` 校验错位；收到跨工作区级联 `409` 时直接展示后端返回的具体原因与受影响子终端信息。
- **新建会话入口（预设 + `hc` 模板）**：
  - 保留既有 `Shell`、`Codex`（参数提示更新为 `--no-daemon --yolo`）、`Agy` 预设；
  - 在「新建会话」弹窗与工作区快捷新建菜单新增 `hc` 模板区（从 `GET /api/templates` 加载；选中模板后可填写可选初始任务 `task`）；无模板或接口暂不可用时平滑退回仅显预设；
  - 模板带 `task` 创建返回 `firstMessage.sent === false` 时，仍打开新创建的终端会话，同时保留原任务内容供复制并显式提示未送达原因（不静默吞错、不自动重建或重发）。
- **跨端未读、网关重启基线与后端离线态**：
  - `useAttention` 统一以 `effectiveSeen = max(localSeen[id], serverSeenSeq[id])` 判断未读，不再用首帧 `snapshot` 吞没 `turn > serverSeenSeq` 的真实未读；同时保留 `initialized` 标志**仅用于抑制首帧历史未读触发 1.2s 完成闪光动画**，仅对首帧之后新产生的 `done` 播动画；
  - 收到 `/api/ws/events` 新连接的权威 `snapshot` 时，用该快照重建各会话 `statusSeq` 基线并推进 `refreshVersion` 使快照前在途旧 HTTP 响应失效，防止网关重启 `statusSeq` 归 1 后永久拒收更新；
  - 点击打开与前台聚焦共用去重同步逻辑：当 `attentionSeq > serverSeenSeq` 时异步调用 `POST /api/term/{id}/seen`（传用户实际查看的 `turn`，同序号在途去重，失败后允许下次重试且不阻塞终端打开）；
  - 当 `GET /api/term` 返回 `503`（包括静默刷新且列表已有旧行时，不得被静默分支隐藏错误）或事件流收到 `backend.available === false` 时，明确展示 `herdr-core` 不可用提示与手动重试入口，保留既有可见列表且绝不误判为 `authExpired`。

## 四、构建、部署与清理契约

- **代码与依赖清理**：
  - 删旧前迁出复用能力：`lockServer`、`isTerminalReportOnly`（含对应测试）、`cleanStatusMessage`、`displayCwd`、`newID` 以及浏览器 WS 协议编解码；
  - 删除旧宿主源码及专属测试：`server/session.go`、`server/workerapp.go`、`server/status.go`、`server/recording.go`、`server/altfilter.go`、`server/launch.go`、`server/control.go`、`server/cli.go`、`server/proto.go`、`server/terminal.go` 及对应 `*_test.go`（含 `weblaunch_test.go`、`terminal_test.go`）；
  - 重写 `server/manager.go`、`server/manager_test.go`、`server/settings_test.go`（移除 `libghostty` 依赖，保留有效设置测试）、`server/workspaces_test.go`、`server/bridge_test.go`、`server/events_test.go`、`server/project_test.go`、`server/project_git_test.go`；
  - 移除 `go.mod` 中的 `go.mitchellh.com/libghostty` 与 `github.com/creack/pty`（保留 `github.com/coder/websocket`、`modernc.org/sqlite` 等纯 Go 依赖）；
  - 删除危险的全量清理脚本 `tests/cleanup.mjs` 及 16 个旧 worker 私有协议脚本 `tests/limet-*.mjs`（保留并更新 `tests/env.mjs` 默认不指向 `~/.limpet`、精简 `tests/README.md`、升级 `tests/limet-reconnect-browser-test.mjs`）。
- **安装脚本与文档更新**：
  - 更新 [deploy/install.sh](../../deploy/install.sh)：保留先 `pnpm build` 再内嵌构建的顺序，发布构建显式设置 `CGO_ENABLED=0` 且移除 `LIMPET_PKG_CONFIG` / `PKG_CONFIG_PATH`、`LIMPET_WORKER_LAUNCH=systemd-run` 与新建 `~/.local/bin/limpet` 软链逻辑；若升级时检测到旧 `~/.local/bin/limpet` 软链仍指向 `$install_dir/limpet-server`，主动移除该失效入口避免误触发服务启动；保留既有端口与 systemd 单元策略，不改动 `herdr-core` 服务；
  - 实现完成后同步更新 `README.md`、`README.en.md`、`README.AGENT.md`、`deploy/README.md`（含旧 `limpet` 软链退役说明与改用 `hc` 提示）。

## 五、非目标

- 不在本期实现 Chat 视图、消息分页或 `agy`/`codex` transcript 解析（归属 [Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md) 与 [Spec 036](036-2026-12-21-codex-chat-adapter.md)）；
- 不在本期接管 `hc machine` 跨机器远端终端（`<machine>/t<n>`）及其远程文件/上传；
- 不读写桌面 Herdr 的 `herdr.space` / `herdr.tab` 空间编排或向 `herdr-core` `doc` 写入任何数据；
- 不保留 `limpet` 本地 CLI 命令入口，不保留旧版 `.vt.gz`/`.txt.gz` 历史录屏功能；
- 不在本期自动执行 `deploy/install.sh` 上线生产服务（上线须由用户另行明确指示）。

## 六、验收标准

1. **纯 Go 编译与后端单测**：
   - 在剥离 `PKG_CONFIG_PATH` 且 `CGO_ENABLED=0` 下，`go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-034" ./server` 编译通过；
   - 默认 cgo 环境下 `go test -race -count=1 ./server` 全量通过，重点覆盖：
     - `herdr-core` framed 9 字节帧编解码、channel 多路复用、`missed` 后直接消费原通道快照、`CREDIT` 仅在写成功后回传、阻塞写超时后有界退出并释放 attach（可写时尽力发 `4001`，其他连接正常收发）；
     - `herdr-core` 不可用返回 `503`、绝不伪造 `200 []` 与 `session_ended`、重连后全量对账恢复；
     - 终态区分：仅权威 `finished`/`removed`（或核实消失）发 `1000`，单纯 `attach CLOSE` / `lost` 走可重试关闭 `1011`；
     - 终端投影：本机 ID 过滤、静默 `cd` 后新鲜 `foreground.cwd` 刷新、4 级默认显示名、本地 `session_names` 重命名与并发预占 `409`、`/proc` 前台实证 `harness` 门控、`GET /api/workspaces` 历史目录来源；
     - `POST /api/workspaces/close`：跨工作区级联子终端 `409` 拒绝、确认后新增子终端 `409` 拒绝、`outlive_parent: true` 不误拦截、部分失败与杀后复核；
     - `herdr.seen`：网关内同终端串行防回退、写前重读过滤旧值、桌面 `labels` 更新实时广播 `seenSeq`；
     - 模板与预设：未知模板 `400`、预设与同名模板不互撞、`first_message.sent == false` 透传；
     - 宽度协议：`ready` 以 `AttachResult.terminal` 校准、`expandOnly` 等宽/扩宽回 `exited` 与不足回 `enabled`、单路径 `RESIZE` 锁宽防旧 `size` 倒灌、`AUTOMATIC_INPUT`（kind 6）转发；
     - 本地 SQLite：新库与旧库无损升级、停止读写 `sessions` 表、`ProjectPanel` 实时 `cwd`。
2. **前端单测与构建**：
   - `pnpm --dir web test` 与 `pnpm --dir web build` 全量通过；
   - 覆盖：父子终端树分组（含防环、父退出退顶、顶层拖拽子随父）、工作区关闭按 `cwd` 统计不与展示切片耦合、跨端 `seenSeq` 未读判定与首帧不闪 1.2s 动画、网关重启同 ID 低序号重建基线与旧 HTTP 晚到拦截、模板 `firstMessage.sent == false` 提示、静默刷新 `503` 后端离线态展示。
3. **隔离实机端到端浏览器回归（严格隔离，零触碰生产 `herdr-core` 与 `~/.limpet`）**：
   - 测试脚手架清除继承的 `HC_TERMINAL_SOCKET`、`HC_TERMINAL_ID`、`HC_SCOPE`、`HC_SOCKET`，以独立 `HC_SESSION` + 临时三项 XDG 启动隔离 `herdr-core`，校验隔离 `core.id` 后仅通过 `LIMPET_HERDR_SOCKET` + 独立临时 `LIMPET_HOME` 启动 `CGO_ENABLED=0` 内嵌前端测试二进制；清理仅按本轮创建的 ID 清单回收，并验证同一隔离实例中的非本轮终端不被误关；
   - 运行升级后的 `tests/limet-reconnect-browser-test.mjs` 全绿：
     - 保留核心回归：创建/输入/重连不丢不重、心跳超时、Cloudflare Access 重定向识别与 `"刷新页面"`、移动端 375px 直输/草稿/传图/全宽与锁宽不挤窄、ProjectPanel、屏幕常亮及壳层无障碍断言；
     - 终态与恢复：`S8` 用非 `keep` 终端验证进程终止进入 `"会话已结束"`；另用 `keep: true` 终端验证进程信号恢复后自动重连且不误判 `"会话已结束"`；
     - 新增 `herdr-core` 专属回归：
       1. 隔离 `herdr-core` 内通过 `hc run --bg` 创建父终端下的子终端，验证侧边栏与移动端 `#quick-switch` 父子层级可见且可接入收发；
       2. 跨端 `herdr.seen` 同步：会话完成后新开标签页即见未读红点（不闪历史完成动画）→ 点开后 `hc get` 核实 `labels["herdr.seen"] == String(turn)`；另一会话用 `hc label` 模拟桌面已读后网页红点实时消退；
       3. 隔离配置临时模板：`GET /api/templates` 返回该模板且通过网页新建模板终端成功启动。

# Spec 034 后端迁移至 `herdr-core` 与父子终端视图

- 日期：2026-12-21
- 状态：草案（待审阅）
- 路线定位：后端迁移 + 手机 Chat 视图三阶段路线中的第 1 阶段（后续为 [Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md) Chat 框架 + `agy`、[Spec 036](036-2026-12-21-codex-chat-adapter.md) `codex` Chat）
- 前置实证基线（2026-12-21 本机实测 `herdr-core 0.1.23`）：
  - **传输协议**：本机默认 socket `${XDG_RUNTIME_DIR}/herdr-core/default.sock` 支持 OpenRPC generation 1 与 `hello(framed: true)` 9 字节帧头 `[channel u32 LE][kind u8][len u32 LE][payload]`（`0=DATA`、`1=CREDIT`、`2=CLOSE`、`3=RESIZE`、`4=FOCUS`、`5=FACTS`、`6=AUTOMATIC_INPUT`、`7=SIZE_CONTROL`）。
  - **事件通道**：`events.subscribe({})` 在响应中返回 `channel` 与全量 `terminals`（含 `live` 与 `finished`），增量事件通过该 `channel` 的 `kind=0` JSON 行推送（`created` / `labels` / `status` / `turn` / `title` / `size` / `lost` / `restarted` / `finished` / `removed`）。
  - **输入与尺寸行为**：`terminal.send` 受 `draft_wait`（实测人工按键后阻塞 `60s`）与安静等待（实测 `~1s`）约束，不适用于人类交互输入；`observe: true` 丢弃写入；以 `observe: false, resumed: true` 申报远端当前 `cols×rows` 并在远端改尺寸时回跟同尺寸，实测可在不抢占电脑端尺寸（`120×40 → 150×45`，手机输入与 PC 断连后均保持 `150×45`）的前提下实现毫秒级 `DATA` 直输。
  - **工作目录与已读语义**：终端当前真实目录在 `foreground.cwd`（`terminal.cwd` 仅为启动目录）；`turn` 每次离开 `working` 递增，桌面 Herdr 通过 `labels["herdr.seen"]` 持久化已读 `turn` 字符串。
  - **测试隔离**：`herdr-core` 遵循 `XDG_RUNTIME_DIR` / `XDG_DATA_HOME`，可在独立临时目录拉起隔离实例用于端到端回归，不触碰生产会话。

## 一、目标与范围

1. **单一终端宿主**：彻底放弃 Limpet 自建的 `worker`、`libghostty-vt`（cgo）、`limpet` CLI、`server.sock` 与快照录制，将 `limpet-server` 重构为面向本机 `herdr-core` 的纯 Go 单二进制 Web 网关（继续内嵌 Vue SPA），消除「`herdr-core` 内套娃运行 `limpet`」的双宿主架构。
2. **完整可见与可控**：手机与桌面网页直接看到并操作本机 `herdr-core` 托管的全部活跃终端，包括经 `hc run --bg` 派生的子 Agent 终端（展示父子层级关系），并支持按预设与 `hc` 模板新建终端。
3. **跨端已读同步**：联动 `herdr-core` 原生 OSC 7501 状态、`turn` 与 `labels["herdr.seen"]`，实现桌面 Herdr 与手机 Limpet 双向同步未读状态。
4. **本地 UI 偏好独立管理**：排序、已打开工作区、回滚行数设置与 Limpet 自定义显示名继续保存在 Limpet 自己的本地极简 SQLite 中，不写入 `herdr-core` 的 `doc` 存储，不污染 Herdr 配置。
5. **既有终端体验零退化**：保留现有移动端/桌面端终端交互（锁定原宽、全宽显示、手机直输/草稿/传图、断线重连、OSC 52 剪贴板、OSC 8 文件链接、ProjectPanel 文件树与 Git Diff、屏幕常亮及 Cloudflare Access 失效识别）。

## 二、后端与 `herdr-core` 集成契约

### 2.1 启动配置、进程边界与数据目录

- **纯 Go 单二进制**：移除 `limpet-server worker`、`limpet` CLI 分发入口、cgo 及 `libghostty-vt` / `creack/pty` 依赖；保留 `limpet-server`（默认启动服务）与 `limpet-server version`。
- **环境变量**：
  - `LIMPET_ADDR`：HTTP/WS 监听地址（默认 `127.0.0.1:4040`，`deploy/install.sh` 写入 `127.0.0.1:${LIMPET_PORT:-13000}`）；
  - `LIMPET_HOME`：本地数据目录（默认 `~/.limpet`，开发与测试使用独立目录如 `~/.limpet-dev`）；
  - `LIMPET_HERDR_SOCKET`：覆盖 `herdr-core` Unix Socket 路径（开发/测试隔离用）；未设置时按 `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock` 解析；
  - 移除 `LIMPET_WORKER_LAUNCH`。
- **`$LIMPET_HOME` 本地存储**：
  - 保留 `server.lock`（单实例防并发写 DB）、`uploads/`（7 天定期清理）、`limpet.db`；
  - `limpet.db` 保留既有 `settings`、`workspace_order`、`session_order`、`open_workspaces`、`store_meta` 表（无缝继承升级前本地偏好），删除废弃的 `sessions` 表的读写依赖（旧表若存在不报错，停止使用），新增 `session_names(id TEXT PRIMARY KEY, name TEXT NOT NULL, updated_at TEXT NOT NULL)` 存 Limpet 自定义显示名；
  - 不再创建或依赖 `server.sock`、`workers/`、`history/`。

### 2.2 `herdr-core` 连接监督与故障语义

- `limpet-server` 启动时即使 `herdr-core` 暂未就绪也允许启动并在后台重连，不崩溃退出；重连采用有界指数退避（`1s` 起步，封顶 `15s`）。
- 建连后执行 `hello(framed: true, generation: 1)` 与 `events.subscribe({})`，以 `terminals` 中 `state == "live"` 的本机终端初始化内存视图，持续消费订阅 channel 增量事件（含 `heartbeat` 保活，收到 `missed` 时重新订阅全量对账，按实际消费回传 `CREDIT`）。
- **禁止以空列表伪装后端故障**：
  - 当 `herdr-core` 不可达或尚未完成初始快照同步时，所有依赖 `herdr-core` 的接口（`GET /api/term`、`POST /api/term`、`GET /api/templates`、`POST /api/term/{id}/close`、`POST /api/term/{id}/seen`、`GET /api/term/{id}/project*` `/files` `/file*` `/resolve` `/git/*`、`GET /api/ws/term/{id}`）均返回 `503 Service Unavailable` 与明确中文错误 JSON（`{"error":"herdr-core 不可用，请确认 hc server 正在运行"}`），绝不返回 `200 []` 或 `404`；
  - `herdr-core` 断线期间（例如 `hc server restart` 计划重启），`/api/ws/events` 不得向前端广播虚假的 `session_ended`；应向前端发送 `{"type":"backend","available":false,"error":"..."}`（或待重连恢复全量同步后再下发最新 `snapshot` 与 `{"type":"backend","available":true}`），避免前端把仍在 `herdr-core hold` 中存活的终端误判为已结束。

### 2.3 本机终端范围与元数据投影

- **范围与 ID 校验**：本期仅纳管本机 `herdr-core` 终端，合法 ID 匹配 `^t[0-9a-z]+$`；`herdr-core` 列表与事件中含 `/` 的跨机器终端（如 `vps/t7`）在本期过滤忽略，HTTP/WS 路径传入非法或跨机器 ID 返回 `400` / `404`。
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
  - `statusSeq`：网关侧按会话单调递增的同步版本号（覆盖状态、harness、`seenSeq`、标题或关键元数据变更），用于 HTTP 与 WS 乱序合并；
  - `attentionSeq`：当 `status.state` 属于 `{"done", "blocked", "error"}` 且 `turn > 0` 时等于 `terminal.turn`，否则为 `0`；
  - `seenSeq`：解析 `labels["herdr.seen"]` 得到的非负整数（缺失或非法为 `0`）。
- 终端进入 `finished` 或 `removed` 时从活会话集合摘除，清理本地 `session_names` 中该 ID 的自定义名记录，并向 `/api/ws/events` 广播 `session_ended`。

### 2.4 跨端已读双向同步契约（`herdr.seen`）

- **唯一事实源**：以 `herdr-core` 的 `turn` 与 `labels["herdr.seen"]` 作为桌面 Herdr 与 Limpet 之间的跨端已读事实源。
  - 当 `status.state ∈ {"done", "blocked", "error"}` 且 `attentionSeq > effectiveSeen`（其中 `effectiveSeen = max(localTabSeen, serverSeenSeq)`）时计为未读；
  - 边界声明：若终端启动后尚未经历过 `working`（`turn == 0`）就处于 `blocked`/`error`，侧边栏行内仍直接按 `status.state` 高亮提示，不合成伪造序号写回 `herdr.seen`，避免与后续 `turn = 1` 冲突。
- **桌面 → Limpet**：`herdr-core` 下发 `labels` 事件更新 `herdr.seen` 时，网关递增该会话 `statusSeq` 并经 `/api/ws/events` 广播最新 `seenSeq`；前端更新 `serverSeenSeq` 后对应未读计数与红点立即消退。
- **Limpet → 桌面（新增 `POST /api/term/{id}/seen`）**：
  - 请求体：`{"turn": <uint64>}`（可选；省略或为 `0` 时取该终端当前 `turn`）；
  - 行为：校验本机活终端存在（不存在返回 `404`），读取服务端当前 `herdr.seen` 与当前 `turn`；将目标值钳制为 `min(reqTurn, currentTurn)`，**仅当目标值严格大于当前 `herdr.seen`** 时调用 `herdr-core` `terminal.label(id, {"herdr.seen": "<target>"})`（严格单调不回退，绝不覆盖桌面端更高的已读值）；
  - 响应：`200 OK` `{"id": "...", "seenSeq": <uint64>}`；重试完全幂等。

### 2.5 创建、模板、重命名、关闭与工作区契约

- **`GET /api/templates`（新增）**：调用 `herdr-core` `templates.list()`，返回 `[{"name": "...", "description": "..."}]`；`herdr-core` 不可用返回 `503`。
- **`POST /api/term`**：
  - 请求体兼容既有 `{ "name", "cwd", "preset" }` 并扩展 `{ "template", "task" }`：
    - `preset`（与 `template` 互斥，同时提供返回 `400`）：
      - `""` / `"shell"`：启动默认交互式 Shell（`keep: true`）；
      - `"agy"`：`argv = ["agy", "--dangerously-skip-permissions"]`（`keep: true`）；
      - `"codex"`：`argv = ["codex", "--no-daemon", "--yolo"]`（`keep: true`，强制 `--no-daemon` 以便纳入 `hc` 生命周期及后续 Spec 036 精确映射）；
    - `template`：按模板名经 `terminal.run` 启动（`argv = [template]`，若提供非空 `task` 则 `argv = [template, task]`）；
  - 统一参数：`cwd` 经既有 `workspaceDir` 校验、`no_parent: true`、`size: { cols: 120, rows: 40 }`（避免继承 `200×120` 过宽默认尺寸）；
  - 若请求包含非空 `name`：按既有 `nameValid` 校验（允许中文，≤100 字符，禁 `:` / `.` / 控制符），在创建前核对与现有活终端有效显示名不重名（重名返回 `409`），创建成功后写入本地 `session_names`；同时将非 `/tmp` 工作区登记到 `open_workspaces`；
  - 响应保持兼容：`200 OK` `{ "id", "name", "cwd", "cmd" }`。
- **`POST /api/term/{id}/rename`**：校验 `nameValid` 与活终端有效显示名唯一性（重名 `409`，不存在 `404`），写入本地 `session_names`，不修改 `herdr-core` 的 `name` 或 `labels`。
- **`POST /api/term/{id}/close`**：调用 `herdr-core` `terminal.kill(id)`（对 `not_found` 返回 `404`；对 `finished` 幂等返回 `200`）；保留 `hc ls --all` 历史语义，不额外调用 `terminal.rm`。
- **`POST /api/workspaces/close`**：保持现有 `{ "key", "expectedSessionIds" }` 请求与响应契约，按有效工作区（`foreground.cwd` 优先）筛选所有活终端，并发调用 `terminal.kill` 后从本地 `open_workspaces` 与 `order` 中移除该工作区；若并发发现新活终端不在 `expectedSessionIds` 内返回 `409`。
- **本地设置与排序接口**：
  - `GET / PUT /api/settings`：继续持久化 `scrollback`（`0..1000000`，默认 `10000`），保存后返回 `{"scrollback": lines, "applied": 0, "unsupported": 0, "failed": 0}`（不再向旧 worker 发同步，新值立即用于前端 xterm 缓冲与后续新建 WS 连接的 `terminal.attach(history)`）；
  - `GET / PUT /api/order`、`GET /api/workspaces`、`GET /api/workspaces/open`、`GET / POST /api/dirs`、`POST /api/uploads` 保持既有接口契约与错误码不变；
  - `GET /api/term/{id}/project`、`/files`、`/file`、`/file/raw`、`/resolve`、`/git/*` 保持全部路径、参数、安全边界与响应不变，仅将根目录来源切换为 `herdr-core` 该终端的实时有效 `cwd`。

### 2.6 终端 WebSocket 中继契约（`GET /api/ws/term/{id}`）

- **握手与升级**：校验本机活终端 ID（非法/不存在 → `404`，`herdr-core` 不可用 → `503`），获取当前远端尺寸 `(curCols, curRows)` 后建立与 `herdr-core` 的独立 framed 连接并调用 `terminal.attach(terminal: id, cols: curCols, rows: curRows, history: currentScrollback, observe: false, resumed: true, resize_notifications: true)`，attach 成功后才升级 WebSocket。
- **浏览器侧帧协议（保持向后兼容）**：
  - 建连立即下发 `{"type":"ready","cols":curCols,"rows":curRows,"fullWidth":true}`；
  - 首批屏幕重绘字节（含 `history` 回滚）转发完成后发送 `{"type":"live"}`（`herdr-core` 无独立重放结束帧，桥接层在首帧重绘交付后短暂静默边界标记进入实时流，供前端开放实时 OSC 52 剪贴板监听）；
  - 实时 PTY 输出以二进制帧下发，仅在每次 WS 写入完成后向 `herdr-core` 回传对应消费字节数的 `CREDIT`（`kind=1`）帧；单次 WS 写超时（`5s`）以 `4001` 关闭该连接，确保单个慢浏览器绝不拖慢 `herdr-core` 或其他客户端；
  - 沿用 20s `ping` / 60s 无入站消息 `4002` 心跳契约；收到 `herdr-core` `CLOSE` 帧或终端 `finished` 事件按 `1000` 关闭（非正常断连按 `1011` 关闭）。
- **宽度模式与多端尺寸同步**：
  - **锁定原宽（`resize` 携带 `cols=0, rows=0` 且非 `fullWidth`）**：标记该连接为 `locked`，不向 `herdr-core` 发送缩小尺寸；当 `herdr-core` 通过 `RESIZE` / `SIZE_CONTROL` 或 `events.subscribe` `size` 通知远端尺寸变更时，桥接层立即在 attach 通道上回发相同的新 `(newCols, newRows)`（防止后续手机打字将远端拉回旧尺寸），并向浏览器下发 `{"type":"size","cols":newCols,"rows":newRows}`；
  - **全宽显示（`resize` 携带 `cols=0, rows=0, fullWidth: true, fitCols, fitRows`）**：
    - 若 `fitCols >= 80 && remoteCols <= fitCols`：保持自适应，返回 `{"type":"fullWidth","status":"already_widest"}`；
    - 若 `fitCols < 80 && remoteCols < 120`：将远端尺寸经 `RESIZE` 扩宽至 `clamp(120, 160)` × `max(remoteRows, fitRows)`，置为 `locked` 并跟随该尺寸，返回 `{"type":"fullWidth","status":"enabled"}`；
    - 其余情况（远端已宽于当前视口）：直接置为 `locked` 保持远端原宽，返回 `{"type":"fullWidth","status":"enabled"}`；
  - **自适应（`cols > 0, rows > 0`）**：取消 `locked`；若携带 `expandOnly: true` 且 `cols <= remoteCols` 则跳过缩窄；否则向 `herdr-core` 发送 `RESIZE(cols, rows)`。
- **输入分类与防误触 `draft_wait`**：
  - 浏览器上行二进制帧中仅含终端自动应答序列（DA / CPR / OSC 颜色与状态回包等既有终端报告集合）时，经 `herdr-core` **`AUTOMATIC_INPUT`（`kind=6`）** 帧转发，不计入人工活动也不夺取尺寸主导权；
  - 其余真实用户输入经 `DATA`（`kind=0`）帧毫秒级直达 `herdr-core`，绝不经 `terminal.send` 中转。

### 2.7 全局事件流契约（`GET /api/ws/events`）

- 保持既有 `snapshot` / `status` / `session_ended` / `ping` / `pong` 消息结构与 `4001` / `4002` 关闭语义，并作两项增量扩展：
  1. `snapshot.items[]` 与 `status` 消息增加 `seenSeq: uint64`（可选兼容）与 `parent?: string`；
  2. 新增 `{"type":"backend","available":boolean,"error"?:string}` 通知，用于在 `herdr-core` 临时断连与恢复时明确告知前端后端状态，严禁把后端断连错误广播成 `session_ended`。

## 三、前端界面与交互契约

- **壳层与既有回归契约不动**：保持 `heading "Limpet"`、按钮 `"新建"` / `"新建会话"`、`<aside aria-label="会话列表">`、`authExpired` 下的 `"刷新页面"` 及 Tailwind v4 `lg: (64rem)` 桌面双栏断点。
- **父子终端层级展示**：
  - 在 `SessionList.vue`（侧边栏）中，当某活终端的 `parent` 指向当前列表中另一活终端时，将其作为子节点紧贴父节点下方缩进渲染（带轻量树形连接标识；多级子孙统一平铺在其根活父节点下方并做防环保护；若父终端已结束不存在则作为普通顶层会话按其 `cwd` 归入工作区）；
  - 手动拖拽排序与组内顺序仅作用于顶层会话，拖动父会话时其子会话整体跟随；子会话不单独跨父拖拽；
  - 在桌面收起态（Icon Rail）与移动端 `#quick-switch` 列表中，子会话同样紧随父会话展示并附紧凑子项标识（如 `↳`），便于手机竖屏一眼识别 `hc` 子 Agent。
- **新建会话入口（预设 + `hc` 模板）**：
  - 保留既有 `Shell`、`Codex`、`Agy` 预设（其中 `Codex` 启动参数说明同步更新为 `--no-daemon --yolo`）；
  - 在「新建会话」弹窗与工作区快捷新建菜单中新增 `hc` 模板区（从 `GET /api/templates` 加载；选中模板后可填写可选初始任务 `task`）；当无模板或接口暂不可用时平滑退回仅展示预设，不阻塞常规新建。
- **跨端未读同步与后端离线态**：
  - `useAttention` 以 `effectiveSeen = max(localSeen[id], serverSeenSeq[id])` 判断未读；**移除**旧版“新标签页首个 `snapshot` 将所有已有关注态静默记为已读”的基线吞没逻辑，使手机新打开页面即可看到桌面端尚未查看的 `turn > herdr.seen` 未读提醒；
  - 用户点击打开或前台聚焦查看某会话且 `attentionSeq > serverSeenSeq` 时，除更新本地 `seen` 外，异步调用 `POST /api/term/{id}/seen` 回写 `herdr.seen`（同序号不重复发，失败不阻塞终端打开）；
  - 当 `GET /api/term` 返回 `503` 或事件流收到 `backend.available === false` 时，列表区与终端重连提示明确展示 `herdr-core` 不可用提示与手动重试入口，绝不清空既有列表假装“暂无会话”或误判为 `authExpired`。

## 四、构建、部署与清理契约

- **代码与依赖清理**：
  - 删除旧 worker 宿主源码及对应测试：`server/session.go`、`server/workerapp.go`、`server/status.go`、`server/recording.go`、`server/altfilter.go`、`server/launch.go`、`server/control.go`、`server/cli.go`、`server/proto.go` 及对应 `*_test.go`；
  - 移除 `go.mod` 中的 `go.mitchellh.com/libghostty` 与 `github.com/creack/pty`（保留 `github.com/coder/websocket`、`modernc.org/sqlite` 等纯 Go 依赖）；
  - 删除测旧 worker 私有协议的 `tests/limet-*.mjs` 脚本（保留 `tests/env.mjs`、`tests/cleanup.mjs` 并更新 `tests/limet-reconnect-browser-test.mjs` 适配 `herdr-core`）。
- **安装脚本与文档更新**：
  - 更新 [deploy/install.sh](../../deploy/install.sh)：移除 `LIMPET_PKG_CONFIG` / `PKG_CONFIG_PATH`、`LIMPET_WORKER_LAUNCH=systemd-run` 及 `~/.local/bin/limpet` 软链创建与检查；构建改为纯 Go `go build -tags limpet_embed`；systemd 单元文件保留 `After=network.target`、既有端口（`127.0.0.1:${LIMPET_PORT:-13000}`）与重启策略，不自动改动 `herdr-core` 服务；
  - 实现完成后同步更新 `README.md`、`README.en.md`、`README.AGENT.md`、`deploy/README.md` 中过时的 `libghostty-vt` / `limpet` CLI / `workers/` 描述。

## 五、非目标

- 不在本期实现 Chat 视图、消息分页或 `agy`/`codex` transcript 解析（归属 [Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md) 与 [Spec 036](036-2026-12-21-codex-chat-adapter.md)）；
- 不在本期接管 `hc machine` 跨机器远端终端（`<machine>/t<n>`）及其远程文件/上传；
- 不读写桌面 Herdr 的 `herdr.space` / `herdr.tab` 空间编排或向 `herdr-core` `doc` 写入任何数据；
- 不保留 `limpet` 本地 CLI 命令入口，不保留旧版 `.vt.gz`/`.txt.gz` 历史录屏功能；
- 不在本期自动执行 `deploy/install.sh` 上线生产服务（上线须由用户另行明确指示）。

## 六、验收标准

1. **纯 Go 编译与后端单测**：
   - 在剥离 `PKG_CONFIG_PATH` 且设置 `CGO_ENABLED=0` 的环境下，`go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-034" ./server` 编译通过；
   - `go test -race -count=1 ./server` 全量通过，重点覆盖：
     - `herdr-core` framed 9 字节帧编解码、channel 多路复用、`CREDIT` 流控与慢消费者隔离（4001 不阻塞其他连接）；
     - `herdr-core` 启动不可用与运行中断线返回 `503`、不伪造 `200 []` 与 `session_ended`、重连后全量对账恢复；
     - 终端投影规则：本机 ID 过滤（排除 `machine/t7`）、`foreground.cwd` 优先于 `terminal.cwd`、4 级默认显示名与本地 `session_names` 重命名（含重名 `409` 及退出清理）、`/proc` 前台实证 `harness` 门控；
     - `herdr.seen` 双向同步：`POST /api/term/{id}/seen` 单调递增不回退、`labels` 事件实时更新 `seenSeq` 并广播；
     - Lock Width（申报并跟随远端尺寸 + 毫秒级 `DATA` 写入）、Full Width（`enabled` / `already_widest`）、`AUTOMATIC_INPUT`（kind 6）转发；
     - 本地 SQLite 升级兼容（忽略旧 `sessions` 表，无损读写既有 `settings` / `order` / `open_workspaces` 与新增 `session_names`）与 `ProjectPanel` 按实时 `cwd` 工作。
2. **前端单测与构建**：
   - `pnpm --dir web test` 与 `pnpm --dir web build` 全量通过；
   - 新增/更新覆盖：父子终端树分组（含父退出后退化为顶层、多级子孙与防环）、顶层拖拽排序保持子项跟随、跨端 `seenSeq` 未读判定与新标签页保留未读提醒、模板创建入口与 `503` 后端离线态展示。
3. **隔离实机端到端浏览器回归（不触碰线上 `herdr-core` 与 `~/.limpet`）**：
   - 在独立临时 `XDG_RUNTIME_DIR` + `XDG_DATA_HOME` 中启动隔离 `herdr-core`，并以 `LIMPET_HERDR_SOCKET` + 临时 `LIMPET_HOME` 启动内嵌前端的 `limpet-server`，运行升级后的 `tests/limet-reconnect-browser-test.mjs` 全绿：
     - 保留核心回归：创建会话、输入与断线重连不丢不重、心跳超时收敛、Cloudflare Access 重定向识别与 `"刷新页面"`、关闭会话与被杀进程进入 `"会话已结束"`、移动端 375px 视口直输/草稿/传图/锁宽不挤窄宽端、ProjectPanel 文件与 Git Diff、屏幕常亮及无障碍壳层断言；
     - 新增 `herdr-core` 专属回归：
       1. 在隔离 `herdr-core` 内通过 `hc run --bg` 启动挂载在父终端下的子终端，验证侧边栏与移动端快速切换器均以父子层级显示该子终端且可点击接入收发；
       2. 验证未读同步：子/父终端进入 `done` 后手机端新打开页面即见未读红点，点击查看后回写 `herdr.seen`（`hc get` 核实 `labels["herdr.seen"] == String(turn)`）；另一终端由 `hc label <t> herdr.seen=<turn>` 模拟桌面端已读后，网页红点实时消退；
       3. 验证在隔离 `herdr-core` 配置临时模板后，`GET /api/templates` 返回该模板且通过网页新建模板终端成功启动。

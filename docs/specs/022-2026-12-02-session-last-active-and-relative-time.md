# Spec 022：会话最近活动时间（`lastActive`）与相对时间展示

- 日期：2026-12-02
- 状态：草案（待审计）
- 关联与范围：
  - **前后端 + Worker 轻量联动**（`server/proto.go`、`server/session.go`、`server/workerapp.go`、`server/manager.go`、`server/store.go`、`server/cli.go`、`web/src/sessions.ts`、`web/src/components/SessionList.vue`）；
  - **零 SQLite schema 版本升级**（保持 `PRAGMA user_version = 2`，不改动 `sessions` 表，不新增高频写库；仅在会话结束时按需推进既有 `open_workspaces.updated_at`）；
  - **向后兼容运行中的老版本 worker**（`handshakeAck.LastActive` 与 `GET /api/term` 的 `lastActive` 均为可选 `omitempty` 字段；升级重启 server 后既有 5/5 老 worker 不受任何影响，前端对其优雅回退 `created` 绝对时间展示，绝不对 `created` 强套相对时间）；
  - 严格保留 Spec 019 视觉锁定项、Spec 021 常驻工作区与关闭契约、以及 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 目标

让用户一眼看出哪些会话刚刚在跑、哪些已经沉寂多时，并让侧边栏默认时间排序真正反映「最近使用/活跃」顺序：

1. **后端精准追踪 `lastActive`**：worker 进程在内存中追踪每次真实**用户输入**与 **PTY 实际输出**时间戳（屏蔽心跳、resize 与自动终端能力查询应答），随既有 `probe` 握手上报 server，零额外轮询、零高频写盘。
2. **相对时间展示与老 worker 兼容**：侧栏会话行与 56px 图标轨 tooltip 优先展示人类可读的相对活动时间（`刚刚` / `X 分钟前` / `X 小时前` / `X 天前` / 日期），悬停 `title` 与「会话详情」弹窗保留精确绝对时间；无 `lastActive` 的老版本 worker 沿用既有 `今天 HH:mm` / `M/D HH:mm`。
3. **默认时间排序切换为 `lastActive` 倒序**：未手动拖拽排序（或点击「恢复按时间排序」）时，组内会话与普通工作区均按最近活动时间倒序排列（老 worker 回退 `created`），关闭组内最后一个活跃会话时顺带推进该常驻工作区的 `updated_at` 防止原地跳底。

---

## 一、Worker 活动追踪与协议扩展（`server/`）

### 1.1 Worker 活动时间定义与单调更新（`server/session.go`、`server/workerapp.go`）

- `session` 新增原子时间戳 `lastActive atomic.Int64`（UTC Unix milliseconds，与 `ack.CreatedAt` 单位一致）：
  - `startSession` 初始化为 `s.createdAt.UnixMilli()`；
  - 提供无锁单调更新方法 `touchActivity()`（CAS 循环保证 `lastActive` 严格单调不减，不会因并发竞争或系统时钟回拨倒退到 `createdAt` 之前）。
- **严格限定仅两处真实活动路径触发 `touchActivity()`**（与既有 `s.status.noteActivity()` 语义完全对齐）：
  1. **用户输入**（`server/workerapp.go` `writeViewerInput`）：仅在 `!isTerminalReportOnly(payload)` 且 `s.ptmx.Write(payload)` 成功后触发——自动排除终端能力查询应答（DA/OSC/CPR/Focus 等）；
  2. **PTY 实际输出**（`server/session.go` `handleOutput`）：在 `s.grid != nil && !s.gridFrozen` 且收到非空 PTY 输出字节时触发。
- **明确不触发 `touchActivity()` 的内部/控制路径**：`writeQueryReplies`（自动查询回复）、`ftResize`（窗口尺寸变化）、WS 心跳 `ping`/`pong`、`probe`、`attach`、`set_scrollback`。

### 1.2 协议字段（向后兼容老 Worker）

- `server/proto.go` 中 `handshakeAck` 新增可选字段：
  ```go
  LastActive int64 `json:"lastActive,omitempty"`
  ```
- `workerHost.handleConn` 处理 `case "probe"` 且 `ready` 时赋值 `ack.LastActive = s.lastActive.Load()`。
- 老版本 worker 不输出该字段（解码后 `ack.LastActive == 0`），server 据此精确区分「新版上报的真实活动时间（`> 0`）」与「老版本无此能力（`== 0`）」。

### 1.3 Server 聚合、API 输出与常驻工作区防跳底

- `workerHandle` 新增 `lastActive time.Time`（零值表示未知/老 worker）：
  - 在 `create()`（`readyAck.LastActive`）、`discover()`（`ack.LastActive`）与 `reconcileWorker()`（`ack.LastActive`）中，若 `ack.LastActive > 0`，换算为 `time.UnixMilli(ack.LastActive).UTC()` 并单调推进（仅当新值晚于当前 `h.lastActive` 时更新）；
  - 绝不在 `probe` / `reconcileWorker` 轮询路径写 SQLite。
- `listedSession` 与 `GET /api/term` 新增可选字段 `lastActive?: string`（RFC3339 毫秒精度，如 `2026-12-02T15:30:07.123Z`）：
  - 仅当 `!h.lastActive.IsZero()` 时输出 `"lastActive"`；老 worker（零值）**必须省略该字段**，确保前端可靠识别老 worker 并回退 `created` 绝对时间格式；
  - `cliSessions` 离线回退路径在 `ack.LastActive > 0` 时同步填充 `listedSession.LastActive`（`limpet ls` 终端列输出保持不变）。
- **关闭末活跃会话原地保序（复用既有 `open_workspaces`，零 schema 升级）**：
  - 当会话在 `markEnded` 结束且 `!h.lastActive.IsZero()` 时，若其所属普通工作区（`key != "/tmp"`）当前存在于 `m.openWorkspaces` 且 `h.lastActive.After(m.openWorkspaces[key])`，在内存推进 `m.openWorkspaces[key] = h.lastActive` 并对 SQLite 执行单条定向 `UPDATE open_workspaces SET updated_at = max(updated_at, ?) WHERE workspace_key = ?`（绝不用 `INSERT`，避免复活已关闭工作区；若该 `UPDATE` 偶发失败仅记日志不阻断会话结束）。

---

## 二、前端相对时间、默认排序与定时轻刷新（`web/`）

### 2.1 数据类型与默认排序切换（`web/src/sessions.ts`）

- `SessionItem` 新增可选字段 `lastActive?: string`。
- 定义统一有效活动时间戳计算：若 `session.lastActive` 存在且可解析为有效毫秒时间戳，取 `Date.parse(session.lastActive)`；否则回退 `Date.parse(session.created)`（兼容老 worker）。
- **默认时间排序切换为活动时间倒序**：
  - 组内默认排序（无 `order.sessions[key]` 手动序列，或手动序列外的新会话）：按有效活动时间倒序，同时间按 `created` 倒序，再按 `id` 升序稳定排序；
  - 组间默认排序（无 `order.workspaces` 手动序列，或手动序列外的新工作区）：每个普通工作区的 `latest` 取 `Math.max(组内活会话最大有效活动时间, 对应 openWorkspace.updatedAt)`，按 `latest` 倒序（同时间按 `key` 升序），`/tmp` 仍永久沉底；
  - 已保存手动拖拽排序（`order.workspaces` / `order.sessions`）优先级完全不变；点击「恢复按时间排序」后按上述活动时间倒序呈现；
  - 56px 图标轨与 `TerminalView.vue` 快速切换面板复用 `groupSessions`，自动与侧边栏保持同一排序语义。

### 2.2 相对时间格式化规则（纯函数，单测全覆盖）

提供纯函数 `formatRelativeTime(iso: string, nowMs: number): string`（导出供单测直接覆盖所有边界）：

| 距今时长 `diffSec = Math.floor((nowMs - ts) / 1000)` | 展示文案 | 说明 |
|---|---|---|
| `< 60`（含轻微时钟偏差 `< 0`） | `刚刚` | 避免出现「-2 秒前」或「0 分钟前」 |
| `60 .. 3599`（1～59 分钟） | `${Math.floor(diffSec / 60)} 分钟前` | 例如 `1 分钟前`、`45 分钟前` |
| `3600 .. 86399`（1～23 小时） | `${Math.floor(diffSec / 3600)} 小时前` | 例如 `1 小时前`、`23 小时前` |
| `86400 .. 604799`（1～6 天） | `${Math.floor(diffSec / 86400)} 天前` | 例如 `1 天前`、`6 天前` |
| `>= 604800`（`>= 7` 天） | 同年 `${M}/${D}`；跨年 `${YYYY}/${M}/${D}` | 与 `nowMs` 所在本地年份比较，紧凑清晰 |

- 若 `iso` 无法解析为有限时间戳，回退空串或原样安全处理，绝不渲染 `NaN`。

### 2.3 UI 展示与无感时钟轻刷新（`web/src/components/SessionList.vue`）

- **侧栏会话行第二行与 56px 图标轨 tooltip**：
  - 当 `s.lastActive` 存在时：`<time :datetime="s.lastActive" :title="\`最近活动：${new Date(s.lastActive).toLocaleString()}\`">{{ formatRelativeTime(s.lastActive, nowMs) }}</time>`；
  - 当 `s.lastActive` **缺失**（老版本 worker）时：保持原样 `<time :datetime="s.created">{{ fmtTime(s.created) }}</time>`，**严禁**对 `s.created` 套用相对时间。
- **「会话详情」弹窗（`mode === 'details'`）**：
  - 保留既有「创建时间」行（精确本地时间）；
  - 在「创建时间」下方新增「最近活动」行：
    - 若 `action.snapshot.lastActive` 存在：显示 `<time :datetime="action.snapshot.lastActive">{{ formatRelativeTime(action.snapshot.lastActive, nowMs) }}（{{ new Date(action.snapshot.lastActive).toLocaleString() }}）</time>`；
    - 若缺失（老版本 worker）：显示 `—`（与现有 `命令 / Harness` 缺省展示风格一致）。
- **页面内轻时钟刷新（零额外网络请求）**：
  - `SessionList.vue` 维护响应式 `nowMs = ref(Date.now())`：仅在页面可见时以 `30_000ms` 间隔更新 `nowMs`，页面切后台（`visibilitychange` 为 `hidden`）暂停定时器，回到前台立即刷新 `nowMs` 并重启定时器，`onBeforeUnmount` 彻底清理；
  - 既保证空闲会话文本平滑从 `刚刚` → `1 分钟前` 跳变，又不产生任何额外 HTTP 请求。
- **视觉与窄宽约束**：完整沿用 Spec 019 的 L4 `11px`、`tabular-nums`、激活行 Ink 3 对比度及 `<= 244px` 截断规则，不引入任何新控件或视觉回归。

---

## 三、非目标（Explicit Non-Goals）

- **不升级 SQLite schema（不新增 `sessions.last_active_at` 列）**：当前仅活会话需要展示和排序 `lastActive`，由 worker 内存持有并经既有 `probe` 同步即可；历史已结束会话的归档检索留待未来需要时再扩展。
- **不在 `/api/ws/events` 推送高频 `lastActive` 事件**：避免终端刷屏时通过事件 WebSocket 产生高频广播风暴；依赖既有 5s 可见页轮询 + 聚焦刷新同步 `lastActive` 已完全足够。
- **不改变 `limpet ls` CLI 表格列宽与输出格式**。

---

## 四、验收标准

1. **后端单元与并发测试（`go test -race ./server/...`）**：
   - 新建 worker 初始 `lastActive == createdAt`；真实用户输入（非 `isTerminalReportOnly`）与 PTY 输出均单调推进 `lastActive`；终端能力查询应答（`isTerminalReportOnly`）、`ftResize`、心跳与 `probe` 均**不**推进 `lastActive`；
   - `GET /api/term` 对新版 worker 输出 RFC3339 `lastActive`，对未上报 `lastActive` 的模拟老版本 worker（`ack.LastActive == 0`）省略 `lastActive` 字段；
   - 活跃老会话（`createdAt` 较早、`lastActive` 较新）结束时，自动推进其所属已存在普通工作区的 `open_workspaces.updated_at`，且绝不复活已关闭的工作区，也不在普通 `probe` 期间触发 SQLite 写入。
2. **前端单测与构建（`npm --prefix web test` & `pnpm --dir web build`）**：
   - `formatRelativeTime` 覆盖全部 6 档边界（负时钟差、`0s`、`59s`、`60s`、`59m`、`1h`、`23h`、`1d`、`6d`、`7d` 同年、跨年、非法字符串）；
   - `groupSessions` 覆盖：按 `lastActive` 倒序排列组内会话与工作区、老 worker 无 `lastActive` 时回退 `created` 参与排序、同时间按 `created`/`id` 稳定破平、手动拖拽排序仍覆盖默认排序。
3. **浏览器端到端实测与视觉审片（独立临时 `LIMPET_HOME`，含深/浅双主题 + 桌面 `288px`/`220px` + 移动 `375×812`/`360×800`）**：
   - 新会话在侧栏第二行与图标轨 tooltip 显示相对时间（如 `刚刚`），hover `title` 含精确时间，「会话详情」同时展示「创建时间」与「最近活动」；
   - 向较早创建的会话发送命令产生输入/输出后，在默认时间排序下该会话自动上浮至同组顶部、其所属工作区同步上浮；
   - 通过路由拦截模拟无 `lastActive` 的老版本 worker 响应，验证列表回退展示绝对时间（`今天 HH:mm` / `M/D HH:mm`）且「会话详情」最近活动显示 `—`；
   - 深浅双主题与多视口实拍核对无排版截断异常或对比度退化。
4. **既有全量回归**：
   - 显式传入独立临时 `LIMPET_HOME` 与空闲 `PORT`/`PORT+2`，使用内嵌前端二进制完整跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
   - 核对正式服 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动。

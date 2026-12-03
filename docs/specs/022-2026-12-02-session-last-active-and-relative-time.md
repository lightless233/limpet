# Spec 022：会话最近活动时间（`lastActive`）与相对时间展示

- 日期：2026-12-02
- 状态：已实施并上线验收通过（`d3b20e0`）
- 关联与范围：
  - **前后端 + Worker 轻量联动**（`server/proto.go`、`server/control.go`、`server/session.go`、`server/workerapp.go`、`server/status.go`、`server/manager.go`、`server/store.go`、`server/cli.go`、`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`）；
  - **零 SQLite schema 版本升级**（保持 `PRAGMA user_version = 2`，不改动 `sessions` 表，不新增高频写库；仅在会话结束时按需定向推进既有 `open_workspaces.updated_at`）；
  - **向后兼容运行中的老版本 worker**（`handshakeAck.LastActive`、`controlRequest.LastActive` 与 `GET /api/term` 的 `lastActive` 均为可选 `omitempty` 字段；升级重启 server 后既有 5/5 老 worker 不受任何影响，前端对其优雅回退 `created` 绝对时间展示，绝不对 `created` 强套相对时间）；
  - 严格保留 Spec 019 视觉锁定项、Spec 021 常驻工作区与关闭契约、以及 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 目标

让用户一眼看出哪些会话刚刚在跑、哪些已经沉寂多时，并让侧边栏默认时间排序真正反映「最近使用/活跃」顺序：

1. **后端精准追踪 `lastActive`**：worker 进程在内存中追踪每次真实**用户输入**与 **PTY 实际输出**时间戳（屏蔽心跳、resize 与自动终端能力查询应答），随既有 `probe` 握手及退出 `ended` 通知上报 server，零额外轮询、零高频写盘。
2. **相对时间展示与老 worker 兼容**：侧栏会话行与 56px 图标轨 tooltip 优先展示人类可读的相对活动时间（`刚刚` / `X 分钟前` / `X 小时前` / `X 天前` / 日期），悬停 `title` 与「会话详情」弹窗保留精确绝对时间；无有效 `lastActive` 的老版本 worker 沿用既有 `今天 HH:mm` / `M/D HH:mm`。
3. **默认时间排序切换为 `lastActive` 倒序**：未手动拖拽排序（或点击「恢复按时间排序」）时，展开侧栏、56px 图标轨与快速切换的组内会话及普通工作区均按统一最近活动时间倒序排列（老 worker 回退 `created`），拖拽期间保持列表顺序稳定，关闭活跃会话时原地保序无先掉位再跳回闪烁。

---

## 一、Worker 活动追踪与协议扩展（`server/`）

### 1.1 Worker 活动时间定义与单调更新（`server/session.go`、`server/workerapp.go`）

- `session` 新增原子时间戳 `lastActive atomic.Int64`（UTC Unix milliseconds，与 `ack.CreatedAt` 单位一致）：
  - 在 `startSession` 启动 PTY 读循环之前初始化为 `s.createdAt.UnixMilli()`；
  - 提供无锁单调更新方法 `touchActivity()`（CAS 循环保证 `lastActive` 严格单调不减，不会因并发竞争或系统时钟回拨倒退到 `createdAt` 之前）。
- **严格限定仅两处真实活动路径触发 `touchActivity()`**：
  1. **用户输入**（`server/workerapp.go` `writeViewerInput`）：在已有 `s.inputMu` 临界区内，仅在过滤后的非空 `payload` 满足 `!isTerminalReportOnly(payload)` 且 `s.ptmx.Write(payload)` **成功返回后**触发（独立于现有的 `s.status.noteActivity()`，自动排除终端能力查询应答如 DA/OSC/CPR/Focus 等）；
  2. **PTY 实际输出**（`server/session.go` `handleOutput`）：在 `s.gridMu` 临界区内通过 `len(batch) > 0 && s.grid != nil && !s.gridFrozen` 检查后触发。
- **明确不触发 `touchActivity()` 的内部/控制路径**：`writeQueryReplies`（自动查询回复）、`ftResize`（窗口尺寸变化）、WS 心跳 `ping`/`pong`、`probe`、`attach`、`set_scrollback`。

### 1.2 协议与退出尾活动上报（向后兼容老 Worker）

- `server/proto.go` 中 `handshakeAck` 与 `server/control.go` 中 `controlRequest` 分别新增可选字段：
  ```go
  LastActive int64 `json:"lastActive,omitempty"`
  ```
- **运行中探测**：`workerHost.handleConn` 处理 `case "probe"` 且 `ready` 时赋值 `ack.LastActive = s.lastActive.Load()`。
- **退出尾活动不丢失**：worker 置位 `s.ending`、排空 PTY 输出并关闭 `ptmx` 后，通过一次 `s.inputMu` 同步屏障等待在途 `writeViewerInput` 完成记账，再经既有本机 `ended` 控制通知（`controlRequest{Op: "ended", UUID: ..., LastActive: s.lastActive.Load()}`）把最终 `lastActive` 送达 server；若 worker 已失联（如 `kill -9`）则 server 保留最后确认值。
- 老版本 worker 不输出该字段（解码后 `LastActive == 0`），server 据此精确区分「新版上报的真实活动时间（`> 0`）」与「老版本无此能力（`== 0`）」。

### 1.3 Server 聚合、API 输出与常驻工作区防跳底

- `workerHandle` 新增 `lastActive time.Time`（受 `m.mu` 保护，零值表示未知/老 worker）：
  - 在 `create()`（`readyAck.LastActive`）、`discover()`（`ack.LastActive`）与 `reconcileWorker()`（`ack.LastActive`）中，于 `m.mu` 下对 `ack.LastActive > 0` 换算为 `time.UnixMilli(ack.LastActive).UTC()` 并单调推进（仅当新值晚于当前 `h.lastActive` 时更新）；探测与等待 worker 退出保持在锁外；
  - 绝不在 `probe` / `reconcileWorker` 轮询路径写 SQLite。
- `listedSession` 与 `manager.list()`（`GET /api/term`）输出可选字段 `lastActive?: string`（固定 3 位毫秒精度的 UTC RFC3339，如 `2026-12-02T15:30:07.123Z`）：
  - `manager.list()` 手工组装返回 map 时，仅当 `item.LastActive != ""`（即 `!h.lastActive.IsZero()`）才写入 `"lastActive"` 键；老 worker（零值）**必须省略该键**；
  - `cliSessions` 离线回退路径在 `ack.LastActive > 0` 时同步填充 `listedSession.LastActive`（`limpet ls` 终端列输出保持不变）。
- **关闭末活跃会话原地保序（复用既有 `open_workspaces`，纳秒单位一致，零 schema 升级）**：
  - 在 `m.mu` 内提供定向推进 helper（供 `markEnded` 与 `handleControl("ended")` 共用）：当会话结束（或 `markEnded` 先执行后同一会话的 `ended` 通知补报最终 `LastActive`）且得到有效活动时间 `t`（`!t.IsZero()`）时：
    - 若其所属普通工作区（`key != "/tmp"`）当前存在于 `m.openWorkspaces` 且 `t.After(m.openWorkspaces[key])`，在内存更新 `m.openWorkspaces[key] = t.UTC()` 并对 SQLite 执行定向 `UPDATE open_workspaces SET updated_at = max(updated_at, ?) WHERE workspace_key = ?`；
    - **存储单位严守纳秒**：绑定参数必须经既有 `timeNanos(t)` 转为 Unix **纳秒**（与 `open_workspaces.updated_at` 既有存储单位一致，绝不可直接绑定毫秒整数）；
    - 仅用 `UPDATE`（绝不 `INSERT`），确保绝不复活已被手动关闭的工作区；若该 `UPDATE` 偶发失败仅记日志不阻断会话结束。

---

## 二、前端相对时间、默认排序与定时轻刷新（`web/`）

### 2.1 统一时间有效性、默认排序与防中间帧掉位（`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/TerminalView.vue`）

- `SessionItem` 新增可选字段 `lastActive?: string`。
- **统一有效性判定**：导出纯函数 `parseValidTime(iso?: string): number | undefined`（仅当 `iso` 非空且 `Number.isFinite(Date.parse(iso))` 返回毫秒数，否则返回 `undefined`），排序、相对时间、`datetime`、`title` 与详情弹窗全部复用同一判定，杜绝非法字符串渲染 `Invalid Date`；有效活动时间 `sessionActivityTime(session)` 优先取 `parseValidTime(session.lastActive)`，否则回退 `parseValidTime(session.created) ?? 0`。
- **默认时间排序切换为活动时间倒序（三入口一致）**：
  - 组内默认排序（无 `order.sessions[key]` 手动序列，或手动序列外的新会话）：按 `sessionActivityTime` 倒序，同时间按 `created` 倒序，再按 `id` 升序稳定排序；
  - 组间默认排序（无 `order.workspaces` 手动序列，或手动序列外的新工作区）：每个普通工作区的 `latest` 取 `Math.max(组内活会话最大有效活动时间, 对应 openWorkspace.updatedAt)`，按 `latest` 倒序（同时间按 `key` 升序），`/tmp` 仍永久沉底；
  - **三入口顺序一致**：`groupSessions` 支持 `openWorkspaces?: OpenWorkspace[]` 与 `includeEmptyWorkspaces?: boolean`（默认 `false`）：
    - 展开侧栏传 `{ includeEmptyTemp: true, openWorkspaces, includeEmptyWorkspaces: true }`（显示空组并参与同名消歧）；
    - 56px 图标轨（`SessionList.vue`）与快速切换面板（`TerminalView.vue`，由 `App.vue` 透传 `:open-workspaces="store.openWorkspaces.value"`）传 `{ openWorkspaces }`（继续仅显示有活会话的组且只对可见组做同名消歧，同时与展开侧栏共享同一组间 `latest` 排序）；
  - 已保存手动拖拽排序（`order.workspaces` / `order.sessions`）优先级完全不变；点击「恢复按时间排序」后按活动时间倒序呈现。
- **消除关闭会话时的中间帧先掉位再跳回**：
  - 在 `useSessions` 的 `endSession(id)` 公共移除入口中，移除即将结束的会话前，若其所属普通工作区（`key != '/tmp'`）当前存在于 `openWorkspaces` 中，以该会话的 `sessionActivityTime` 推进本地该工作区的保底活动时间戳（并在 `loadOpenWorkspaces()` 合并权威快照时，只要该工作区仍存在且权威 `updatedAt` 尚未追平该保底值，则暂保持不低于保底值；权威快照追平或该工作区已被移除时自动清理保底值）。由此无论通过按钮关闭还是 WS `session_ended`，末会话结束的同一帧工作区都稳稳停在原位，无任何闪跳。

### 2.2 相对时间格式化规则（纯函数，单测全覆盖）

提供纯函数 `formatRelativeTime(iso: string, nowMs: number): string`（导出供单测直接覆盖全部边界）：

| 距今时长 `diffSec = Math.floor((nowMs - ts) / 1000)` | 展示文案 | 说明 |
|---|---|---|
| `< 60`（含轻微时钟偏差 `< 0`） | `刚刚` | 避免出现「-2 秒前」或「0 分钟前」 |
| `60 .. 3599`（1～59 分钟） | `${Math.floor(diffSec / 60)} 分钟前` | 例如 `1 分钟前`、`45 分钟前` |
| `3600 .. 86399`（1～23 小时） | `${Math.floor(diffSec / 3600)} 小时前` | 例如 `1 小时前`、`23 小时前` |
| `86400 .. 604799`（1～6 天） | `${Math.floor(diffSec / 86400)} 天前` | 例如 `1 天前`、`6 天前` |
| `>= 604800`（`>= 7` 天） | 同年 `${M}/${D}`；跨年 `${YYYY}/${M}/${D}` | 与 `nowMs` 所在本地年份比较，紧凑清晰 |

- 若 `parseValidTime(iso)` 为 `undefined`，返回空串（调用方按无有效 `lastActive` 回退）。

### 2.3 UI 展示、拖拽稳定、实时 Tooltip 与轻时钟刷新（`web/src/components/SessionList.vue`）

- **侧栏会话行第二行与 56px 图标轨 tooltip**：
  - 当 `parseValidTime(s.lastActive) !== undefined` 时：`<time :datetime="s.lastActive" :title="\`最近活动：${new Date(s.lastActive!).toLocaleString()}\`">{{ formatRelativeTime(s.lastActive!, nowMs) }}</time>`；
  - 当无有效 `lastActive`（老版本 worker 或非法值）时：回退 `<time :datetime="s.created">{{ fmtTime(s.created) }}</time>`，**严禁**对 `s.created` 套用相对时间；
  - **已打开的图标轨 tooltip 实时同步**：通过按 `session.id` 关联当前 `sessions` 的响应式计算属性读取最新会话数据（找不到时回退打开时快照），确保持续悬停期间轮询带来的最新 `lastActive` 实时刷新，不会拿旧时间误计时。
- **「会话详情」弹窗（`mode === 'details'`）**：
  - 保留既有「创建时间」行（精确本地时间）；
  - 在「创建时间」下方新增「最近活动」行（沿用可换行的 `dd`）：
    - 若 `parseValidTime(action.snapshot.lastActive) !== undefined`：显示 `<time :datetime="action.snapshot.lastActive">{{ formatRelativeTime(action.snapshot.lastActive!, nowMs) }}（{{ new Date(action.snapshot.lastActive!).toLocaleString() }}）</time>`；
    - 否则（老版本 worker 或无效值）：显示 `—`。
- **拖拽期间防活动轮询重排错位**：
  - 当用户真正进入拖拽（`drag.value?.active === true`）时，冻结当前渲染的工作区与组内会话显示顺序（基于起拖瞬间的 key/id 序列保留仍存在项，并沿用既有 `dragSourceValid` 在源失效时取消拖拽），直到松手提交或取消后解除冻结，确保拖拽指示线位置与 `commitDrag` 提交保存的顺序完全一致。
- **页面内轻时钟刷新（零额外网络请求）**：
  - `SessionList.vue` 维护响应式 `nowMs = ref(Date.now())`：挂载时若 `document.visibilityState === 'visible'` 启动 `30_000ms` 定时器，切后台暂停，回前台立即更新 `nowMs` 并重启定时器，`onBeforeUnmount` 彻底清理；
- **视觉与窄宽约束**：完整沿用 Spec 019 的 `.session-meta` L4 `11px`、Ink 3 激活行对比度、`tabular-nums` 与 `<= 244px` 截断规则，不引入任何视觉回归。

---

## 三、非目标（Explicit Non-Goals）

- **不升级 SQLite schema（不新增 `sessions.last_active_at` 列）**：当前仅活会话需要展示和排序 `lastActive`，由 worker 内存持有并经既有 `probe`/`ended` 同步即可。
- **不在 `/api/ws/events` 推送高频 `lastActive` 事件**：避免终端刷屏产生高频事件风暴；依赖既有 5s 可见页轮询 + 聚焦刷新即可。
- **不改变 `limpet ls` CLI 表格列宽与输出格式**。

---

## 四、验收标准

1. **后端单元与并发测试（`go test -race ./server/...`）**：
   - 静默子进程验证初值 `lastActive == createdAt`；过滤后的非空真实用户输入写入 PTY 成功后与真实 PTY 输出均单调推进 `lastActive`；不回显子进程验证终端能力查询应答（`isTerminalReportOnly`）、`ftResize`、心跳与 `probe` 均**不**推进 `lastActive`；
   - 直接验证 `GET /api/term`：新版 worker 输出带 3 位毫秒小数的 UTC RFC3339 `lastActive`，模拟老版本 worker（`ack.LastActive == 0`）省略 `lastActive` 键；
   - **退出尾活动不丢失**：验证会话活动后不经再次 `probe` 直接退出（或 `markEnded` 先执行后 `ended` 补报），最终活动时间仍正确推进已存在普通工作区的 `open_workspaces.updated_at`（重读 SQLite 断言存储值为正确 Unix **纳秒**，绝不复活已关闭工作区，且普通 `probe` 不触发 SQLite 写入）。
2. **前端单测与构建（`npm --prefix web test` & `pnpm --dir web build`）**：
   - `formatRelativeTime` 与 `parseValidTime` 覆盖全部 6 档与非法值边界（负时钟差、`0s`、`59s`、`60s`、`59m`、`1h`、`23h`、`1d`、`6d`、`7d` 同年、跨年、非法字符串）；
   - `groupSessions` 覆盖：按 `lastActive` 倒序排列、老 worker 回退 `created`、同时间稳定破平、手动拖拽排序覆盖默认排序、三入口（展开侧栏/图标轨/快切）对有会话工作区顺序一致且图标轨/快切不显示空组；
   - 关闭会话保底逻辑覆盖：延迟 `/api/workspaces/open` 响应时，移除末会话的中间帧工作区不掉位，权威快照追平或整组移除后保底清理。
3. **浏览器端到端实测与视觉审片（独立临时 `LIMPET_HOME`，含深/浅双主题 + 桌面细指针 `288px`/`220px` + 桌面粗指针 `220px` + 移动 `375×812`/`360×800`）**：
   - 新会话在侧栏与图标轨 tooltip 显示 `刚刚`、`title` 含精确时间，「会话详情」同时展示「创建时间」与「最近活动」；保持图标轨 tooltip 打开时刷新更新后的 `lastActive`，验证 tooltip 实时同步；
   - 向较早创建的会话发送命令产生输入/输出后，默认排序下该会话及所属工作区自动上浮；延迟 `/api/workspaces/open` 关闭该组最后一个会话时中间帧原地不掉位；
   - 拖拽中（最后一次 `pointermove` 与 `pointerup` 之间）注入触发活动重排的刷新，验证提交保存的 ID 顺序与指示线一致未错位；
   - 拦截移除 `lastActive`（及注入非法字符串）模拟老 worker/异常值，验证列表回退绝对时间（`今天 HH:mm`）、详情显示 `—` 且零 `Invalid Date`；
   - 深浅双主题 + 多视口实拍核对，含桌面粗指针 `220px` 搭配命令徽章与最长时间文案（如 `59 分钟前`）断言零横向溢出。
4. **既有全量回归**：
   - 显式传入独立临时 `LIMPET_HOME` 与空闲 `PORT`/`PORT+2`，使用内嵌前端二进制完整跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`（保留 S10 精确按钮名 `新建会话`）；
   - 核对正式服 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动。

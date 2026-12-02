# Plan 022：会话最近活动时间（`lastActive`）与相对时间展示

- 对应 Spec：[Spec 022](../specs/022-2026-12-02-session-last-active-and-relative-time.md)
- 日期：2026-12-02
- 范围：前后端 + Worker 轻量联动（`server/` + `web/`）；零 SQLite schema 版本升级（保持 `user_version = 2`），零 `/api/ws/events` 高频推送，完全兼容运行中的老版本 worker，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：先完成 worker 活动追踪、`probe` 协议扩展、server 聚合与关闭推进 `open_workspaces.updated_at`（单元 1），再落地前端相对时间格式化、默认活动时间排序与侧栏/详情/图标轨展示及轻时钟刷新（单元 2），最后执行内嵌构建、隔离环境 Playwright 专项与实拍验收及 `S1–S10` 全量回归（单元 3）。

---

### 单元 1：Worker `lastActive` 追踪、协议扩展与 Server 聚合

- **目标**：在 worker 内存中无锁单调追踪真实用户输入与 PTY 输出时间戳并经 `probe` 上报，在 server 聚合输出至 `GET /api/term`（老 worker 省略字段），并在会话结束时定向推进既有普通工作区的 `open_workspaces.updated_at`。
- **涉及模块**：`server/proto.go`、`server/session.go`、`server/workerapp.go`、`server/manager.go`、`server/store.go`、`server/cli.go`，以及对应单元测试（如 `server/workerapp_test.go` / `server/manager_test.go` / `server/workspaces_test.go`）。
- **关键边界与防错点**：
  - **零噪音触发点**：`session.lastActive`（`atomic.Int64`，Unix ms）初始为 `createdAt.UnixMilli()`，经 CAS 循环单调推进；仅在 `writeViewerInput`（`!isTerminalReportOnly(payload)` 且 `ptmx.Write` 成功）与 `handleOutput`（`grid != nil && !gridFrozen`）两处调用；绝不在 `writeQueryReplies`、`ftResize`、`probe`、心跳或 `attach` 触发。
  - **老 worker 精确兼容**：`handshakeAck.LastActive` 与 `listedSession.LastActive` 均标 `omitempty`；仅当 `ack.LastActive > 0` 时 server 才单调更新 `workerHandle.lastActive` 并在 `GET /api/term` 输出 RFC3339 毫秒时间戳；老 worker 保持 `h.lastActive.IsZero()` 且 JSON 省略 `"lastActive"`。
  - **零轮询写库 & 不复活已关工作区**：普通 `probe` / `reconcileWorker` 绝不写 SQLite；仅在 `markEnded` 结束活会话且 `!h.lastActive.IsZero()`、对应普通工作区当前仍在 `m.openWorkspaces` 且 `h.lastActive.After(m.openWorkspaces[key])` 时，更新内存快照并执行 `UPDATE open_workspaces SET updated_at = max(updated_at, ?) WHERE workspace_key = ?`（绝不 `INSERT`；写失败仅记日志不阻断结束）。
  - **不改动 `limpet ls` 输出格式与 SQLite `user_version`**。
- **完成标准**：`go test -race ./server/...` 全部通过（含新增用户输入/PTY 输出推进、终端报告/resize/probe 不推进、老 worker 省略 `lastActive`、会话结束推进已存在工作区但不复活已关闭工作区等单测）。

---

### 单元 2：前端相对时间、默认活动时间排序与定时轻刷新

- **目标**：在 `web/src/sessions.ts` 实现 `formatRelativeTime` 纯函数与按 `lastActive`（回退 `created`）倒序的默认排序；在 `SessionList.vue` 落地列表行、图标轨 tooltip、「会话详情」弹窗展示与可见页 30 秒轻时钟刷新。
- **涉及模块**：`web/src/sessions.ts`、`web/src/components/SessionList.vue`、`web/tests/session-status.test.mjs`（或补充单测文件）。
- **关键边界与防错点**：
  - **严格区分新/老 worker 展示**：列表行与图标轨 tooltip 仅在 `s.lastActive` 存在时显示 `formatRelativeTime(s.lastActive, nowMs)` 并带精确时间 `title`；缺失时回退原 `fmtTime(s.created)`，绝不对 `s.created` 显示「X 分钟前」。
  - **「会话详情」清晰并列**：保留「创建时间」，紧跟新增「最近活动」行（有值展示「相对时间（精确本地时间）」，无值展示 `—`）。
  - **相对时间全边界**：负时钟差与 `< 60s` 统一「刚刚」，`1–59 分钟前`、`1–23 小时前`、`1–6 天前`，`>= 7 天` 按 `nowMs` 同年 `M/D` / 跨年 `YYYY/M/D`，非法字符串安全降级绝不输出 `NaN`。
  - **默认排序一致性**：组内按 `sessionActivityTime` 倒序（同时间按 `created` 倒序、`id` 升序）；普通工作区 `latest` 合并组内最大有效活动时间与 `openWorkspace.updatedAt`；手动排序优先级不变；`TerminalView.vue` 快速切换与 56px 图标轨通过 `groupSessions` 自动一致。
  - **时钟资源与可见性守卫**：`nowMs` 30 秒定时器仅在 `document.visibilityState === 'visible'` 运行，切后台暂停、回前台立即同步并重启、组件卸载清理；不新增额外网络轮询。
- **完成标准**：`npm --prefix web test` 与 `pnpm --dir web build` 全部通过。

---

### 单元 3：内嵌构建、隔离环境 Playwright 专项与 `S1–S10` 全量回归

- **目标**：构建发布形态内嵌前端二进制，在隔离临时环境完成 `lastActive` 真实动态排序、老 worker 回退兼容、双主题×多视口布局核验与 `S1–S10` 回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  1. 执行 `go test -race ./server/...`、`npm --prefix web test`、`pnpm --dir web build`，带上 `deploy/install.sh` 同款 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-022" ./server`。
  2. 在独立绝对路径临时 `LIMPET_HOME` 与空闲端口运行 Playwright 专项验证并核对截图：
     - 验证新会话在侧栏与图标轨 tooltip 显示 `刚刚`、`title` 含精确时间、「会话详情」同时展示「创建时间」与「最近活动」；
     - 创建两个工作区/多个会话，向较早创建的会话发命令产生真实输入输出后，等待同步刷新验证该会话在组内与所属工作区在默认排序下自动上浮；关闭该活跃会话后，其常驻工作区原地保留不跳底；
     - 通过路由拦截移除一条会话的 `lastActive` 字段模拟老版本 worker，验证列表行回退绝对时间（`今天 HH:mm`）且「会话详情」最近活动显示 `—`；
     - 覆盖深/浅双主题 × 桌面 `288px`/`220px` + 移动 `375×812`/`360×800`，断言时间列无溢出错位、对比度与 Spec 019 一致。
  3. 显式传入独立临时 `LIMPET_HOME` 与空闲 `PORT` / `PORT+2`，运行 `SERVER_BIN="$PWD/.runtime/limpet-server-022" node tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿。
  4. 普通 `kill` 停测试服，清理临时脚本、临时 `LIMPET_HOME`、截图与 `.runtime/limpet-server-022`，核对正式 `~/.limpet` 与 `~/.limpet-dev` 未受扰动，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **零高频写盘与零协议破坏**：`lastActive` 仅驻留 worker 内存并复用既有 `probe` 与 `/api/term` 同步（不增新定时器、不推高频 WS 事件、不升 SQLite `user_version`）；老版本运行中 worker 100% 平滑兼容且前端不误报相对时间。
2. **真实活动信号纯净**：严格只由非终端报告的用户输入与真实 PTY 输出单调推进，绝不被心跳、resize、查询应答或探测污染。
3. **默认排序与常驻体验一致**：默认排序统一按最近活动时间倒序，关闭活跃会话同步推进 `open_workspaces.updated_at`（定向 `UPDATE` 不复活已关组），手动拖拽排序与 Spec 019/021 视觉交互零回归。

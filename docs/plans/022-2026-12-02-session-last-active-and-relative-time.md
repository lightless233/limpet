# Plan 022：会话最近活动时间（`lastActive`）与相对时间展示

- 对应 Spec：[Spec 022](../specs/022-2026-12-02-session-last-active-and-relative-time.md)
- 日期：2026-12-02
- 范围：前后端 + Worker 轻量联动（`server/` + `web/`）；零 SQLite schema 版本升级（保持 `user_version = 2`），零 `/api/ws/events` 高频推送，完全兼容运行中的老版本 worker，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：先完成 worker 活动追踪、`probe`/`ended` 协议扩展、server 聚合与关闭推进 `open_workspaces.updated_at`（单元 1），再落地前端统一时间解析、相对时间格式化、三入口一致默认排序、防关闭中间帧掉位、拖拽冻结顺序、实时图标轨 tooltip 与轻时钟刷新（单元 2），最后执行内嵌构建、隔离环境 Playwright 专项与实拍验收及 `S1–S10` 全量回归（单元 3）。

---

### 单元 1：Worker `lastActive` 追踪、协议/退出上报与 Server 聚合

- **目标**：在 worker 内存中无锁单调追踪真实用户输入与 PTY 输出时间戳并经 `probe` 与本机 `ended` 通知上报；在 server 聚合输出至 `GET /api/term`（老 worker 省略字段），并在会话结束或补报尾活动时以纳秒精度定向推进既有普通工作区的 `open_workspaces.updated_at`。
- **涉及模块**：`server/proto.go`、`server/control.go`、`server/session.go`、`server/workerapp.go`、`server/status.go`、`server/manager.go`、`server/store.go`、`server/cli.go`，以及对应单元测试（`server/workerapp_test.go` / `server/manager_test.go` / `server/workspaces_test.go`）。
- **关键边界与防错点**：
  - **初始化与纯净触发点**：`session.lastActive`（`atomic.Int64`，Unix ms）在启动 `readLoop` 之前初始化为 `createdAt.UnixMilli()`，经 CAS 循环单调推进；仅在 `writeViewerInput`（已有 `s.inputMu` 临界区内、过滤后非空且 `!isTerminalReportOnly(payload)` 且 `ptmx.Write` **成功之后**）与 `handleOutput`（`gridMu` 内非空且 `grid != nil && !gridFrozen`）两处调用；绝不在 `writeQueryReplies`、`ftResize`、`probe`、心跳或 `attach` 触发。
  - **退出尾活动不丢失**：worker 置位 `s.ending`、排空 PTY 输出并关闭 `ptmx` 后，通过一次 `s.inputMu` 同步屏障等待在途输入记账完成，再经既有本机 `controlRequest{Op: "ended", LastActive: ...}` 上报最终时间戳；server 在 `handleControl("ended")` 与 `markEnded` 共用 `m.mu` 下的工作区推进逻辑，即使 `markEnded` 已先移出 `m.sessions` 仍允许同一会话的 `ended` 补记一次最终活动时间。
  - **老 worker 精确兼容 & HTTP 手工 map 出口**：`handshakeAck.LastActive`、`controlRequest.LastActive` 与 `listedSession.LastActive` 均标 `omitempty`；`workerHandle.lastActive` 读写受 `m.mu` 保护，探测与等退出留在锁外；**`manager.list()` 手工组装 map 时按 `item.LastActive != ""` 显式加键**（固定 3 位毫秒小数 UTC RFC3339），老 worker 零值必须省略该键。
  - **纳秒单位一致 & 零轮询写库**：普通 `probe` / `reconcileWorker` 绝不写 SQLite；会话结束定向推进已存在普通工作区时，SQL 参数必须经 `timeNanos(...)` 转为 Unix **纳秒**（严禁直传毫秒），仅执行 `UPDATE open_workspaces SET updated_at = max(updated_at, ?) WHERE workspace_key = ?`（绝不 `INSERT` 复活已关组，写失败仅记日志）。
  - **单测因果清晰**：用静默子进程测初值 `lastActive == createdAt`，用不回显/不重绘子进程测 resize/终端报告不推进，覆盖「活动后不经再次 probe 直接退出或关闭」及重读 SQLite 校验纳秒值。
- **完成标准**：`go test -race ./server/...` 全部通过，SQLite `user_version` 仍为 `2`。

---

### 单元 2：前端相对时间、三入口默认排序、防跳位、拖拽稳定与实时 Tooltip

- **目标**：在 `web/src/sessions.ts` 实现 `parseValidTime` / `formatRelativeTime`、按活动时间倒序的三入口一致 `groupSessions` 及 `endSession` 末会话保底防掉位；在 `App.vue`、`TerminalView.vue`、`SessionList.vue` 落地展示、拖拽期顺序冻结、实时图标轨 tooltip 与可见页 30 秒轻时钟刷新。
- **涉及模块**：`web/src/sessions.ts`、`web/src/App.vue`、`web/src/components/TerminalView.vue`、`web/src/components/SessionList.vue`、`web/tests/session-status.test.mjs`。
- **关键边界与防错点**：
  - **统一有效性判定**：排序、相对时间、`datetime`、`title` 与「会话详情」统一复用 `parseValidTime`，无效或缺失值走老 worker 回退分支（列表与 tooltip 显示原 `fmtTime(s.created)`，详情显示 `—`，绝不出现 `Invalid Date` 或对 `created` 套相对时间）。
  - **三入口顺序一致**：`groupSessions` 新增 `includeEmptyWorkspaces?: boolean`（默认 `false`）；展开侧栏传 `includeEmptyWorkspaces: true`，56px 图标轨与 `TerminalView.vue`（经 `App.vue` 透传 `openWorkspaces`）传 `{ openWorkspaces }`，对有会话的组共享同一 `latest` 顺序，图标轨与快切继续不显示空组且只对可见组做同名消歧。
  - **消除关闭会话中间帧先掉位再跳回**：`endSession(id)` 移除会话同批用即将移除会话的 `sessionActivityTime` 推进仍存在的普通工作区本地排序保底值，`loadOpenWorkspaces()` 不得压低该保底值，直至权威快照追平或该组被移除后清理。
  - **拖拽期冻结显示顺序**：`drag.value?.active` 期间冻结当前工作区与组内会话渲染次序（保留仍存在项，沿用 `dragSourceValid` 取消失效拖拽），松手提交/取消后恢复，杜绝拖拽中轮询重排导致写入错位。
  - **实时图标轨 tooltip 与 30s 可见时钟**：打开后的图标轨 tooltip 按 `session.id` 读取当前最新 `SessionItem`（移除时回退打开快照）；`nowMs` 30 秒定时器仅在 `visibilityState === 'visible'` 运行、后台暂停、回前台立即刷新、卸载清理。
- **完成标准**：`npm --prefix web test` 与 `pnpm --dir web build` 全部通过（覆盖 `formatRelativeTime` 全边界、三入口排序一致性、延迟 `GET /api/workspaces/open` 中间帧保序等单测）。

---

### 单元 3：内嵌构建、隔离环境 Playwright 专项与 `S1–S10` 全量回归

- **目标**：构建发布形态内嵌前端二进制，在隔离临时环境完成 `lastActive` 动态排序、防掉位、拖拽冻结、实时 tooltip、老 worker 兼容、双主题×多视口布局（含桌面粗指针 `220px`）与 `S1–S10` 全量回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  1. 执行 `go test -race ./server/...`、`npm --prefix web test`、`pnpm --dir web build`，带上 `deploy/install.sh` 同款 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-022" ./server`。
  2. 在独立绝对路径临时 `LIMPET_HOME` 与空闲端口运行 Playwright 专项验证并核对截图：
     - 验证新会话在侧栏与图标轨 tooltip 显示 `刚刚`、`title` 含精确时间、「会话详情」同时展示「创建时间」与「最近活动」；保持图标轨 tooltip 打开期间刷新更新后的 `lastActive` 验证实时同步；
     - 向较早创建的会话发命令产生输入输出后验证组内与工作区默认上浮；故意延迟 `/api/workspaces/open` 后关闭该活跃会话，断言中间帧与最终帧工作区均原地不掉位；
     - 在拖拽最后一次 `pointermove` 与 `pointerup` 之间注入触发活动重排的刷新，验证提交保存的 ID 顺序与指示线完全一致；
     - 拦截模拟无 `lastActive` 老 worker 与非法时间字符串，验证回退 `今天 HH:mm`、详情显示 `—` 且零 `Invalid Date`；
     - 覆盖深/浅双主题 × 桌面细指针 `288px`/`220px` + 桌面粗指针 `220px`（搭配命令徽章与最长时间文案如 `59 分钟前` 断言零横向溢出）+ 移动 `375×812`/`360×800`。
  3. 显式传入独立临时 `LIMPET_HOME` 与空闲 `PORT` / `PORT+2`，运行 `LIMPET_HOME="$PWD/.runtime/limpet-s10-022" PORT=<free> SERVER_BIN="$PWD/.runtime/limpet-server-022" node tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿（保留 S10 精确按钮名 `新建会话`）。
  4. 普通 `kill` 停测试服，清理临时脚本、临时 `LIMPET_HOME`、截图与 `.runtime/limpet-server-022`，核对正式 `~/.limpet` 与 `~/.limpet-dev` 未受扰动，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **零高频写盘、纳秒一致与老 worker 兼容**：`lastActive` 仅驻留 worker 内存并经既有 `probe`/`ended` 同步（零 schema 升级、零高频 WS 事件）；会话结束定向 `UPDATE open_workspaces` 严守纳秒单位且绝不复活已关组；老 worker 省略 `lastActive` 且前端不误报相对时间或 `Invalid Date`。
2. **真实活动信号纯净且尾活动不丢**：仅由过滤后的真实用户输入写成功与非冻结 PTY 输出单调推进，退出排空后经 `ended` 通知补齐最终活动时间。
3. **交互稳定与三入口一致**：展开侧栏、图标轨与快速切换共享同一默认活动时间排序；关闭末会话中间帧原地保序；拖拽期冻结显示次序防轮询错位；图标轨 tooltip 实时同步最新活动时间。

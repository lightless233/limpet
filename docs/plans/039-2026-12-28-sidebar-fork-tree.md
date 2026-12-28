# Plan 039：侧边栏 Fork 对话双轨层级展示实施计划

- 日期：2026-12-28
- 对应规格：[Spec 039](../specs/039-2026-12-28-sidebar-fork-tree.md)
- 执行方式：4 个顺序衔接、每单元独立可编译可验证的工程单元（后端只读 Fork 祖先链解析与并发接入 → 前端状态清除与双轨建树核心 → 侧边栏/Rail/`#quick-switch`/详情弹窗双轨视图 → 隔离真实 `herdr-core` 浏览器 E2E 回归与视觉核验）。

---

## 单元 1：后端只读解析 Antigravity Fork 祖先链与事件投影接入

- **目标**：在 `server/` 内建立纯只读、WAL 感知缓存且不阻塞无关投影入口的 Antigravity `conversationId` 与 `forkAncestors` 解析能力，同步透传到 `GET /api/term` 和 `/api/ws/events`，保持进程级 `Parent` 与关闭工作区语义完全不变。
- **涉及范围**：新增 `server/fork.go` 与 `server/fork_test.go`；修改 `server/events.go`、`server/projection.go`、`server/handlers.go`、`server/manager.go`、`server/manager_test.go` 及 `server/events_test.go`。
- **关键变更与边界**：
  1. **确切 `agy` PID 识别与 `parent_references` 解析模块（`server/projection.go`、`server/fork.go`）**：
     - 扩展 `foregroundHarness(pid)` 返回 `(harness string, agyPid int)`，同步迁移 `server/manager_test.go` 中的 `foregroundHarness` 直接调用（及若调整 `projectTerminal` 签名同步迁移该文件内的调用）；后续仅对 `harness == "agy"` 且使用该确切 `agyPid` 探测会话身份，避免重复扫进程树或误扫旁支子进程。
     - Antigravity 数据根目录默认 `~/.gemini/antigravity-cli`，支持 `LIMPET_ANTIGRAVITY_DIR` 覆写（沿用 `LIMPET_HERDR_SOCKET` 隔离先例，统一作用于 `/proc/<agyPid>/fd` 路径前缀校验与 DB 定位）。
     - 会话 ID 提取优先级：`/proc/<agyPid>/fd`（优先 `presence/<uuid>.lock`，其次 `conversations/<uuid>.db`，排除多 UUID 歧义）> `/proc/<agyPid>/cmdline`、`t.Foreground.Argv`、`t.Argv` 中的 `--conversation`/`-r`/`--resume` > 匹配 `herdr.session_app` 的 `labels["herdr.session_id"]`；严格校验会话 ID 合法性，拒绝路径穿越。
     - 使用 `modernc.org/sqlite` 以 `mode=ro` + `PRAGMA query_only=ON` + 短 `busy_timeout` 读取 `conversations/<sid>.db` 的 `parent_references`（`ORDER BY idx ASC`，不使用 `immutable=1`，绝不执行写 SQL，遵循 SQLite WAL 协议允许正常 `-shm` 读协调；目录不可写且缺 `-shm` 时静默降级）。
     - 内置轻量 protobuf wire parser 提取 field 6 UUID：合法未知字段正常跳过，排除自引用并按 `idx` 去重；若任意记录结构损坏或 field 6 非合法 UUID 则整链降级为 `nil`。
     - 维护独立互斥保护的内存缓存：缓存键覆盖 `(sid, dbMtime, dbSize, walExists, walMtime, walSize)`；**仅缓存成功查库结果**（空链统一为 `nil`，发布切片不可原地修改），缺库、锁忙或失败均不写入成功缓存；为单测保留可注入的 proc 探测边界。
  2. **协议、IO 边界与并发时序接入（`events.go`、`projection.go`、`handlers.go`、`manager.go`）**：
     - 在 `eventStatus` 增加 `ConversationID`（`omitempty`）与 `ForkAncestors`（`omitempty`）；`sessionView` 仅通过嵌入继承，不重复声明。
     - 保持 `projectTerminal` 为纯内存计算（不直接触库）；`rename`、`seen`、`status`、`closeWorkspace` 等非身份变更入口直接复用 `s.view` 已缓存的身份字段（退出 `agy` 时清空）。
     - `handleList` 在持 `m.mu` 前（与 `resolveWorkspaceKey` 同阶段）锁外预解析活终端的 fork 元数据并传入入锁合并；保留 `reqObs < s.fgObs` 旧列表丢弃保护，并在 `s.view.StatusSeq > listVersion` 分支中**独立于 `Foreground.Cwd != ""` 条件**允许同 PID 合并新观测到的身份变化（同时推进 `s.fgObs = reqObs`）。
     - `manager.snapshot` 与 `manager.change`（仅 `created`/`restarted`/`foreground` 及 `herdr.session_id`/`herdr.session_app` 变更的 `labels`）刷新身份；改变身份相关标签的 `labels` 事件同步推进 `s.fgObs = ++m.obsSeq`，防止慢 `GET /api/term` 回滚新身份；仅在字段真实变化时推进 `m.version` 并广播。
- **完成证据**：`go test -race -count=1 ./server` 全绿，覆盖 protobuf 解码（多级/跳合法未知字段/自引用/损坏直接父混存整链降级）、WAL 活跃库主库不变仅 `-wal` 提交下轮可见、锁忙/无权限缺 `-shm` 降级与解锁恢复、确切 `agyPid` 的 `/proc` > `cmdline`/`argv` > `label` 优先级及非 `agy` 免疫、`rename`/`seen`/`closeWorkspace` 零查库、以及 `labels` 推进 `fgObs` 防旧列表回滚回归。

---

## 单元 2：前端状态清除语义与同工作区双轨树构建

- **目标**：在前端状态层与纯分组模块中建立完整的双轨树模型（`workspace` / `fork` / `helper`），确保退出 `agy` 时旧字段被准确清除，并同步迁移依赖 `groupSessions` 和 `branches` 结构的既有调用点与单测，保持本单元结束时 TypeScript 与构建全绿。
- **依赖**：单元 1 的 `eventStatus` 字段契约明确。
- **涉及范围**：`web/src/attention.ts`、`web/src/sessions.ts`、`web/src/components/SessionList.vue`（最小类型适配）、`web/src/components/TerminalView.vue`（最小类型适配）、`web/tests/session-status.test.mjs`。
- **关键变更与边界**：
  1. **状态合并与清除（`attention.ts`、`sessions.ts`）**：
     - `SessionStatus` 新增 `conversationId?: string` 与 `forkAncestors?: string[]`。
     - `applyStatus` 显式写入 `conversationId: item.conversationId` 与 `forkAncestors: item.forkAncestors`，确保后端因 `omitempty` 省略字段（如退出 `agy` 改跑 `zsh`/`pi`）时，对象合并会用 `undefined` 覆写 `rows` 旧值，立即解除 fork 挂靠；保留 WS 首帧降序重置与权威刷新收敛语义。
  2. **双轨森林与树线纯函数（`sessions.ts`）**：
     - 保持进程级 `parent` 优先：所有活进程子终端仍先挂到进程父节点下并随根父工作区展示。
     - 基于全部进程级顶层会话建立全局 `allLiveSids: Set<string>`；在每个工作区内建立 `bySid` 映射（同 `conversationId` 多开按 `created` 最早、`id` 最小者入图，其余重复终端不参与 fork 挂靠、作为独立顶层根保留）。
     - 仅对本组入图代表按 `forkAncestors` 逆序匹配：命中本组 `bySid`（非自身）→ 挂靠；未命中本组但命中 `allLiveSids`（异组存活）→ 立即停止向上找并提升为本组根；都不命中（确已关闭）→ 继续向上跳级；配合按终端 ID 的 `visited` 防环。
     - 顶层家族根按全家族（根 + fork 后代 + 挂靠 helper）最大 `sessionActivityTime`（基于最近一次列表数据）参与工作区排序与手动排序合并；同一父节点下先展开其 `helper` 子树（活动时间倒序），再展开其 `fork` 子树（`created` 升序，平局 `id` 升序）；`opts.frozen` 仅冻结顶层家族根顺序。
     - `TreeItem` 保留 `depth` 与 `child?: boolean`，新增 `fork?: boolean` 与 `track: 'workspace' | 'fork' | 'helper'`；`treeBranches` 升级为输出 `{ shape, track }[][]`（深度封顶 3 级），确保先 helper 后 fork 混排时垂直树线完整衔接（下方有 fork 的祖先列 `pipe` 使用 `fork` 轨色）。
- **完成证据**：`pnpm --dir web test` 与 `pnpm --dir web build`（含 `vue-tsc`）全部通过，单测覆盖退出清除与首帧收敛、异组活父（P 在 B / P 关闭 / P 回 A / A+B 同开 P）、多开/防环、进程父优先、混排树线、家族最新活动时间上浮、兄弟按创建时间正序、拖拽冻结与深度封顶。

---

## 单元 3：侧边栏、Icon Rail、`#quick-switch` 与详情弹窗的双轨视觉落地

- **目标**：在全部会话列表视图落地双轨树线、fork 分支图标、主对话样式区分与「对话 ID」详情展示，守住 `220px` 窄栏、`56px` Icon Rail 与移动端 `375px`/`360px` 粗指针的像素预算与既有无障碍/壳层契约。
- **依赖**：单元 2 的双轨模型就绪。
- **涉及范围**：`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css`。
- **关键变更与边界**：
  1. **双轨树线与行高/字号样式（`style.css` + `SessionList.vue` scoped 样式）**：
     - `.tree-line` 根据 `data-track="workspace" | "fork" | "helper"` 分别渲染 `1.5px` `--limpet-tree`、`1.5px` 柔和强调色与 `1px` 淡化中性线（深浅双主题清晰可辨，水平中心对齐）。
     - **同时更新 `SessionList.vue` 的 `<style scoped>` 与 `style.css`**：将 helper 弱化样式（桌面 `28px`/移动 `38px` 行高、`12.5px`/`13px` 淡文字）精准限定到 `[data-child]:not([data-fork])`；`[data-fork]` 保持主对话行高（`30px`/`40px`）与文字层级，仅在 `<= 236px` 极窄栏下与子行一同隐藏时间。
  2. **展开态侧边栏与详情弹窗（`SessionList.vue`）**：
     - 会话行补挂 `:data-fork="s.fork || undefined"`，树线槽位绑定 `:data-branch="branch.shape"` 与 `:data-track="branch.track"`；
     - `s.fork` 为真时左侧渲染强调色 `AppIcon name="branch"`（保持与 `.harness-icon` 等宽 `15px` 及相同左偏移，确保深度 1–3 实际增加缩进的边上下级树线从图标中心垂直引出）；时间展示条件调整为 `!s.child || s.fork || rowStatus(s)`；拖拽手势与 `.drag-handle`/`.drag-placeholder` 继续仅按 `!s.child` 控制，沿用既有拖拽锚点与提交逻辑。
     - 会话详情弹窗在存在 `action.snapshot.conversationId` 时展示可复制的「对话 ID」行。
  3. **Icon Rail 与 `#quick-switch`（`SessionList.vue`、`TerminalView.vue`）**：
     - Icon Rail 按钮补挂 `:data-fork="s.fork || undefined"`，fork 子项将 `.rail-child` 折线着色为强调色并渲染强调色 `branch` 图标；
     - 移动端 `#quick-switch` 同步绑定 `data-track`、`data-fork` 与 `branch` 图标。
- **完成证据**：`pnpm --dir web test`、`pnpm --dir web build` 与 `env -u PKG_CONFIG_PATH CGO_ENABLED=0 go build -tags limpet_embed -o "$PWD/.runtime/limpet-039-test" ./server` 全部通过。

---

## 单元 4：隔离真实 `herdr-core` 浏览器 E2E 回归与视觉验收

- **目标**：验证既有 E2E 全量场景零退化，并在真实 `herdr-core` + 隔离 Antigravity SQLite 夹具下验证 fork 双轨层级（含深度 3）、拖拽、父关闭重挂、详情展示与多视口零溢出。
- **依赖**：单元 1–3 完成。
- **涉及范围**：`tests/limet-reconnect-browser-test.mjs`（严格使用 `LIMPET_HOME="$HOME/.limpet-dev"` 隔离实例与临时 `-o` 二进制，测试结束清理临时产物与测试会话）。
- **验收要点**：
  1. 在首次启动测试 server 前即在隔离 `env` 中注入 `LIMPET_ANTIGRAVITY_DIR`（指向本轮 `LIMPET_HOME` 子目录，绝不触碰真实 `~/.gemini/antigravity-cli`），构造包含合法 protobuf `parent_references` 的 `conversations/<sid>.db` 文件；
  2. 使用独立路径的 `node <tmp>/agy.js --conversation <uuid>` 常驻假进程（命中 `projection.go` 对 `node` + `agy.js` 的可信 `/proc` 识别并保留独立 `argv`，避免 `/bin/sh -c` 冲突）启动 fork 家族，并仅对 helper 传 `--parent`，形成「父 `agy`（深度 0）→ helper（深度 1）+ 2 个子 fork（深度 1）→ 孙 fork（深度 2）→ 曾孙 fork（深度 3）」以及同工作区另一个无关顶层根；先经 `GET /api/term` 断言 `harness === "agy"`、`conversationId`、`forkAncestors` 与 `workspace`；
  3. 断言侧边栏顺序（先 helper 后按创建时间排序的 fork 兄弟）、`data-track` 双轨颜色/线宽差异（伪元素背景与 `elbow` 边框）、深度 1–3 实际增缩进边上 `branch` 图标与下级 `.tree-line` 中心对齐（误差 `< 1px`）、fork 子行主行高/主文字/相对时间而空闲 helper 隐藏时间；
  4. 在关闭父之前验证拖拽家族根（同组存在另一无关顶层根）带走整棵 fork 子树并触发 `PUT /api/order` 且持久化排序仅含根 ID；再关闭中间父/顶层父 `agy` 验证存活后代自动跳级挂到存活祖父或脱离为顶层；验证会话详情弹窗展示并可复制 `conversationId`；
  5. 在桌面 `220px`（`pointer: fine` 与 `pointer: coarse`）、`260px`（深/浅双主题）、`56px` Icon Rail 与移动端 `375px` / `360px`（列表 + `[id$="-quick-switch"]:popover-open`）执行 DOM 量化断言（整行与容器 `scrollWidth <= clientWidth`、单行不换行、操作区零重叠、短标题完整显示、长标题省略且保留可见宽度），并人工复核关键渲染截图；
  6. 运行最终全套验证：`go test -race -count=1 ./server`、`pnpm --dir web test`、`pnpm --dir web build`、纯 Go 内嵌构建与完整 `tests/limet-reconnect-browser-test.mjs`。

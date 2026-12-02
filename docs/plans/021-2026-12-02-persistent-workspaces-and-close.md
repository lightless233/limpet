# Plan 021：工作区常驻与手动关闭工作区

- 对应 Spec：[Spec 021](../specs/021-2026-12-02-persistent-workspaces-and-close.md)
- 前置依赖：[Spec 020](../specs/020-2026-12-02-sqlite-storage-migration.md)（已上线，SQLite 存储底座 `LIMPET_HOME/limpet.db`）
- 日期：2026-12-02
- 范围：前后端联动（`server/` + `web/`）；零 worker 协议改动，不改动既有 `GET /api/workspaces` 历史推荐接口、`GET/PUT /api/order` 与 `web/src/components/TerminalView.vue` 重连/尾帧状态机，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：先在 Spec 020 的 SQLite 底座上完成 `user_version = 1 → 2` schema 升级、常驻工作区持久化与批量关闭 API（单元 1），再升级前端状态同步与分组排序逻辑（单元 2），再落地侧边栏双入口 `···` 菜单与统一二次确认弹窗（单元 3），最后构建内嵌前端二进制并在隔离环境执行量化 Playwright 专项验收与 `S1–S10` 全量回归（单元 4）。

---

### 单元 1：后端 SQLite `open_workspaces` 持久化与批量关闭 API

- **目标**：在 Spec 020 的 `limpet.db` 之上实现 schema `1 → 2` 升级（新增 `open_workspaces` 表并更新开库 6 表校验）、活会话首次纳管同事务登记/冷升级、带 `expectedSessionIds` 确认范围保护与单事务原子移除的 `POST /api/workspaces/close`，以及纯内存只读的 `GET /api/workspaces/open`。
- **涉及模块**：`server/store.go`（冻结 v1 追加 v2 迁移、6 表校验、工作区与关闭原子事务）、`server/workspaces.go`（新文件：统一 key 规范化与 HTTP 处理）、`server/manager.go`、`server/main.go`，及对应单元测试（如 `server/workspaces_test.go`、`server/store_test.go`）。
- **关键边界与防错点**：
  - **统一 Key 规范化优先级**：先按 `$HOME` 走 `displayCwd` 归约主目录（`""`）与 `"~/..."`，再将 `"/tmp"` 与 `"/tmp/*"` 归一为 `"/tmp"`（确保即使测试环境中 `$HOME` 位于 `/tmp/...` 下，前后端归一化仍完全一致）；拒绝含 NUL 或非法相对路径的输入（`400`）；未知 `cwd`（冷恢复探测失败且 `reg.Cwd == ""`）不误登为主目录 `""`。
  - **字段缺失 vs 空串 `""` & 已删目录**：`POST /api/workspaces/close` 用 `*string` 区分缺 `key`（`400`）与合法主目录 `{"key": ""}`；可选 `expectedSessionIds *[]string` 校验确认范围；绝不调用 `os.Stat` 校验目录仍在磁盘存在。
  - **冷升级不漏老会话 & 单事务原子纳管**：`newManager()` 在 `recoverWorkers()` 前装载 `openWorkspaces` 缓存；`create()` 与 `discover()` 首次纳管活会话时，即使 `sessions` 行元数据未变（v1 → v2 冷升级），只要 `key != "/tmp"` 也执行 `open_workspaces` upsert，且与必要的 `sessions` 写入在同一 SQLite 事务中提交；绝不从 `sessions` 导入已结束历史目录。
  - **并发边界与严格锁序**：`create()` 在 `pendingIDs` 阶段同步记录 `pendingWorkspaces[id] = key`；关闭流程先做完整性扫描（读目录失败或未知 socket 非 stale 探测失败返 `503`），在第一次 kill 前检查 `pendingWorkspaces` 与 `expectedSessionIds`（出现未确认新会话直接返 `409` 不 kill），释放 `m.mu` 后并发关闭匹配活会话与匹配 `drainingSockets`；全部关闭成功后在 **`m.mu → orderMu → SQLite tx`** 同一临界区内复查活会话/预占/收尾（普通工作区与 `/tmp` 统一，命中返 `409`），无残留则在单事务内删除 `open_workspaces` + `workspace_order` + `session_order`（`/tmp` 仅删 `session_order`）；任何执行过 kill 后返回的 `409`/`503`/`500` 均携带本次已确认关闭的 `closedIds`。
  - **既有接口零回归**：保留 `GET /api/workspaces`（`[]string`）与 `GET/PUT /api/order` 契约完全不变。
- **完成标准**：`go test ./server/...` 全部通过（含 `user_version 0→1→2` 与 `1→2` 升级、6 表校验、冷升级不漏活会话、`$HOME` 在 `/tmp` 下归一化一致、空/非空关闭、`/tmp` 批量关闭、已删目录关闭、`expectedSessionIds` 未确认新会话 `409`、`pendingWorkspaces` `409`、部分失败 `503` + `drainingSockets` 重试幂等、单事务同步清排序等测试）。

---

### 单元 2：前端常驻工作区状态同步与分组排序升级

- **目标**：在 `web/src/sessions.ts` 中接入 `GET /api/workspaces/open` 跨端同步与 `POST /api/workspaces/close` 调用，扩展 `groupSessions` 支持合并空常驻工作区、统一同名叶目录消歧、按 `updatedAt` 保持默认排序原地不跳动，并补充纯逻辑单测（不改动 `TerminalView.vue`）。
- **涉及模块**：`web/src/sessions.ts`、`web/tests/`（补充或新增分组排序与状态同步单测）。
- **关键边界与防错点**：
  - **无竞态同步与防跳过收尾刷新**：为 `openWorkspaces` 维护 `workspacesVersion` / `appliedWorkspacesVersion` 与在途关闭计数（`closingWorkspaceCount > 0` 时暂停 `loadOpenWorkspaces()`，与 `savingOrder` 同模式，不新增独立定时器也不引入跨重启归零的 server rev）；关闭结束后通过 `refetchMissingMetadata()`（复用 `pendingRefetch` 机制）保证收尾刷新不会被在途轮询吞掉。
  - **响应处理与鉴权**：`closeWorkspace(key, expectedSessionIds)` 对响应中的 `closedIds` 逐一调用 `endSession(id)`（延续既有 S7 路径）；`200` 且 `removed === true` 立即更新本地 `openWorkspaces`；鉴权重定向沿用 `request()` 置位 `authExpired`。
  - **分组与消歧边界**：在 `byLeaf` 消歧之前将 `openWorkspaces` 合并入 `groups`，使空工作区与有会话工作区共享同名消歧；普通工作区 `latest = Math.max(组内活会话最大 created, Date.parse(openWorkspace.updatedAt))`，确保关闭最后一个会话后工作区停在原位；`/tmp` 永远沉底且忽略任何误传的 `"/tmp"` 条目；`TerminalView.vue` 快速切换与 `railWorkspaces` 继续只展示含活会话的工作区。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 3：侧边栏工作区 `···` 入口、弹出菜单与统一二次确认弹窗

- **目标**：按 Spec 021 §4 在 `SessionList.vue` 中为工作区头部新增 `···` 操作按钮、独立工作区操作菜单，以及覆盖 `0` 会话 / `N` 会话 / `/tmp` 的统一二次确认弹窗，同时严格守住 Spec 019 的全部视觉锁定项与窄屏防挤压预算。
- **涉及模块**：`web/src/components/SessionList.vue`（严禁破坏 `web/src/style.css` 既有 Design Token 与 Spec 019 锁定项）。
- **关键边界与防错点**：
  - **Spec 019 锁死项零回退**：工作区 `+` 菜单保持直接 4 项纯新建无冗余标题；所有行内按钮仅用 `.icon-btn-inline` 无实心灰块；沿用 `:has(:focus-visible)` 防点击残留；`<dialog closedby="closerequest">` 保留右上角 `×`、`Esc` 关闭、`取消` 默认聚焦、`.control-danger` 确认按钮。
  - **菜单模式清晰拆解**：将 `menuTarget` 显式区分为 `session` / `workspace-create` / `workspace-actions` 三种模式，独立管理各自按钮的 `aria-expanded` 与自动失效关闭条件（含关闭中、工作区消失、`/tmp` 会话数归零）。
  - **统一二次确认、途中退出与焦点归还**：普通工作区（无论 `0` 或 `N` 个会话）与 `/tmp`（`N >= 1`）一律弹二次确认，文案动态读取实时 `group.items.length`；提交时传实时 `expectedSessionIds`，期间保留弹窗显示 `关闭中…` 并标记 `closingWorkspaces`；若途中用户按 `Esc`/`×` 退出，请求继续执行且失败回落侧栏 `closeError`；成功关闭普通工作区或权威刷新已无该组时清除本地 `collapsed` 记录；弹窗关闭在 DOM 更新后按「原触发按钮 → 全局 `createButton` / `/tmp` 的 `+`」归还焦点；`authExpired` 优先关闭弹窗。
  - **像素预算与防挤压**：桌面细指针作为整组更新显隐规则（覆盖 `+` 与 `···` 的 `[aria-expanded="true"]` / `[aria-busy="true"]`），双按钮工作区留 `padding-inline-end: 50px`（空 `/tmp` 单 `+` 留 `26px`）；移动 `360px`/`375px` 保持双 `36×36px` 且保证 `h2` `>= 180px`、`<bdi>` `>= 140px`、单行零重叠；`>= 64rem` 极窄粗指针侧栏（`<= 244px`）收紧 `.drag-handle`（`28px`）与工作区行内按钮（`32px`）；`startDrag` 排除 `.row-action-trigger` 覆盖新 `···`。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 4：内嵌构建、隔离环境端到端专项验收与 `S1–S10` 全量回归

- **目标**：在隔离临时环境中完成后端+前端全链路实测、多视口双主题量化布局与实拍验收，以及既有 `S1–S10` 回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  1. 执行 `go test ./server/...`、`npm --prefix web test`、`pnpm --dir web build`，带上 `deploy/install.sh` 同款 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-021" ./server`。
  2. 在独立绝对路径临时 `LIMPET_HOME`（如 `$PWD/.runtime/limpet-test-021`）与空闲端口启动测试 server，运行 Playwright 专项验收并实拍检查：
     - **工作区常驻与重启持久化**：创建普通工作区会话 → 关闭该唯一会话 → 验证工作区原地留在原位（未跳底、未消失）→ 刷新页面 + 重启 server 后依然常驻 → 点 `+` 直接新建会话恢复；
     - **统一二次确认与关闭链路**：分别对 `0` 会话普通工作区、`>= 2` 会话普通工作区（含 1 个当前 `activeId` 激活终端）点 `···` →「关闭工作区」→ 验证均弹二次确认框、右上角 `×`、`取消` 默认聚焦、`Esc` 取消、点击空白不关闭 → 确认后会话全关、激活终端进入「会话已结束」、普通工作区移除且重启不复活、焦点按规则落回；
     - **`/tmp` 临时工作区边界**：`0` 会话时确认无 `···` 仅有 `+`；创建 2 个 `/tmp` 会话后出现 `···` →「关闭全部临时会话」→ 二次确认后清空全部临时会话且 `/tmp` 分组沉底保留；
     - **部分失败（`503`）状态一致恢复 & `authExpired` 定向断言**：先让 1 个会话真实关闭并模拟另 1 个关闭失败返回 `503`（保证后续 `/api/term` 状态一致不复活已关行），验证弹窗不关闭并展示错误、工作区保留、放行重试后成功关闭；另测新工作区接口鉴权重定向触发 `authExpired`；
     - **双主题 × 多视口量化布局**：深/浅双主题下覆盖桌面细指针 `288px`/`220px`、桌面粗指针 `220px`（断言媒体查询实际命中并量测 `28px` 手柄与 `32px` 按钮）、移动 `375×812` & `360×800`，断言工作区头部单行无换行、`scrollWidth <= clientWidth`、桌面细指针悬停 `+`/`···` 与标题零重叠且点击不残留、移动 `360px` 下 `h2` `>= 180px` 且 `<bdi>` 展开态 `>= 140px`。
  3. 显式传入独立临时 `LIMPET_HOME`（绝不依赖 `env.mjs` 默认值）与空闲 `PORT` / `PORT+2`，运行 `LIMPET_HOME="$PWD/.runtime/limpet-s10-021" PORT=<free> SERVER_BIN="$PWD/.runtime/limpet-server-021" node tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿。
  4. 普通 `kill` 停测试服，清理临时脚本、临时 `LIMPET_HOME`、截图与 `.runtime/limpet-server-021`，确认 `~/.limpet` 与 `~/.limpet-dev` 未受影响，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **事务一致性与兼容零破坏**：依托 Spec 020 的 SQLite 事务在 `m.mu → orderMu → SQLite tx` 下同步维护 `open_workspaces`、`workspace_order` 与 `session_order`；既有 `GET /api/workspaces`、`GET/PUT /api/order`、`TerminalView.vue` 重连/尾帧状态机与 `S1–S10` 全部保持向后兼容。
2. **确认范围、失败语义绝不静默漂移**：Web 提交携带 `expectedSessionIds` 防轮询空窗误杀新会话；批量关闭遇扫描异常、并发新建或 worker 超时绝不提前移除工作区且如实回传 `closedIds`；关闭接口绝不因目录已删而拒删；`0` 会话与 `N` 会话统一走二次确认无特例。
3. **跨端轻同步与视觉锁定守卫**：沿用既有 `refresh()` + `pendingRefetch` 同步 `openWorkspaces`（无额外定时器、无易归零 server rev、读路径零 `os.Stat`）；严格守住 Spec 019 已锁定的 `+` 纯新建菜单、无灰块行内微按钮与弹窗交互规范。

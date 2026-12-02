# Plan 021：工作区常驻与手动关闭工作区

- 对应 Spec：[Spec 021](../specs/021-2026-12-02-persistent-workspaces-and-close.md)
- 前置依赖：[Spec 020](../specs/020-2026-12-02-sqlite-storage-migration.md)（SQLite 存储底座 `LIMPET_HOME/limpet.db`）
- 日期：2026-12-02
- 范围：前后端联动（`server/` + `web/`）；零 worker 协议改动，不破坏既有 `GET /api/workspaces` 历史推荐接口与 `GET/PUT /api/order`，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：先在 Spec 020 的 SQLite 底座上完成 `user_version = 2` schema 升级、常驻工作区持久化与批量关闭 API（单元 1），再升级前端状态同步与分组排序逻辑（单元 2），再落地侧边栏双入口 `···` 菜单与统一二次确认弹窗（单元 3），最后构建内嵌前端二进制并在隔离环境执行量化 Playwright 专项验收与 `S1–S10` 全量回归（单元 4）。

---

### 单元 1：后端 SQLite `open_workspaces` 持久化与批量关闭 API

- **目标**：在 Spec 020 的 `limpet.db` 之上实现 schema `1 → 2` 升级（新增 `open_workspaces` 表）、活会话自动登记/冷升级、单事务原子移除工作区与排序残留的 `POST /api/workspaces/close`，以及纯内存只读的 `GET /api/workspaces/open`。
- **涉及模块**：`server/store.go`（schema 迁移与工作区表读写）、`server/workspaces.go`（key 规范化与 HTTP 处理）、`server/manager.go`、`server/order.go`、`server/main.go`，及对应单元测试（如 `server/workspaces_test.go`）。
- **关键边界与防错点**：
  - **统一 Key 规范化**：主目录（`""` / `"~"` / `$HOME`）统一归一为 `""`；`/tmp` 与 `/tmp/*` 统一归一为 `"/tmp"` 且绝不写入 `open_workspaces`；`$HOME/*` 归一为 `"~/..."`；其余绝对路径经 `filepath.Clean`；拒绝包含 NUL 或非法相对路径的输入（返回 `400`）。
  - **字段缺失 vs 空串 `""`**：`POST /api/workspaces/close` 请求体用 `*string` 区分缺少 `key` 字段（`400`）与合法主目录 `{"key": ""}`；关闭接口**绝不调用 `os.Stat` 校验目录存在**，允许移除磁盘上已被删除的目录。
  - **无持锁阻塞**：绝不在持有 `m.mu` 期间等待 worker 关闭；`GET /api/workspaces/open` 纯内存返回（空列表返回 `[]` 而非 `null`）。
  - **自动登记边界**：仅在 `create()` 与 `discover()`（覆盖启动 `recoverWorkers` 与运行期发现 CLI worker）纳入活会话时 upsert `{key, updatedAt}`；绝不从 `sessions` 表导入已结束的旧历史目录。
  - **批量关闭与单事务原子移除**：先 `scanWorkers(false)` 再按规范 key 快照匹配活会话并并发关闭；`errNotFound` 视为已关闭成功；任意会话关闭失败时返回 `503`、`removed: false`、`closedIds`、`failedIds` 与最新 `workspaces`，**绝不移除该工作区**；全部关闭后复查是否存在并发新建的同 key 活会话（若有则返回 `409` 且不移除）；普通工作区移除时在**单条 SQLite 事务**中同步删除 `open_workspaces`、`workspace_order` 与 `session_order` 的对应记录（`/tmp` 仅删除 `session_order` 中 `workspace_key = '/tmp'` 的行）。
  - **既有接口零回归**：保留 `GET /api/workspaces` 返回 `[]string` 不变。
- **完成标准**：`go test ./server/...` 全部通过（含 `user_version 1→2` 升级、冷升级、空/非空关闭、`/tmp` 批量关闭、已删目录关闭、部分失败 `503` + 重试幂等、并发新建 `409`、单事务同步清排序等测试）。

---

### 单元 2：前端常驻工作区状态同步与分组排序升级

- **目标**：在 `web/src/sessions.ts` 中接入 `GET /api/workspaces/open` 跨端同步与 `POST /api/workspaces/close` 调用，扩展 `groupSessions` 支持合并空常驻工作区、统一同名叶目录消歧、按 `updatedAt` 保持默认排序原地不跳动，并补充纯逻辑单测。
- **涉及模块**：`web/src/sessions.ts`、`web/tests/`（补充或新增分组排序单测）。
- **关键边界与防错点**：
  - **单调版本号防竞态**：为 `openWorkspaces` 维护独立 `workspacesVersion` / `appliedWorkspacesVersion`（与 `orderVersion` 同模式），在 `refresh()` 中并行调用 `loadOpenWorkspaces()`，避免慢到达的旧 GET 覆盖刚刚完成的 `closeWorkspace()` 结果；不增加独立轮询定时器。
  - **部分失败与 `activeId` 一致性**：`closeWorkspace(key)` 无论返回 `200` 还是 `503`/`409`，只要响应包含 `closedIds` 即逐一调用 `endSession(id)`，确保当前查看终端平稳转入「会话已结束」且后台保活槽位正常逐出；同步应用响应中的 `workspaces` 并触发静默 `refresh`。
  - **分组与消歧边界**：在 `byLeaf` 消歧之前将 `openWorkspaces` 合并入 `groups`，使空工作区与有会话工作区共享同名消歧；普通工作区 `latest = Math.max(组内活会话最大 created, Date.parse(openWorkspace.updatedAt))`，确保关闭最后一个会话后工作区停在原位；`/tmp` 永远沉底且忽略任何误传的 `"/tmp"` 条目。
  - **调用面隔离**：仅侧边栏主列表传入 `openWorkspaces`；`TerminalView.vue` 快速切换与 `railWorkspaces` 继续只展示含活会话的工作区。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 3：侧边栏工作区 `···` 入口、弹出菜单与统一二次确认弹窗

- **目标**：按 Spec 021 §4 在 `SessionList.vue` 中为工作区头部新增 `···` 操作按钮、独立工作区操作菜单，以及覆盖 `0` 会话 / `N` 会话 / `/tmp` 的统一二次确认弹窗，同时严格守住 Spec 019 的全部视觉锁定项与窄屏防挤压预算。
- **涉及模块**：`web/src/components/SessionList.vue`（如确需少量样式变量再微调，不得破坏 `web/src/style.css` 既有 Design Token）。
- **关键边界与防错点**：
  - **Spec 019 锁死项零回退**：工作区 `+` 菜单保持直接 4 项纯新建无冗余标题；所有行内按钮仅用 `.icon-btn-inline` 无实心灰块；沿用 `:has(:focus-visible)` 防点击残留；`<dialog closedby="closerequest">` 保留右上角 `×`、`Esc` 关闭、`取消` 默认聚焦、`.control-danger` 确认按钮。
  - **菜单模式清晰拆解**：将 `menuTarget` 显式区分为 `session` / `workspace-create` / `workspace-actions` 三种模式，独立管理各自按钮的 `aria-expanded` 与自动失效关闭条件（含关闭中、工作区消失、`/tmp` 会话数归零）。
  - **统一二次确认与实时会话数**：普通工作区（无论 `0` 或 `N` 个会话）与 `/tmp`（`N >= 1`）一律弹二次确认，文案动态读取实时 `group.items.length`；提交期间保留弹窗显示 `关闭中…` 并标记 `closingWorkspaces`（同步禁用该工作区 `+`/`···` 与其子会话行）；成功关闭普通工作区时清除其本地 `collapsed` 状态；失败时保留弹窗内联展示 `actionError` 支持直接重试。
  - **像素预算与防挤压**：桌面细指针下双按钮工作区悬停/聚焦时 `> h2` 预留 `padding-inline-end: 50px`（仅单 `+` 的空 `/tmp` 预留 `26px`）；粗指针常态双按钮在 `360px`/`375px` 保持 `36×36px`，在 `>= 64rem` 极窄侧栏（`<= 244px`）适度收紧 `.drag-handle`（`28px`）与工作区行内按钮（`32px`），杜绝换行与横向溢出；确认 `startDrag` 排除 `.row-action-trigger` 覆盖新 `···` 按钮。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 通过。

---

### 单元 4：内嵌构建、隔离环境端到端专项验收与 `S1–S10` 全量回归

- **目标**：在隔离临时环境中完成后端+前端全链路实测、多视口双主题量化布局与实拍验收，以及既有 `S1–S10` 回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  1. 执行 `go test ./server/...`、`npm --prefix web test`、`npm --prefix web run build`、`go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-021" ./server`。
  2. 在独立绝对路径临时 `LIMPET_HOME`（如 `$PWD/.runtime/limpet-test-021`）与空闲端口启动测试 server，运行 Playwright 专项验收并实拍检查：
     - **工作区常驻与重启持久化**：创建普通工作区会话 → 关闭该唯一会话 → 验证工作区原地留在原位（未跳底、未消失）→ 刷新页面 + 重启 server 后依然常驻 → 点 `+` 直接新建会话恢复；
     - **统一二次确认与关闭链路**：分别对 `0` 会话普通工作区、`>= 2` 会话普通工作区（其中 1 个为当前 `activeId` 激活终端）点 `···` →「关闭工作区」→ 验证均弹二次确认框、右上角 `×`、`取消` 默认聚焦、`Esc` 取消、点击空白不关闭 → 确认后会话全关、激活终端进入「会话已结束」、工作区从侧边栏移除且重启不复活；
     - **`/tmp` 临时工作区边界**：`0` 会话时确认无 `···` 按钮仅有 `+`；创建 2 个 `/tmp` 会话后出现 `···` →「关闭全部临时会话」→ 二次确认后清空全部临时会话且 `/tmp` 分组继续沉底保留；
     - **部分失败恢复路径**：拦截模拟 `POST /api/workspaces/close` 返回 `503`（含 `closedIds`、`removed: false`、`error`）→ 验证弹窗不关闭并展示错误、已关会话立即移除、工作区保留 → 放行后重试成功关闭；
     - **双主题 × 多视口量化布局**：深/浅双主题下覆盖桌面细指针 `288px`/`220px`、桌面粗指针 `220px`、移动 `375×812` & `360×800`，断言工作区头部单行不换行、`scrollWidth <= clientWidth`、桌面悬停 `+`/`···` 与标题零重叠且点击后不残留、移动 `360px` 标题剩余宽度充足。
  3. 独立临时 `LIMPET_HOME` + 空闲端口运行 `SERVER_BIN="$PWD/.runtime/limpet-server-021" node tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿。
  4. 普通 `kill` 停测试服，清理临时脚本、临时 `LIMPET_HOME`、截图与 `.runtime/limpet-server-021`，确认 `~/.limpet` 与 `~/.limpet-dev` 未受影响，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **事务一致性与兼容零破坏**：依托 Spec 020 的 SQLite 事务同步维护 `open_workspaces`、`workspace_order` 与 `session_order`；既有 `GET /api/workspaces`（历史 chips）、`GET/PUT /api/order` 与 `S1–S10` 全部保持向后兼容。
2. **失败语义绝不静默漂移**：批量关闭遇任意 worker 失败必返回 `503` 且绝不提前移除工作区；关闭接口绝不因目录已在磁盘删除而拒删；`0` 会话与 `N` 会话统一走二次确认无特例。
3. **跨端轻同步与视觉锁定守卫**：沿用既有 `refresh()` 生命周期同步 `openWorkspaces`（无额外定时器、读路径零 `os.Stat`）；严格守住 Spec 019 已锁定的 `+` 纯新建菜单、无灰块行内微按钮与弹窗交互规范。

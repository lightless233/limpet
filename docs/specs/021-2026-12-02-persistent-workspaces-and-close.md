# Spec 021：工作区常驻与手动关闭工作区

- 日期：2026-12-02
- 状态：已实施并上线验收通过（`906b132`）
- 关联与范围：
  - **前后端联动**（`server/` + `web/`），建立在 [Spec 020](020-2026-12-02-sqlite-storage-migration.md) 的 `LIMPET_HOME/limpet.db`（SQLite）之上，通过 `PRAGMA user_version = 1 → 2` 新增 `open_workspaces` 表；不触碰 worker 进程二进制协议、不破坏既有 `GET /api/workspaces`（新建会话历史目录 chips 接口）与 `GET/PUT /api/order`（手动排序接口，保持无条件 LWW 语义）、不修改 `web/src/components/TerminalView.vue` 终端重连/尾帧状态机；
  - 完整继承并锁定 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md)、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md)、[Spec 016](016-2026-12-01-session-keepalive-pool.md)、[Spec 019](019-2026-12-02-global-ui-design-system-and-scrollbar-fix.md) 的既有契约与实机视觉锁定项（`@lucide/vue`、`+` 按钮纯新建 4 项菜单、`<dialog closedby="closerequest">` + 右上角 `×` + `Esc` 退栈、`:has(:focus-visible)` 防点击残留、无 `<= 244px` 左边距跳变等）；
  - 完整兼容 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归断言；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 目标

解决当前侧边栏「组内最后一个会话关闭后，整个工作区分组立即消失，下次在同一项目开新会话又要重新选目录」的痛点，并补齐工作区级别的批量清理能力：

1. **工作区常驻（SQLite 持久化、跨端同步）**：除 `/tmp` 临时工作区外，任何创建或恢复过活会话的普通工作区（含主目录 `~`）均由 Go server 持久化到 `LIMPET_HOME/limpet.db` 的 `open_workspaces` 表。组内所有会话关闭或退出后，该工作区仍常驻侧边栏（会话数为 `0`），PC Web 与手机 PWA 自动同步，随时可点 `+` 再次新建会话。
2. **手动关闭工作区（统一二次确认）**：每个普通工作区头部新增 `···` 操作入口，提供「关闭工作区」；无论组内当前有 `0` 个还是 `N` 个会话，**一律弹出二次确认框**（不做特例），并把用户确认时看到的会话集合带给服务端防轮询空窗误杀新会话。确认后批量关闭组内全部活会话，并在单条 SQLite 事务中移除该工作区及其排序残留。
3. **`/tmp` 临时工作区保护规则**：`/tmp` 临时工作区继续永久沉底、不可移除自身；当其下有 `>= 1` 个会话时，提供 `···` →「关闭全部临时会话」（同样二次确认，仅关闭临时会话并保留临时工作区本身）；当其下有 `0` 个会话时不显示 `···`。

---

## 一、工作区 Key 规范与 SQLite Schema 演进（`user_version = 2`）

### 1.1 统一工作区 Key 空间（前后端归一化优先级一致）

前后端沿用同一套规范化工作区 Key 空间（以下称 `key`），并严格统一**归一化优先级**（先按 `$HOME` 映射 `displayCwd`，再判定 `/tmp`），确保即使在测试环境 `$HOME` 位于 `/tmp/...` 下，前后端对同一路径也永远得出完全一致的 `key`：

| 归一化步骤 / 目录含义 | 规范化 `key` | 说明 |
|---|---|---|
| 1. `""`、`"~"` 或 `filepath.Clean(cwd) == filepath.Clean(home)` | `""` | 侧边栏显示为「主目录」，可常驻、可手动关闭 |
| 2. `"~/..."` 或位于 `$HOME/` 下的子目录 | `"~/..."`（经 `filepath.Clean` 展开再 `displayCwd` 归约） | 与前端 `displayCwd` 保持一致（注意若 `"~/.."` 逃出 `$HOME`，按展开后的实际绝对路径继续走后续规则） |
| 3. 经上述归约后为 `"/tmp"` 或 `"/tmp/*"` | `"/tmp"` | 侧边栏显示为「临时工作区」，永久沉底，**绝不写入 `open_workspaces` 表** |
| 4. 其他绝对路径（如 `"/opt/limpet"`） | 经 `filepath.Clean` 的绝对路径 | 普通工作区 |

- 校验规则：拒绝包含 NUL 字符或非 `""`/`"~"`/`"~/..."`/绝对路径的非法相对路径（返回 `400 Bad Request`）。
- 未知 `cwd` 保护：冷恢复或探测失败时，若历史注册记录 `reg.Cwd == ""` 且尚未经 worker 探测得知真实工作目录，**不**误将其登记为主目录 `""`，待探测得知 `Cwd`（或确认会话创建目录）后再登记。
- `POST /api/workspaces/close` **只校验 `key` 语法合法性，绝不调用 `os.Stat` 要求目录在磁盘上仍存在**，确保目录在外部被删除后用户仍能正常关闭并移除该常驻工作区。

### 1.2 `open_workspaces` 表契约（`PRAGMA user_version: 1 → 2`）

在 `LIMPET_HOME/limpet.db` 中冻结 v1 迁移并追加 schema migration `1 → 2`：

```sql
CREATE TABLE open_workspaces (
  workspace_key TEXT PRIMARY KEY,
  updated_at    INTEGER NOT NULL -- Unix nanoseconds (UTC)
);
```

- **开库校验与启动装载**：
  - `openStore` 的核心表完整性校验更新为 6 张表（纳入 `open_workspaces`）；
  - `newManager()` 在调用 `recoverWorkers()` 之前先从 `open_workspaces` 装载内存缓存 `openWorkspaces`；
  - 仅由 server 独占读写，worker 与离线 CLI 不感知（延续 Spec 020 前向兼容规则，020 worker 不受 `user_version = 2` 影响）。
- **活会话自动登记与冷升级规则（同事务、不漏老会话）**：
  - 在 `create()` 与 `discover()`（覆盖启动 `recoverWorkers` 冷升级恢复既有活 worker 及运行期纳管 CLI worker）**首次纳管活会话**时，只要已得知有效目录且规范 `key != "/tmp"`，即检查是否需要登记或推进该工作区的 `updated_at`（取已有值与会话 `createdAt` 的较大者；若 `createdAt.IsZero()` 则取 `time.Now()`）；
  - **独立于 `sessions` 是否变更**：即使 v1 → v2 冷升级时活会话在 `sessions` 表中的元数据未变化，也必须执行 `open_workspaces` upsert，确保线上已有活会话的工作区自动进入常驻列表；
  - **单事务原子性**：当 `sessions` 与 `open_workspaces` 均需写入时，放在同一条 SQLite 事务中提交，提交成功后再更新内存缓存；写库失败沿用既有 `create()` 清理 worker 与 `discover()` 未纳管语义；
  - **不导入 `sessions` 表中已结束的历史会话目录**，避免升级后侧边栏被大量陈年目录淹没；
  - 单个会话结束（正常退出、手动关闭单个会话、worker 异常退出）**不会**从 `open_workspaces` 删除对应工作区。

---

## 二、后端 HTTP API 契约

保留既有 `GET /api/workspaces`（返回 `[]string`，供「新建会话」弹窗历史目录 chips 使用）与 `GET/PUT /api/order`（保持既有结构与单用户 LWW 语义）完全不变，新增以下两个端点：

### 2.1 `GET /api/workspaces/open`

- 返回当前常驻的普通工作区列表（不含 `"/tmp"`），纯内存只读返回，**禁止在读路径执行磁盘 `os.Stat` 或 worker 探测**。
- 响应 `200 OK`：
  ```json
  [
    { "key": "~/program/limpet", "updatedAt": "2026-12-02T10:50:00Z" }
  ]
  ```
  空列表时返回 `[]`（绝不返回 `null`）。

### 2.2 `POST /api/workspaces/close`

- 请求体（上限 4KiB）：
  ```json
  {
    "key": "~/program/limpet",
    "expectedSessionIds": ["0123456789abcdef"]
  }
  ```
  - `key` 使用 `*string` 校验：缺少 `key` 字段、非法 JSON 或非法路径 → `400 Bad Request` (`{"error": "..."}`)；`{"key": ""}` 表示主目录 `~`，属于合法请求。
  - `expectedSessionIds`（可选 `*[]string`，Web 端固定传入用户二次确认框中看到的实时会话 ID 列表，空工作区传 `[]`）：用于防止轮询空窗期间另一端或 CLI 刚新建的未确认会话被误杀。
- **并发预占与严格锁序**：
  - `create()` 在 `pendingIDs` 阶段同步记录 `pendingWorkspaces[id] = normalizedKey`，使关闭路径能识别正在启动中的同工作区 Web 会话；
  - 写库与内存发布严格遵守单一锁序 **`m.mu → orderMu → SQLite tx`**（所有事务内 SQL 统一走 `*sql.Tx`；worker 扫描、探测与 `closeSession` 等待均在持锁与事务之外执行）；
  - 优雅停服沿用 Spec 020 机制：HTTP handler 内等待全部并发关闭子任务完成后再返回，受 `drainServer` 排空保护。
- **执行流程与失败语义**：
  1. **完整性扫描**：执行一次非恢复态扫描发现未纳管 worker；若读取 `workersDir` 失败或存在无法归属的未知 socket 非 stale 探测错误，无法确认该工作区已完整枚举，直接返回 `503 Service Unavailable`（`removed: false`、`closedIds: []`）且不移除工作区。
  2. **收集目标与确认范围校验（第一次 kill 之前）**：在 `m.mu` 下收集属于目标 `key` 的全部活会话（`m.sessions`）、正在启动中的 Web 预占（`pendingWorkspaces`）以及仍在收尾中的同 `key` socket（`drainingSockets`，依据 `m.registry[id].Cwd` 匹配）：
     - 若存在 `pendingWorkspaces` 命中目标 `key` → 不执行 kill，直接返回 `409 Conflict`（提示「该工作区有新会话正在启动，请稍后重试」，带 `closedIds: []`、`removed: false`、`workspaces`）；
     - 若调用方传入了 `expectedSessionIds`，检查是否存在不属于 `expectedSessionIds` 的活会话 → 若存在额外未确认的活会话，不执行任何 kill，直接返回 `409 Conflict`（提示「该工作区有新会话启动，请确认最新会话数后重试」，带 `closedIds: []`、`removed: false`、`workspaces`）；已提前自行结束的 ID 允许缺席。
  3. **并发关闭目标会话**：释放 `m.mu` 后并发对全部目标会话（含匹配 `drainingSockets`）执行 `closeSession`；`errNotFound` 仅在目标已不存在时视为已关闭成功。
  4. **部分失败语义（严禁吞错与提前移除）**：
     - 若任意会话关闭失败（例如 worker 超时），**不得**移除 `open_workspaces` 或清理排序；
     - 返回 `503 Service Unavailable`：
       ```json
       {
         "error": "已关闭 1 个会话，1 个会话关闭失败：...",
         "key": "~/program/limpet",
         "closedIds": ["0123456789abcdef"],
         "failedIds": ["fedcba9876543210"],
         "removed": false,
         "workspaces": [ ... ]
       }
       ```
     - 重试本接口具备幂等性：再次扫描并仅关闭剩余活会话/待收尾 socket，待全部关闭成功后完成移除。
  5. **同一临界区最终复查与单事务提交**：
     - 全部目标关闭成功后，在 **`m.mu → orderMu`** 临界区内复查是否仍有属于目标 `key` 的活会话、Web `pendingWorkspaces` 预占或匹配 `drainingSockets`：
       - 若仍有并发新建的同 `key` 会话（对普通工作区与 `/tmp` 统一适用）→ 保留工作区与排序，返回 `409 Conflict`（带本次已确认关闭的 `closedIds`、`removed: false`、`workspaces`）；
       - 若无残留：在**单条 SQLite 事务**中执行：
         - 普通工作区（`key != "/tmp"`）：删除 `open_workspaces`、`workspace_order` 与 `session_order` 中该 `key` 的记录（提交后同步更新内存 `openWorkspaces` 与 `order` 快照）；
         - 临时工作区（`key == "/tmp"`）：仅删除 `session_order` 中 `workspace_key = '/tmp'` 的记录（提交后同步更新内存 `order` 快照，绝不写入或移除 `/tmp` 自身）；
       - 若清理事务失败：返回 `500 Internal Server Error`（仍携带本次已确认关闭的 `closedIds`、`removed: false`、`workspaces`）；
       - 成功响应 `200 OK`：
         ```json
         {
           "key": "~/program/limpet",
           "closedIds": ["0123456789abcdef"],
           "removed": true,
           "workspaces": [ ... ]
         }
         ```
     - 已不在 `open_workspaces` 且无活会话/预占的普通工作区再次调用本接口：幂等返回 `200 OK`（`closedIds: []`、`removed: true`、`workspaces`）。
     - （CLI 边界声明：在最终提交之后才被 server 扫描纳管的独立 CLI worker 视为新打开的工作区，自然重新登记。）

---

## 三、前端状态同步与分组排序契约（`web/src/sessions.ts`）

### 3.1 跨端同步（无新增独立定时器、无服务端修订号膨胀）

- `useSessions` 新增 `openWorkspaces`（`OpenWorkspace[]`，元素为 `{ key: string; updatedAt: string }`）状态与 `closeWorkspace(key: string, expectedSessionIds: string[])` 方法：
  - 在既有 `refresh()` 中与 `loadOrder()` 并行静默拉取 `GET /api/workspaces/open`，沿用与 `orderVersion` 相同的单调版本号防竞态；
  - 维护在途关闭计数（`closingWorkspaceCount > 0` 时暂停 `loadOpenWorkspaces()`，与 `savingOrder` 模式一致），防止关闭请求在途期间旧 GET 覆盖状态，也避免引入服务重启归零风险；
  - `closeWorkspace(key, expectedSessionIds)` 收到 `200` / `409` / `503` / `500` 响应时：
    - 只要响应包含 `closedIds`，立即对每条 ID 调用 `endSession(id)`（复用与现有单会话关闭 S7 完全一致的 `TerminalPool` 路径，不改动 `TerminalView.vue`）；
    - 若为 `200` 且 `removed === true`，立即从本地 `openWorkspaces` 移除 `key` 并推进 `appliedWorkspacesVersion`；
    - 请求结束后通过 `refetchMissingMetadata()`（复用在途 `pendingRefetch` 机制，**避免 `refresh({ silent: true })` 因已有在途轮询被直接跳过**）触发一次权威收尾刷新，同步最新会话、常驻工作区与排序。
  - 若 `GET /api/workspaces/open` 或 `POST /api/workspaces/close` 遇到 `opaqueredirect`（鉴权失效），统一复用 `request()` 置位 `authExpired = true`。

### 3.2 分组、同名消歧、排序与空工作区行为

- `groupSessions(sessions, order, opts)` 扩展可选参数 `openWorkspaces?: OpenWorkspace[]`：
  - 仅侧边栏主列表（`SessionList.vue`）传入 `openWorkspaces` 与 `includeEmptyTemp: true`；
  - **56px 图标轨（`railWorkspaces`）**与 **终端快速切换面板（`TerminalView.vue`）**保持仅显示 `items.length > 0` 的工作区；
  - **同名目录消歧统一覆盖空工作区**：将 `openWorkspaces` 中无活会话的普通工作区在 `byLeaf` 消歧之前纳入 `groups`，确保例如 `~/work/api`（有会话）与 `~/personal/api`（空常驻）能正确消歧为 `work/api` 与 `personal/api`；
  - **默认时间排序防跳动**：每个普通工作区的 `latest` 取 `Math.max(组内活会话最大 created 时间戳, 对应 openWorkspace.updatedAt 时间戳)`。由此关闭某工作区最后一个会话后，该工作区**原地保留当前排序位置，不会瞬间跳到底部**；
  - **手动拖拽排序完整支持空工作区**：空普通工作区与有会话普通工作区一样可拖拽排序；`/tmp` 临时工作区继续不可拖拽、永久沉底；
  - 空工作区展开时与当前空 `/tmp` 保持完全一致的克制形态（不渲染多余的「暂无会话」占位行），折叠时计数显示 `0`。

---

## 四、侧边栏 UI 与弹窗交互契约（`web/src/components/SessionList.vue`）

严格遵循 Spec 019 既定 Design Token、控件层级（`@layer components` 下的 `.icon-btn-inline`）与弹窗铁律：

### 4.1 工作区头部双入口（`+` 与 `···`）

- **保留 `+` 按钮原貌不变**：`aria-label="在此工作区新建：${group.title}"`，点开直接呈现 Spec 019 锁定的 4 项纯新建菜单（3 个预设 + 分隔线 + `自定义新建…`，无冗余分组标题）。
- **新增 `···` 按钮（`.icon-btn-inline.row-action-trigger.workspace-actions-trigger`）**：
  - 图标：`<AppIcon name="more" :size="14" />`；
  - 显示条件：普通工作区（无论 `0` 或 `N` 个会话）始终渲染；`/tmp` 临时工作区仅在 `group.items.length > 0` 时渲染（`0` 会话时不渲染无用入口）；
  - `aria-label`：统一为 `工作区操作：${group.title}`；
  - 与 `+` 同在 `.workspace-actions` 中并排（桌面 `gap: 2px`，无灰底方块；触屏 `gap: 0`）。
- **像素预算与防挤压约束**：
  - **桌面细指针**（`@media (hover: hover) and (pointer: fine)`）：
    - `.workspace-actions` 绝对定位在右端（`inset-inline-end: 6px`），常态隐藏（`opacity: 0; pointer-events: none`）；
    - 作为整组显隐规则统一更新：仅在 `.workspace-heading` 命中 `:hover`、`:has(:focus-visible)` 或 `.workspace-actions > button` 中任一按钮为 `[aria-expanded="true"]` / `[aria-busy="true"]` 时显露全部工作区按钮（沿用 Spec 019 的 `:has(:focus-visible)` 防鼠标点击残留规则）；
    - 显露时隐藏 `.workspace-count`，并为 `> h2` 预留精确右侧净空：双按钮工作区（含 `···`）留 `padding-inline-end: 50px`（`22 + 2 + 22 + 4`），仅单 `+` 的空 `/tmp` 留 `padding-inline-end: 26px`，保证标题与按钮零重叠。
  - **粗指针 / 移动端**（`@media (pointer: coarse)`）：
    - 常态可见 `.workspace-actions`（在 flex 流右侧，不重叠标题）；
    - 常规移动宽（`360px` / `375px`）：双按钮沿用 `36×36px`，工作区标题槽位（`h2` / `.workspace-toggle`）宽度 `>= 180px`、标题正文 `<bdi>` 展开态 `>= 140px` 且带省略号，整行单行无换行、无横向溢出（`scrollWidth <= clientWidth`）、标题与按钮零重叠；
    - 桌面宽屏窄侧栏粗指针降级（`@media (width >= 64rem)` 且 `@container sidebar (width <= 244px)`）：将工作区行内 `.drag-handle` 收至 `28px`、`.workspace-actions > .icon-btn-inline` 收至 `min-inline-size: 32px; min-block-size: 32px;`，确保在 `220px` 极窄粗指针侧栏下标题保持可读且全行零横向溢出。
- **拖拽拦截**：`startDrag` 既有 `.row-action-trigger` 排除逻辑自然覆盖新建 `+` 与新 `···` 两个按钮，防止点击按钮误触拖拽。

### 4.2 工作区 `···` 弹出菜单

复用同一个原生 `<div popover="auto" class="action-popover">`，区分 3 种目标模式（`session` / `workspace-create` / `workspace-actions`）：

- **普通工作区**：
  - 单项危险动作：`<AppIcon name="close" :size="14" /> 关闭工作区`（`.action-item.action-danger`）
- **`/tmp` 临时工作区（`items.length > 0`）**：
  - 单项危险动作：`<AppIcon name="close" :size="14" /> 关闭全部临时会话`（`.action-item.action-danger`）
- 当工作区处于关闭进行中、工作区被移除、或 `/tmp` 最后一个会话自行结束导致 `items.length === 0` 时，若该工作区菜单正打开则自动收起。

### 4.3 统一二次确认弹窗（`0` 会话与 `N` 会话均弹确认）

复用现有 `<dialog ref="dialog" closedby="closerequest" class="session-dialog">`（保留右上角 `×`、禁点空白关闭、`Esc` 关闭、`取消` 默认聚焦、`.control-danger` 确认按钮）：

| 场景 | 弹窗标题 | 确认文案（动态读取当前实时会话数 `N`） | 确认按钮 |
|---|---|---|---|
| 普通工作区（`N >= 1`） | `关闭工作区` | `关闭工作区「${title}」会同时关闭其中的 ${N} 个会话并终止其进程，并从侧边栏移除该工作区。` | `确认关闭`（进行中显示 `关闭中…`） |
| 普通工作区（`N === 0`） | `关闭工作区` | `将工作区「${title}」从侧边栏移除？之后在该目录新建会话时会重新显示。` | `确认关闭`（进行中显示 `关闭中…`） |
| `/tmp` 临时工作区（`N >= 1`） | `关闭全部临时会话` | `关闭临时工作区中的全部 ${N} 个会话会终止其进程，临时工作区本身仍会保留。` | `确认关闭`（进行中显示 `关闭中…`） |

- **提交、途中退出、错误与焦点归还状态转换**：
  - 点击「确认关闭」时，取当前实时 `group.items.map(s => s.id)` 作为 `expectedSessionIds` 发起 `POST /api/workspaces/close`，同时进入 `busy`（按钮文案变 `关闭中…` 且禁用重复提交）并把目标工作区记入 `closingWorkspaces`（禁用该工作区行内 `+`/`···` 与其子会话行操作）；
  - **请求途中用户按 `Esc` 或点 `×`/`取消` 退出弹窗**：允许退出弹窗，但已在途的关闭请求继续执行、`closingWorkspaces` 保持至请求结束释放；若请求失败且弹窗已关闭，错误回落到侧边栏 `closeError` 提示，不吞错；
  - **`authExpired` 优先**：若触发登录失效，优先关闭弹窗并走既有「登录已失效 / 刷新页面」分支；
  - **成功（`200`）**：关闭弹窗，若为普通工作区则同步清除本地 `collapsed` 记录（且当权威刷新后普通工作区已从侧边栏消失时也顺带清理孤立折叠记录），侧边栏即时移除该工作区（`/tmp` 保留为空工作区）；
  - **失败（`409` / `503` / `500` / 网络错误）**：若弹窗仍打开，**保持弹窗打开**并在弹窗内以 `role="alert"` 展示后端错误原因（`409` 时同步刷新后确认文案自动显示最新实时会话数），用户可直接再次点击「确认关闭」重试或点击「取消」退出；
  - **焦点归还**：弹窗关闭并在 DOM 更新后优先归还仍可用且在文档中的原触发按钮；若普通工作区已被移除则落回全局「新建会话」按钮（`createButton`），若 `/tmp` 的 `···` 已隐藏则落回 `/tmp` 的 `+` 按钮。

---

## 五、非目标（Explicit Non-Goals）

- **不包含会话「最近活动时间（`lastActive`）」追踪、相对时间展示及默认排序切为 `lastActive`**：已拆分至后续 **Spec 022**。
- **不新增「新建空工作区（不启动会话）」的独立入口**：工作区仍由创建/发现会话自然产生。
- **不改动 `GET /api/workspaces` 历史目录推荐接口、`GET/PUT /api/order`（不加条件修订号）、worker 协议与 `TerminalView.vue` 终端重连/尾帧状态机**。
- **不在本 Spec 中新增工作区路径复制按钮或工作区重命名功能**。

---

## 六、验收标准

1. **后端 SQLite Schema 升级与 API 合约（`go test ./server/...`）**：
   - `user_version = 1 → 2` 升级平滑保留既有表数据，开库校验覆盖全部 6 张核心表；冷升级时已有元数据完整的活会话也能自动写入 `open_workspaces`，`/tmp` 与 `/tmp/sub` 永不写入；`$HOME` 位于 `/tmp/...` 时归一化结果仍与前端完全一致；
   - 关闭组内全部单个会话及重启 server 后，`GET /api/workspaces/open` 仍完整返回该常驻工作区，且不导入 `sessions` 表中已结束的旧历史目录；
   - `POST /api/workspaces/close` 覆盖：空普通工作区移除、`N` 会话普通工作区批量关闭+单事务原子移除 `open_workspaces`/`workspace_order`/`session_order`、`/tmp` 批量关闭全部 `/tmp` 及 `/tmp/*` 会话且保留 `/tmp`、已从磁盘删除的目录仍可正常关闭、重复关闭幂等返回 `200`、缺少 `key` 字段或非法相对路径返回 `400`、`{"key": ""}` 正确关闭主目录、传入 `expectedSessionIds` 遇未确认新会话直接返回 `409` 且不 kill 新会话、`pendingWorkspaces` 并发新建返回 `409`、部分 worker 关闭失败返回 `503`（含 `closedIds`/`failedIds` 且不移除工作区）、待收尾 `drainingSockets` 重试收敛。
2. **前端单测与构建（`npm --prefix web test` & `npm --prefix web run build`）**：
   - 覆盖 `groupSessions` 合并 `openWorkspaces`（含空工作区保留、同名叶目录与空工作区消歧、关闭末会话后按 `updatedAt` 原地不跳动、`order.workspaces` 手动排序与空工作区兼容、`railWorkspaces` / 快速切换不含空工作区），以及关闭期间防旧 GET 覆盖与 `pendingRefetch` 收尾刷新逻辑。
3. **浏览器端到端实测与视觉全量审片（独立临时 `LIMPET_HOME`，含深/浅双主题 + 桌面细指针 `288px`/`220px` + 桌面粗指针 `220px` + 移动 `375×812`/`360×800`）**：
   - 组内最后一个会话关闭后，普通工作区仍留在侧边栏原位，刷新页面及重启 server 后依然常驻，点 `+` 可直接恢复新建会话；
   - 普通工作区（`0` 会话与 `>= 1` 会话）点 `···` →「关闭工作区」**均弹出二次确认框**（含右上角 `×`、`取消` 默认聚焦、禁点空白关闭、`Esc` 关闭）；确认后 `N` 会话全部关闭、激活终端进入「会话已结束」、普通工作区从侧边栏移除且重启不复活、焦点按规则落回；
   - `/tmp` 在 `0` 会话时仅显示 `+` 不显示 `···`；有会话时显示 `···` →「关闭全部临时会话」→ 二次确认后清空所有 `/tmp` 会话并保留 `/tmp` 分组；
   - 部分失败（`503`）专项用例保证 mock/真实状态一致（1 个会话真实关闭 + 另 1 个模拟失败，后续 `/api/term` 不复活已关行），验证弹窗保留展示错误、工作区不消失、重试后成功关闭；并补充新工作区接口鉴权重定向触发 `authExpired` 定向验证；
   - 布局量化断言：深/浅双主题下全视口工作区头部单行无换行、`scrollWidth <= clientWidth`、桌面细指针悬停 `+`/`···` 全显且与标题零重叠、点击后不残留、移动 `360px`/`375px` 下 `h2` `>= 180px` 且 `<bdi>` `>= 140px`、桌面粗指针 `220px` 实际命中媒体查询并量测 `28px` 手柄与 `32px` 按钮。
4. **既有全量回归**：
   - 显式传入独立临时 `LIMPET_HOME` 与空闲 `PORT`/`PORT+2`，使用内嵌前端二进制完整跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
   - 核对正式服 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动。

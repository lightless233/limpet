# Spec 020：工作区常驻与手动关闭工作区

- 日期：2026-12-02
- 状态：草案（待审计）
- 关联与范围：
  - **前后端联动**（`server/` + `web/`），不触碰 worker 进程二进制协议、不修改 `settings.json` 契约、不破坏既有 `GET /api/workspaces`（新建会话历史目录 chips 接口）与 `GET/PUT /api/order`（手动排序接口）；
  - 完整继承并锁定 [Spec 010](010-2026-11-28-workspace-grouping-and-preset-launch.md)、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md)、[Spec 016](016-2026-12-01-session-keepalive-pool.md)、[Spec 019](019-2026-12-02-global-ui-design-system-and-scrollbar-fix.md) 的既有契约与实机视觉锁定项（`@lucide/vue`、`+` 按钮纯新建 4 项菜单、`<dialog closedby="closerequest">` + 右上角 `×` + `Esc` 退栈、`:has(:focus-visible)` 防点击残留、无 `<= 244px` 左边距跳变等）；
  - 完整兼容 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归断言；
  - 严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`（含既有 worker、`settings.json`、`order.json`）。

---

## 目标

解决当前侧边栏「组内最后一个会话关闭后，整个工作区分组立即消失，下次在同一项目开新会话又要重新选目录」的痛点，并补齐工作区级别的批量清理能力：

1. **工作区常驻（后端持久化、跨端同步）**：除 `/tmp` 临时工作区外，任何创建或恢复过活会话的普通工作区（含主目录 `~`）均由 Go server 持久化到 `LIMPET_HOME/workspaces.json`。组内所有会话关闭或退出后，该工作区仍常驻侧边栏（会话数为 `0`），PC Web 与手机 PWA 自动同步，随时可点 `+` 再次新建会话。
2. **手动关闭工作区（统一二次确认）**：每个普通工作区头部新增 `···` 操作入口，提供「关闭工作区」；无论组内当前有 `0` 个还是 `N` 个会话，**一律弹出二次确认框**（不做特例）。确认后批量关闭组内全部活会话并从常驻列表移除该工作区。
3. **`/tmp` 临时工作区保护规则**：`/tmp` 临时工作区继续永久沉底、不可移除自身；当其下有 `>= 1` 个会话时，提供 `···` →「关闭全部临时会话」（同样二次确认，仅关闭临时会话并保留临时工作区本身）；当其下有 `0` 个会话时不显示 `···`。

---

## 一、工作区 Key 规范与后端持久化（`LIMPET_HOME/workspaces.json`）

### 1.1 统一工作区 Key 空间

前后端沿用现有 `order.json` 与 `web/src/sessions.ts` 的同一套规范化工作区 Key 空间（以下称 `key`）：

| 目录含义 | 规范化 `key` | 说明 |
|---|---|---|
| 用户主目录（`~`、`$HOME`、空串 `""`） | `""` | 侧边栏显示为「主目录」，可常驻、可手动关闭 |
| `/tmp` 及 `/tmp/*` 任意子目录 | `"/tmp"` | 侧边栏显示为「临时工作区」，永久沉底，**绝不写入 `workspaces.json`** |
| `$HOME` 下的子目录（如 `/home/u/program/limpet`） | `"~/program/limpet"` | 与 `displayCwd` 保持一致 |
| `$HOME` 与 `/tmp` 以外的绝对路径（如 `/opt/limpet`） | `"/opt/limpet"` | 经 `filepath.Clean` 规范化 |

- 后端提供统一的规范化校验：接收 `""`、`"~"`、`"~/..."` 或合法绝对路径并归约为上述规范 `key`；包含 NUL 字符或非法相对路径时返回 `400 Bad Request`。
- `POST /api/workspaces/close` **只校验 `key` 语法合法性，绝不调用 `os.Stat` 要求目录在磁盘上仍存在**，确保目录在外部被删除后用户仍能正常关闭并移除该常驻工作区。

### 1.2 持久化文件契约（`LIMPET_HOME/workspaces.json`）

- 单独落盘于 `LIMPET_HOME/workspaces.json`（server 独占读写，worker 不感知；绝不写入 `settings.json`，也不与 `order.json` 混写），写盘采用既有 `atomicWrite`（`0600` 临时文件 + `rename`），独立互斥锁串行化读写，**不得在持 `manager.mu` 期间做 `workspaces.json` 磁盘 I/O 或 worker 探测**。
- JSON 结构：
  ```json
  {
    "workspaces": [
      { "key": "~/program/limpet", "updatedAt": "2026-12-02T10:50:00Z" },
      { "key": "", "updatedAt": "2026-12-02T09:12:00Z" }
    ]
  }
  ```
- 规范化与容错：
  - 去重相同 `key`（保留较新的 `updatedAt`），过滤 `"/tmp"` 与非法路径；
  - 启动时文件缺失视为空列表；JSON 损坏时记日志并回退为空列表，**不阻塞 server 启动**（与 `order.json` 同等韧性）。
- **自动登记与冷升级规则**：
  - 仅在 **活会话** 被创建（Web `POST /api/term`）或被发现/恢复（启动 `recoverWorkers` / 运行期 `discover` 纳入 CLI 创建的 worker）时，若其规范 `key != "/tmp"`，自动将 `{ key, updatedAt }` 登记/刷新到 `workspaces.json`（`updatedAt` 取当前已记录值与会话 `createdAt` 的较大者）；
  - **不导入 `sessions.json` 中已结束的历史会话目录**，避免老用户升级后侧边栏被大量陈年目录淹没；
  - 单个会话结束（正常退出、手动关闭单个会话、worker 异常退出）**不会**从 `workspaces.json` 移除对应工作区；
  - 仅当用户通过 `POST /api/workspaces/close` 成功关闭该普通工作区时，才将其从 `workspaces.json` 移除。

---

## 二、后端 HTTP API 契约

保留既有 `GET /api/workspaces`（返回 `[]string`，供「新建会话」弹窗历史目录 chips 使用）语义与路径完全不变，新增以下两个端点：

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
  { "key": "~/program/limpet" }
  ```
  - 请求体非法 JSON、缺少合法字符串字段或 `key` 非法路径 → `400 Bad Request` (`{"error": "..."}`)；注意 `{"key": ""}` 表示主目录 `~`，属于合法请求（必须区分「字段缺失」与「空串 `""`」，可用指针 `*string` 校验字段存在）。
- 执行流程与并发/失败语义：
  1. 触发一次非恢复态 worker 扫描（确保不漏掉刚刚由 CLI 启动的同工作区活会话），收集当前所有规范工作区 key 等于目标 `key` 的活会话快照（不持 `m.mu` 等待关闭）。
  2. 并发关闭所有匹配会话（复用既有单会话回收逻辑 `closeSession`）；若某会话在关闭期间已自行结束（`errNotFound`），视为已关闭成功，不记为失败。
  3. **部分失败语义（严禁吞错与提前移除）**：
     - 若存在任意会话关闭失败（例如 worker 关闭超时），**不得**将该工作区从 `workspaces.json` 移除，也**不得**清理其 `order.json` 项；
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
     - 调用方重试本接口具备**幂等性**：仅关闭剩余活会话，待全部关闭成功后完成移除。
  4. **全部关闭成功（含原本 `0` 个活会话的情况）**：
     - 对普通工作区（`key != "/tmp"`）：再次检查当前是否仍有并发新建的同 `key` 活会话；若无活会话，则从 `workspaces.json` 移除 `key` 并原子落盘（若写盘失败返回 `500` 且如实报告 `removed: false`），并顺带清理 `order.json` 中该 `key` 在 `workspaces` 列表与 `sessions[key]` 中的残留项（`order.json` 清理失败只记日志，不回滚已完成的关闭与移除）；若期间恰好有并发新建活会话仍在运行，则保留 `workspaces.json` 记录并返回 `removed: false` + 明确错误或 `409 Conflict`（推荐 `409 Conflict`，提示「关闭期间该工作区有新会话启动，未移除工作区」，避免静默不一致）。
     - 对临时工作区（`key == "/tmp"`）：仅关闭全部临时会话，清理 `order.json` 中 `sessions["/tmp"]` 的残留顺序项，绝不写入或移除 `/tmp` 自身，返回 `removed: false`。
     - 成功响应 `200 OK`：
       ```json
       {
         "key": "~/program/limpet",
         "closedIds": ["0123456789abcdef"],
         "removed": true,
         "workspaces": [ ... ]
       }
       ```
     - 已不在 `workspaces.json` 且无活会话的普通工作区再次调用本接口：幂等返回 `200 OK`（`closedIds: []`、`removed: true`），避免多标签页/多设备重复点关闭报错。

---

## 三、前端状态同步与分组排序契约（`web/src/sessions.ts`）

### 3.1 跨端同步（无新增独立定时器）

- `useSessions` 新增 `openWorkspaces`（`OpenWorkspace[]`，元素为 `{ key: string; updatedAt: string }`）状态与 `closeWorkspace(key: string)` 方法：
  - 在既有 `refresh()` 中与 `loadOrder()` 并行静默拉取 `GET /api/workspaces/open`（递增单调版本号，防止在途旧响应覆盖刚刚完成的 `closeWorkspace` 本地更新，与 `orderVersion` 机制一致）；
  - 不新增额外轮询定时器；依赖既有 5s 可见页轮询 + `visibilitychange`/`focus`/`online` 即时刷新 + `POST /api/workspaces/close` 响应即时落库，兼顾 PC Web 与手机 PWA 跨端同步与零轮询风暴；
  - `closeWorkspace(key)` 收到 `200` 或 `503` 响应时：
    - 只要响应包含 `closedIds`，立即对每条 ID 调用 `endSession(id)`（保持 `activeId` 终端平稳进入「会话已结束」且不破坏历史/保活池，非活跃保活槽位正常逐出）；
    - 只要响应包含 `workspaces` 数组，立即以新版本号更新本地 `openWorkspaces`；
    - 同步刷新 `order` 与会话列表（静默 `refresh({ silent: true })`）。

### 3.2 分组、同名消歧、排序与空工作区行为

- `groupSessions(sessions, order, opts)` 扩展可选参数 `openWorkspaces?: OpenWorkspace[]`：
  - 仅侧边栏主列表（`SessionList.vue`）传入 `openWorkspaces` 与 `includeEmptyTemp: true`；
  - **56px 图标轨（`railWorkspaces`）**与 **终端快速切换面板（`TerminalView.vue`）**保持仅显示 `items.length > 0` 的工作区（无会话可切的工作区不占紧凑切换空间）；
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
  - `aria-label`：普通工作区为 `工作区操作：${group.title}`，`/tmp` 为 `临时工作区操作`（或统一 `工作区操作：${group.title}`，推荐统一 `工作区操作：${group.title}` 方便自动化与读屏一致性）；
  - 与 `+` 同在 `.workspace-actions` 中并排（桌面 `gap: 2px`，无灰底方块；触屏 `gap: 0`）。
- **像素预算与防挤压约束**：
  - **桌面细指针**（`@media (hover: hover) and (pointer: fine)`）：
    - `.workspace-actions` 绝对定位在右端（`inset-inline-end: 6px`），常态隐藏（`opacity: 0; pointer-events: none`）；
    - 仅在 `.workspace-heading` 命中 `:hover`、`:has(:focus-visible)` 或任一操作按钮为 `[aria-expanded="true"]` / `[aria-busy="true"]` 时显露（沿用 Spec 019 的 `:has(:focus-visible)` 防鼠标点击残留规则）；
    - 显露时隐藏 `.workspace-count`，并为 `> h2` 预留精确右侧净空：双按钮工作区（含 `···`）留 `padding-inline-end: 50px`（`22 + 2 + 22 + 4`），仅单 `+` 的空 `/tmp` 留 `padding-inline-end: 26px`，保证标题与按钮零重叠。
  - **粗指针 / 移动端**（`@media (pointer: coarse)`）：
    - 常态可见 `.workspace-actions`（在 flex 流右侧，不重叠标题）；
    - 常规移动宽（`360px` / `375px`）：双按钮沿用 `36×36px`，工作区标题可分配宽度 `>= 180px`，整行单行无换行、无横向溢出；
    - 桌面宽屏窄侧栏粗指针降级（`@media (width >= 64rem)` 且 `@container sidebar (width <= 244px)`）：将工作区行内 `.drag-handle` 略收至 `28px`、`.workspace-actions > .icon-btn-inline` 收至 `min-inline-size: 32px; min-block-size: 32px;`，确保即使在 `220px` 极窄粗指针侧栏下标题仍保持可读空间且全行零横向溢出。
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

- **提交与错误处理**：
  - 点击「确认关闭」后进入 `busy` 状态（按钮文案变 `关闭中…` 且禁用重复提交），同时把目标工作区记入 `closingWorkspaces`（禁用该工作区行内 `+`/`···` 与其子会话行操作）；
  - 成功（`200`）：关闭弹窗，若为普通工作区则同步清除本地 `collapsed` 记录（避免下次重新打开该工作区时沿用旧折叠态），侧边栏即时移除该工作区（`/tmp` 保留为空工作区）；
  - 部分失败或网络/服务异常（`503` / `409` / `500`）：**保持弹窗打开**并在弹窗内以 `role="alert"` 清晰展示后端错误原因（如已关闭数与失败原因），已成功关闭的会话立即在列表中移除，用户可直接再次点击「确认关闭」重试或点击「取消」退出；
  - 若打开确认框后目标普通工作区已被另一端关闭且已无会话，仍允许幂等提交并正常收口。

---

## 五、非目标（Explicit Non-Goals）

- **不包含会话「最近活动时间（`lastActive`）」追踪、相对时间展示及默认排序切为 `lastActive`**：已拆分至下一轮 **Spec 021**。
- **不新增「新建空工作区（不启动会话）」的独立入口**：工作区仍由创建/发现会话自然产生，后续如有需要再单独评估。
- **不改变 `GET /api/workspaces` 历史目录推荐接口的行为与返回结构**，不改动 `settings.json` 与 worker 协议。
- **不在本 Spec 中新增工作区路径复制按钮或工作区重命名功能**。

---

## 六、验收标准

1. **后端持久化与 API 合约（`go test ./server/...`）**：
   - 新建/恢复普通工作区会话（含主目录 `~`）自动写入 `LIMPET_HOME/workspaces.json`，`/tmp` 与 `/tmp/sub` 永不写入；
   - 关闭组内全部单个会话及重启 server 后，`GET /api/workspaces/open` 仍完整返回该常驻工作区，且不导入 `sessions.json` 中已结束的旧历史目录；
   - `workspaces.json` 缺失或 JSON 损坏时 server 正常启动且回退空列表；
   - `POST /api/workspaces/close` 覆盖：空普通工作区移除、`N` 会话普通工作区批量关闭+移除+清理 `order.json`、`/tmp` 批量关闭全部 `/tmp` 及 `/tmp/*` 会话且保留 `/tmp`、已从磁盘删除的目录仍可正常关闭、重复关闭幂等返回 `200`、缺少 `key` 字段或非法相对路径返回 `400`、`{"key": ""}` 正确关闭主目录、部分 worker 关闭失败返回 `503` 且**不**移除工作区、再次重试可成功收敛。
2. **前端单测与构建（`npm --prefix web test` & `npm --prefix web run build`）**：
   - 覆盖 `groupSessions` 合并 `openWorkspaces`（含空工作区保留、同名叶目录与空工作区消歧、关闭末会话后按 `updatedAt` 原地不跳动、`order.workspaces` 手动排序与空工作区兼容、`railWorkspaces` / 快速切换不含空工作区）。
3. **浏览器端到端实测与视觉全量审片（独立临时 `LIMPET_HOME`，含深/浅双主题 + 桌面细指针 `288px`/`220px` + 桌面粗指针 `220px` + 移动 `375×812`/`360×800`）**：
   - 组内最后一个会话关闭后，普通工作区仍留在侧边栏原位，刷新页面及重启 server 后依然常驻，点 `+` 可直接恢复新建会话；
   - 普通工作区（`0` 会话与 `>= 1` 会话）点 `···` →「关闭工作区」**均弹出二次确认框**（含右上角 `×`、`取消` 默认聚焦、禁点空白关闭、`Esc` 关闭）；确认后 `N` 会话全部关闭、若其中包含当前 `activeId` 终端则平稳进入「会话已结束」、普通工作区从侧边栏移除且重启不复活；
   - `/tmp` 在 `0` 会话时仅显示 `+` 不显示 `···`；有会话时显示 `···` →「关闭全部临时会话」→ 二次确认后清空所有 `/tmp` 会话并保留 `/tmp` 分组；
   - 模拟 `POST /api/workspaces/close` 部分失败（`503`）时，弹窗保留展示错误、已关会话移除、工作区不消失、重试后成功关闭；
   - 布局量化断言：所有测试视口下工作区头部单行无换行、`scrollWidth <= clientWidth`、桌面细指针悬停 `+`/`···` 与标题零重叠且点击后不残留、移动 `360px`/`375px` 标题剩余宽度充足。
4. **既有全量回归**：
   - 使用内嵌前端二进制在独立临时 `LIMPET_HOME` 完整跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
   - 核对正式服 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动。

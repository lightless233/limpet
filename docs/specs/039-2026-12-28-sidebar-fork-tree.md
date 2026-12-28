# Spec 039：侧边栏 Fork 对话双轨层级展示

- 日期：2026-12-28
- 状态：已实现（已验收提交）
- 关联与范围：
  - **前后端联动**（`server/` + `web/`），承接 [Spec 037](037-2026-12-21-herdr-style-sidebar-and-activity-denoising.md)（Herdr 风格单行树状侧边栏与活动时间去噪）与 [Spec 038](038-2026-12-21-dynamic-git-workspaces-and-quick-create.md)（动态 Git 工作区与实时事件同步）；
  - 需求背景：用户当前在 Herdr 桌面端使用自定义 layout（`my-herdr` 的 `unified-side` mod），已支持将 Antigravity（`agy`）fork 出来的对话在侧边栏按父子层级展开并与进程级子终端（helper）形成双轨树；Limpet 侧边栏目前仅按 `herdr-core` 的进程级 `parent` 构树，导致 fork 对话在网页端与移动端全部平铺。本次在 Limpet 补齐活会话的 fork 双轨层级展示，且不改动 `herdr-core` 协议、`my-herdr` 代码或 Limpet 本地 SQLite schema。

---

## 一、目标与已确认产品决策

1. **以 Antigravity 本地 SQLite 作为单一事实源**：不依赖 Herdr 桌面端进程内 `shared("agent.forks")`；由 `limpet-server` 直接只读读取本机 `<antigravityDir>/conversations/<sid>.db` 的 `parent_references` 表获取 fork 祖先链，同时覆盖 Herdr 右键 ACP fork 与终端内直接 `/fork` 产生的对话。
2. **第一阶段仅做活会话双轨层级（不做 Ghost Parent）**：不在侧边栏渲染已关闭父会话的虚拟占位行或一键 Resume；若直接父会话**已关闭**且更上层祖先仍在同工作区存活，子会话自动跳级挂到最近存活祖先下；若直接父（或中间祖先）在**其他工作区存活**，则停止向上查找并将本会话提升为当前工作区的顶层根。
3. **双轨视觉与交互语义分离**：
   - `herdr-core` 进程级子终端（`hc` helper）继续走现有进程父子轨（淡色细线、弱化辅助样式、遵循父进程工作区归属与 `DieWithParent` 保护）；
   - Antigravity fork 对话走独立对话层级轨（强调色树线 + 强调色 `git-branch` 图标），保持主对话的文字可读性、行高与相对时间展示，仅在**同工作区内**构树，不跨工作区强拉。
4. **排序规则**：
   - 顶层 fork 家族根按**整棵家族（根 + 所有 fork 后代 + 所有挂载的进程 helper）的最新活动时间**参与工作区默认排序（基于当前列表的 `sessionActivityTime`，遵循既有列表刷新节奏，有活跃子 fork 时整棵家族自然上浮）；
   - 同一父节点下的兄弟 fork 按终端创建时间 `created` 正序排列（先 fork 的在上、后 fork 的在下，聊天过程中分支顺序保持稳定）；
   - 拖拽排序仍仅作用于顶层根（拖家族根带走整棵 fork 子树及其 helper）。

---

## 二、后端契约（`server/`）

### 2.1 活 `agy` 会话 ID 识别

仅当终端经既有 `/proc` 信任边界确认为 `v.Harness == "agy"` 时，才尝试解析其当前活跃的 Antigravity `conversationId`；非 `agy` 终端（包括曾运行 `agy` 后退出改跑 `pi`/`zsh` 而残留 `herdr.session_id` 标签的终端）一律视为无 `conversationId` 且无 `forkAncestors`。

Antigravity 数据根目录 `<antigravityDir>` 默认取 `~/.gemini/antigravity-cli`（支持通过可选环境变量 `LIMPET_ANTIGRAVITY_DIR` 覆写，沿用既有 `LIMPET_HERDR_SOCKET` 隔离先例，同时统一作用于 `/proc` fd 路径匹配与 DB 文件定位）。

解析复用 `/proc` 识别出的确切 `agy` PID，按以下优先级取首个合法非空会话 ID（合法性校验匹配安全会话 ID / UUID 规则，拒绝路径分隔符与 `..`）：

1. **确切 `agy` 进程打开文件证据（最权威）**：扫描已识别出的该 `agy` PID 的 `/proc/<agyPid>/fd` 符号链接目标（不盲扫壳进程下的无关旁支子进程）：
   - 严格匹配位于 `<antigravityDir>/presence/<uuid>.lock` 的文件（若存在多个不同 UUID 冲突则视为歧义不猜，退入下一层）；
   - 其次严格匹配位于 `<antigravityDir>/conversations/<uuid>.db` 的文件（同样排除多 UUID 歧义）；
   - 能实时追踪同一 `agy` 进程内执行 `/resume` 或 `/fork` 后的会话切换。
2. **命令行启动参数**：依次检查该 `agy` PID 的 `/proc/<agyPid>/cmdline`（可绕开 `zsh -lic` 单串包装）、`t.Foreground.Argv` 与 `t.Argv` 中的 `--conversation <id>`、`--conversation=<id>`、`-r <id>`、`-r=<id>`、`--resume <id>`、`--resume=<id>`（覆盖刚启动尚未建立 lock 的瞬间）。
3. **终端标签兜底**：仅当上述两层均未命中，且 `labels["herdr.session_app"]` 为空或归一化为 `antigravity`/`agy` 时，读取 `labels["herdr.session_id"]`。

### 2.2 Fork 祖先链读取、降级与缓存语义

1. **只读连接边界与解码**：
   - 定位 `<antigravityDir>/conversations/<conversationId>.db`；
   - 以 `mode=ro` 配合 `PRAGMA query_only=ON` 与短 `busy_timeout` 打开（不使用 `immutable=1`，以确保能读到处于 WAL 活跃写入态的已提交页面）；
   - **只读边界说明**：应用层绝不执行任何写 SQL、绝不修改主库 `.db` 数据；本机 Antigravity 会话库均为 WAL 模式，允许 SQLite 依据 WAL 并发只读协议正常使用 `-shm` 共享读标记以防止读期间被 checkpoint 覆写。若所在目录不可写且缺少 `-shm` 导致 SQLite 无法打开，按下方规则静默降级返回空链；
   - 查询 `SELECT data FROM parent_references ORDER BY idx ASC`；
   - 从每条 protobuf 编码的 `data` 中解析 top-level field 6（wire type 2，长度分隔字节串）：
     - 对 wire 格式合法的其他未知字段正常跳过；
     - 对 field 6 校验为合法 UUID，按 `idx` 顺序去重收集并排除等于自身 `conversationId` 的项，产出 `forkAncestors`（索引 `0` 为最顶层根祖先，末项为直接父会话 ID）；
     - **损坏降级粒度**：若任意记录出现 protobuf 结构损坏（截断、非法 wire type 等）或 field 6 解出非合法 UUID，导致祖先链结构不可信，则**整链降级为空（`nil`）**，避免拿残缺半链挂错父节点；
   - 不读取 `conversation_summaries.db` 的 `parent_conversation_id`（该列记录的是 Antigravity 内部 `invoke_subagent` 关系，不与用户 fork 混用）。
2. **故障静默降级**：
   - 会话 DB 尚不存在（刚启动未落盘）、目录受限且缺 `-shm`、权限不足、锁忙超时或缺少 `parent_references` 表时，均静默返回 `nil`，绝不影响 `/api/term`、`/api/ws/events` 或其他终端的正常投影与推送。
3. **WAL 感知缓存与刷新**：
   - 缓存键同时跟踪主库与 WAL 文件状态：`(conversationId, dbMtime, dbSize, walExists, walMtime, walSize)`（对 `<db>` 与 `<db>-wal` 各做一次 `os.Stat`），确保写端向 WAL 提交但尚未 checkpoint 回主 `.db` 时下一次检查立即失效重读；
   - **仅缓存 SQLite 成功查询结果**（且缓存切片发布后不可原地修改、空链统一用 `nil` 表示，避免 `reflect.DeepEqual` 误判触发广播）；DB 不存在、锁忙、打开或查询失败一律不写入成功缓存，确保落盘或解锁后立即可恢复；
   - 仅当某个终端的 `conversationId` 或 `forkAncestors` 发生真实变化时才推进投影版本并广播，重复轮询不得产生冗余 WS 广播。

### 2.3 传输契约、IO 边界与并发时序保护

1. **结构体字段（单一声明）**：
   - 在 [events.go](file:///home/lightless/program/limpet/server/events.go) 的 `eventStatus` 中新增两个字段（`sessionView` 经嵌入自动继承，不重复声明）：
     - `ConversationID string`（`json:"conversationId,omitempty"`）
     - `ForkAncestors []string`（`json:"forkAncestors,omitempty"`）
   - `GET /api/term`、`/api/ws/events` 的 `snapshot` 与 `status` 增量均输出同一结构；
   - **`Parent` 字段语义完全不变**，仍仅表示 `herdr-core` 的进程级 `t.Parent`，不得用 fork 关系覆写 `Parent`。
2. **明确允许触发 IO 的入口（`projectTerminal` 保持纯计算）**：
   - `projectTerminal` 不直接执行 `/proc/<pid>/fd` 扫描或 SQLite 查询；
   - 仅在以下入口解析或刷新 fork 身份信息：`handleList`（持 `m.mu` 之前的锁外阶段）、`manager.snapshot`、以及 `manager.change` 中可能改变会话身份的事件（`created`、`restarted`、`foreground`，以及 `herdr.session_id` 或 `herdr.session_app` 发生变化的 `labels`）；
   - 纯 `status`、`turn`、`title`、`size`、`keep`、`handleRename`、`handleSeen` 以及 `closeWorkspace` 提示名构造等入口均直接复用当前会话已缓存的 `conversationId`/`forkAncestors`（若已脱离 `agy` 则清空），绝不为无关操作触发查库。
3. **防回滚时序（衔接 Spec 038 `obsSeq` / `fgObs`）**：
   - `manager.change` 在处理改变身份相关标签（`herdr.session_id` 或 `herdr.session_app` 变化）的 `labels` 事件时，与 `created`/`restarted`/`foreground` 一样递增 `m.obsSeq` 并更新 `s.fgObs`，防止在途慢 `GET /api/term` 把已更新或清空的身份回滚为旧值；
   - `handleList` 锁外完成所有活终端的 `workspace` 与 fork 身份解析后，入锁遵守 `obsSeq`/`fgObs` 保护：
     - 若 `reqObs < s.fgObs`，直接丢弃旧列表记录（不覆盖 `cwd`/`workspace` 也不覆盖 `conversationId`/`forkAncestors`）；
     - 若 `s.view.StatusSeq > listVersion`（期间仅收到 `status` 等不推进 `fgObs` 的事件），保留既有的同 PID 非空 `Foreground.Cwd` 合并，并**独立于 `Foreground.Cwd != ""` 条件**合并同 PID 下新观测到的 `conversationId`/`forkAncestors` 变化，同时记录 `s.fgObs = reqObs`（保障会话内 `/resume` 或 `/fork` 在 `status` 活跃期间也能经 5s 轮询及时同步）；
     - 整条更新分支传入锁外解析结果，无变化时不触发广播。

---

## 三、前端数据与分组契约（`web/src/attention.ts` & `web/src/sessions.ts`）

### 3.1 增量合并与退出清除语义

1. `SessionStatus` 新增可选字段 `conversationId?: string` 与 `forkAncestors?: string[]`。
2. **退出 `agy` 时必须显式清除旧字段**：
   - 当终端从 `agy` 退出到 `zsh` 或切换为 `pi`/`codex` 时，后端新事件因 `omitempty` 不再携带 `conversationId` 和 `forkAncestors`；
   - `applyStatus` 构造新的 `SessionStatus` 时，必须显式写入 `conversationId: item.conversationId` 与 `forkAncestors: item.forkAncestors`（不可使用 `?? old` 继承旧值），确保 `sessions` 计算属性中 `{ ...row, ...statuses.get(row.id) }` 能用 `undefined` 覆盖 `rows` 中残留的旧值，让该终端立刻脱离 fork 树回归普通顶层会话；
   - 保留 WS 重连首帧对服务重启后低序号的重置语义，以及首帧降序覆盖较新已完成的 `GET /api/term` 时触发的静默权威刷新收敛。

### 3.2 同工作区双轨建树算法（`groupSessions`）

1. **进程级 `parent` 优先（单一父节点不变量）**：
   - 第一步与既有逻辑完全一致：凡 `session.parent` 指向当前活跃集合中的其他终端，该终端属于进程级 `helper` 子树，挂载到其进程父节点下并随根父进程所在工作区展示；
   - 进程级 helper 不参与 fork 森林的父节点竞争或挂靠（极端情况下若在 helper 终端里启动了 fork `agy`，仍归属进程父节点，保证每个终端只有一个逻辑父节点、且 `DieWithParent` 语义清晰）。
2. **同工作区内构建 fork 森林（区分「异组存活父」与「已关闭父」）**：
   - 先基于**全部进程级顶层会话**建立全局存活集合 `allLiveSids: Set<string>`（仅收集非空 `conversationId`）；
   - 再将进程级顶层会话按各自 `workspaceKey` 分入工作区组；在每个工作区内部，为具有 `conversationId` 的顶层会话建立本工作区映射 `bySid`：若同一 `conversationId` 在本工作区同时被多个活终端打开，按 `created` 最早（平局按 `id` 字典序最小）者作为该 `conversationId` 的入图代表，其余重复终端不参与 fork 挂靠、作为独立顶层根保留（对齐 `my-herdr` 的 `duplicateItems` 策略，防丢行、防歧义与防重复挂载）；
   - 对每个入图代表，若其 `forkAncestors` 非空，**从数组末尾向前（直接父 → 祖父 → … → 根）逐个检查祖先 `ancSid`**：
     - 若 `ancSid === self.conversationId`：跳过；
     - 若 `ancSid` 命中本工作区 `bySid`（且目标终端不是自身）：选中该代表作为 `forkParent` 并停止查找；
     - 若 `ancSid` 未命中本工作区 `bySid`，但存在于 `allLiveSids`（说明该祖先正在**其他工作区存活**）：**立即停止继续向上查找**，将当前会话提升为当前工作区的顶层根（绝不跳过异组活父错挂到本组祖父下）；
     - 若 `ancSid` 既不在本工作区 `bySid` 也不在 `allLiveSids`（确已关闭）：继续向上检查更上层祖先（实现直接父关闭时的跳级挂靠）；
   - 遍历构树时按终端 ID 做 `visited` 防环校验（若出现异常互指循环，沿用既有兜底破环策略，保证每个活终端严格渲染一次）。
3. **展开顺序与排序**：
   - **顶层家族根排序**：每个顶层家族根计算 `familyLatest = max(整棵家族所有节点（根 + fork 后代 + 所有挂靠的进程 helper）的 sessionActivityTime)`（数据来自最近一次列表刷新，遵循既有 `LastActive` 刷新节奏，不因普通 WS 状态推送频繁重排）：
     - 无手动排序（`order.sessions[key]`）时，顶层家族根按 `familyLatest` 倒序（平局按根 `created` 倒序、`id` 升序）排列；
     - 有手动排序时，不在手动列表中的新顶层根按 `familyLatest` 倒序置顶，在手动列表中的顶层根按手动顺序排在下方；
     - `group.latest` 仍等于本组全部节点（含后代与 helper）的最大活动时间；
     - 拖拽冻结 `opts.frozen` 仅冻结顶层家族根的顺序，冻结期间后台新产生的子 fork 或 helper 仍按最新关系挂回各自真实父节点下，不串父、不断线。
   - **子级顺序**：每个节点的后代展开顺序固定为：**先展开自身进程级 `helper` 子树（沿用既有按活动时间倒序），再展开自身直接 `fork` 子树（同父兄弟按 `created` 升序，平局按 `id` 升序）**。
4. **节点元数据与双轨树线槽位**：
   - 每个 `TreeItem` 携带：
     - `depth: number`（实际逻辑深度，根为 `0`，直接 fork 或直接 helper 为 `1`，依此类推）；
     - `child?: boolean`（`depth > 0 || undefined`，保持所有顶层/非顶层判定、拖拽、冻结和选择器兼容）；
     - `fork?: boolean`（仅当该行通过 fork 边挂载为子行时为 `true`，顶层根与进程级 helper 为 `undefined`）；
     - `track: 'workspace' | 'fork' | 'helper'`（该行自身连接边所属轨道：顶层根为 `'workspace'`，fork 子行为 `'fork'`，进程子终端为 `'helper'`）；
     - `branches: TreeBranch[]`，其中 `TreeBranch = { shape: 'pipe' | 'blank' | 'tee' | 'elbow'; track: 'workspace' | 'fork' | 'helper' }`。
   - 树线纯函数计算（自底向上单遍扫描，视觉深度封顶 `Math.min(depth, 3)`）：
     - 记录每一层下方最近未闭合兄弟的轨道 `nextTrack[level]`；
     - 越过更浅层父项时截断 `nextTrack.length = depth + 1`；
     - 对祖先列 `0 .. depth - 1`：有后续兄弟则输出 `{ shape: 'pipe', track: nextTrack[level] }`，否则 `{ shape: 'blank', track: 'workspace' }`；
     - 对当前列 `depth`：有后续同级（包括父节点下先 `helper` 后 `fork` 的混合同级）则输出 `{ shape: 'tee', track: item.track }`，否则 `{ shape: 'elbow', track: item.track }`；
     - 同步更新 `nextTrack[depth] = item.track`。

---

## 四、前端视觉与交互契约（`SessionList.vue`、`TerminalView.vue`、`style.css`）

### 4.1 侧边栏展开态与 `#quick-switch`

1. **双轨树线渲染**：
   - 每个 `.tree-line` 携带 `data-branch`（`pipe`/`blank`/`tee`/`elbow`）与 `data-track`（`workspace`/`fork`/`helper`）：
     - `data-track="workspace"`：维持现有 `1.5px` `var(--limpet-tree)`；
     - `data-track="fork"`：`1.5px` 柔和强调色（如 `color-mix(in srgb, var(--limpet-accent) 72%, transparent)`，深浅主题下均清晰且不刺眼）；
     - `data-track="helper"`：`1px` 淡化中性线（低于 `--limpet-tree` 对比度，水平居中对齐），与 fork 轨视觉区分明显。
   - 保持 `.tree-start` 顶部衔接规则，确保无断线、无错位。
2. **Fork 子行视觉与图标对齐**：
   - DOM 属性：保留 `data-session-id`、`data-depth`、`data-child="true"`（保证拖拽跳过、冻结与既有回归语义不变），并新增 `data-fork="true"`；
   - **左侧图标**：当 `s.fork` 为真时，用强调色 `GitBranch`（复用 [AppIcon.vue](file:///home/lightless/program/limpet/web/src/components/AppIcon.vue) 的 `branch` 图标）替代 `HarnessIcon`，并赋予与 `.harness-icon` 相同的 `15px × 15px` 占位及左对齐居中公式，确保在未达视觉深度封顶（深度 1–3）的每一级边上，下级树线从图标正中心垂直引出；
   - **行高、文字与时间（同步覆盖 `SessionList.vue` scoped 样式与 `style.css` 全局树样式）**：
     - 进程级 helper（`[data-child]:not([data-fork])`）保持既有弱化样式（桌面 `28px` / 移动 `38px`、`12.5px` / `13px` 淡文字、空闲不显示右侧时间）；
     - Fork 子行（`[data-fork]`）作为用户主对话，保持与顶层根行一致的行高（桌面 `30px` / 移动 `40px`）、主文字字号（`13px` / `13.5px`）与对比度，**空闲与活跃均展示自己的紧凑相对时间**（仅在 `<= 236px` 极窄侧栏容器查询下与子行一同隐藏时间以保护标题宽度）；
   - **拖拽与菜单**：
     - fork 子行与 helper 一样不可单独拖拽，移动端不显示 `.drag-handle` 并保留等宽 `.drag-placeholder` 对齐右侧状态圆环；
     - 右键/点击 `⋯` 菜单照常提供「重命名 / 会话详情 / 关闭会话」。
3. **会话详情弹窗**：
   - 在现有「会话详情」弹窗中，当 `action.snapshot.conversationId` 非空时追加「对话 ID」一行（等宽截断 + 一键复制按钮），便于对照 Herdr；无 `conversationId` 时不显示该行。
4. **移动端 `#quick-switch`**：
   - [TerminalView.vue](file:///home/lightless/program/limpet/web/src/components/TerminalView.vue#L2515-L2525) 同步消费双轨 `branches`、`data-track`、`data-fork` 与 `branch` 图标，视觉与侧边栏保持一致。

### 4.2 Icon Rail（`56px`）

- fork 子项保留缩进与 `.rail-child` 圆角折线，并在 `data-fork="true"` 时将 `.rail-child` 边框着色为强调色、图标渲染为强调色 `branch` 图标（尺寸 `16px`–`18px` 居中，清晰可辨）；
- 悬停提示卡片继续正常展示名称、工作区、状态、命令/Harness 与相对时间。

---

## 五、边界与约束

1. **既有壳层与回归不变量（对应 `AGENTS.md`）**：
   - 保持 `heading "Limpet"`、`<aside aria-label="会话列表">`、主新建按钮无障碍名 `"新建会话"`（可见文案 `"新建"`）、`authExpired` 下的 `"刷新页面"` 与 Tailwind v4 `64rem` 桌面断点；
   - 不破坏既有进程级 `--parent` 测试断言（`data-child="true"`、`data-depth="1"`、`.tree-line` 与父 `.harness-icon` 中心对齐、`.rail-child` 可见、移动端拖父带子持久化仅包含根）。
2. **跨工作区与关闭工作区语义不变**：
   - 因 fork 森林仅在同工作区内连接，不会引入新的跨工作区挂靠；`workspaceSessionIds` 与 `POST /api/workspaces/close` 继续按每个终端自身 `workspace` key 精确匹配，`DieWithParent` 级联保护不变；关闭 fork 家族父终端不会影响其独立进程的 fork 子终端。
3. **多开、异常数据与窄栏安全**：
   - 同一 `conversationId` 在多个活终端打开时不丢行、不重复挂载子节点；
   - `parent_references` 含未知但合法的 protobuf 字段时跳过，含结构损坏、非 UUID、自引用或环路时安全降级或破环，不得崩溃或死循环；
   - 窄栏（`220px`，含 `pointer: fine` 与 `pointer: coarse`）与移动端（`375px` / `360px`）深度达到 3 级时，整行与容器满足 `scrollWidth <= clientWidth`、单行不换行、操作区零重叠、短标题完整显示、长标题正常省略且保留可读宽度。

---

## 六、非目标

1. 不实现已关闭父会话的 Ghost 占位行、已关闭分支计数汇总行或一键 Resume（留作后续按需扩展）；
2. 不在 Limpet 侧边栏或详情弹窗发起 ACP `session/fork`，也不实现悬浮 Fork Tree / Pi Tree 弹窗；
3. 不改动 `my-herdr`、`herdr-core` RPC 协议或 Limpet SQLite schema；
4. 不扩展到非 Antigravity agent 的 fork 解析（当前仅 `agy` 在本地提供 `parent_references`）；
5. 不重构 `SessionList.vue` 既有的拖拽锚点机制（拖拽沿用既有顶层根冻结与提交路径）。

---

## 七、验收标准

1. **后端单测（`go test -race -count=1 ./server`）**：
   - 覆盖 protobuf `parent_references` 解码：单级、多级祖先链保序、跳过合法未知 wire field、忽略自引用，以及「有效祖先 + 损坏直接父（或非 UUID）混存」时整链降级为空；
   - 覆盖 WAL 只读 SQLite 读取与缓存：真实临时 WAL 库（写端保持连接、禁用自动 checkpoint、主库 `.db` 属性不变仅 `-wal` 提交 `parent_references`）下一轮即可见；主 `.db` 业务内容未被修改；权限受限且缺 `-shm` 或锁忙时不写入成功缓存且静默降级、锁忙解除后可恢复；
   - 覆盖 `agy` `conversationId` 提取优先级：确切 `agy` PID 的 `/proc/<agyPid>/fd`（含多 UUID 歧义排除与严格 `<antigravityDir>` 前缀校验）> `/proc/<agyPid>/cmdline` 与 `argv`（`--conversation` / `=` / `-r` / `--resume`）> 匹配 `herdr.session_app` 的 `herdr.session_id`；非 `agy` 终端即便带有残留 `herdr.session_id` 也返回空；
   - 覆盖传输、IO 边界与时序：`GET /api/term`、WS `snapshot` 与 `status` 均一致携带或省略 `conversationId`/`forkAncestors`；`rename`/`seen`/`closeWorkspace` 不触发查库；`labels` 变更 `herdr.session_id`/`herdr.session_app` 推进 `fgObs` 防止旧列表回滚新身份；`handleList` 锁外解析且在 `StatusSeq > listVersion` 时独立于 `Cwd` 非空条件合并同 PID 身份变更；无变化不产生冗余广播。
2. **前端单测与构建（`pnpm --dir web test` & `pnpm --dir web build`）**：
   - 覆盖 `applyStatus` 退出 `agy` 后显式清除 `conversationId` 与 `forkAncestors`，以及重连首帧降序重置与补拉收敛；
   - 覆盖 `groupSessions` 全部 fork 场景：单级/多级 fork、同一组数据依次验证「直接父 P 在工作区 B（C 提升为根不跳挂到 G）」「P 关闭（C 跳级挂到 G）」「P 回到工作区 A（G → P → C）」「A/B 两组同时打开 P」、同组同 `conversationId` 多开不丢行、环路安全破环、进程级 `parent` 优先于 `forkAncestors`、同一节点下先 helper 后 fork 混排的树线衔接不断裂（`helper` 行首列 `tee` 衔接下方 `fork`，祖先列 `pipe` 使用下方 `fork` 轨色）、顶层家族按全家族最大 `lastActive` 倒序上浮、兄弟 fork 按 `created` 升序排列、拖拽冻结顶层根时新增子 fork/helper 仍挂在真实父节点下、视觉深度封顶 3 级；
   - `vue-tsc` 与 Vite 构建零报错。
3. **纯 Go 内嵌构建**：
   - `env -u PKG_CONFIG_PATH CGO_ENABLED=0 go build -tags limpet_embed -o <tmp-bin> ./server` 编译通过。
4. **隔离真实 `herdr-core` 浏览器 E2E 回归（`tests/limet-reconnect-browser-test.mjs`）**：
   - 既有全量场景（含进程级 `--parent`、跨端已读、动态 Git 工作区、极速新建、移动端拖拽、项目面板等）全绿无退化；
   - 新增 fork 双轨场景（首次启动测试 server 前即在隔离 `env` 中设置 `LIMPET_ANTIGRAVITY_DIR` 指向本轮 `LIMPET_HOME` 子目录，绝不触碰真实 `~/.gemini/antigravity-cli`；使用独立路径的 `node <tmp>/agy.js --conversation <uuid>` 常驻假进程并先经 `GET /api/term` 断言 `harness === "agy"`、`conversationId`、`forkAncestors` 与 `workspace`）：
     - 构造「父 `agy`（深度 0）→ 进程 `--parent` helper（深度 1）+ 2 个子 fork（深度 1）→ 孙 fork（深度 2）→ 曾孙 fork（深度 3）」及同工作区另一个无关顶层根；
     - 验证侧边栏顺序、强调色 fork 树线（伪元素背景与 `elbow` 边框）vs helper 细线、深度 1–3 实际增缩进边上 `branch` 图标与下级 `.tree-line` 中心对齐（误差 `< 1px`）、fork 子行行高/主文字/时间与空闲 helper 隐藏时间；
     - 验证拖拽家族根（在关闭父之前、同组存在另一顶层根时）带走整棵 fork 子树并触发 `PUT /api/order` 且仅持久化根 ID；
     - 验证关闭中间父/顶层父 `agy` 后，存活后代自动跳级挂到存活祖父或脱离为顶层；
     - 验证桌面 `220px`（`pointer: fine` 与 `pointer: coarse`）、`260px`（深/浅双主题）、`56px` Icon Rail 与移动端 `375px` / `360px`（列表 + `[id$="-quick-switch"]:popover-open`）下整行/容器 `scrollWidth <= clientWidth`、单行不换行、操作区零重叠、短标题完整显示、长标题正常省略且保留可见宽度；
     - 验证「会话详情」弹窗展示并可复制 `conversationId`。

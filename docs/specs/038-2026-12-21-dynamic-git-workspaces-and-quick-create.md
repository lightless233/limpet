# Spec 038：动态 Git 工作区与极速新建会话

- 日期：2026-12-21
- 状态：已实现（已验收提交，未执行生产上线）
- 关联与范围：
  - **前后端联动**（`server/` + `web/`），承接 [Spec 034](034-2026-12-21-herdr-core-backend-migration.md) 与 [Spec 037](037-2026-12-21-herdr-style-sidebar-and-activity-denoising.md)，正式替代 [Spec 021](021-2026-12-02-persistent-workspaces-and-close.md) 的常驻空工作区与 `/tmp` 固定临时工作区模型；
  - 继承既有壳层、树状侧边栏、官方 Herdr Harness 图标、右侧 4 类活跃状态指示、移动端右侧拖拽手柄（2A）、无父终端折叠（3B）、后端 `LastActive` 降噪（1A）与终态只读提示条契约，不触碰 `herdr-core` RPC 协议与终端重连/输入状态机。

---

## 一、目标与已确认产品决策

将侧边栏的「项目 / 工作区」从 Limpet 早期维护的常驻列表切换为对齐 Herdr 直觉的**纯动态目录分组**，消除长期残留的 0 会话空项目，并大幅缩短日常新建终端的操作路径：

1. **Git 仓库根目录归并（已确认 1A）**：每个活终端按实时工作目录归入所属工作区；在正常可识别的 Git 工作树内自动归并至当前 checkout 顶层目录（普通仓库归仓库根、linked worktree 归 worktree 自身根目录、submodule 归自身根目录），与右侧 `ProjectPanel` 的项目根目录保持一致；非 Git 目录按精确目录归组（`$HOME` 防误吞、`.git/` 内部保留原路径与不可访问目录降级见 2.1 与第三节）。
2. **顶栏 `+ 新建` 在 `~` 秒开 Shell（已确认 2B）**：点顶栏 `+ 新建`（以及 Icon Rail `+`、桌面空态「新建会话」）零弹窗直接在 `~` 启动默认 Shell 并立即接入；旁置紧凑下拉入口 `⌄` 提供 Herdr 风格的快速预设、最近目录、`hc` 模板与指定目录新建，不再要求填写会话名。
3. **`/tmp` 平权动态展示（已确认 3A）**：取消固定沉底的「临时工作区」常驻占位；`/tmp` 与其他目录一致，无活会话时隐藏，有活会话时显示为 `tmp`（保留红色方块区分），按活动时间自然排序并支持拖拽排序。
4. **工作区行内 `+` 轻菜单（已确认 A）**：点击任意工作区行内 `+` 弹出带官方 Herdr 图标的紧凑菜单（`Shell`、`agy`、`Codex` 及可选 `hc` 模板），点选预设即在该工作区根目录一步秒开、零表单。

---

## 二、核心行为与跨组件契约

### 2.1 动态工作区归属规则（单一事实源）

后端作为工作区归属的单一事实源，对每个活终端的实时目录（`foreground.cwd` 优先，缺省回退初始 `cwd`）以及新建请求的目录按以下顺序计算规范化 `workspace` key：

1. **路径与符号链接规范化**：清洗路径并展开 `~/`；空路径或清洗后等于 `$HOME` 时，规范 key 为 `""`（侧边栏展示为 `~`）。对于可访问目录，先统一以 `filepath.EvalSymlinks` 解析真实路径（`$HOME` 同步以 `filepath.EvalSymlinks` 规范化），再做 `$HOME` 边界判断与 Git 根探测，确保符号链接入口与 Linux `/proc/<pid>/cwd` 及 `ProjectPanel` 的工作区归属完全一致；终端对象的 `cwd` 字段仍保留精确展示路径。
2. **目录存在性与 `$HOME` 防误吞边界**：
   - 进入向上 `.git` 探测前，先确认目标目录本身存在且为可访问目录（`os.Stat`），避免已删除子目录被仍存在的祖先仓库吸收，也避免把某层缺少 `.git` 误判为目录消失；目录不存在或无权限时直接回退语法规范化后的原路径。
   - 当真实目录等于规范化 `$HOME` 时直接返回 `""`，**不向上探测 `$HOME/.git`**；对 `$HOME` 之下的子目录向上查找 `.git` 时，必须在 `$HOME` 之前停止，防止用户主目录 dotfiles 仓库将所有非 Git 项目误并入 `~`。
3. **Git 顶层归并（纯文件系统探测）**：从规范绝对目录向上逐级检查 `.git` 目录或常规 `.git` 文件（覆盖普通仓库、linked worktree 各自独立根目录与 submodule 根目录），命中首个即作为工作区根目录；若当前路径本身位于某个 `.git` 目录内部（任一路径段为 `.git`），视为非工作树，直接保留当前目录。
4. **展示格式统一**：归并后的目录按 `displayCwd` 规约为 `~/...`（位于规范化 `$HOME/` 下）或干净绝对路径（如 `/tmp`、`/tmp/demo`、`/opt/limpet`）。**不再将 `/tmp/*` 折叠为 `/tmp`**。
5. **标题、颜色与重名消歧**：
   - `""` 固定显示为 `~`；
   - 其余工作区默认取末级目录名（如 `/tmp` 显示为 `tmp`、`~/program/limpet` 显示为 `limpet`）；
   - 重名消歧覆盖所有非主目录工作区（包括 `/tmp`，例如 `/tmp` 与 `~/foo/tmp` 同存时自动消歧）；若存在字面名为 `~` 的真实子目录（如 `~/foo/~`），必须带父级消歧以免与主目录 `""`（`~`）重名；
   - 工作区色块继续按完整规范 `key` 计算（`"/tmp"` 保持红色 `#dc2626`）。
6. **子终端归属**：父终端在线时，子终端在侧边栏树、Icon Rail 与 `#quick-switch` 中继续紧跟根父终端所在工作区展示；关闭工作区的目标匹配仍按每个终端自身 `workspace` key 计算并保留跨工作区 `DieWithParent` 级联保护。

### 2.2 实时归组、增量事件与并发时序保护

- **结构体单一声明（防止 Go 嵌入字段遮蔽）**：`Cwd`、`Cmd` 与 `Workspace` 仅声明在嵌入结构体 `eventStatus` 中，外层 `sessionView` 不再重复声明同名字段，确保 `GET /api/term`、`/api/ws/events` `snapshot` 与 `status` 三条路径字段完全一致；其中 `workspace` 的 JSON 序列化**不得省略空串 `""`**，保证从项目目录 `cd ~` 回到主目录时能准确回迁。
- **独立观测顺序保护（防旧列表、并发乱序列表与 `missed`/对账快照下的 ABA 回滚）**：
  - 列表与前景的新旧顺序必须**独立于展示值变化（`StatusSeq`）**：在 `manager` 内维护单调递增的内部观测序号 `obsSeq`（不暴露到 JSON/WS，也不因等值更新触发广播），每个会话记录已采纳的最新观测序号 `fgObs`：
    - `handleList` 发起前在 `m.mu` 下分配请求序号 `reqObs = ++m.obsSeq`（同时记录 `listVersion = m.version` 与 `removedVersion = m.removedVersion`）；
    - `m.snapshot`（含初始连接与 `missed` 对账快照）分配 `snapObs = ++m.obsSeq`，对快照中所有活终端更新 `s.fgObs = snapObs`（即使内容与缓存完全等值、未推进 `StatusSeq` 也更新）；
    - `m.change` 处理 `created`、`restarted`、`foreground` 事件时分配 `evObs = ++m.obsSeq`，更新 `s.fgObs = evObs`（即使内容等值也更新）；纯 `status` / `labels` / `turn` / `title` / `size` / `keep` 事件不更新 `s.fgObs`。
  - `handleList` 拿到响应并在锁外完成各终端 `workspace` 解析后，入锁按序判定：
    1. 若 `removed && s == nil`，跳过（不复活已结束会话）；
    2. **先检查观测顺序（不以 `StatusSeq` 推进为前提）**：若 `s != nil && reqObs < s.fgObs`，直接丢弃该旧列表记录（既不整条覆盖、也不合并 `Foreground.Cwd`、也不广播），直接返回当前 `s.view`；
    3. 否则若 `s != nil && s.view.StatusSeq > listVersion`（仅被非前景事件推进），保留较新状态字段；仅当 `t.Foreground.PID == s.term.Foreground.PID && t.Foreground.Cwd != ""` 时合并 `t.Foreground.Cwd`（即使等值也不触发额外广播），并在该分支记录 `s.fgObs = reqObs` 以作废更早发起的旧列表；
    4. 否则执行整条更新 `updateLocked(t, true)` 并记录 `s.fgObs = reqObs`（即使内容与缓存相同、未广播也更新内部 `s.fgObs`，从而作废更早发起的并发旧列表）。
  - 重复相同的 `GET /api/term` 结果不触发无变化广播；`manager.change` 仅在 `cwd` 实际变化时重探路径，避免持全局锁反复访问文件系统。
- **前端增量合并与首帧保护**：
  - 消费 WS `snapshot`/`status` 的 `cwd`、`workspace`（用属性存在性或 `!== undefined` 判定，允许 `""`，缺失可选字段不显式写 `undefined` 覆盖行值）与 `cmd`，自动迁移会话分组并更新 `HarnessIcon`，原空组自动消失；
  - 保留 WS 首帧对网关重启低序号的重置语义；若连接首帧 `snapshot` 实际导致某会话 `statusSeq` 回退到低于较新已完成的 `GET /api/term`，立即触发一次静默权威刷新以纠偏。

### 2.3 彻底移除常驻空工作区与存储演进

- **SQLite Schema 迁移（`PRAGMA user_version: 3 → 4`）**：
  - 保留既有历史迁移脚本，追加 `3 → 4` 执行 `DROP TABLE IF EXISTS open_workspaces;`；
  - 开库核心表完整性校验更新为 5 张表（`session_names`、`settings`、`workspace_order`、`session_order`、`store_meta`）；
  - 新建会话仅在显式提供自定义名称时写入 `session_names`，不再登记工作区。
- **HTTP API 调整**：
  - **移除 `GET /api/workspaces/open`**（客户端不再拉取常驻空工作区，彻底消除与外部 `hc` 目录折叠状态的加载竞态）；
  - **保留 `GET /api/workspaces`**：
    - 从 `herdr-core` 全部终端（live + finished）提取目录：活终端取实时 `foreground.cwd`（缺省取启动 `cwd`）；因上游 `herdr-core` 在会话 `finish` 时清空 `foreground`（且 `last_cwd` 为私有字段），已结束终端明确取其启动 `cwd`；
    - 对每个终端先验证其原始目录仍在磁盘上存在且为目录，再应用 2.1 的规范化与 Git 根归并（防止已删除子目录被仍存在的祖先仓库吸收），排除 `""`（`~`）后按各工作区可用时间戳最大值（`StatusMS` / `CreatedMS` 等）倒序去重返回 `[]string`；
  - **保留 `GET/PUT /api/order`**：取消对 `"/tmp"` 的过滤限制，允许 `"/tmp"` 与其他目录一样参与 `workspaces` 手动排序；
  - **简化 `POST /api/workspaces/close`**：
    - 请求入参 `key` 仅做语法清洗（展开 `~/`、`filepath.Clean`、不反解符号链接，不强制目录磁盘存在、不折叠 `/tmp/*`），防止目录改链把关闭请求误解释到另一工作区；
    - `POST /api/term` 的并发预占 `pendingWorkspaces` 与 `POST /api/workspaces/close` 的活终端匹配均使用 2.1 同一套符号链接规范化 + Git 根归属函数（即使经符号链接或在仓库子目录并发启动新会话也能命中父仓库根的 `409 Conflict` 保护）；
    - 首次 `kill` 前继续校验首轮列表中的所有目标活终端均在 `expectedSessionIds` 内（`actual ⊆ expected`，首轮发现任何未确认的新增/替换会话即返回 `409 Conflict` 且零终止）与跨工作区 `DieWithParent` 级联保护（首轮命中返回 `409 Conflict` 且零终止）；首轮校验后在途新加入的并发会话由后置复查返回 `409` 并保留 `closedIds` 部分关闭对账。结合前端打开弹窗时冻结目标集并在漂移时失效（见 2.4），既 100% 阻断「同数静默换人」，又允许在点确认后的网络传输窗口内已自然退出的目标不触发无谓 `409`；
    - 关闭全部目标会话后，在事务内清理 `workspace_order` 与 `session_order` 中该 `key` 的残留（对 `/tmp` 与普通目录一视同仁），返回 `{ key, closedIds, removed: true }`（不再返回 `workspaces` 列表）；前端成功后同步清理本地折叠态与本地 `order` 中该 `key` 并作废在途旧 `GET /api/order`。
- **侧边栏三端视图统一**：展开态侧边栏、56px Icon Rail 与移动端 `#quick-switch` 共用同一份纯活跃工作区分组逻辑；无任何活会话时侧边栏直接展示「还没有会话」（不再显示空的「临时工作区」）。

### 2.4 新建入口、防重协调与工作区操作交互（2B + A）

1. **统一创建协调与未送达弹窗保护**：
   - 顶栏主按钮、顶栏 `⌄` 下拉项、Icon Rail `+`、桌面空态「新建会话」、工作区行内 `+` 菜单与「指定目录新建…」表单全部收口由 `SessionList` 统一管理在途创建状态；
   - 主目录在内部防重与锁表中使用同一规范 key（`""` 与 `"~"` 归为同一 key，请求发包时统一传 `cwd: "~"`）；
   - 普通创建请求成功调用 `openCreated` 时，**仅当本次响应包含未送达首条任务时才更新 `delivery` 并打开「初始任务未送达」弹窗**（关闭时由弹窗自身 `@close` 清理）；若「初始任务未送达」弹窗当前已打开，并发完成的其他普通创建请求**绝不得清空或覆写 `delivery`**，避免弹窗内容被掏空、丢失原任务文本与复制入口。
2. **顶栏组合新建按钮 `[ + 新建 | ⌄ ]`**（`authExpired` 时隐藏）：
   - **左半主按钮**：保持精确无障碍名 `aria-label="新建会话"`（可见文案 `+ 新建`）；点击**不弹窗，直接 `POST /api/term { cwd: "~", preset: "shell" }` 在 `~` 秒开默认 Shell 并立即接入终端**；请求在途时显示轻加载态并禁止重复提交，失败在侧边栏顶部错误区提示。
   - **右半下拉触发器**：`aria-label="更多新建选项"`，点击展开共享 popover 菜单并采用**独立于工作区的菜单目标类型**（不依赖 `~` 分组当前存在与否；异步拉取历史目录与模板仅在当前该次菜单仍打开时更新并重定位，支持 Escape 回焦）：
     - **在 `~` 启动**：带官方 `HarnessIcon` 的 `Shell`（显式映射 `'shell'` 图标而非 `'program'`）、`agy`、`Codex`（点选即在 `~` 秒开，零弹窗）；
     - **最近目录**：最多展示 5 条（打开菜单时静默刷新 `GET /api/workspaces`），点选即在该目录秒开 Shell；
     - **`hc 模板`**（仅当本机存在模板时显示）：点选进入精简弹窗，预选该模板以便填写可选初始任务与目录；
     - **`指定目录新建…`**：打开精简新建弹窗（预设/模板选择 + 模板可选初始任务 + 工作目录输入 + 目录选择器 + 历史目录 chips），**移除「会话名」输入框**（默认自动标题；创建后仍可通过会话菜单「重命名」改名）。
   - **窄栏与粗指针像素预算**：在 `220px` 桌面最窄栏下，对窄容器单独压缩顶栏间距与组合主按钮横向内边距，确保 `pointer: fine` 与 `pointer: coarse` 下 `Limpet` 标题保留可读宽度且全员单行不换行、无横向溢出、无重叠；移动端（`pointer: coarse`，含 `375px` / `360px`）组合按钮两半以清晰分隔线区分，下拉触发器 `⌄` 宽度 `>= 32px` 且高度满足触控热区。
3. **Icon Rail `+` 与桌面空态页「新建会话」**：均通过 `SessionList` 暴露的统一快捷新建入口执行「在 `~` 秒开 Shell」，共享防重与错误展示。
4. **工作区行内 `+` 按钮（已确认 A）**：
   - 悬停（桌面）或常驻（移动端）显示，点击展开紧凑菜单：带官方 `HarnessIcon` 的 `Shell`（显式 `'shell'` 图标）、`agy`、`Codex`（点击即在该工作区根目录一步秒开，零弹窗）；若本机存在 `hc` 模板则附模板分组（点选带入当前工作区目录与该模板进入精简弹窗以填写可选初始任务）。不再展示冗余的「自定义新建…」。
5. **工作区行内 `⋯` 按钮、拖拽与安全关闭确认**：
   - 所有工作区（含 `tmp` 与 `~`）统一起用桌面整行拖拽（移除 `/tmp` 排除与末尾索引偏移，全组冻结）、移动端右侧 `.drag-handle` 与 `⋯` 操作菜单；
   - `⋯` 菜单统一展示 **「关闭全部会话」**，打开二次确认弹窗时**冻结当前实际目标会话 ID 集合 `expectedIds`**（按冻结集计算展示数量，而非提交时重算）：
     - 若目标集中包含因根父终端在别组而挂在其他工作区展示的子终端，在弹窗中明示这些挂靠目标，并注明仅随父终端在本组展示的异组子终端不属于本次关闭目标；
     - 弹窗打开期间实时比对当前工作区目标集与冻结集：一旦发生会话移入、移出、替换或分组消失，立即令当前确认提交按钮失效并给出明确变动提示（分组仍在时提供刷新为最新目标集后重新确认，分组已空时仅允许关闭弹窗），提交时发送已确认的冻结 `expectedIds`。

---

## 三、边界与约束

1. **安全与信任边界不变**：`v.Harness` 保持仅由 `/proc` 进程树决定（仅 `agy` / `codex`），`status.app` 仅作前端图标显示，`POST /api/term` 的 `name` 参数后端仍保留合法性校验兼容 API 直接调用方。
2. **目录不存在或权限受限时的降级**：探测前先验原目录存在，向上探测 `.git` 遇权限错误或目录消失时静默停止，退回语法规范化后的原 `cwd`，不得导致 `GET /api/term` 报错或阻塞；空 `cwd` 在关闭路径仍保留无法确认保护（`503`）。
3. **折叠状态健壮性**：`limpet.collapsed-workspaces` 继续按 `workspace` key 持久化，保留「展开/收起全部工作区」按钮与切到活跃会话自动展开目标工作区；工作区因 `cd` 或会话退出暂时消失时不误报错误，任意工作区（含 `/tmp`）被手动「关闭全部会话」成功后清理其折叠记录。
4. **壳层与既有回归约束**：保持 `heading "Limpet"`、`<aside aria-label="会话列表">`、主新建按钮精确无障碍名 `"新建会话"`、`authExpired` 下的 `"刷新页面"` 与 Tailwind v4 `64rem` 桌面断点。

---

## 四、非目标

1. 不在侧边栏读取或展示 Git 分支名、ahead/behind 计数，也不新增 Git worktree 创建/删除弹窗；
2. 不依赖或读写 `herdr-app` 桌面端本地布局文件（`spaces` / `herdr.space`）；
3. 不改变 `ProjectPanel` 的文件浏览/Diff 契约（含其针对错误仓库的报错语义）、终端重连协议或 Chat 模式范围（留待 Spec 035–036）。

---

## 五、验收标准

1. **后端单测（`go test -race -count=1 ./server`）**：
   - 覆盖 Git 根归并全部边界：普通仓库子目录归并仓库根、linked worktree 与 submodule 子目录归并各自根、符号链接指向仓库子目录解析真实路径并归并仓库根、非 Git 目录保留精确目录、`/tmp` 与 `/tmp/sub` 不再折叠、`~` 与 `~/non-git` 不被 `$HOME/.git` 误吞、`.git/` 内部路径不越级归并、已删/不可访问目录不报错且不被祖先仓库吸收；
   - 覆盖 `handleList` 独立观测顺序保护：同 PID 旧列表晚到不回滚 `foreground` 更新的新目录、纯 `status` 抢先仍可按同 PID 且非空 `cwd` 合并静默 `cd`、缓存 `A` 下旧列表 `B` 延迟且较新等值列表 `A` 或 `missed`+`snapshot(A)` 先到时最终 `GET` 与 WS 均不回退到 `B`、并发列表与重复相同列表不额外广播；
   - 覆盖 SQLite 真实旧表升级：从历史迁移前缀构建带 `legacy_json_migrated=1` 的真实 v2（升级验证新建 `session_names`、删除 `open_workspaces` 并保留排序/设置/元信息）与 v3 旧库（升级验证删除 `open_workspaces` 并完整保留已有 `session_names`、排序、设置与元信息）；
   - 覆盖 `GET /api/term`、WS `snapshot` 与 WS `status` 三处序列化均包含非空 `cwd`/`cmd`/`workspace` 及回迁 `~` 的空串 `"workspace":""`（验证无嵌入字段遮蔽）；
   - 覆盖 `GET /api/workspaces` 基于 `herdr-core` 历史（含已结束会话回退启动目录、已删子目录排除、最大时间戳排序与 Git 根去重）、`GET /api/workspaces/open` 已移除、`GET/PUT /api/order` 保留 `"/tmp"` 排序；
   - 覆盖 `POST /api/workspaces/close`：按 Git 根匹配子目录活终端、符号链接挂起 `terminal.run` 时关闭父仓库返回 `409` 且零 `kill`、入参 `key` 仅做语法清洗、保留 `actual ⊆ expected`（含同数换人拦截）与跨工作区 `DieWithParent` 冲突保护。
2. **前端单测与构建（`pnpm --dir web test` & `pnpm --dir web build`）**：
   - 覆盖纯动态分组（无空工作区、无常驻临时工作区）、`workspace` 字段优先于 `cwd`、`~` 显示名与字面 `~` 目录消歧、`/tmp` 参与同名消歧与红色色块、全组拖拽冻结与自由排序、WS 增量 `cwd`/`workspace`/`cmd`（含回迁 `""` 且不以 `undefined` 覆盖行值）及首帧降序补权威刷新、关闭工作区后立即同步清本地排序与折叠且作废旧 `GET /api/order`、Shell 图标显式映射 `'shell'`；TypeScript 校验与 Vite 构建零报错。
3. **纯 Go 内嵌构建**：
   - `env -u PKG_CONFIG_PATH CGO_ENABLED=0 go build -tags limpet_embed -o <tmp-bin> ./server` 编译通过。
4. **隔离真实 `herdr-core` 浏览器 E2E 回归（`tests/limet-reconnect-browser-test.mjs`）**：
   - 既有核心终端/重连/移动端/项目面板场景全绿；
   - 验证点顶栏 `+ 新建`、Icon Rail `+` 与桌面空态「新建会话」**零弹窗在 `~` 秒开 Shell 并接入**；在终端内 `cd` 进入独立 Git 仓库子目录后，**不依赖额外主动 `GET /api/term`** 即由 WS 实时归并到仓库根分组且原空 `~` 消失；退出末会话后对应工作区自动消失；
   - 验证并发创建防重与保护：主目录行与顶栏跨入口连点不重复建、延迟响应与并发快建不清空已打开的「初始任务未送达」弹窗及原文；
   - 验证关闭工作区确认冻结：弹窗停留期间目标同数换人或变化时确认失效/拦截、父子跨组归属明示、分组消失时正确收敛；
   - 验证顶栏下拉 `⌄` 菜单在 0 会话/无模板/加载失败下均可用且 Escape 回焦，包含带正确 Shell/Harness 图标的快速预设、最近目录（点选直开）、`hc` 模板与「指定目录新建…」（弹窗无会话名输入，仍支持选目录与模板初始任务）；
   - 验证工作区行内 `+` 菜单展示带官方图标的预设与模板、点选即在该工作区根目录一步创建；
   - 验证显式创建的 `cwd=/tmp` 受控终端显示为 `tmp`（红块），无会话时不占位，且在移动端/桌面端支持拖拽排序与 `⋯ → 关闭全部会话`；
   - 验证桌面 `220px` 最窄栏（`pointer: fine` 与 `pointer: coarse`）及移动端 `375px` / `360px` 顶栏组合按钮 `[ + 新建 | ⌄ ]` 与工作区行无换行、无横向溢出、无相邻元素挤压与重叠。

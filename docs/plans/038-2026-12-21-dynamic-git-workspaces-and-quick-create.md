# Plan 038：动态 Git 工作区与极速新建会话实施计划

- 日期：2026-12-21
- 对应规格：[Spec 038](../specs/038-2026-12-21-dynamic-git-workspaces-and-quick-create.md)
- 执行方式：4 个顺序衔接、每单元独立可编译可验证的工程单元（后端单一事实源与迁移 → 前端状态层/分组迁移与消费者收口 → 极速新建与安全关闭菜单 UI → 隔离 E2E 回归与视觉验收），先做减法清掉 `open_workspaces` 与 `/tmp` 特判，再接入新行为。

---

## 单元 1：后端动态 Git 工作区、Schema 迁移与实时事件同步

- **目标**：建立基于符号链接规范化与 Git 顶层的单一工作区归属源，修复旧列表回滚新目录竞态，移除 `open_workspaces` 常驻表与 `/api/workspaces/open`，取消 `/tmp` 排序与路径折叠特判，并将 `cwd` / `workspace` / `cmd` 纳入 WS 增量推送。
- **涉及范围**：`server/workspaces.go`、`server/projection.go`、`server/events.go`、`server/handlers.go`、`server/store.go`、`server/order.go`、`server/manager.go`、`server/main.go` 及 `server/*_test.go`。
- **关键变更与边界**：
  1. **单一路径与 Git 根归属**：实现统一的 `resolveWorkspaceKey(raw, home)`：对可访问路径先验证目录存在并用 `filepath.EvalSymlinks` 解析真实路径（`$HOME` 同步规范化），再做 `$HOME` 边界截断与向上 `.git` 探测（覆盖 `.git` 目录与 worktree/submodule `.git` 文件；路径位于 `.git/` 内部时保留原路径；不可访问或不存在时静默回退语法清洗路径），同时去掉 `/tmp/* → /tmp` 强制折叠。另提供仅做语法清洗的关闭入参归一化，避免符号链接目标变更误关别组。
  2. **结构体无遮蔽与独立观测顺序保护**：将 `Cwd`、`Cmd`、`Workspace` 仅声明在嵌入的 `eventStatus` 中（移除 `sessionView` 重复字段，且 `workspace` 不含 `omitempty`），确保 `GET /api/term`、WS `snapshot` 与 WS `status` 输出一致。在 `manager` 增加独立于展示版本号 `m.version` 的单调观测序号 `m.obsSeq`，在 `liveSession` 记录 `fgObs`：`handleList` 发起前分配 `reqObs`、`m.snapshot` 与 `m.change`（`created`/`restarted`/`foreground`）均递增并更新 `fgObs`（等值也更新，不触发广播）；`handleList` 入锁先判 `reqObs < s.fgObs` 直接丢弃旧结果，再在 `s.view.StatusSeq > listVersion` 分支保留「同 PID 且 `t.Foreground.Cwd != ""`」条件合并静默 `cd` 并记录 `s.fgObs = reqObs`（即使无非空 `cwd` 或等值也更新以作废更早旧列表），整条更新分支无论是否等值均记录 `s.fgObs = reqObs`。同时在 `handleList` 持锁前完成工作区路径解析、`manager.change` 仅在 `cwd` 变化时重探。
  3. **SQLite 迁移与存储测试修复**：保留历史迁移并追加 `3 → 4` 执行 `DROP TABLE IF EXISTS open_workspaces;`，核心表校验更新为 5 张表，移除 `openWorkspaces` 内存态、`loadOpenWorkspaces` 与 `GET /api/workspaces/open`。更新 `server/store_test.go` 使用历史迁移前缀构造带 `legacy_json_migrated=1` 的真实 v2（验证建 `session_names`、删 `open_workspaces`、保排序/设置）与 v3 旧库（验证删 `open_workspaces`、保已有 `session_names` 与排序/设置）；同步更新 `server/order_test.go` 与 `server/workspaces_test.go`。
  4. **最近目录、排序与关闭工作区**：`GET /api/workspaces` 基于 `herdr-core` 全量终端（live 取实时目录、finished 取启动目录），先验原目录存在再归并 Git 根、排除 `~` 并按最大可用时间戳倒序去重；`normalizeSessionOrder` 放开 `"/tmp"`；`POST /api/term` 的 `pendingWorkspaces` 与 `POST /api/workspaces/close` 共用 `resolveWorkspaceKey`，保留 `actual ⊆ expected` 校验、跨工作区 `DieWithParent` 冲突拦截与后置 `409` 的 `closedIds` 部分关闭对账，并对所有工作区统一清理排序残留。
- **完成证据**：`go test -race -count=1 ./server` 全部通过，覆盖全部 Git 根与符号链接边界、同 PID 旧列表晚到不回滚、缓存 `A` 下旧列表 `B` 延迟而较新等值 `A` 或 `missed`/`snapshot(A)` 先到时 GET 与 WS 均不回退 `B`、纯 `status` 抢先仍保留同 PID 非空 `cwd` 静默合并、重复相同列表不广播、真实 v2/v3→v4 升级、GET/snapshot/status 字段非空与 `""` 回迁、finished 回退启动目录与已删子目录排除、`/tmp` 排序，以及符号链接挂起 `terminal.run` 时关闭父仓库返回 `409` 且零 `kill`。

---

## 单元 2：前端状态层、纯动态分组与既有消费者同步迁移

- **目标**：彻底移除前端 `openWorkspaces`、`TEMP_WORKSPACE_KEY` 与空工作区特判，**同步迁移全部消费者（含 `SessionList.vue`、`App.vue`、`TerminalView.vue`）保持本单元编译全绿**，并补齐拖拽末尾指示器、全组冻结与关闭清理。
- **依赖**：单元 1 的后端契约就绪。
- **涉及范围**：`web/src/attention.ts`、`web/src/sessions.ts`、`web/src/sidebar-layout.ts`、`web/src/App.vue`、`web/src/components/TerminalView.vue`、`web/src/components/SessionList.vue`、`web/tests/session-status.test.mjs`、`web/tests/sidebar-layout.test.mjs`。
- **关键变更与边界**：
  1. **WS 增量消费与首帧保护**：`SessionStatus` / `StatusItem` 接入 `cwd`、`workspace`、`cmd`；`applyStatus` 保留 `workspace: ""` 且不因缺字段写入 `undefined` 覆盖行值；保留首帧网关重启低序号语义，并在首帧实际把 `statusSeq` 降序覆盖较新已完成的 `GET /api/term` 时触发一次静默权威刷新。
  2. **精简 store 与关闭后本地一致性**：删除 `openWorkspaces`、`loadOpenWorkspaces`、`workspaceActivityFloors` 与 `TEMP_WORKSPACE_KEY`；`normalizeOrder` 允许 `"/tmp"`；`closeWorkspace` 成功后立即同步从本地 `order`（`workspaces` 与 `sessions`）剔除该 `key`、对所有 `key`（含 `/tmp`）清除折叠态，并作废在途旧 `GET /api/order` 以防关闭后立刻拖另一组时写回已关 `key`。
  3. **纯动态分组、消歧与全组拖拽**：`groupSessions` 删除空工作区与 `/tmp` 沉底特判，拖拽冻结覆盖全部组；`groupSessions` 与 `workspaceSessionIds` 共用 `session.workspace ?? workspaceKey(session.cwd)`（后者严格按每个终端自身键匹配，不取父树展示项）；保留 `""` 显示 `~`、让 `/tmp` 参与同名消歧并消歧字面名为 `~` 的真实目录、`workspaceColor` 继续按完整 `key` 判定；同步移除 `SessionList.vue` 中所有旧导入、`/tmp` 拖拽过滤与末行 `- 1` 偏移（末尾提示改为 `index >= total` 与 `i === total - 1`）；在 `sidebar-layout.ts` 补齐显式 `'shell'` 图标映射（不再回落 `'program'`）。
- **完成证据**：`pnpm --dir web test` 与 `pnpm --dir web build`（含 `vue-tsc`）全部通过，覆盖纯动态分组、`/tmp` 与字面 `~` 消歧、WS `cd` 换组与 `""` 回迁、首帧降序刷新、关闭后立刻拖另一组及 Shell 图标映射单测。

---

## 单元 3：极速新建交互、安全关闭确认与工作区菜单重构

- **目标**：落地 2B 顶栏 `[ + 新建 | ⌄ ]` 组合按钮、统一创建防重与未送达弹窗保护、工作区行内 `+` 图标菜单（A）、冻结目标集的「关闭全部会话」弹窗，以及窄栏粗指针布局校准。
- **依赖**：单元 2 的精简 store 与迁移后的 `SessionList.vue` 就绪。
- **涉及范围**：`web/src/components/SessionList.vue`、`web/src/App.vue`、`web/src/style.css`。
- **关键变更与边界**：
  1. **统一创建协调与未送达弹窗保护**：由 `SessionList` 统一管理所有入口（顶栏主按钮、顶栏 `⌄` 下拉、Icon Rail `+`、桌面空态经 exposed `quickCreate`、工作区 `+` 菜单与精简弹窗）的在途状态，主目录内部防重统一归一（`""` 与 `"~"` 共用同一 key，发包转 `"~"`）；`openCreated` 仅在本次响应存在未送达任务时设置 `delivery`，并发普通成功响应绝不清空或覆盖已打开的「初始任务未送达」弹窗。
  2. **顶栏 `[ + 新建 | ⌄ ]` 与独立菜单宿主**：左半保持精确 `aria-label="新建会话"` 直接在 `~` 秒开 Shell；右半 `aria-label="更多新建选项"` 使用独立 `menuTarget.kind = 'header-create'`（不依赖 `menuGroup` 存在），异步历史与模板仅更新仍打开的当次菜单并重新定位，保留焦点与 Escape 回焦；菜单依次展示「在 `~` 启动」（显式 `'shell'` / `agy` / `Codex` 官方图标）、「最近目录」（最多 5 条，点选直开）、可选「`hc 模板`」及「指定目录新建…」（弹窗移除「会话名」输入框）。
  3. **工作区行内 `+` 与冻结目标的安全关闭弹窗**：行内 `+` 菜单展示带官方图标的 `Shell`/`agy`/`Codex` 与可选 `hc 模板`（移除「自定义新建…」）；`⋯ → 关闭全部会话` 打开弹窗时冻结 `expectedIds`，按冻结集显示数量、明示跨组挂靠目标与不含仅随父展示的异组子项，目标集变动或分组消失时立即使确认失效并引导刷新重确认/关闭。
  4. **窄栏与移动端像素预算**：针对 `220px` 侧栏（含 `pointer: coarse`）压缩顶栏动作区间距与主按钮横向内边距，保证 `Limpet` 标题有可读空间、全员单行不换行/无横向溢出/无重叠，同时保持粗指针 `>= 32px` 触控热区。
- **完成证据**：`pnpm --dir web test`、`pnpm --dir web build`（含 `vue-tsc`）与内嵌 Go 二进制构建均零报错通过。

---

## 单元 4：隔离真实 `herdr-core` E2E 回归与视觉验收

- **目标**：将既有 E2E 夹具迁移到真实动态分组并补充 Spec 038 全链路回归，用实机 DOM 量化断言与截图核验窄栏、粗指针、浅深色与移动端效果。
- **依赖**：单元 1–3 完成。
- **涉及范围**：`tests/limet-reconnect-browser-test.mjs`（严格使用 `LIMPET_HOME="$HOME/.limpet-dev"` 隔离实例与临时 `-o` 内嵌二进制）。
- **验收要点**：
  1. **动态分组与 WS 实时归组**：端到端验证顶栏 `+ 新建`、Icon Rail `+` 与桌面空态按钮（区分侧栏与 `<main>` 同名按钮，保持 `"新建会话"`）零弹窗在 `~` 秒开 Shell；在终端内 `cd` 到独立 Git 仓库子目录后，**暂缓 `cd` 后的 `GET /api/term` 自动轮询并直接核对 WS 增量**，验证无需轮询兜底即实时归入仓库根且原空 `~` 消失；退出末会话后分组自动消失；显式创建 `cwd=/tmp` 受控终端（替代原 `/tmp/lt-*` 折叠夹具）验证红块 `tmp`、拖拽与关闭，模板场景单独准备目标组并按返回 ID 清理（0 会话与无模板场景在创建 `control`/模板前或独立隔离阶段验收）。
  2. **菜单、并发防重与安全关闭**：覆盖顶栏 `⌄` 菜单在 0 会话/无模板/加载失败/Escape 回焦下的表现、最近目录直开与精简弹窗（无会话名框）；覆盖延迟响应、主目录跨入口连点防重及并发快建不清空未送达弹窗原文；覆盖关闭工作区弹窗期间同数换人失效/拦截、父子跨组与分组消失场景。
  3. **视口与粗指针 DOM 量化验收**：覆盖桌面 `220px`（`pointer: fine` 与 `pointer: coarse`）与移动端 `375px`/`360px` 下顶栏 `[ + 新建 | ⌄ ]` 及工作区行的 `getBoundingClientRect()`、无重叠、`scrollWidth <= clientWidth`、单行不换行与垂直居中，并人工复核刷新后的浅深色关键截图。
  4. **最终验证命令**：全量运行 `go test -race -count=1 ./server`、`pnpm --dir web test`、`pnpm --dir web build`、`env -u PKG_CONFIG_PATH CGO_ENABLED=0 go build -tags limpet_embed -o "$PWD/.runtime/limpet-038-test" ./server` 与完整浏览器 E2E 套件（结束后清理临时产物与测试会话）。

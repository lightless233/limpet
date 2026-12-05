# Plan 028：项目文件只读浏览、Git Diff 审阅与终端路径跳转

- **对应 Spec**：[Spec 028](../specs/028-2026-12-05-project-files-and-git-diff.md)
- **日期**：2026-12-05
- **范围**：跨层改动 `server/`（worker PID 记录、按需 `/proc` 实时 `cwd` 探测、项目边界校验与只读文件/Git/路径解析 HTTP API）与 `web/`（轻量高亮/Markdown/Diff 渲染、桌面三栏可调宽面板与移动全屏抽屉、终端 `ILinkProvider` 路径点击与移动端胶囊交互）；不动 worker 二进制协议、SQLite schema、`tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，严禁触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4 → 单元 5` 顺序推进：
1. 先在后端落地会话实时 `cwd` / 项目根锚定、路径与 symlink 越界防护，以及只读目录/文件/raw 流/路径解析 API 并跑通 Go 竞态单测（单元 1）；
2. 再在同一项目锚定与安全边界之上落地只读 Git 状态、最近 Commit 与单文件 Diff API 并跑通全量 Go 竞态单测（单元 2）；
3. 然后在前端引入轻量渲染依赖，落地纯逻辑解析模块与独立 `ProjectPanel` 审阅组件并跑通前端单测（单元 3）；
4. 再完成 `App.vue` 桌面三栏/移动抽屉历史栈集成与 `TerminalView.vue` 顶栏按钮、xterm `ILinkProvider` 及移动端浮条联动并跑通前端构建（单元 4）；
5. 最后构建内嵌前端单二进制，在独立临时 `LIMPET_HOME` 完成全套 Playwright 专项 E2E 验收（含 375px / 1024px 量化布局断言、XSS 清洗、symlink 越界、shell `cd` 跟随、终端路径跳转）与 `S1–S10` 回归并严格清理（单元 5）。

---

### 单元 1：后端项目锚定、实时 CWD 探测与只读文件 / 路径解析 API

- **目标**：
  1. 在 `server/manager.go` 为 `workerHandle` 补充记录 `pid int`（在创建、发现、巡检握手取得 `handshakeAck.PID` 时填充，不改动 worker 协议）；
  2. 实现会话 `effectiveCwd` 与 `projectRoot` 解析：活跃会话按需读取 `/proc/<worker_pid>/task/<worker_pid>/children`，筛选 `sid == child_pid && tty_nr != 0`（多候选取最早 `starttime`）的 PTY 根子进程并读取 `/proc/<child>/cwd`，任何失败或已结束会话平滑回退到 `reg.Cwd`；再以 `git -C <realCwd> rev-parse --show-toplevel`（`GIT_OPTIONAL_LOCKS=0`、超时 3s）锚定 `projectRoot` 与 `initialDir`；
  3. 落地统一路径越界与 symlink 防护（词法校验 + `filepath.EvalSymlinks` + `filepath.Rel` 边界核对），注册并实现以下纯 `GET` 路由（见 `server/main.go`）：
     - `GET /api/term/{id}/project`
     - `GET /api/term/{id}/files`
     - `GET /api/term/{id}/file`
     - `GET /api/term/{id}/file/raw`
     - `GET /api/term/{id}/resolve`
  4. 补齐对应 Go 单元测试，覆盖真实子进程 `cd` 实时跟随、子目录 Git 仓库与非 Git 目录、已结束会话回退、`..`/绝对路径/NUL/越界 symlink 拦截、文件分类（文本/Markdown/图片/二进制/>1 MiB）、`/file/raw` 安全响应头（`nosniff`、`sandbox` CSP、非白名单强制 `attachment`）及 `/resolve` 多级解析顺序。
- **涉及模块**：`server/manager.go`、`server/main.go`、新增项目文件处理器与测试文件（如 `server/project.go`、`server/project_test.go`）。
- **关键边界与防错点**：
  - **不持 `m.mu` 做外部 I/O**：从 `m.mu` 中仅拷贝会话快照（`pid`、`reg.Cwd`、`exists`）后立刻解锁，再执行 `/proc` 读取、`EvalSymlinks`、`os.ReadDir` 与 `git` 子进程，避免慢盘或子进程阻塞全局会话列表与 WS 接入；
  - **严格只读与防 XSS**：`/file/raw` 绝不内联返回 `.html` / `.js` 等可执行类型；图片白名单内联流必须带 `X-Content-Type-Options: nosniff` 与 `Content-Security-Policy: default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox`；非白名单或 `download=1` 强制 `Content-Disposition: attachment`；
  - **懒加载与内存上限**：`/files` 只读单层目录，永不递归；`/file` 先 `Stat` 检查 1 MiB（文本）/ 10 MiB（图片）上限后再读内容；`/file/raw` 流式输出不整文件缓存在内存。
- **完成标准**：`go test -race -count=1 ./server` 全量通过。

---

### 单元 2：后端只读 Git 变更、Commit 历史与单文件 Diff API

- **目标**：
  1. 复用单元 1 的项目锚定与统一 Git 命令执行器（`GIT_OPTIONAL_LOCKS=0`、`GIT_TERMINAL_PROMPT=0`、`LC_ALL=C.UTF-8`、绑定 `r.Context()` 与 5s 超时、标准输入隔离 `nil`/`DEVNULL`），在 `server/main.go` 注册并实现：
     - `GET /api/term/{id}/git/status`
     - `GET /api/term/{id}/git/commits`
     - `GET /api/term/{id}/git/commit/{hash}`
     - `GET /api/term/{id}/git/diff`
  2. 正确处理边界场景：非 Git 目录返回 `200` + `isGit: false`；空仓库（0 commit）不报错；首个 root commit 使用 `git diff-tree --root`；使用 `-z` 解析含空格/中文/引号/重命名的路径；untracked 文件按上限合成标准 unified diff；`hash` 严格校验 `^[0-9a-fA-F]{4,40}$`；文件列表 500 条截断与单文件 diff `512 KiB` 超限返回 `tooLarge: true`；
  3. 用真实临时 Git 仓库编写 Go 竞态单测，覆盖空仓库、root commit、staged+unstaged 同文件并存、重命名、含中文/空格路径、untracked 合成 diff、二进制文件、>512 KiB 大 diff、`hash` 注入与非 Git 目录降级。
- **涉及模块**：`server/main.go`、新增 Git 只读处理器与测试文件（如 `server/project_git.go`、`server/project_git_test.go`）。
- **关键边界与防错点**：
  - **防命令选项注入与锁冲突**：所有 `<path>` 参数一律放在 `--` 之后；`hash` 必须先经 hex 正则校验；`GIT_OPTIONAL_LOCKS=0` 必须在每次 `git` 调用的 `cmd.Env` 中显式设置，绝不污染工作区 `.git/index.lock`；
  - **已删除文件 diff 与 untracked 越界防护**：已删除文件走词法校验 + `git -- <path>`；`scope=untracked` 读磁盘文件前必须经过单元 1 的 `EvalSymlinks` 项目根越界校验与二进制/大小上限检查；
  - **受限输出读取**：`git diff` 输出通过带字节上限的 reader 截断并提前中止读取，避免误触超大生成文件时撑爆服务端内存。
- **完成标准**：`go test -race -count=1 ./server` 全量通过。

---

### 单元 3：前端轻量渲染层、纯逻辑模块与项目面板组件

- **目标**：
  1. 在 `web/package.json` 引入轻量只读渲染依赖：`highlight.js`（仅按需导入 `highlight.js/lib/core` 与常用语言子集）、`marked`、`dompurify`（及 `@types/dompurify`）；
  2. 提取纯逻辑模块并配确定性 `node --test` 单测：
     - Unified diff 解析与 Split 对齐模块（支持标准 hunk、新增/删除/重命名、无末尾换行标记、行号映射）；
     - 终端路径 token 提取模块（支持 xterm `isWrapped` 逻辑行拼接、`path:line(:col)` / `path(line,col)` / `path#Lline`、`a/` `b/` 前缀、标点剥离、过滤 `http(s)://` 与 `host:port`）；
     - 项目面板布局与宽度持久化模块（`limpet.project-panel` 读写、最小/最大宽度与终端最小留宽钳制、异常存储容错）；
     - 项目只读 API 客户端（复用 `redirect: 'manual'`、`cache: 'no-store'` 与 `opaqueredirect → authExpired` 回调，支持 `AbortController` 取消过时会话请求）；
  3. 实现 `ProjectPanel` 及其子视图组件（变更列表 + 最近 Commit + Diff 查看器、文件面包屑与目录树、代码/Markdown/图片/大文件与二进制预览）：
     - 契合 Limpet 深/浅双主题 CSS 变量（`--limpet-*`）、高信息密度、护眼低对比度风格；
     - Markdown 渲染必须经 `DOMPurify` 清洗，并支持「预览 / 源码」切换、项目内相对链接站内跳转与外部链接安全新开；
     - 代码与 Diff 视图支持行号、指定行滚动定位与高亮反馈、软换行开关、复制全文与原始文件下载。
- **涉及模块**：`web/package.json`、`web/pnpm-lock.yaml`、`web/src/components/AppIcon.vue`、新增纯逻辑模块与单测（`web/src/project-*.ts`、`web/tests/project-*.test.mjs`）、新增面板组件（`web/src/components/ProjectPanel.vue` 及按需拆分的子视图组件）、`web/src/style.css`。
- **关键边界与防错点**：
  - **绝不污染既有回归选择器**：面板内不得使用匹配 `header [data-status]` 的元素，不得使用 `<main>` 或 `<aside aria-label="会话列表">`；
  - **深浅色主题与零 XSS**：代码块与 Diff 增删高亮同时适配深色与 `:root[data-theme="light"]`；`v-html` 仅允许接收经 `DOMPurify.sanitize()` 清洗后的 Markdown HTML（或转义后的高亮 token），严禁将原始文件内容或未清洗 HTML 直接注入 DOM；
  - **细指针 / 粗指针热区适配**：面板内按钮与列表行区分桌面细指针与移动粗指针尺寸，窄屏下路径面包屑、文件名与 `+N / -M` 徽标严格 `min-w-0` + `truncate`，防止横向撑爆。
- **完成标准**：`pnpm --dir web test` 与 `pnpm --dir web build` 全部通过。

---

### 单元 4：壳层集成（桌面三栏 / 移动抽屉）与终端路径跳转联动

- **目标**：
  1. 在 `web/src/App.vue` 与 `web/src/style.css` 集成单实例 `ProjectPanel`：
     - 桌面端（`>= 64rem`）：面板打开时三栏布局 + 右侧拖拽调宽句柄（含键盘调节与双击重置）；拖拽右侧句柄期间将暂停信号透传给 `TerminalView`（复用 `sidebarResizing` / `fitPaused` 路径），松手后统一触发终端重排与 Spec 026 自动收敛复核；
     - 移动端（`< 64rem`）：打开面板为全屏 `role="dialog"` 抽屉并压入 `history` 条目 `{ limpetSession, limpetName, limpetPanel: true }`，`popstate` 返回手势仅关闭面板回到终端；
     - 切换活跃会话或会话鉴权失效时，及时取消过时请求并同步面板状态；
  2. 在 `web/src/components/TerminalView.vue` 集成顶栏按钮与终端路径跳转：
     - 顶栏新增「项目文件」图标按钮（`aria-label="项目文件"`、`:aria-pressed="projectPanelOpen"`），在 `375px` 移动端与 `1024px` 桌面端保持单行无挤压；
     - 注册自定义 xterm `ILinkProvider`（调用单元 3 的路径提取逻辑，与 `WebLinksAddon` 共存）；
     - 桌面端（`pointer: fine`）：非选区单击走 `/resolve` → 命中则派发事件打开面板定位文件/行号或目录，未命中弹既有浮动 `role="status"` 轻提示；
     - 移动端（`pointer: coarse`）：短轻点命中候选时静默走 `/resolve`，仅命中存在时在快捷键条上方弹出可关闭胶囊 `打开 <短路径>[:行号]`（滚动/输入/切会话/6s 自动收起），点击胶囊才切进全屏面板，绝不干扰正常点击输入、滚动与 Spec 014 触控选区。
- **涉及模块**：`web/src/App.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css`（及必要单测更新）。
- **关键边界与防错点**：
  - **历史栈不残留脏状态**：刷新页面时清理残留 `limpetPanel` 历史标记；移动端在面板打开状态下切会话或回列表时保证返回步数依然干净（面板内返回 → 终端 → 会话列表）；
  - **不破坏终端渲染与手势不变量**：终端链接激活逻辑不得修改 `deliver()` 写屏障、保活池离屏暂停（Spec 025）、OSC 52（Spec 023）或 Spec 014 长按选区手势判定；
  - **守住 `S1–S10` 壳层锚点**：保留 `heading "Limpet"`、精确按钮名 `"新建会话"`、`<aside aria-label="会话列表">`、`header [data-status]` 与 `authExpired` 下的 `"刷新页面"`。
- **完成标准**：`pnpm --dir web test` 与 `pnpm --dir web build` 全部通过。

---

### 单元 5：内嵌构建、隔离环境 Playwright 专项验收与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端单二进制，在独立临时 `LIMPET_HOME` 完成 Spec 028 §6.3 全套真实浏览器端到端验收、`S1–S10` 既有回归与严格清理。
- **涉及模块**：无产品代码变更（验收后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离**：先确保 `web/dist` 最新（`pnpm --dir web build`），复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-028" ./server`；使用独立临时 `LIMPET_HOME`、临时 Git 测试仓库与空闲 loopback 端口；
  2. **Playwright 专项验收**：
     - **Git 变更 + 最近 Commit + Diff 视图**：在临时仓库制造 staged/unstaged/untracked 改动与 commit，验证变更列表、最近提交展开、Unified/Split 切换、以及「查看完整文件」跳转；
     - **文件浏览 + 预览 + 安全**：目录懒加载、隐藏文件切换、代码高亮与行号、Markdown 预览（注入 `<img src=x onerror="window.__xss=1">` 验证被清洗且 `window.__xss === undefined`）与源码切换、PNG 图片正常加载（`naturalWidth > 0`）、>1 MiB / 二进制文件降级提示与下载、项目外 symlink 置灰且直调接口返回 `403`；
     - **终端路径跳转（桌面 + 移动）**：桌面点击终端输出 `sub/demo.go:15` 与软折行长路径直达第 15 行并高亮；点击 `README.md:5` 自动切源码定位第 5 行；点击不存在路径弹轻提示；移动 `375px` 轻点真实路径出胶囊、点胶囊开全屏抽屉、浏览器 `back()` 仅关闭抽屉回终端；
     - **Shell `cd` 实时跟随**：在运行中会话里 `cd` 到第二个临时 Git 仓库，刷新面板验证项目根与变更切换过去；
     - **量化布局与拖拽断言**：在 `375px`（移动）与 `1024px`（桌面 `64rem`）下用 DOM `getBoundingClientRect()` 与 `scrollWidth <= clientWidth` 验证顶栏单行无溢出、相邻标题与按钮不重叠；验证桌面拖动右侧面板宽度流畅且松手后终端列宽正常同步；
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（显式传 `SERVER_BIN` 与独立 `LIMPET_HOME`），验证 `S1–S10` 全绿；
  4. **严格清理**：先经 API 关闭全部测试会话并确认 0 残留 worker → 普通 `kill`（SIGTERM）停测试 server → 删除临时测试仓库、临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-028`，确认 `~/.limpet` 与 `~/.limpet-dev` 未触碰。

---

## 跨单元关键不变量

1. **严格只读与项目根越界零妥协**：全部新增接口仅限 `GET`；所有磁盘路径经词法校验 + `EvalSymlinks` 严格锁在 `projectRoot` 内；`/file/raw` 带 `nosniff` + `sandbox` CSP / 非白名单 `attachment`；Markdown 经 `DOMPurify` 清洗。
2. **零锁阻塞与零锁冲突**：服务端绝不持 `m.mu` 执行 `/proc`、文件系统或 `git` 子进程；全部 `git` 调用带 `GIT_OPTIONAL_LOCKS=0`、超时与请求取消传播，不与正在运行的 AI agent 争抢 `.git/index.lock`。
3. **零回归与双端可用**：不破坏 `S1–S10` 壳层断言、Spec 014 触控选区、Spec 015 侧栏拖拽、Spec 016/025 保活渲染与 Spec 026 全宽显示；移动端 `375px` 与桌面 `64rem` 均通过 DOM 量化布局校验。

# Plan 028：项目文件只读浏览、Git Diff 审阅与终端路径跳转

- **对应 Spec**：[Spec 028](../specs/028-2026-12-05-project-files-and-git-diff.md)
- **日期**：2026-12-05（修订三）
- **范围**：跨层改动 `server/`（worker PID 记录、多线程安全 `/proc` 实时 `cwd` 探测、基于 `os.Root` 的项目隔离与跨请求 `projectKey` 校验、只读文件/Git/路径解析 HTTP API）与 `web/`（轻量高亮/Markdown/Diff 渲染、三栏让宽桌面布局与移动模态抽屉历史栈、终端 `ILinkProvider` 路径点击与移动端胶囊交互）；不动 worker 二进制协议、SQLite schema、`tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`。
- **外部依赖说明**：`highlight.js`、`marked`、`dompurify` 尚未写入 `web/package.json` 锁版（不安装空壳 `@types/dompurify`），其最终锁定版本的细微导出/类型行为属**未核实外部契约**，单元 3 安装锁版后以本地 `node_modules` 实测与构建为准。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4 → 单元 5` 顺序推进：
1. 先在后端落地 worker PID 记录、多线程安全 `/proc` PTY 根进程 `cwd` 探测、项目根与 `projectKey` 校验、`os.Root` 隔离读取与只读文件/路径解析 API 并跑通 Go 竞态单测（单元 1）；
2. 再在同一项目锚定与统一只读 Git 执行器（防外部 diff/textconv、进程组回收、字面 pathspec）之上落地 Git 状态、提交历史与单文件 Diff API 并跑通全量 Go 竞态单测（单元 2）；
3. 然后在前端安装轻量依赖，落地核心纯逻辑模块（Unified/Split Diff 解析、路径提取与宽字符坐标映射、三栏让宽算子）与独立 `ProjectPanel` 组件并跑通单测（单元 3）；
4. 再完成 `App.vue` 桌面三栏/移动抽屉统一历史栈集成与 `TerminalView.vue` 顶栏按钮、桌面 `Ctrl/Cmd` 鼠标追踪分流、移动端干净轻点胶囊联动并跑通构建（单元 4）；
5. 最后构建内嵌前端单二进制，在独立临时 `LIMPET_HOME` 完成 Playwright 专项 E2E 验收与 `S1–S10` 回归并严格清理（单元 5）。

---

### 单元 1：后端项目锚定、实时 CWD 探测、`os.Root` 隔离与只读文件 / 解析 API

- **目标**：
  1. 在 `server/manager.go` 为 `workerHandle` 补充 `pid int`，在 `create`、`discoverContext`（新旧 handle，覆盖冷启动恢复与 CLI 注册）及 `reconcileWorkerContext` 的 `readyFor` 分支更新（`reg.Cwd` 保留既有启动目录语义）；
  2. 实现无锁外部 I/O 的会话项目解析：
     - 持 `m.mu` 拷贝会话快照后解锁；活跃会话遍历 `/proc/<worker_pid>/task/*/children`（未命中时兜底扫 `/proc` 核对 `ppid == worker_pid`），筛选 `ppid == worker_pid && sid == child_pid && tty_nr != 0 && state != 'Z'`（多候选取最早 `starttime`）并读 `/proc/<child>/cwd`；失败或已结束会话平滑回退 `reg.Cwd`；
     - 用 `git -C <realCwd> -c core.fsmonitor=false rev-parse --show-toplevel`（`GIT_OPTIONAL_LOCKS=0`、超时 3s、仅剥末尾 `\r?\n`）锚定 `projectRoot`、`initialDir` 与 `projectKey = sha256(projectRoot)[:16]`；仅对缺 `git` 或确认无 `.git` 发现失败降级为 `isGit: false`，损坏 worktree 与其余错误明确保留返回；
  3. 落地统一 `root=<projectKey>` 跨请求校验（不一致返回 `409 Conflict` + `code: "project_changed"`）与基于 Go 标准库 `os.OpenRoot(projectRoot)` 的统一非阻塞安全读取（常规文件入口采用 `O_RDONLY|O_NONBLOCK` 打开后对同一 `fd` 做 `Stat()` 校验、目录入口 `/files` 采用 `O_RDONLY|O_DIRECTORY|O_NONBLOCK` 打开句柄再列举、`/resolve` 直接走受限 `Stat()`，全链路防 FIFO 阻塞；项目内绝对软链规范换算后再经 `Root` 打开、越界软链返 `403`、悬空软链在目录中标 `dangling: true` 且直读返 `404`）；
  4. 在 `server/main.go` 注册并实现纯 `GET` 路由：`/api/term/{id}/project`、`/files`、`/file`、`/file/raw`、`/resolve`，并补齐 Go `-race` 单元测试（含 CLI 首次 `start` 多线程路径、`cd` 跟随、损坏 worktree 报错、`409` 项目切换、`/file`+`/file/raw`+`/files` FIFO 非阻塞拒绝、`os.Root` 与安全响应头校验）。
- **涉及模块**：`server/manager.go`、`server/main.go`、新增项目文件处理器与测试（如 `server/project.go`、`server/project_test.go`）。
- **关键边界与防错点**：
  - **绝不持 `m.mu` 做外部 I/O**：`/proc`、`os.Root`、磁盘与 `git` 子进程均在解锁后执行；
  - **`/file/raw` 防 XSS 与零整文件缓存**：固定图片白名单 MIME + `X-Content-Type-Options: nosniff` + `Content-Security-Policy: default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox`；非白名单或 `download=1` 强制 `Content-Disposition: attachment`；流式传输。
- **完成标准**：`go test -race -count=1 ./server` 全量通过。

---

### 单元 2：后端只读 Git 变更、Commit 历史与单文件 Diff API

- **目标**：
  1. 封装统一只读 Git 执行器：`-c core.fsmonitor=false -c core.quotepath=false`、diff 类命令统一加 `--no-ext-diff --no-textconv`、环境 `GIT_OPTIONAL_LOCKS=0` / `GIT_TERMINAL_PROMPT=0` / `LC_ALL=C.UTF-8`、`Stdin = nil`、绑定 `r.Context()` + 5s 超时、独立进程组（`Setpgid: true`）与 `Cancel` 杀 `-pid` + `WaitDelay` 彻底回收；
  2. 在 `server/main.go` 注册并实现纯 `GET` 路由（均校验 `root=<projectKey>`）：
     - `GET /api/term/{id}/git/status`（`status --porcelain=v1 -z -uall` 严格按 `new\0old\0` 解析、`diff --numstat -z` 严格按 `\0old\0new\0` 解析并关联；支持 `T` 与 unmerged 冲突态——冲突项置 `conflicted: true` 与 `scopes: []`、分 scope 统计、500 条截断、untracked 经 `os.Root` 非阻塞读取 `<= 256 KiB` 统计）；
     - `GET /api/term/{id}/git/commits`（兼容非 Git 与空仓库）；
     - `GET /api/term/{id}/git/commit/{hash}`（`hash` 严格 hex 校验，`diff-tree --root --diff-merges=first-parent` 严格仅输出第一父改动并兼容首提交）；
     - `GET /api/term/{id}/git/diff`（全部路径包装 `:(literal)<path>`；按当前 `commit`/`scope` 核对变更项确认合法 rename 配对后才传双路径 `oldPath`+`path`，严禁单文件接口吐出两份变更；仅在 `commit` 为空查工作区 diff 时对冲突项短路返回 `conflicted: true` 不传 combined diff，历史 commit diff 不受当前工作区冲突影响；unborn `all` 用空树基准，净差异为空标 `emptyNetDiff: true`，untracked 经 `os.Root` 非阻塞读取合成标准 diff，输出读至 `512 KiB + 1` 中止并终止进程组返回 `tooLarge: true` + `limitBytes: 524288`）；
  3. 用真实临时 Git 仓库编写 Go `-race` 单元测试，覆盖空仓库、首提交、merge commit（验证仅含第一父改动）、含中文/空格/`[id].vue`/前导 `-` 路径、rename 精确双路径与伪配对拦截、同文件 staged+unstaged 与净 diff 为空、冲突态（工作区 diff 返 `conflicted: true` 且同名文件历史 commit diff 正常返回 patch）、untracked 空文件/无末尾换行/超限、外部 diff 屏蔽与超限取消清理。
- **涉及模块**：`server/main.go`、新增 Git 只读处理器与测试（如 `server/project_git.go`、`server/project_git_test.go`）。
- **关键边界与防错点**：
  - **路径字面量与双路径顺序零混用**：`status -z` 与 `numstat -z` 的 rename 字段顺序相反，必须独立解析再关联；所有单文件 diff 走 `-- :(literal)...` 杜绝 glob 误匹配与目录展开；
  - **已删除/历史路径不走磁盘校验**：历史或工作区已删除文件仅词法校验后走 Git 对象，untracked 读盘必须经 `os.Root`。
- **完成标准**：`go test -race -count=1 ./server` 全量通过。

---

### 单元 3：前端轻量渲染层、纯逻辑模块与项目面板组件

- **目标**：
  1. 在 `web/` 安装并锁版轻量依赖：`highlight.js`（仅按需引入 `highlight.js/lib/core` + 常用语言子集）、`marked`、`dompurify`（不装空壳 `@types/dompurify`）；
  2. 落地精简纯逻辑模块并配 `node --test` 单测：
     - Unified Diff 解析与 Split 对齐模块；
     - 终端路径提取与中文/emoji 宽字符 buffer cell 坐标映射模块（含 `isWrapped` 逻辑行拼接，参考 `@xterm/addon-web-links` 的 `_mapStrIdx`）；
     - 三栏有效宽度让宽算子（按 Spec §4.1 算式保留左右偏好不改写，`1024px` + 左栏 `480px` 偏好下先压右栏至 `320px`，再将左栏有效宽临时压缩至 `384px`、最低下限 `220px`，保证终端 `>= 320px` 零溢出）；
  3. 复用 `sessions.ts` 的 `request()` 鉴权失效模式（支持 `AbortController` 与 `409 project_changed` 识别），实现 `ProjectPanel` 及子视图组件：
     - 变更 Tab（未提交变更含多 scope 切换/`emptyNetDiff` 提示、冲突项直显冲突状态与「查看完整文件」+ 最近提交 + Unified/Split Diff 查看器，已删除/不存在的历史文件隐藏工作树打开/下载按钮）；
     - 文件 Tab（面包屑、隐藏文件开关、单层懒加载、越界/悬空软链置灰禁用、代码高亮行号定位与复制、Markdown `DOMPurify` 预览/源码切换与相对目录链接拦截、`#fragment` 锚点、图片预览及 `onerror` 经 `/project` 同时核对鉴权与 `projectKey`、下载前核对 `projectKey`、大文件/二进制降级与下载）。
- **涉及模块**：`web/package.json`、`web/pnpm-lock.yaml`、`web/src/components/AppIcon.vue`、`web/src/sessions.ts`（如需复用导出 `request` 封装）、新增核心纯逻辑模块与单测、新增 `web/src/components/ProjectPanel.vue`（及按需拆分视图子组件）、`web/src/style.css`。
- **关键边界与防错点**：
  - **零污染既有回归选择器**：面板内严禁出现匹配 `header [data-status]` 的元素，不得使用 `<main>` 或 `<aside aria-label="会话列表">`；
  - **双主题与 XSS 零缺口**：代码/Diff 配色同时适配深色与 `:root[data-theme="light"]`；`v-html` 仅接受 `DOMPurify` 清洗后的 Markdown HTML 或转义高亮结果；Markdown 站内链接按当前 `.md` 所在目录解析并阻断项目外路径与非 `http(s)` 协议。
- **完成标准**：`pnpm --dir web test` 与 `pnpm --dir web build` 全部通过。

---

### 单元 4：壳层集成（桌面三栏 / 移动抽屉历史栈）与终端路径跳转联动

- **目标**：
  1. 在 `web/src/App.vue` 与 `web/src/style.css` 集成单实例 `ProjectPanel` 与布局/历史统一状态机：
     - 桌面端（`>= 64rem`）：应用单元 3 三栏有效宽度算子与右侧拖拽调宽句柄（布局偏好持久化留在 `App.vue` 同侧管理）；左右两侧拖拽共用 `layoutResizing` 透传给 `TerminalView`，拖拽取消/失焦/跨断点一律结清，松手走现有 `fitPaused()` 与 Spec 026 收敛路径；
     - 移动端（`< 64rem`）：全屏 `role="dialog" aria-modal="true"` 模态抽屉（含焦点管理并纳入 `TerminalView.vue` 的 `OPEN_OVERLAY` 判断）；为每次页面加载生成内存 `pageEpoch` 写入全部 `history.state`，`popstate` 严格校验 `limpetEpoch === pageEpoch` 与面板项 `limpetSession === activeId && !desktop`，遇到失效面板前进项时调用 `history.back()` 退回唯一有效终端项（不原地 `replaceState` 复制第二层终端项），统一处理关闭、切会话、跨 `64rem` 断点与刷新清理，彻底消除旧前进项或刷新双层残留复活旧会话，并保留已结束活跃页只读审阅与 S4 刷新落点；
  2. 在 `web/src/components/TerminalView.vue` 与 `web/src/terminal-touch-gesture.ts` 集成顶栏入口与终端路径跳转：
     - 顶栏新增 `aria-label="项目文件"` 按钮（`375px` 移动与 `1024px` 桌面保持单行不挤压）；
     - 注册自定义 xterm `ILinkProvider`（置于 OSC 8 与 `WebLinksAddon` 之后）：桌面普通模式无选区单击跳转；**TUI 鼠标追踪开启时普通单击完全归 TUI，`Ctrl/Cmd + 左键` 在 capture 阶段复用宽字符 cell 路径查找独立拦截 `mousedown`/`mouseup`（不发鼠标帧给 TUI）并在有效抬起时调用同一 `/resolve` 跳转入口**；
     - 移动端直接复用 `terminal-touch-gesture.ts` 的干净短轻点回调查命中路径 → 带 `(sessionId, connectionEpoch, tapToken)` 静默请求 `/resolve` → 仅有效命中时在快捷键条上方展示被动胶囊（携带该次 `/resolve` 返回的 `projectKey`，与选区、OSC 52 协调互斥，滚动/输入/切会话/失活/6s 自动作废收起）。
- **涉及模块**：`web/src/App.vue`、`web/src/components/TerminalView.vue`、`web/src/terminal-touch-gesture.ts`、`web/src/style.css`（及必要单测更新）。
- **关键边界与防错点**：
  - **严守终端核心链路不变量**：不触碰 `deliver()` 写屏障、Spec 014 长按选区/捏合、Spec 023 OSC 52、Spec 025 离屏暂停与 `S1–S10` 全部既有 DOM 锚点；
  - **跨请求代次防错乱**：会话切换或收到 `409` 时丢弃旧面板导航与旧终端跳转回包。
- **完成标准**：`pnpm --dir web test` 与 `pnpm --dir web build` 全部通过。

---

### 单元 5：内嵌构建、隔离环境 Playwright 专项验收与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端单二进制，完成 Spec 028 §6.3 全套真实浏览器端到端验收、`S1–S10` 既有回归与严格清理。
- **涉及模块**：无产品代码变更（验收后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离例外说明**：先执行 `pnpm --dir web build`，再复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-028" ./server`；本次专项 E2E 使用独立临时 `LIMPET_HOME`（作为相对 `AGENTS.md` 常规开发目录 `~/.limpet-dev` 的明确隔离例外，避免污染既有开发态），严禁触碰 `~/.limpet` 与 `~/.limpet-dev`；为旧重连脚本预留空闲 `PORT` 与 `PORT+2`；
  2. **Playwright 专项验收**：
     - **Git 变更 + Commit + `409` 项目切换**：覆盖未提交改动（含 staged/unstaged/untracked/删除/冲突直看完整文件）、普通与 merge commit（仅第一父改动）展开、Unified/Split 切换、已删除文件不显示工作树下载、会话内 `cd` 切换仓库后点旧列表与旧图片触发 `409`/探测自动刷新；
     - **文件预览 + XSS + 鉴权 `302`**：目录懒加载、隐藏文件、代码高亮、Markdown 预览/源码切换（含 `<img onerror>` 清洗、子目录 `.md` 相对链接跳转、`#fragment`）、图片预览、大文件/二进制下载、越界与悬空软链置灰且直调拒绝、中继模拟面板接口 `302` 触发 `authExpired`；
     - **终端路径跳转 + TUI 鼠标追踪归属 + 移动历史栈**：桌面单击普通路径/中文宽字符行/软折行路径直达高亮、`README.md:5` 自动切源码；TUI 鼠标追踪开启时普通单击不误开面板、`Ctrl/Cmd + 单击` 独立命中打开文件且断言未向 PTY 发送鼠标上报帧；移动 `375px` 干净轻点出胶囊进全屏抽屉，并实测「开面板后切会话 + 前进落到失效面板项后退回唯一终端再单步回列表」「跨 `64rem` 断点」「刷新后后退」均无脏历史项或双层终端项；
     - **量化布局与拖拽 WS 观测**：在 `1024px`（左栏置最大偏好 `480px`）与 `375px` 下用 DOM `getBoundingClientRect()` / `scrollWidth <= clientWidth` 验证顶栏与三栏零溢出不重叠；实测拖动右侧面板宽度期间零 WS `resize` 帧、松手后终端列宽与 Spec 026 收敛正常；
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（显式传绝对 `SERVER_BIN` 与隔离 `LIMPET_HOME`，`PORT` / `PORT+2` 空闲），验证 `S1–S10` 全绿；
  4. **严格清理**：先经 API 关闭本轮全部测试会话并确认 0 残留 worker → 普通 `kill`（SIGTERM）停测试 server → 删除临时测试仓库、临时脚本、临时 `LIMPET_HOME` 与 `.runtime/limpet-server-028`，确认 `~/.limpet` 与 `~/.limpet-dev` 未触碰。

---

## 跨单元关键不变量

1. **严格只读、无 TOCTOU 与跨项目零串读**：全部新增接口仅限 `GET`；`os.Root` 三类入口统一非阻塞（文件 `O_RDONLY|O_NONBLOCK` + 单 `fd` `Stat()`、目录 `O_RDONLY|O_DIRECTORY|O_NONBLOCK`、`/resolve` 受限 `Stat()`）；跨请求 `root=<projectKey>` 防旧导航串读新仓库；Git 强制 `--no-ext-diff --no-textconv`、`--diff-merges=first-parent`、`-- :(literal)`、`GIT_OPTIONAL_LOCKS=0` 与进程组回收；`/file/raw` 带 `nosniff` + `sandbox` CSP / `attachment`，Markdown 经 `DOMPurify` 清洗。
2. **零锁阻塞与明确语义**：服务端绝不持 `m.mu` 做 `/proc`、磁盘或 Git I/O；`effectiveCwd` 固定锚定 PTY 根进程（遍历 `task/*/children` + `/proc` 兜底）；非仓库降级与真实探测错误严格区分。
3. **双端布局、事件归属与既有回归零破坏**：三栏有效宽度让宽消除 `1024px` 溢出且不改用户偏好；移动历史栈统一由 `App.vue` 消费防复活旧会话；桌面 TUI 鼠标追踪期普通单击归 TUI、移动端复用干净轻点与宽字符映射；完整守住 `S1–S10` 与 Spec 006/014/015/016/023/025/026 契约。

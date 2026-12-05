# Spec 028：项目文件只读浏览、Git Diff 审阅与终端路径跳转

- **日期**：2026-12-05（修订三）
- **状态**：已实施并验收
- **关联与范围**：
  - 涉及 `server/`（worker PID 记录、按需 `/proc` 实时工作目录探测、基于 `os.Root` 的只读项目文件与 Git 查询 HTTP API、路径解析与跨请求项目身份校验）与 `web/`（桌面三栏可调宽面板 / 移动全屏抽屉、变更与最近 Commit Diff 查看器、文件树与代码/Markdown/图片预览、终端路径点击跳转）；
  - 不修改 worker 二进制协议、SQLite schema、`tests/limet-reconnect-browser-test.mjs` 或 `deploy/install.sh`；
  - 完整保留 [Spec 006](006-2026-11-26-local-cli-attach.md) CLI 所有权、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与 `fitPaused()`、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 保活池、[Spec 023](023-2026-12-03-osc52-remote-clipboard.md) OSC 52、[Spec 025](025-2026-12-03-keepalive-render-pause-and-webgl-recovery.md) 离屏暂停、[Spec 026](026-2026-12-04-full-width-display.md) 全宽显示，以及 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部既有回归断言。

---

## 一、背景与用户确认需求

远程（尤其是手机或外网浏览器）通过 Limpet 盯跑 AI coding agent 时，终端被全屏 TUI 占用，难以顺手查看 AI 刚刚修改了哪些文件、具体 diff、生成的文档/代码或测试截图；在手机竖屏另开 Shell 跑 `lazygit` / `git diff` 也存在折行混乱、触控滚动与复制不便的问题。

用户已确认的核心范围：
1. **原生内置**：直接集成进 Limpet 单二进制（Go 后端 + 内嵌 Vue 前端），复用既有会话与 Cloudflare Access 门禁，不另起服务或端口；
2. **严格只读**：仅提供查看与原始文件下载，不提供在线编辑、删除、上传或任何 Git 写操作（stage/commit/discard 等留给终端）；
3. **目录限制在当前项目**：所有浏览、Diff 与下载严格锚定并限制在当前会话所属项目根目录内；
4. **首期包含终端路径跳转**：识别终端输出中的项目内文件路径及行号，支持点击/轻点直达面板对应文件与行号。

---

## 二、当前项目锚定、跨请求身份与安全边界

### 2.1 会话有效工作目录（`effectiveCwd`）解析
收到任一 `/api/term/{id}/...` 请求时，后端先持 `m.mu` 仅拷贝会话快照（`exists`、`live`、`workerPID`、`reg.Cwd`）并立即解锁，再按需解析（零常驻轮询、不改动 worker 协议、不持锁做外部 I/O）：

1. **会话存在性**：
   - 若 `id` 既不在活会话也不在 `registry`：返回 `404 Not Found`（`{"error": "会话不存在"}`）；
   - **已结束但仍在 `registry` 中的会话**（如命令跑完退出的活跃标签页）：允许继续使用其记录的启动目录 `reg.Cwd` 进行只读审阅。
2. **活跃会话实时目录锚定（明确以 PTY 根进程为准）**：
   - 服务端在创建（`create`）、发现（`discoverContext`，覆盖启动恢复与 CLI 注册）与巡检对账（`reconcileWorkerContext` 的 `readyFor` 分支）时，将既有 `handshakeAck.PID` 记录到 `workerHandle.pid`；`reg.Cwd` 保持既有启动目录语义，不影响工作区分组；
   - **明确归属规则**：`effectiveCwd` 固定锚定**会话的 PTY 根进程**（直接执行 `limpet codex` 时为 `codex`；执行 `limpet` 开 shell 后 `cd /proj && codex` 时为该 shell，二者目录一致），**不追踪临时前台子命令的目录**（避免跑 `cd /tmp && ...` 或脚本子进程导致面板频繁跳动）；
   - **多线程安全的进程查找（Linux `/proc`）**：
     - Go runtime 为多线程（CLI 首次 `start` 在连接处理 goroutine 中执行 `cmd.Start()`），不能只读主线程 `task/<worker_pid>/children`；
     - 按顺序查找 PTY 根子进程：先遍历 `/proc/<worker_pid>/task/*/children` 汇总全部线程的子进程 PID；若读取失败或未命中（例如并发收割过继孤儿导致单次列表不完整），兜底扫描 `/proc/<pid>/stat` 中 `ppid == worker_pid` 的进程；
     - 对候选进程解析 `/proc/<child>/stat`（正确跳过括号内含空格的 `comm`），筛选满足 `ppid == worker_pid && sid == child_pid && tty_nr != 0 && state != 'Z'` 的进程；若极少数情形存在多个候选，取 `starttime` 最早者（即 worker 最先创建的 PTY 会话首进程），再 `os.Readlink("/proc/<child>/cwd")`；
   - 任何探测失败（非 Linux、权限不足、进程已退、`workerPID == 0` 或目标目录已删除）一律静默回退到 `reg.Cwd`。
3. **目录有效性**：若最终 `effectiveCwd` 为空、非绝对路径或磁盘上不再是可读目录，返回 `404 Not Found`（`{"error": "会话工作目录不存在或不可访问"}`）。

### 2.2 项目根目录（`projectRoot`）与跨请求项目身份（`projectKey`）
对 `effectiveCwd` 执行 `filepath.EvalSymlinks` 得到真实目录 `realCwd`：
- 后端执行 `git -C <realCwd> rev-parse --show-toplevel`（带统一只读环境、超时 `3s` 且绑定请求 `ctx`）：
  - **命中 Git 仓库**（含普通仓库、Git worktree、已初始化子模块）：仅剥离 stdout 末尾换行符（`\r?\n`，绝不使用 `strings.TrimSpace` 误伤末尾含空格的目录名），对结果执行 `EvalSymlinks` 得到 `projectRoot`，并复核 `realCwd` 确实位于 `projectRoot` 内；设置 `isGit = true`、`initialDir = filepath.Rel(projectRoot, realCwd)`（`.` 归一为空串 `""`）；
  - **明确降级为非 Git 目录**：仅当宿主机未安装 `git`（`exec.ErrNotFound`），或 `rev-parse` 返回明确仓库发现失败（stderr 含 `not a git repository (or any of the parent directories): .git`）且从 `realCwd` 向上遍历未发现任何 `.git` 文件/目录时，才设 `projectRoot = realCwd`、`isGit = false`、`initialDir = ""`；
  - **保留真实探测失败**：其余错误（如 `rev-parse` 超时、`.git` 权限不足、配置损坏，或存在 `.git` 文件但指向失效 gitdir 的损坏 worktree）**不得静默降级为非 Git 目录**，直接返回 `500`/`504` 与可读原因，避免面板悄悄把根缩回 `cwd` 或误切文件页。
- **跨请求项目身份 `projectKey`**：
  - 定义 `projectKey = hex(sha256(projectRoot))[:16]`（16 位小写十六进制）；
  - 同一 Git 仓库内在不同子目录间 `cd` 时 `projectRoot` 不变，`projectKey` 保持稳定，旧的根相对路径不失效；
  - `/project` 与 `/resolve` 返回当前 `projectKey`；后续 `/files`、`/file`、`/file/raw`、`/git/*` 均支持查询参数 `root=<projectKey>`（前端必须携带）；
  - 当请求携带 `root` 且与当前解析出的 `projectKey` 不一致时（例如用户在终端里 `cd` 进了另一个仓库，或会话结束回退到另一启动目录），后端拒绝按旧相对路径读取新项目文件，直接返回 **`409 Conflict`**：
    ```json
    {"error": "项目目录已切换", "code": "project_changed", "projectKey": "<currentKey>"}
    ```
    前端收到 `409` 后自动刷新 `/project`、丢弃旧列表/旧路径导航并轻提示「项目目录已切换」。

### 2.3 基于 `os.Root` 的路径与符号链接边界
所有磁盘读写接口均使用相对 `projectRoot` 的 `/` 分隔路径 `relPath`（空串表示 `projectRoot`）：
1. **词法校验**：拒绝包含 NUL 字节、前导 `/`、反斜杠 `\`、或清洗后等于 `..` / 以 `../` 开头的路径（返回 `400 Bad Request`）；
2. **无 TOCTOU 的项目根隔离读取（Go `os.Root`）**：
   - 使用 Go 标准库 `os.OpenRoot(projectRoot)` 打开项目根句柄：
     - 常规文件读取入口（`/file`、`/file/raw`、untracked 行统计与合成 diff）统一通过 `root.OpenFile(relPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)` 非阻塞打开，避免目录中无写端的 FIFO 命名管道阻塞 goroutine；打开后立即对**同一个已打开文件描述符 `f.Stat()`** 验证 `Mode().IsRegular()`（非常规文件如目录/FIFO/设备/socket 立即关闭并返 `400 Bad Request`）及大小上限，消除检查与打开之间的 TOCTOU 窗口；
     - 仅需判断存在性与类型的 `/resolve` 直接走受限 `root.Stat()`，不打开文件流；
     - 目录列举入口（`/files`）统一通过 `root.OpenFile(relDir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)` 非阻塞打开目录句柄（若目标为 FIFO 或非目录，内核直接返回非目录错误而不阻塞，接口返回 `400 Bad Request`），再从该句柄读取单层目录项；
   - **项目内绝对符号链接兼容**：`os.Root` 原生安全放行项目内相对符号链接并拒绝越界链接；当遇到指向 `projectRoot` 内部的绝对符号链接时，先经 `EvalSymlinks` 核对目标确在 `projectRoot` 内并换算为规范相对路径，再经同一个 `os.Root` 打开；
   - **越界与悬空符号链接**：
     - 指向 `projectRoot` 之外的符号链接：目录列表保留条目并标注 `outsideRoot: true`（前端置灰不可点击），直读返回 `403 Forbidden`（`{"error": "路径指向当前项目目录之外，已禁止访问"}`）；
     - 悬空符号链接（目标不存在）：目录列表保留条目并标注 `dangling: true`（前端置灰不可点击），直读返回 `404 Not Found`；
3. **Git 历史路径例外**：已删除文件或重命名前的旧路径按 Git 对象处理，不要求磁盘存在，仅做词法校验并按 §3.5 字面 pathspec 传给 `git`。

### 2.4 只读与 XSS / 安全响应头契约
- 全部新增路由仅限 `GET` 方法，访问门禁由前置 Cloudflare Access 承担，只读边界由 `os.Root` + 只读 Git 参数承担；
- `GET /api/term/{id}/file/raw`：
  - 始终设置 `X-Content-Type-Options: nosniff` 与 `Cache-Control: no-store`；
  - 仅当 `download != 1` 且扩展名命中安全图片白名单（`png` / `jpeg` / `gif` / `webp` / `bmp` / `avif` / `ico` / `svg`）时以内联固定 MIME 返回，并附加 **`Content-Security-Policy: default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox`**，确保 `.svg` 等资源永不在 Limpet 同源执行脚本；
  - 当 `download=1` 或非图片白名单类型时，强制 `Content-Disposition: attachment; filename*=UTF-8''...` 与 `application/octet-stream`；
- 前端 Markdown 预览经 `DOMPurify` 白名单清洗后挂载，链接导航走 §4.2 严格路由规则。

---

## 三、后端 HTTP API 契约

统一 JSON 响应格式：`application/json; charset=utf-8`（`/file/raw` 除外）；错误统一 `{"error": "<可读中文说明>"}`（项目切换附加 `"code": "project_changed"` 与 `"projectKey"`）。

### 3.0 统一只读 Git 执行约束
所有服务端 `git` 子进程统一通过单一执行器运行：
- **全局参数**：`git -C <projectRoot> -c core.fsmonitor=false -c core.quotepath=false ...`；
- **Diff 只读防副作用参数**：所有 `diff` / `diff-tree` 调用必须显式附加 `--no-ext-diff --no-textconv`（既避免用户 `~/.gitconfig` 的外部 diff 破坏 unified diff 解析，也阻断 `cachetextconv` 写对象/notes）；
- **环境变量与标准输入**：`GIT_OPTIONAL_LOCKS=0`、`GIT_TERMINAL_PROMPT=0`、`LC_ALL=C.UTF-8`，`cmd.Stdin = nil`（隔离标准输入）；
- **超时、取消与进程组回收**：绑定 `r.Context()` 与单项超时（`rev-parse` 为 `3s`，其余查询 `5s`）；启用独立进程组（`SysProcAttr{Setpgid: true}`）配合 `cmd.Cancel` 向 `-pid` 发送 `SIGKILL` 与有界 `WaitDelay`，确保请求取消、超时或输出超限中止时彻底结束进程组并完成 `Wait`，不留僵尸或泄漏子进程；
- **不做额外过滤器前置审计**：不针对 `.gitattributes` clean filter 或 partial clone 额外自建静态检查器；若 Git 执行返回错误，直接向前端返回可读 stderr 摘要。

### 3.1 项目元信息：`GET /api/term/{id}/project`
```json
{
  "sessionId": "0123456789abcdef",
  "projectKey": "9f86d081884c7d65",
  "isGit": true,
  "rootName": "limpet",
  "rootDisplay": "~/program/limpet",
  "cwdDisplay": "~/program/limpet/web",
  "initialDir": "web",
  "branch": "master",
  "head": "4c6be99",
  "detached": false,
  "emptyRepo": false
}
```
- 非 Git 目录：`isGit: false`，`branch` / `head` 为空串；
- Git 空仓库（unborn HEAD）：`isGit: true`、`emptyRepo: true`、`branch` 尽力取当前符号分支名（`symbolic-ref --short HEAD`），不报错；
- 游离 HEAD：`detached: true`，`branch` 为空串，`head` 为短 hash。

### 3.2 Git 未提交变更：`GET /api/term/{id}/git/status?root=<projectKey>`
- 非 Git 目录返回 `200 OK`：`{"projectKey": "...", "isGit": false, "changes": []}`；
- 解析规则（严格 `-z` 零字节分隔，原生支持空格、中文、引号与前导 `-` 文件名）：
  1. `git status --porcelain=v1 -z -uall`：
     - 普通条目：`XY <path>\0`；
     - Rename / Copy（`X` 或 `Y` 为 `R`/`C`）：严格按 Git 协议读取为 **`XY <newPath>\0<oldPath>\0`**（新路径在前、旧路径在后）；
     - 完整支持状态码：`M`、`A`、`D`、`R`、`C`、`T`（类型变更）、`?`（未跟踪）以及 unmerged 冲突组合（`DD`/`AU`/`UD`/`UA`/`DU`/`AA`/`UU` → `conflicted: true`）；
  2. `git diff --numstat -z --no-ext-diff --no-textconv`（unstaged）与 `git diff --cached --numstat -z --no-ext-diff --no-textconv`（staged）：
     - 普通条目：`<add>\t<del>\t<path>\0`；
     - Rename / Copy：严格按 Git 协议读取为 **`<add>\t<del>\t\0<oldPath>\0<newPath>\0`**（空路径字段后旧路径在前、新路径在后）；
     - 各自独立解析后按 `path` 关联到对应 `staged` / `unstaged` 统计，绝不混用字段顺序；
  3. 未跟踪文件行统计仅经 `os.Root` 对 `<= 256 KiB` 非二进制常规文件计数，超出或二进制记 `0` 并置 `binary: true`（若为二进制）。
- **每条变更的 `scopes` 与统计语义**：
  - 同一路径保持单条记录，明确返回实际可用的 `scopes` 数组（按顺序取自 `"staged"`、`"unstaged"`、`"untracked"`，例如同文件同时有暂存删除 + 未跟踪新建时为 `["staged", "untracked"]`；合并冲突项设 `conflicted: true`、`scopes: []`，首期不进入普通 2-way diff 解析器，改为直接引导查看含冲突标记的完整文件）；
  - 分别返回 `stagedAdditions`/`stagedDeletions` 与 `unstagedAdditions`/`unstagedDeletions`（未跟踪归入 `unstagedAdditions`），同时提供总计 `additions`/`deletions` 方便列表单行紧凑展示；
  - 列表上限 `500` 条，超出截断并置 `truncated: true`、`totalCount` 保留总数。
```json
{
  "projectKey": "9f86d081884c7d65",
  "isGit": true,
  "branch": "master",
  "head": "4c6be99",
  "emptyRepo": false,
  "truncated": false,
  "totalCount": 3,
  "changes": [
    {
      "path": "server/handlers.go",
      "oldPath": "",
      "staged": "M",
      "unstaged": "M",
      "untracked": false,
      "conflicted": false,
      "scopes": ["staged", "unstaged"],
      "additions": 14,
      "deletions": 5,
      "stagedAdditions": 12,
      "stagedDeletions": 4,
      "unstagedAdditions": 2,
      "unstagedDeletions": 1,
      "binary": false
    }
  ]
}
```

### 3.3 Git 最近提交列表：`GET /api/term/{id}/git/commits?root=<projectKey>&limit=20`
- `limit` 默认 `20`，范围钳制 `[1, 50]`；
- 非 Git 目录返回 `{"projectKey": "...", "isGit": false, "commits": []}`；空仓库返回 `{"projectKey": "...", "isGit": true, "emptyRepo": true, "commits": []}`；
- 正常返回 `hash`、`shortHash`、`subject`、`author`、`committedAt`（ISO 8601）。

### 3.4 单个 Commit 变更文件清单：`GET /api/term/{id}/git/commit/{hash}?root=<projectKey>`
- `hash` 必须匹配 `^[0-9a-fA-F]{4,40}$`（否则 `400`）；未知提交返回 `404`；
- 统一使用 `git diff-tree --root --diff-merges=first-parent --no-commit-id -r -M --name-status -z <hash>` 与对应的 `--numstat -z`（`--root` 兼容仓库首提交，`--diff-merges=first-parent` 严格仅输出相对第一父提交的改动，不混入第二父提交）；
- 同样按 `name-status -z` 与 `numstat -z` 各自字段顺序解析并关联，返回 `hash`、`shortHash`、`subject`、`body`、`author`、`committedAt`、`truncated`、`totalCount` 与 `files`（每项含 `path`、`oldPath`、`status`、`additions`、`deletions`、`binary`，上限 `500` 条）。

### 3.5 单文件 Diff：`GET /api/term/{id}/git/diff`
查询参数：`root`（项目身份，前端必传）、`path`（必填，相对项目根）、`oldPath`（可选，重命名/复制时的旧相对路径）、`commit`（可选，4–40 位 hex）、`scope`（`commit` 为空时有效，枚举：`all` | `unstaged` | `staged` | `untracked`，默认 `all`）。

- **字面路径、重命名精确配对与单文件保证**：
  - 严禁裸传 `-- <path>`（防止 `[id].vue`、`*` 等被当成 glob pathspec 或展开目录）；所有路径参数均包装为 **`-- :(literal)<path>`**（同时兼容合法前导连字符文件名如 `-foo.txt`）；
  - 服务端在生成 patch 前，先按当前目标 `commit` 或 `scope` 的变更项核对目标文件身份：
    - 仅当 `path` 在该 `commit`/`scope` 中确认为 rename/copy 且配对源为 `oldPath` 时，才同时传入 `:(literal)<oldPath>` 与 `:(literal)<path>`（配合 `-M`）输出单个重命名增量 diff；
    - 绝不接受不成对的 `oldPath` 导致输出两份独立文件的 diff，也拒绝将目录参数展开为多文件；
- **各模式行为**：
  - `commit` 非空（历史提交 diff，**不受当前工作区冲突状态影响**）：`git diff-tree --root --diff-merges=first-parent -p -M --unified=3 --no-ext-diff --no-textconv <commit> -- :(literal)...`；
  - `commit` 为空（工作区未提交 diff）：
    - 若目标路径在当前工作区处于合并冲突态（`conflicted`）：直接返回 `conflicted: true`、`diff: ""`，不将 Git combined diff 交给普通 2-way 解析器；
    - `scope=staged`：`git diff --cached -M --unified=3 --no-ext-diff --no-textconv -- :(literal)...`；
    - `scope=unstaged`：`git diff -M --unified=3 --no-ext-diff --no-textconv -- :(literal)...`；
    - `scope=untracked`：经 `os.Root` 安全读取目标文件，若为二进制则 `binary: true`，否则合成为标准 unified diff（含 `diff --git`、`--- /dev/null`、`+++ b/<path>`、空文件处理、无末尾换行时补 `\ No newline at end of file`），按**最终合成 patch 字节数 `<= 512 KiB`** 封顶；
    - `scope=all`：
      - 若仓库存在 `HEAD`：对已跟踪文件执行 `git diff HEAD -M --unified=3 --no-ext-diff --no-textconv -- :(literal)...`（当同文件暂存与未暂存互相抵消导致输出为空时，返回 `emptyNetDiff: true` 供前端提示切换 `已暂存 / 未暂存`）；
      - 若仓库为 `emptyRepo`（unborn HEAD）：使用 Git 标准空树对象 `4b825dc642cb6eb9a060e54bf8d69288fbee4904` 作为比较基准对比工作区（若该文件仅在暂存区则回退 `staged`，仅未跟踪则回退 `untracked`）；
- **大小与二进制保护**：
  - 所有 diff 读取流以 **`512 KiB`（`524288` 字节）** 为上限（读到 `512 KiB + 1` 即中止读取并经进程组 `Cancel` + `Wait` 回收子进程），返回 `tooLarge: true`、`limitBytes: 524288`、`diff: ""`（不编造未读完的总字节数）；
  - 命中二进制 diff 标记时返回 `binary: true`、`diff: ""`。
- 响应结构：
```json
{
  "projectKey": "9f86d081884c7d65",
  "path": "server/handlers.go",
  "oldPath": "",
  "scope": "all",
  "commit": "",
  "binary": false,
  "conflicted": false,
  "tooLarge": false,
  "limitBytes": 524288,
  "emptyNetDiff": false,
  "diff": "diff --git a/server/handlers.go b/server/handlers.go\n..."
}
```

### 3.6 目录浏览：`GET /api/term/{id}/files?root=<projectKey>&path=<relDir>&hidden=0|1`
- 经 `os.Root` 以 `O_RDONLY|O_DIRECTORY|O_NONBLOCK` 懒加载单层目录（绝不递归扫描，目标为非目录或无写端 FIFO 时立即返 `400` 不阻塞）；
- `hidden` 默认 `0`（隐藏 `.` 开头项），`hidden=1` 全部列出；
- 对符号链接条目判定：
  - 目标存在且在 `projectRoot` 内：按目标实际类型（`dir` / `file`）展示，`isSymlink: true`；
  - 目标在 `projectRoot` 外：`outsideRoot: true`（前端置灰标注「项目外」，不可打开）；
  - 悬空链接（目标不存在）：`dangling: true`（前端置灰标注「链接失效」，不可打开）；
- 排序：目录优先于文件，同类按名称不区分大小写升序（同串按区分大小写决胜）。

### 3.7 文件预览元数据与内容：`GET /api/term/{id}/file?root=<projectKey>&path=<relPath>`
- 经 `os.Root` 非阻塞打开（`O_RDONLY|O_NONBLOCK`）并对同一 `fd` 执行 `Stat()`；目录/FIFO/非常规文件返 `400`，越界软链返 `403`，不存在/悬空链返 `404`；
- 分类顺序与上限：
  1. **安全图片白名单**（`.png/.jpg/.jpeg/.gif/.webp/.bmp/.avif/.ico/.svg`）：`<= 10 MiB` 返回 `kind: "image"` + `mime` + `rawUrl`（带 `root=<projectKey>`）；`> 10 MiB` 返回 `kind: "too_large"`、`limitBytes: 10485760`；
  2. **超大文本**：`> 1 MiB`（`1048576`）直接返回 `kind: "too_large"`、`limitBytes: 1048576`，不读入内存；
  3. **二进制检测**：读前 `8 KiB` 含 `0x00` 或非法 UTF-8 比例过高（且非文本 MIME）返回 `kind: "binary"`；
  4. **文本文件**：返回 `kind: "text"`、`content`、`lineCount`、`language`、`isMarkdown`、`rawUrl`。

### 3.8 原始文件流 / 下载：`GET /api/term/{id}/file/raw?root=<projectKey>&path=<relPath>&download=0|1`
- 校验 `root` 身份并经 `os.Root` 非阻塞打开常规文件（`O_RDONLY|O_NONBLOCK` + 单 `fd` `Stat()`），按 §2.4 响应头流式输出（不将大文件整块读入内存）。

### 3.9 终端路径解析：`GET /api/term/{id}/resolve?target=<rawTarget>`
1. 预处理：去掉前导 `file://`；
2. 候选解析顺序（每步均须经 `os.Root` / 项目根边界校验确认存在且未越界）：
   - 若为绝对路径：检验目标是否落在 `projectRoot` 内；
   - 若为相对路径：① 相对 `effectiveCwd` → ② 相对 `projectRoot` → ③ 若以 `a/` 或 `b/` 开头，剥离前缀后再相对 `projectRoot`；
3. 返回：`{"exists": true, "projectKey": "<key>", "kind": "file"|"dir", "path": "<relPathFromProjectRoot>"}` 或 `{"exists": false, "projectKey": "<key>"}`（均 `200 OK`）。

---

## 四、前端界面、交互与终端联动契约

### 4.1 布局、三栏宽度约束与移动端历史栈
- **桌面端（`>= 64rem`，与 Tailwind v4 `lg:` 一致）**：
  - 顶栏右侧新增按钮：`aria-label="项目文件"`、`:aria-pressed="panelOpen"`；
  - 面板打开且存在 `activeId` 时，`App.vue` 切换为三栏网格：`左侧会话栏 | 中间终端舞台 | 右侧项目面板（<aside aria-label="项目文件">）`；
  - **三栏有效宽度让宽规则（彻底消除 `1024px` 溢出冲突）**：
    - 保留用户各自持久化偏好：左侧栏（`limpet.sidebar-layout`，`[220px, 480px]` / rail `56px`）与右侧面板（`limpet.project-panel`，默认 `440px`，范围 `[320px, min(720px, 55vw)]`）；
    - 中间终端舞台保留最小宽度 `MIN_TERMINAL_WIDTH = 320px`；
    - 渲染时按当前视口宽 `vw` 动态计算有效宽度（**绝不覆写用户持久化偏好**）：
      1. 若 `sidebarEffective + 320 + panelEffective <= vw`：按偏好直接渲染；
      2. 若超出：先将右侧面板有效宽压缩至最低 `320px`；
      3. 若仍超出（例如左栏偏好 `480px`、视口 `1024px`）：再将展开态左侧栏有效宽临时压缩至 `max(220, vw - 320 - panelEffective)`（此时 `220 + 320 + 320 = 860 <= 1024`，零溢出且不强行折叠左栏）；
  - **统一拖拽暂停信号**：左右两侧拖拽共用单一 `layoutResizing = sidebarResizing || panelResizing` 透传给 `TerminalView` 的 `fitPaused()` 路径；取消拖拽、失去指针捕获或跨断点一律结清，松手后一次性恢复 `fit` 并触发 Spec 026 全宽自动收敛复核，拖拽期间零高频 WS `resize` 帧。
- **移动端（`< 64rem`）**：
  - 顶栏新增同一「项目文件」图标按钮；在 `375px` 宽度下顶栏保持单行、无横向溢出、相邻标题与按钮不重叠（`scrollWidth <= clientWidth`）；
  - 打开面板呈现全屏模态抽屉（`<div role="dialog" aria-modal="true" aria-label="项目文件">`），具备模态焦点管理并纳入 `TerminalView.vue` 的 `OPEN_OVERLAY` 浮层判断；
  - **统一历史栈状态机（由 `App.vue` 单一入口管理）**：
    - 每次页面加载生成一次性内存 `pageEpoch`，写入本页压入/替换的所有 `history.state`（`{ limpetSession, limpetName, limpetPanel?, limpetEpoch: pageEpoch }`）；
    - 仅移动端从终端打开面板时压入 `{ limpetSession, limpetName, limpetPanel: true, limpetEpoch: pageEpoch }`；点击关闭按钮优先 `history.back()`（由 `popstate` 收敛关闭面板回到终端）；
    - 若在处于 `limpetPanel` 历史层时发生「切换会话」、「返回会话列表」或「窗口拉宽跨过 `>= 64rem`」：先关闭面板并消费掉该面板层再推进目标动作，**严禁直接对 `limpetPanel` 栈顶 `replaceState` 为新会话**；
    - **`popstate` 防复活校验**：
      - 任何 `state.limpetEpoch !== pageEpoch` 的条目（包含刷新前残留的一层终端项或两层面板项），一律视为过期条目——绝不激活旧会话，直接归位到会话列表并原地清理；
      - 同轮页面内收到 `state.limpetPanel === true` 时，仅当 `state.limpetSession === activeId.value && !desktop.value` 才打开面板；若为切会话后残留的旧会话前进项或已处于桌面端，绝不复活旧会话，也**不得原地 `replaceState` 将该面板槽位改写为重复的终端项**，而是直接调用 `history.back()` 沿历史栈退回上一条唯一有效的终端项，守住「一次返回回列表」不变量；
    - 页面刷新重载（`onMounted`）时清理当前栈顶残留标记（配合 `pageEpoch` 使退栈落回旧层时同样安全归位），守住既有 S4 刷新落点与单步返回列表语义；
    - 活跃的已结束会话（`slot.ended`）保持可开面板只读审阅，关面板回到该结束会话页。
- **会话切换、刷新、鉴权与 `/file/raw` `409` 恢复**：
  - 面板由 `App.vue` 单实例托管并绑定 `activeId`；切换活跃会话立即中止上一会话的在途请求并重新加载；面板从关闭切为打开时自动刷新最新状态，平时不轮询（提供显式刷新按钮）；
  - 所有 JSON API 请求复用现有 `request()` 的 `redirect: 'manual'` + `cache: 'no-store'` + `opaqueredirect → store.authExpired.value = true` 机制；
  - **图片与下载的 `409` / 鉴权统一恢复**：
    - 图片 `<img>` `onerror` 时通过 `request()` 探测一次 `GET /api/term/{id}/project`：若命中 `opaqueredirect` 置 `authExpired = true`；若返回 `200` 且新 `projectKey !== currentKey` 则自动刷新面板上下文并轻提示「项目目录已切换」；若 `projectKey` 未变则显示图片加载失败；
    - 点击下载按钮前先用 `request()` 核对一次 `/project` 的 `projectKey`（若已切换则先刷新面板并提示重新选择，避免浏览器导航落入 `409` 错误页）；核对一致后发起带 `root=<projectKey>` 的原生流式下载（Access 过期或中途失败按浏览器下载/重登上下文处理）。

### 4.2 面板双 Tab 内容交互
面板顶部紧凑栏：项目名 + 分支徽标 + 「变更 / 文件」切换 + 刷新 + 关闭。**严禁在面板内使用匹配 `header [data-status]` 的元素**，不得使用 `<main>` 或 `<aside aria-label="会话列表">`。

1. **「变更」Tab（Git 仓库默认打开；非 Git 目录自动切到「文件」Tab，手动切回时提示「当前目录不是 Git 仓库」）**：
   - **未提交变更**：展示状态标签（`已暂存`/`未暂存`/`新增`/`删除`/`重命名`/`类型变更`/`冲突`）与行统计；
     - 同一文件具备多个可用 `scopes` 时，Diff 顶部提供 `全部 / 未暂存 / 已暂存`（或 `未跟踪`）切换；若 `scope=all` 返回 `emptyNetDiff: true`，给出明确提示「相对 HEAD 净差异为空，可切换已暂存 / 未暂存查看」；
     - 冲突项（`conflicted: true`）标「冲突」徽标，点击后直接展示合并冲突状态说明与「查看完整文件」按钮（首期不将 combined diff 送入普通 Unified/Split 解析器）；
     - 工作区干净时显示「工作区无未提交改动」，下方紧接最近提交列表；
   - **最近提交**：默认展示前 20 条（短 hash、提交标题、相对时间），点击展开该提交改动文件列表（含 merge commit 第一父改动与首提交），点文件查该提交下的 diff；
   - **Diff 查看器**：窄面板/移动端（`< 560px`）默认 **Unified**，宽面板（`>= 560px`）支持 `Unified / Split` 切换；展示旧/新行号、增删高亮、轻量语法高亮（`highlight.js/lib/core` 按需语言子集，适配深/浅双主题）、软换行开关；仅当文件在当前工作区存在且未被删除时显示「查看完整文件」按钮，已删除或不存在的历史文件不提供必然 `404` 的工作树查看/下载入口；超过 `512 KiB` 的大 diff 展示清晰降级提示（含 `512 KiB` 上限说明）。

2. **「文件」Tab**：
   - 面包屑路径（相对 `projectRoot`）+ 显示隐藏文件开关 + 刷新按钮 + 单层懒加载目录列表（越界/悬空软链置灰标注且禁用点击）；
   - **文本代码**：行号、滚动定位并高亮目标行、轻量语法高亮、软换行、复制全文、下载；
   - **Markdown**：支持 `预览 / 源码` 切换（默认「预览」；带行号跳转时自动切到「源码」并定位高亮该行）；经 `marked` + `DOMPurify` 清洗后挂载；点击 `<a>` 链接按严格规则拦截：
     - `#fragment`：页内锚点平滑滚动；
     - 相对路径：按**当前 `.md` 所在目录**规范化，留在 `projectRoot` 内则在面板中打开对应文件/目录（支持 `file.md#heading`），越界则拦截提示；
     - 外部链接：仅放行 `http:` / `https:` 并以 `target="_blank" rel="noopener noreferrer"` 打开，其余协议一律拒绝；
   - **图片**：适应容器预览（透明背景棋盘格衬底）+ 元信息 + 下载；
   - **二进制 / 超大文件**：清晰原因提示 + 文件大小/MIME + 下载按钮。

### 4.3 终端路径点击跳转契约
- **识别与宽字符坐标映射**：
  - 在 `TerminalView.vue` 注册自定义 xterm `ILinkProvider`（注册顺序保持 OSC 8 与 `WebLinksAddon` 优先，不拦截 `http(s)://` / `mailto:`）；
  - OSC 8 链接使用底层 URI，显示文字可以是「Spec 005」等标签。仅接受 `http:`、`https:` 和 host 为空或 `localhost` 的 `file:`。本地文件解码百分号编码，支持 `#L10`、`#L10-L20`（定位起始行）及路径末尾的 `:42`、`:42:5`。拒绝远端文件 host、畸形文件编码和其他协议；
  - 合并 xterm `isWrapped` 软折行后提取路径候选（`path:line`、`path:line:col`、`path(line,col)`、`path#Lline`、`./...`、`a/` `b/`、项目内绝对路径与常见根目录文件名），过滤 URL 与 `host:port`；
  - 将正则字符串索引经 buffer cell 宽度映射到 xterm 一基闭区间 `range`（参考 `@xterm/addon-web-links` 的 `_mapStrIdx` 宽字符处理），保证含中文、emoji、组合字及软折行的文本点击坐标零偏移（明确边界：TUI 自行插入硬换行或框线 `│` 切碎的路径不做启发式拼接）。
- **桌面端事件归属（`pointer: fine`）**：
  - 普通终端（`terminal.modes.mouseTrackingMode === 'none'`）：无选区时，明文路径通过 xterm `ILinkProvider` 单击触发 `/resolve`。OSC 8 由 xterm `linkHandler` 接管，本地文件走同一个 `/resolve`，网页用带 `noopener,noreferrer` 的新窗口打开。刷新并重新接入后，快照重放中的 OSC 8 文件链接仍支持定位；
  - **TUI 鼠标追踪开启时（`terminal.modes.mouseTrackingMode !== 'none'`）**：普通单击归 TUI。**仅 `Ctrl`（Windows/Linux）或 `Cmd`（macOS）+ 左键单击**激活链接，capture 阶段先用 buffer cell 命中悬停 OSC 8 范围，再查明文路径。命中后阻断 `mousedown` 和匹配的 `mouseup`，确认无拖动后按普通模式打开文件或网页，该次点击向 PTY 上报零鼠标帧；
  - 命中文件则打开面板定位并高亮目标行（Markdown 带行号自动切源码）；命中目录则进入该目录；未命中弹轻提示「项目内未找到：<target>」不抢终端焦点。
- **移动端事件归属（`pointer: coarse`）**：
  - 明文路径直接复用 `terminal-touch-gesture.ts` 判定的**干净短轻点**（无长按选区、无捏合、无滚动位移），按触点映射 buffer cell。OSC 8 的兼容鼠标激活还须匹配同一次轻点的触点和链接范围，并在 500 ms 内发生。仅本地文件链接可触发胶囊，网页链接不触发应用导航；
  - 命中候选时静默请求 `/resolve`，请求绑定 `(sessionId, connectionEpoch, tapToken)`，期间若发生滚动、输入、切会话或失活立即作废；
  - 仅当回包 `exists === true` 且代次仍有效时，在快捷键条上方弹出可关闭胶囊 `打开 <短路径>[:行号]`（胶囊携带该次 `/resolve` 返回的 `projectKey`，与选区浮条、OSC 52 提示协调互斥，滚动/输入/切会话/6s 后自动收起）；未命中静默忽略，不打扰输入与手势；点胶囊以该 `projectKey` 对齐并打开全屏抽屉直达目标文件与行号。

---

## 五、非目标（Explicit Non-Goals）

1. **不做任何写操作**：不支持编辑保存、重命名、新建/删除文件、上传或任何 Git 写操作；
2. **不做前台临时子命令目录追踪**：明确锚定 PTY 根进程 `cwd`，不引入易抖动的前台子进程猜测；
3. **不做项目外目录浏览、全仓库全文搜索（ripgrep）、LSP 代码跳转或后台 `inotify` 监听**；
4. **不引入 Monaco / CodeMirror 等重型编辑器**；
5. **不做 `.gitattributes` clean filter / partial clone 静态前置审计**。

---

## 六、验收标准

### 6.1 后端 Go 单测（`go test -race -count=1 ./server`）
1. **实时 `cwd` 与项目根锚定**：覆盖 Web 启动与 **CLI 首次 `start`（多线程 goroutine 启动 PTY）** 两条路径、真实子进程 `cd` 实时跟随、子目录 Git 仓库与非 Git 目录、已结束会话回退 `reg.Cwd`、`rev-parse` 非仓库降级 vs 超时/权限/损坏配置/**移动后失效 worktree** 保留报错、目录名末尾空格保留；
2. **跨请求身份与 `os.Root` 边界**：覆盖 `root=<projectKey>` 一致放行、项目切换返 `409`（`code: project_changed`）、同仓子目录 `cd` 不失效；覆盖 `..`/前导 `/`/NUL/越界软链（`403`）/项目内绝对软链放行/悬空软链（目录标 `dangling`、直读 `404`）/无写端 FIFO 非阻塞拒绝（`/file`、`/file/raw` 与 `/files` 均返 `400` 且不阻塞）；覆盖 `/file/raw` 安全头（`nosniff`、`sandbox` CSP、非白名单强制 `attachment`）；
3. **Git 只读契约**：覆盖空仓库（0 commit，含 unborn `scope=all`）、首个 root commit、merge commit（`--diff-merges=first-parent`，验证不包含第二父独有改动）、含空格/中文/方括号 `[id].vue`/前导 `-` 路径、rename 精确配对双路径增量 diff（及拒绝伪配对输出双文件）与 `status -z`/`numstat -z` 字段顺序、同文件 staged+unstaged（含净 diff 为空 `emptyNetDiff`）、`T` 与 unmerged 冲突态（工作区 diff 返回 `conflicted: true` 不输出 combined diff，同时验证同名文件处于工作区冲突时查历史 commit diff 仍正常返回该提交 patch）、untracked 合成 diff（含空文件与无末尾换行）、二进制与 >512 KiB 超限中止（进程组清理无泄漏）、`--no-ext-diff --no-textconv` 屏蔽外部 diff、`hash` 防注入。

### 6.2 前端单测与构建（`pnpm --dir web test` & `pnpm --dir web build`）
1. 纯逻辑单测覆盖：Unified Diff 解析与 Split 对齐、终端路径提取与中文/emoji 宽字符 cell 坐标映射（含软折行）、三栏有效宽度让宽算子（含 `1024px` + 左栏 `480px` 偏好不溢出且不改偏好）；
2. TypeScript 检查与生产构建零报错，依赖精简（不引入空壳 `@types/dompurify`）。

### 6.3 内嵌构建与真实浏览器端到端验收（独立隔离临时 `LIMPET_HOME`）
1. **Git 变更与自动 Commit 审阅**：未提交改动（staged + unstaged + untracked + 冲突/删除）与普通/merge commit（仅第一父改动）展开、Unified/Split 切换、冲突项展示说明与查看完整文件、已删除文件不给工作树下载按钮、`cd` 切仓后点击旧列表与旧图片预览触发 `409`/探测自动刷新；
2. **文件浏览、预览与安全**：多级目录懒加载、隐藏文件、代码高亮行号、Markdown 预览与源码切换（验证 `<img onerror>`/`<script>` 清洗、子目录 `.md` 相对链接跳转、`#fragment` 锚点）、图片正常加载、>1 MiB/二进制降级下载、越界与悬空软链置灰且接口拒绝、面板接口 `302` 触发 `authExpired` 登录失效提示；
3. **终端路径点击跳转**：
   - 桌面普通终端单击 `sub/demo.go:15`、中文行内路径与软折行路径直达高亮；`README.md:5` 自动切源码定位；TUI 鼠标追踪开启时普通单击归 TUI、不误开面板，`Ctrl/Cmd + 单击` 独立命中打开目标文件且断言未向 PTY 发送鼠标上报帧；
   - 移动 `375px` 干净轻点真实路径出胶囊、点胶囊开全屏抽屉；实测「开面板后切会话 + 前进落到失效面板项后退回唯一终端再单步返回列表」「跨 `64rem` 断点」「刷新重载后后退」均无脏历史项复活旧会话或复制双层终端项；
4. **量化布局与既有回归**：
   - 桌面 `1024px`（左栏设最大偏好 `480px`）与移动 `375px` 视口下，DOM 量化校验顶栏单行无溢出、三栏不挤压溢出、右侧拖拽期间零 WS `resize` 帧、松手恢复 `fit`/Spec 026 收敛；
   - 原样运行 `tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿。

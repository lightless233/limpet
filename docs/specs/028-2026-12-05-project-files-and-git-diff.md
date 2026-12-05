# Spec 028：项目文件只读浏览、Git Diff 审阅与终端路径跳转

- **日期**：2026-12-05
- **状态**：草案（待用户确认）
- **关联与范围**：
  - 涉及 `server/`（会话实时工作目录探测、只读项目文件与 Git 查询 HTTP API、路径解析与越界防护）与 `web/`（桌面右侧可调宽面板 / 移动全屏抽屉、变更与最近 Commit Diff 查看器、文件树与代码/Markdown/图片预览、终端路径点击跳转）；
  - 不修改 worker 二进制协议、SQLite schema、`tests/limet-reconnect-browser-test.mjs` 或 `deploy/install.sh`；
  - 完整保留 [Spec 006](006-2026-11-26-local-cli-attach.md) CLI 所有权、[Spec 014](014-2026-12-01-canvas-touch-selection.md) 画布触控选区、[Spec 015](015-2026-12-01-resizable-sidebar-and-icon-rail.md) 侧栏调宽与 `fitPaused()`、[Spec 016](016-2026-12-01-session-keepalive-pool.md) 保活池、[Spec 025](025-2026-12-03-keepalive-render-pause-and-webgl-recovery.md) 离屏暂停、[Spec 026](026-2026-12-04-full-width-display.md) 全宽显示，以及 `tests/limet-reconnect-browser-test.mjs` `S1–S10` 全部既有回归断言。

---

## 一、背景与用户确认需求

远程（尤其是手机或外网浏览器）通过 Limpet 盯跑 AI coding agent 时，终端被全屏 TUI 占用，难以顺手查看 AI 刚刚修改了哪些文件、具体 diff、生成的文档/代码或测试截图；在手机竖屏另开 Shell 跑 `lazygit` / `git diff` 也存在折行混乱、触控滚动与复制不便的问题。

用户已确认的核心范围：
1. **原生内置**：直接集成进 Limpet 单二进制（Go 后端 + 内嵌 Vue 前端），复用既有会话与 Cloudflare Access 门禁，不另起服务或端口；
2. **严格只读**：仅提供查看与原始文件下载，不提供在线编辑、删除、上传或任何 Git 写操作（stage/commit/discard 等留给终端）；
3. **目录限制在当前项目**：所有浏览、Diff 与下载严格锚定并限制在当前会话所属项目根目录内；
4. **首期包含终端路径跳转**：识别终端输出中的项目内文件路径及行号，支持点击/轻点直达面板对应文件与行号。

---

## 二、当前项目锚定与安全边界

### 2.1 会话有效工作目录（`effectiveCwd`）解析
收到任一 `/api/term/{id}/...` 请求时，后端按会话 ID 按需解析（零常驻轮询、不改动 worker 协议）：

1. **会话存在性检查**：
   - 若 `id` 不在当前 `sessions` 也不在 `registry`：返回 `404 Not Found`（`{"error": "会话不存在"}`）；
   - **已结束但仍在 `registry` 中的会话**（例如命令跑完退出的会话标签页）：允许继续使用其记录的启动目录 `reg.Cwd` 进行只读审阅。
2. **活跃会话实时目录探测（Linux `/proc` 按需读取）**：
   - 服务端记录活跃 worker 的进程 `pid`（来自既有握手 `handshakeAck.PID`）；
   - 当会话活跃且 `pid > 0` 时，服务端尝试读取 `/proc/<worker_pid>/task/<worker_pid>/children`，筛选出持有控制终端的 PTY 根子进程（`/proc/<child>/stat` 中 `sid == child_pid` 且 `tty_nr != 0`；若存在多个候选，取进程启动时间 `starttime` 最早者，规避 Spec 027 `SUBREAPER` 过继孤儿干扰），并 `os.Readlink("/proc/<child>/cwd")`；
   - 若实时读取到的路径是存在的绝对目录，将其作为 `effectiveCwd`；
   - 任何探测失败（非 Linux、权限不足、进程刚退出、目标目录已删除、旧记录缺 `pid`）一律静默回退到 `reg.Cwd`。
3. **目录有效性**：若最终 `effectiveCwd` 为空、非绝对路径或磁盘上不再是可读目录，返回 `404 Not Found`（`{"error": "会话工作目录不存在或不可访问"}`）。

### 2.2 项目根目录（`projectRoot`）判定
基于 `effectiveCwd` 经 `filepath.EvalSymlinks` 规范化后的真实路径 `realCwd`：
- 后端执行 `git -C <realCwd> rev-parse --show-toplevel`（带 `GIT_OPTIONAL_LOCKS=0`、超时 `3s` 且绑定请求 `ctx`）：
  - **命中 Git 仓库**（含普通仓库、Git worktree、子模块）：`projectRoot = EvalSymlinks(toplevel)`、`isGit = true`、`initialDir = filepath.Rel(projectRoot, realCwd)`（`.` 归一化为空串 `""`，使子目录启动的会话在文件树中默认聚焦到其子目录，同时可向上浏览到仓库根并打开全仓库 Git diff 路径）；
  - **非 Git 目录**（退出码非 0 或宿主机未安装 `git`）：`projectRoot = realCwd`、`isGit = false`、`initialDir = ""`。

### 2.3 路径越界与符号链接防护
所有接受路径参数的只读接口均使用**相对路径 `relPath`**（`/` 分隔，允许为空代表 `projectRoot` 本身）：
1. **词法校验**：拒绝包含 NUL 字节、前导 `/`、反斜杠 `\`、或清洗后等于 `..` / 以 `../` 开头的路径（返回 `400 Bad Request`）；
2. **文件系统实路径边界（用于目录浏览、文件读取、原始流下载与终端路径解析）**：
   - 拼接 `candidate = filepath.Join(projectRoot, filepath.FromSlash(relPath))`；
   - 对 `candidate` 执行 `filepath.EvalSymlinks`；若目标不存在返回 `404 Not Found`；
   - 计算 `filepath.Rel(projectRoot, resolved)`：若结果为 `..` 或以 `../` 开头，说明经符号链接逃逸出项目根目录，**必须拒绝并返回 `403 Forbidden`**（`{"error": "路径指向当前项目目录之外，已禁止访问"}`）；
3. **已删除文件的 Git Diff 例外**：Git 提交历史或工作区中已被删除的文件在磁盘上不再存在，跳过 `EvalSymlinks`，仅做严格词法校验并通过 `-- <relPath>` 传给 `git -C <projectRoot>`（禁止参数注入，拒绝以 `-` 开头作为选项解释）。

### 2.4 只读与 XSS / 安全响应头契约
- 全部新增路由仅限 `GET` 方法，自动继承服务端 `http.NewCrossOriginProtection()` 与前置 Cloudflare Access 门禁；
- `GET /api/term/{id}/file/raw`：
  - 始终设置 `X-Content-Type-Options: nosniff` 与 `Cache-Control: no-store`；
  - 仅当 `download != 1` 且文件属于安全图片预览白名单（`png` / `jpeg` / `gif` / `webp` / `bmp` / `avif` / `ico` / `svg`）时以内联方式返回，且**必须附加 `Content-Security-Policy: default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox`**，确保直接访问 `.svg` 等 raw URL 永不在 Limpet 同源执行脚本；
  - 当 `download=1` 或文件不属于安全图片白名单时，强制返回 `Content-Disposition: attachment; filename*=UTF-8''...` 与 `application/octet-stream`（防 HTML/JS/SVG 同源打开触发 XSS）；
- 前端 Markdown 预览必须经 `DOMPurify` 白名单清洗后再挂载 DOM，剥离 `<script>`、`<iframe>`、`on*` 事件与 `javascript:` URL。

---

## 三、后端 HTTP API 契约

统一响应格式：`application/json; charset=utf-8`（`/file/raw` 除外）；错误统一为 `{"error": "<可读中文说明>"}`。所有 Git 子进程统一设置 `GIT_OPTIONAL_LOCKS=0`、`GIT_TERMINAL_PROMPT=0`、`LC_ALL=C.UTF-8`（防止锁冲突、弹认证交互或本地化输出干扰解析），并绑定 `r.Context()` 与单项超时（默认 `5s`，`rev-parse` 为 `3s`）。

### 3.1 项目元信息：`GET /api/term/{id}/project`
返回当前会话锚定的项目上下文：
```json
{
  "sessionId": "0123456789abcdef",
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
- Git 空仓库（尚未有任何 commit / unborn HEAD）：`isGit: true`、`emptyRepo: true`、`branch` 尽力返回当前符号分支名（如 `master`/`main`），不报错；
- 游离 HEAD：`detached: true`，`branch` 为空串，`head` 为短 hash。

### 3.2 Git 未提交变更：`GET /api/term/{id}/git/status`
- 非 Git 目录返回 `200 OK`：`{"isGit": false, "changes": []}`（不以 500/400 污染控制台）；
- Git 目录通过 `git status --porcelain=v1 -z -uall` 解析（`-z` 原生处理含空格、中文、引号路径及重命名），并结合 `git diff --numstat -z` 与 `git diff --cached --numstat -z` 补齐行数统计：
```json
{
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
      "unstaged": " ",
      "untracked": false,
      "additions": 12,
      "deletions": 4,
      "binary": false
    }
  ]
}
```
- **状态语义**：
  - `staged` / `unstaged` 为单字符状态码（`' '` / `'M'` / `'A'` / `'D'` / `'R'` / `'C'` / `'U'`）；未跟踪文件 `untracked: true`、`staged: "?"`、`unstaged: "?"`；
  - 同一文件若同时存在 staged 与 unstaged 改动，列表中保持单条记录（由 `staged`、`unstaged` 两个字段同时体现，前端展示明确徽标并允许切换查看范围），避免同一文件反复刷屏；
  - 列表上限 `500` 条，超出时截断并置 `truncated: true`、`totalCount` 保留总数；
  - 未跟踪文件的行数统计仅对 `<= 256 KiB` 的非二进制文件计数，超出或二进制文件不扫盘（`additions: 0`）。

### 3.3 Git 最近提交列表：`GET /api/term/{id}/git/commits?limit=20`
- `limit` 默认 `20`，范围钳制至 `[1, 50]`；
- 非 Git 目录返回 `{"isGit": false, "commits": []}`；空仓库返回 `{"isGit": true, "emptyRepo": true, "commits": []}`；
- 正常返回：
```json
{
  "isGit": true,
  "emptyRepo": false,
  "commits": [
    {
      "hash": "4c6be99...",
      "shortHash": "4c6be99",
      "subject": "docs: mark server performance work implemented",
      "author": "lightless233",
      "committedAt": "2026-12-04T14:51:00+08:00"
    }
  ]
}
```

### 3.4 单个 Commit 变更文件清单：`GET /api/term/{id}/git/commit/{hash}`
- `hash` 必须匹配 `^[0-9a-fA-F]{4,40}$`（防参数注入，否则 `400`）；未知提交返回 `404`；
- 使用 `git diff-tree --root --no-commit-id -r -M --name-status -z <hash>` 与 `--numstat -z`（`--root` 确保仓库首个提交同样正常展示全部新增文件）：
```json
{
  "hash": "4c6be99...",
  "shortHash": "4c6be99",
  "subject": "...",
  "body": "...",
  "author": "lightless233",
  "committedAt": "2026-12-04T14:51:00+08:00",
  "truncated": false,
  "totalCount": 2,
  "files": [
    {
      "path": "docs/specs/027-2026-12-04-server-performance-and-subreaper.md",
      "oldPath": "",
      "status": "M",
      "additions": 8,
      "deletions": 2,
      "binary": false
    }
  ]
}
```
- 文件列表上限 `500` 条，超出设 `truncated: true`。

### 3.5 单文件 Diff：`GET /api/term/{id}/git/diff`
查询参数：`path`（必填，相对项目根）、`commit`（可选，4–40 位 hex）、`scope`（`commit` 为空时有效，枚举：`all` | `unstaged` | `staged` | `untracked`，默认 `all`）。
- 行为分派：
  - `commit` 非空：`git diff-tree --root -p -M --unified=3 <commit> -- <path>`；
  - `scope=staged`：`git diff --cached -M --unified=3 -- <path>`；
  - `scope=unstaged`：`git diff -M --unified=3 -- <path>`；
  - `scope=untracked`：校验 `path` 实路径在 `projectRoot` 内后读取文件并合成为标准 unified diff（`--- /dev/null`、`+++ b/<path>`、`@@ -0,0 +1,N @@`）；若为二进制或超出 `512 KiB` 则直接返回 `binary: true` 或 `tooLarge: true`；
  - `scope=all`：若仓库已有 `HEAD` 且文件已被跟踪，执行 `git diff HEAD -M --unified=3 -- <path>`（合并展示相对 `HEAD` 的完整改动）；若仓库为 `emptyRepo` 或文件为 untracked，自动按 `staged` 或 `untracked` 分支处理。
- 大小与二进制保护：
  - 单个 diff 响应上限 `512 KiB`（读取子进程输出带上限截断）；超出时返回 `tooLarge: true`（或保留前段并设 `truncated: true`——统一规定：**超过 `512 KiB` 时直接置 `tooLarge: true`、`diff: ""` 并附 `sizeBytes`，引导用户直接打开原文件查看或下载**，避免半截 hunk 解析错乱）；
  - 命中 `Binary files ... differ` 或 `GIT binary patch` 时置 `binary: true`、`diff: ""`。
- 响应结构：
```json
{
  "path": "server/handlers.go",
  "oldPath": "",
  "scope": "all",
  "commit": "",
  "binary": false,
  "tooLarge": false,
  "sizeBytes": 2048,
  "diff": "diff --git a/server/handlers.go b/server/handlers.go\n..."
}
```

### 3.6 目录浏览：`GET /api/term/{id}/files?path=<relDir>&hidden=0|1`
- 懒加载单层目录（绝不递归扫描整个项目）；
- `path` 为空时列出 `projectRoot`；`hidden` 默认 `0`（隐藏 `.` 开头的文件与目录；`hidden=1` 时一并列出）；
- 对每个符号链接条目调用 `EvalSymlinks` 判定目标类型与是否越界：若目标在项目外，标记 `outsideRoot: true`（前端置灰标注「项目外」，不可打开）；
- 排序规则：目录优先于文件，同类按名称不区分大小写升序（同串再按区分大小写决胜）；
- 响应结构：
```json
{
  "path": "web/src",
  "parent": "web",
  "entries": [
    {
      "name": "components",
      "path": "web/src/components",
      "kind": "dir",
      "size": 0,
      "mtime": "2026-12-05T10:00:00Z",
      "isSymlink": false,
      "outsideRoot": false
    }
  ]
}
```

### 3.7 文件预览元数据与内容：`GET /api/term/{id}/file?path=<relPath>`
- 校验 `relPath` 为项目根内的常规文件（指向目录返 `400`，越界 symlink 返 `403`，不存在返 `404`）；
- 分类与上限（单一真相，顺序判定）：
  1. **图片预览**：扩展名命中安全图片白名单（`.png/.jpg/.jpeg/.gif/.webp/.bmp/.avif/.ico/.svg`）：
     - 若文件 `<= 10 MiB`：`kind: "image"`，返回 `mime` 与 `rawUrl`；
     - 若文件 `> 10 MiB`：`kind: "too_large"`，前端提供下载按钮；
  2. **超大文件**：文件 `> 1 MiB`（`1048576` 字节）：直接返回 `kind: "too_large"`、`limitBytes: 1048576`，不读入内存；
  3. **二进制检测**：读取前 `8 KiB` 检查是否含 `0x00` NUL 字节，或非空文件经 UTF-8 有效性判定非法字节比例过高（且非纯文本 MIME）→ 返回 `kind: "binary"`、`mime`；
  4. **文本文件**：返回 `kind: "text"`、`content`、`lineCount`、`language`（按扩展名/文件名推导，如 `go`/`typescript`/`vue`/`rust`/`markdown`/`json`/`yaml`/`toml`/`bash` 等）、`isMarkdown`（`.md`/`.mdx`/`.markdown`）。
- 响应结构：
```json
{
  "kind": "text",
  "path": "server/handlers.go",
  "name": "handlers.go",
  "size": 9778,
  "mtime": "2026-12-04T14:46:00Z",
  "mime": "text/plain; charset=utf-8",
  "language": "go",
  "isMarkdown": false,
  "lineCount": 332,
  "content": "package main\n...",
  "rawUrl": "/api/term/0123456789abcdef/file/raw?path=server%2Fhandlers.go"
}
```

### 3.8 原始文件流 / 下载：`GET /api/term/{id}/file/raw?path=<relPath>&download=0|1`
- 严格通过 2.3 实路径校验与 2.4 安全响应头流式输出文件内容（`http.ServeContent` 或流式拷贝，避免将大文件整块读入内存）。

### 3.9 终端路径解析：`GET /api/term/{id}/resolve?target=<rawTarget>`
供前端点击终端内识别到的路径时校验并归一到 `projectRoot` 相对路径：
1. 预处理：去掉前导 `file://`；若带末尾行/列号后缀由前端拆离后仅传纯路径（后端若仍收到空白则 `TrimSpace`）；
2. 按优先级尝试解析，每步均须通过 `EvalSymlinks` 且严格落在 `projectRoot` 内：
   - 若为绝对路径：直接检验是否位于 `projectRoot` 内；
   - 若为相对路径：
     1. 先相对 `effectiveCwd`（处理在子目录 `web/` 启动会话时终端输出的 `src/App.vue`）；
     2. 再相对 `projectRoot`（处理 `git diff` 或构建输出的项目根路径 `web/src/App.vue`）；
     3. 若以 `a/` 或 `b/` 开头（Git unified diff 常见前缀），剥离前缀后再相对 `projectRoot` 尝试。
3. 返回：
   - 命中：`{"exists": true, "kind": "file"|"dir", "path": "<relPathFromProjectRoot>"}`；
   - 未命中或越界：`{"exists": false}`（返回 `200 OK`，避免把点击普通文本当成服务端报错）。

---

## 四、前端界面、交互与终端联动契约

### 4.1 布局与持久化
- **桌面端（`>= 64rem`，与 Tailwind v4 `lg:` 一致）**：
  - 顶栏右侧新增按钮：`aria-label="项目文件"`、`:aria-pressed="panelOpen"`（使用明确表达文件/仓库审阅语义的图标）；
  - 面板打开且存在 `activeId` 时，`App.vue` 切换为三栏网格：`左侧会话栏 | 中间终端舞台 | 右侧项目面板（<aside aria-label="项目文件">）`；
  - 右侧面板配备垂直拖拽调宽句柄（与左侧 `.sidebar-resizer` 保持同等视觉与键盘无障碍规范）：
    - 默认宽 `440px`，允许范围 `[320px, min(720px, 55vw)]`（同时保证中间终端舞台最小留宽 `>= 320px`，窗口收窄时自动钳制不挤压溢出）；
    - 面板开关与宽度偏好持久化到 `localStorage['limpet.project-panel']`；
    - 拖拽右侧句柄期间，复用 `TerminalView` 的 `sidebarResizing`（扩展为统一的布局拖拽暂停信号）暂停终端 `fit`，松手后一次性恢复 `fit` 并触发 Spec 026 全宽自动收敛检查，防止高频 PTY `resize` 风暴；
- **移动端（`< 64rem`）**：
  - 顶栏新增同一「项目文件」图标按钮；在 `375px` 宽度下顶栏必须保持单行、无横向溢出、且左侧会话名保留可读空间（`scrollWidth <= clientWidth`）；
  - 点击打开全屏覆盖抽屉（`<div role="dialog" aria-modal="true" aria-label="项目文件">`）；
  - **浏览器历史栈协同**：移动端打开面板时压入 `{ limpetSession, limpetName, limpetPanel: true }`（若当前已在终端页），使系统侧滑返回 / 浏览器后退**仅关闭面板回到终端**，而不退回会话列表；关闭按钮触发 `history.back()`（或无标记时直接关闭状态）；桌面端面板开关不污染 `history` 栈。
- **会话切换与刷新**：
  - 面板由 `App.vue` 单实例托管并绑定当前 `activeId`；切换活跃会话时立即取消上一会话的在途请求，切换到新会话项目上下文并刷新当前视图；
  - 面板内不主动轮询，提供显式「刷新」按钮；每次从关闭切为打开时自动拉取最新状态（解决“AI 刚改完，我点开面板就要看到最新改动”）。
- **Access 鉴权失效一致性**：
  - 所有面板 API 请求统一使用 `redirect: 'manual'`、`cache: 'no-store'`；遇到 `res.type === 'opaqueredirect'` 时置 `store.authExpired.value = true`，面板展示统一的登录失效提示，不静默吞错。

### 4.2 面板双 Tab 内容交互
面板顶部紧凑栏：项目名 + 分支徽标（若 Git）+ 「变更 / 文件」分段切换 + 刷新按钮 + 关闭按钮（桌面端显示宽度可调，移动端显示返回/关闭）。**严禁在面板内使用匹配 `header [data-status]` 的元素**，避免干扰既有测试选择器。

1. **「变更」Tab（默认打开 Tab；非 Git 项目自动切到「文件」Tab，切回变更时显示「当前目录不是 Git 仓库」）**：
   - 分区 1：**未提交变更**（带变更文件总数徽标）：
     - 列出所有未提交文件，显示状态标签（`已暂存`/`未暂存`/`新增`/`删除`/`重命名`）与 `+N / -M`；
     - 若文件同时有 staged 和 unstaged 改动，Diff 视图顶部提供 `全部(HEAD) / 未暂存 / 已暂存` 切换；
     - 工作区干净时简洁显示「工作区无未提交改动」，下方紧接最近 Commit 列表（契合 AI 自动 commit 工作流）。
   - 分区 2：**最近提交**（可折叠/默认展示前 20 条）：
     - 每条显示短 hash、提交标题、相对时间；
     - 点击某条 commit 展开该提交改动的全部文件列表（含 `+N / -M`），点击任一文件查看该提交下的 Diff。
   - **Diff 查看器**：
     - 移动端与较窄面板（`< 560px`）默认 **Unified 单栏**；宽面板（`>= 560px`）提供 `Unified / Split` 切换；
     - 展示旧/新行号、增删高亮背景、轻量语法高亮、软换行开关，以及「查看完整文件」快捷入口（文件未删除时一键切到文件预览定位该文件）；
     - 二进制或超过 `512 KiB` 的大 diff 显示清晰说明并提供「打开原文件 / 下载」入口。

2. **「文件」Tab**：
   - 顶部提供面包屑路径（相对 `projectRoot`，可点任意父级目录返回）+ 「显示隐藏文件」开关 + 刷新按钮；
   - 懒加载当前目录子项（目录优先、图标区分目录/文件/越界软链）；目录浏览与文件查看在窄面板/移动端为列表↔详情切换（带返回按钮），在较宽面板可保持轻量单层切换或记忆滚动位置；
   - **文件查看器**：
     - **文本代码**：行号（支持定位与高亮目标行，持续闪烁/高亮便于扫一眼定位）、轻量语法高亮（`highlight.js/lib/core` 按需加载常用语言子集）、软换行开关、一键复制全文、下载按钮；
     - **Markdown**：默认提供 `预览 / 源码` 切换（默认进入「预览」，当携带行号跳转如 `README.md:42` 时自动切到「源码」并定位到第 42 行！）；渲染经 `marked` + `DOMPurify` 清洗；Markdown 内的项目相对链接点击后在面板内打开对应文件，外部 `http(s)://` 链接 `target="_blank" rel="noopener noreferrer"`；
     - **图片**：居中适应容器预览（支持深浅色背景格子衬托透明 PNG）+ 尺寸/大小元信息 + 下载按钮；
     - **二进制 / 超大文件**：明确提示原因（二进制文件或超过 `1 MiB` 预览上限）+ 文件大小 + MIME + 下载按钮。

### 4.3 终端路径点击跳转契约
- **识别范围**：
  - 在 `TerminalView.vue` 中注册自定义 xterm `ILinkProvider`（与现有 `WebLinksAddon` 并存，不拦截 `http://` / `https://` / `mailto:`）；
  - 通过 xterm buffer 的 `isWrapped` 合并逻辑整行后再做正则提取，支持跨终端行软折行的长路径（明确边界：TUI 自行插入硬换行或边框字符 `│` 切碎的路径不做启发式拼接）；
  - 识别形态：
    - 相对/绝对路径：`server/handlers.go`、`./web/src/App.vue`、`a/server/main.go`、`/home/.../file.ts`、常见根目录文件名（如 `README.md`、`AGENTS.md`、`go.mod`、`package.json`、`Makefile`、`Dockerfile` 等带扩展名或常见无扩展名文件）；
    - 可选位置后缀：`:42`、`:42:10`、`(42)`、`(42,10)`、`#L42`；
    - 剥离首尾成对引号/括号及末尾标点（`.,;:)]}'"`），过滤版本号或 `host:port` 误匹配。
- **桌面端交互（`pointer: fine`）**：
  - 鼠标悬停显示下划线与指针光标；
  - 无选区（`!terminal.hasSelection()`）单击时调用 `GET /api/term/{id}/resolve?target=...`：
    - 命中文件：打开项目面板 → 切到「文件」Tab → 打开该文件并滚动高亮目标行号（带行号的 Markdown 自动切到源码视图定位）；
    - 命中目录：打开项目面板 → 切到「文件」Tab → 进入该目录；
    - 未命中：显示短暂浮动轻提示「项目内未找到：<target>」，不打开面板、不抢终端焦点。
- **移动端交互（`pointer: coarse`）**：
  - 禁止在轻点瞬间直接切走页面，不干扰正常点击唤起输入、滚动、双指缩放与 Spec 014 长按画布选区；
  - 当检测到一次干净轻点命中路径候选时，先静默请求 `/resolve`：
    - 仅当 `exists === true` 时，在终端底部（快捷键条上方）弹出轻量浮动胶囊：`打开 <短路径>[:行号]` + 关闭 `×`；
    - 若未命中，**静默忽略**，完全不打扰输入；
    - 胶囊在用户滚动、开始输入、切换会话或 6 秒无操作后自动收起；点击胶囊则打开移动端全屏面板并直达该文件与行号。

---

## 五、非目标（Explicit Non-Goals）

1. **不做任何写操作**：不支持编辑保存、重命名、新建/删除文件、上传、或 `git add/commit/checkout/reset/discard`；
2. **不提供项目外目录越权浏览**：不允许通过面板切到当前项目根之外的宿主机任意路径（新建会话目录选择器 `GET /api/dirs` 保持既有行为不变）；
3. **不做全仓库全文搜索（ripgrep）与 LSP 代码跳转**：避免引入重型索引与服务端常驻开销，留待后续真有需求再独立评估；
4. **不引入重型编辑器（如 Monaco / CodeMirror）**：保持单二进制轻量化与移动端秒开体验；
5. **不做后台文件监听（inotify / fsnotify）自动推送**：按需加载 + 手动刷新即可满足审阅需求，避免触发 WSL2/大型仓库 watcher 句柄上限。

---

## 六、验收标准

### 6.1 后端 Go 单测（`go test -race -count=1 ./server`）
1. **路径与安全边界**：`..` 穿越、前导 `/`、NUL 字节、指向项目外的符号链接、越界 `resolve` 均被正确拦截（400/403 或 `exists:false`）；`file/raw` 对 `.svg`/`.html` 返回正确 `X-Content-Type-Options: nosniff`、`sandbox` CSP 或强制 `attachment`；
2. **会话实时 `cwd` 与项目根解析**：验证 `git` 仓库根、子目录会话（`initialDir` 非空）、非 Git 目录、已结束会话回退 `reg.Cwd`、以及真实子进程 `cd` 后通过 `/proc/<pid>/cwd` 跟进到新项目目录；
3. **Git 只读契约**：覆盖空仓库（0 commit）、首个 root commit（`diff-tree --root`）、含空格/中文路径与重命名、同时有 staged+unstaged 的文件、untracked 合成 diff、二进制 diff、超出 `512 KiB` 大 diff 保护、`hash` 参数防注入；
4. **文件分类与上限**：覆盖常规文本、Markdown、图片、二进制（含 NUL）、超大文本（> 1 MiB）与 `hidden=0/1` 过滤。

### 6.2 前端单测与构建（`pnpm --dir web test` & `pnpm --dir web build`）
1. 纯逻辑单测覆盖：Unified Diff 解析（普通 hunk、新增/删除文件、rename、无末尾换行标记、Split 对齐）、终端路径提取（含软折行合并、`:line:col` / `(line,col)` / `#Lline`、`a/` `b/` 前缀、过滤 URL 与标点）、面板宽度钳制与 `localStorage` 序列化/异常容错；
2. TypeScript 严格检查与生产构建零报错，验证新增依赖打入后包体保持轻量。

### 6.3 内嵌构建与真实浏览器端到端验收（隔离临时 `LIMPET_HOME`）
1. **Git 变更与自动 Commit 审阅**：在临时 Git 仓库内制造未提交改动（含 staged + unstaged + untracked）与一次 commit，确认桌面端与移动端均能打开面板查看变更列表、切到最近提交展开文件并查看 diff（桌面可切 Unified/Split），点击「查看完整文件」正常跳转；
2. **文件树、预览与安全边界**：浏览多级目录、切隐藏文件、查看代码高亮与行号、Markdown 预览与源码切换（验证恶意 `<img onerror>`/`<script>` 被清洗不执行）、图片正常加载、>1 MiB 文件与二进制给出明确提示并可下载、项目外 symlink 标记且不可打开；
3. **终端路径点击跳转**：
   - 桌面端终端输出含 `subdir/file.go:25` 与跨行折断的长路径，点击后打开面板定位高亮第 25 行；输出 Markdown 路径带行号时自动以源码视图定位到该行；点击不存在路径弹出轻提示且不打断终端；
   - 移动端（`375px`）轻点真实路径弹出底部胶囊，点击胶囊进入全屏面板定位对应行；轻点普通文字不弹胶囊；系统/浏览器返回先关面板回终端，再返回才回会话列表；
4. **本地 shell `cd` 实时跟随**：在测试会话里执行 `cd` 切换到另一个 Git 仓库后刷新面板，项目根与变更列表自动切到新仓库；
5. **布局量化断言与既有回归**：
   - 桌面 `1024px`（`64rem`）与移动 `375px` 视口下，顶栏无换行、无横向溢出、相邻标题与按钮不互相挤压（`scrollWidth <= clientWidth` 及矩形不重叠）；
   - 桌面拖动右侧面板宽度不触发拖拽中高频 resize，松手后终端自适应或按 Spec 026 全宽收敛正常；
   - 原样运行 `tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿。

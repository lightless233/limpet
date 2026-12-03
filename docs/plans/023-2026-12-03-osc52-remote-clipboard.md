# Plan 023：OSC 52 远端终端剪贴板写入与统一会话信号

- 对应 Spec：[Spec 023](../specs/023-2026-12-03-osc52-remote-clipboard.md)
- 日期：2026-12-03
- 范围：前后端轻量联动（`server/` + `web/`）；零 WS/HTTP 协议扩展、零 SQLite schema 变更（保持 `user_version = 2`），兼容老版本 worker，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：先完成后端新建会话 PTY `SSH_TTY` 注入、快照不回放 OSC 52 与跨分片透传的单元测试及 WSLg 环境兼容核实（单元 1），再落地前端 OSC 52 解析安全边界、`TerminalView.vue` 自动写入与一键兜底交互（单元 2），最后执行内嵌构建、隔离环境 Playwright 专项与双主题实拍验收及 `S1–S10` 全量回归（单元 3）。

---

### 单元 1：后端新建会话 `SSH_TTY` 注入与流/快照不变量锁定

- **目标**：在 `server/session.go` 的 `startSessionPTY` 为所有新建 Limpet 会话（Web 与 CLI 统一）按需注入 `SSH_TTY=<slave.Name()>`，同时保留已有非空 `SSH_TTY` 与全部既有 WSL/图形环境变量；用测试锁定 `formatVT` 快照不回放 OSC 52 且实时流/`altFilter` 完整透传大尺寸 OSC 52。
- **涉及模块**：`server/session.go`、`server/session_test.go`、`server/altfilter_test.go`。
- **关键边界与防错点**：
  - **环境变量保真**：在 `pty.Open()` 获取 `slave.Name()` 后、`cmd.Start()` 前处理 `cmd.Env`；当 `cmd.Env == nil` 时须先基于 `os.Environ()` 拷贝，严禁构造出仅含 `SSH_TTY` 的残缺环境；已有非空 `SSH_TTY` 保持不变，缺失或空值 `SSH_TTY=` 设为 `SSH_TTY=<slave.Name()>` 且不残留重复空项。
  - **不破坏既有变量**：不增删 `DISPLAY`、`WAYLAND_DISPLAY`、`WSL_DISTRO_NAME`、`WSL_INTEROP`、`TERM`、`PATH`，也不额外注入 `SSH_CONNECTION`/`SSH_CLIENT`。
  - **快照与分片不变量测试**：验证喂入 `\x1b]52;c;...\x07` 与 ST 终止形态后，`formatVT(grid)` 输出不含 `\x1b]52;`，且 `altFilter` 在跨批切分大载荷（如 `~100 KB`）时原样透传不损坏序列。
  - **WSLg 前置核实**：在本机隔离环境下核实同时带 `SSH_TTY=/dev/pts/...`、`DISPLAY=:0`、`WAYLAND_DISPLAY=wayland-0` 时，不触发阻塞或环境异常；若观测到 `codex` 因 `DISPLAY=:0` 走 X11 `arboard` 卡死，须先停下汇报再决定调整，不得静默改契约。
- **完成标准**：`go test -race ./server/...` 全部通过，SQLite `user_version` 保持 `2`。

---

### 单元 2：前端 OSC 52 安全解析、实时写入与一键兜底条

- **目标**：新增纯函数解析模块（`web/src/osc52.ts`）并在 `TerminalView.vue` 注册 OSC 52 处理器，实现安全只写、激活态门控、单调序号防竞态，以及自动写入失败/页面隐藏时的不抢焦一键「点击复制」兜底。
- **涉及模块**：`web/src/osc52.ts`、`web/src/components/TerminalView.vue`、`web/src/style.css`、`web/tests/`（新增 OSC 52 单测）。
- **关键边界与防错点**：
  - **安全与解码正确性**：`registerOscHandler(52, ...)` 恒返回 `true`；仅接受目标为空或含 `c`；严格拒绝 `?` 读取查询、空载荷、非法 Base64 与超过 `512 KiB`（在解码前先按 Base64 长度拦截）的载荷；使用字节数组 + `TextDecoder('utf-8')` 解码，严禁直接把 `atob()` 结果写入剪贴板。
  - **保活池与竞态隔离**：`!props.active`、已卸载、连接代际不匹配或非 `connected` 状态直接忽略；维护单调 `osc52Seq`，在 `deactivate()`、`disposeConnection()`、卸载、`ended`/`authExpired` 时统一失效旧回调并清理兜底文本与定时器。
  - **不抢焦兜底 UX**：自动写入阶段仅调用 `navigator.clipboard?.writeText(text)`，失败或页面隐藏时绝不自动调 `textarea.select()` 抢焦/打断 IME，而是展示顶部居中紧凑兜底条（「点击复制」+ `×`，`15s` 自动消退，弹层打开时隐藏，窄屏 `360px` 无溢出）；点击「点击复制」在同步用户手势内优先 `navigator.clipboard?.writeText` 并在需要时降级离屏只读 `<textarea>`（`inputMode="none"`），成功后展示「已复制」并按桌面/移动规则恢复焦点。
- **完成标准**：`npm --prefix web test` 与 `pnpm --dir web build` 全部通过（覆盖 OSC 52 解析全边界单测）。

---

### 单元 3：内嵌构建、隔离环境 Playwright 专项与 `S1–S10` 回归

- **目标**：构建发布形态内嵌二进制，在独立临时 `LIMPET_HOME` 下完成 OSC 52 端到端自动写入、拒绝降级一键兜底、安全只读拦截、保活池后台隔离、刷新重连不重放、双主题×多视口实拍与 `S1–S10` 回归。
- **涉及模块**：无产品代码变更（验证后清理全部临时产物）。
- **验收要点**：
  1. 运行 `go test -race ./server/...`、`npm --prefix web test`、`pnpm --dir web build`，携带 `deploy/install.sh` 同款 `PKG_CONFIG_PATH` 构建 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-023" ./server`。
  2. 在独立绝对路径临时 `LIMPET_HOME` 与空闲端口运行 Playwright 专项并核对截图：
     - 验证新建会话进程内 `SSH_TTY` 为非空 `/dev/pts/...`；
     - 在激活会话中输出含中文与 Emoji 的 OSC 52 及约 `100 KB` 大载荷（BEL 与 ST 两种终止符），断言浏览器剪贴板内容逐字一致且显示「已复制」；
     - 拦截 `navigator.clipboard.writeText` 抛 `NotAllowedError` 模拟权限/失焦拒绝，验证出现兜底条且终端焦点未被抢占，点击「点击复制」后成功写入剪贴板并切为「已复制」；验证点击 `×` 可关闭兜底条；
     - 输出 `\x1b]52;c;?\x07` 读取查询，断言未触发 `clipboard.readText` 且 PTY 未收到回包；
     - 切换至另一会话后向后台保活会话输出 OSC 52，断言剪贴板未被覆写且当前页无兜底条；
     - 刷新页面重连后断言历史 OSC 52 不被重新写入剪贴板；
     - 核对深/浅双主题 × 桌面 `1280×800` 与窄屏移动 `360×800` 的兜底条与「已复制」反馈截图，量测无横向溢出、无遮挡。
  3. 显式传入独立临时 `LIMPET_HOME` 与空闲 `PORT`，运行 `tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿。
  4. 用普通 `kill` 停测试服，清理临时脚本、临时 `LIMPET_HOME`、截图与测试二进制，确认正式 `~/.limpet` 与 `~/.limpet-dev` 未受扰动，按 `AGENTS.md` 提交（不 push、不部署）。

---

## 跨单元关键不变量

1. **只写不读**：浏览器端任何路径均不得响应 OSC 52 `?` 查询或回写本地剪贴板内容给 PTY。
2. **后台与历史零污染**：非激活保活会话与刷新重连快照均不得触发剪贴板写入或兜底提示。
3. **无损 UTF-8 与体积防护**：多字节 UTF-8 经 `TextDecoder('utf-8')` 完整还原；`512 KiB` 上限在解码前生效。
4. **环境最小侵入**：仅补齐缺失/空的 `SSH_TTY=<slave.Name()>`，保留已有非空 `SSH_TTY` 与全部既有 WSLg / Spec 006 环境。

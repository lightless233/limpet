# Plan 023：OSC 52 远端终端剪贴板写入与统一会话信号

- 对应 Spec：[Spec 023](../specs/023-2026-12-03-osc52-remote-clipboard.md)
- 日期：2026-12-03
- 范围：前后端轻量联动（`server/` + `web/`）；仅新增一条 `ftLive` / `{"type":"live"}` 实时流起始边界帧，零 HTTP `/api/term` 改动、零 SQLite schema 升级（保持 `user_version = 2`），兼容老版本 worker，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进：先完成后端 `startSessionPTY` 统一 `SSH_TTY` 注入、`ftLive` 实时边界帧与 `cont` 半截 OSC 52 中和及 WSL2 四工具核实（单元 1），再落地前端严格 OSC 52 解析模块、跨队列/跨分片实时门控、串行写入队列、条目绑定与精确 15 秒可见兜底条（单元 2），最后执行内嵌构建、独立隔离环境 Playwright 专项与双主题同屏冲突实拍及 `S1–S10` 全量回归（单元 3）。

---

### 单元 1：后端 `SSH_TTY` 注入、`ftLive` 实时边界与 `cont` 防护

- **目标**：在 `server/session.go` 统一为所有新建会话（Web 与 CLI 汇聚点 `startSessionPTY`）规范化并注入 `SSH_TTY=<slave.Name()>`；在 `server/proto.go`、`server/workerapp.go`、`server/bridge.go` 新增 `ftLive` / `{"type":"live"}` 实时边界帧（`server/terminal.go` 静默忽略），并中和 `cont` 中以 `\x1b]52;` 开头的半截序列而不影响 OSC 7501 续接。
- **涉及模块**：`server/proto.go`、`server/session.go`、`server/workerapp.go`、`server/bridge.go`、`server/session_test.go`、`server/workerapp_test.go`、`server/bridge_test.go`。
- **关键边界与防错点**：
  - **单一非空 `SSH_TTY` 规范化**：在 `pty.Open()` 获取 `slave.Name()` 后、`cmd.Start()` 前处理 `cmd.Env`；`cmd.Env == nil` 时使用 `cmd.Environ()` 保留 `PWD` 等继承环境；多条 `SSH_TTY=` 重复键时保留最后一个非空值并去重，无非空值时去除空键并追加 `SSH_TTY=<slave.Name()>`；不改动任何既有 WSLg / Spec 006 环境变量，不注入 `SSH_CONNECTION`/`SSH_CLIENT`。单测须用直接子进程（非登录 shell）断言实际环境。
  - **`ftLive` 发送范围与既有测试兼容**：`serveViewer` **仅在 `replay=true`（`attach` 路径）** 发完 `out` 与 `cont` 后发送 `ftLive`；首个 CLI 启动 viewer（`start`，`replay=false`）不发 `ftLive`，完整保留 Spec 006 首帧契约及 `workerapp_test.go` 原有 CLI / OSC 7501 续接断言。`bridge_test.go` 补充新版 worker 转发 `{"type":"live"}`、旧版 worker 无 `live` 的对照断言。
  - **无跨帧缓冲中和半截 OSC 52**：`cont` 仅在已以 `\x1b]52;`（或 `\xc2\x9d52;`）开头时就地改写前缀为无害私有 OSC（如 `\x1b]7599;`），**不**在 `serveViewer` 添加跨切点流式挂起缓冲解析器；保留 OSC 7501 / CSI 续接与 `formatVT` 快照不含 OSC 52，并在测试中覆盖本地 `attach` 的 `\x1b]52;c;SGVs` 负例与实时正对照。
  - **WSL2 四工具实测核对**：在本机 WSL2 隔离环境下（明确无 `tmux` 复用器）分别验证 Web 与本地 CLI 路径：核对 `codex 0.172.0` 的 `/copy`（发 OSC 52 且不阻塞）、大段 bracketed paste、WSL 图片粘贴与主动文本读取预期行为，以及 `limpet attach` 原始 OSC 52 透传；记录本机 `claude`、`opencode`、`agy` 版本与触发结果。
- **完成标准**：`go test -race ./server/...` 全部通过，SQLite `user_version` 仍为 `2`。

---

### 单元 2：前端严格 OSC 52 解析、跨队列门控、串行写入与一键兜底条

- **目标**：新增 `web/src/osc52.ts` 纯解析模块（严格校验 `Pc`/`Pd`/填充/精确 `512 KiB` 解码上限/严格 UTF-8 与 BOM 保留）；在 `TerminalView.vue` 实现基于 `{"type":"live"}` 与入队期接收状态的前台实时门控、串行 OSC 52 提交队列、条目绑定与精确 15 秒可见兜底条。
- **涉及模块**：`web/src/osc52.ts`、`web/src/components/TerminalView.vue`、`web/src/style.css`、`web/tests/`（新增 OSC 52 纯函数与 xterm 集成单测）。
- **关键边界与防错点**：
  - **严格解析（作用于 xterm.js 归一化回调数据）**：`registerOscHandler(52, ...)` 恒返回 `true`；`Pc` 仅认 `""` 或 `/^[cps0-7]+$/` 且含 `c`；拒 `?` 查询、拒空载荷、拒错误填充（如 `Zg=`、`len % 4 === 1`）与非法字符；解码前按长度和填充数精确计算解码字节，严格卡 `1..524,288` 字节（`524,289` 拒）；使用 `new TextDecoder('utf-8', { fatal: true, ignoreBOM: true })`。
  - **与 xterm 6.0.0 一致的跨队列/跨分片零污染门控**：在 `ws.onmessage` 按 `current.live && props.active && !props.authExpired && !props.ended && status.value === 'connected'` 记录字节接收资格与失效代际，并严格遵循 xterm 6.0.0 用 `ESC`（`0x1b`）结束上一条 OSC 同时开启下一条转义序列的规则处理脏 OSC 尾部与同帧新序列的边界（不改写传给终端的原始字节）；`live` 与状态切换共用 `drain()` 既有 `terminal.write('', cb)` FIFO 屏障，且继续由每块 `Uint8Array` 写回调释放 `16 MiB` 高水位，绝不阻塞背压。确保老 worker 无 `{"type":"live"}` 禁用、`cont` 短前缀接实时尾部抑制、后台积压/跨切换分片零误写，且 `props.authExpired` / `props.ended`（不依赖 `reconnectTimer`）与 `reconnecting` 立即失效清理。
  - **页面级串行提交与条目绑定**：将全页面 OSC 52 在途单飞写入状态收口至 `web/src/osc52.ts` 模块级（跨 `App.vue` 保活池多个 `TerminalView` 共享），全页面在途最多 1 次 `writeText()`；等待期间新到的自动写入仅合并最新候选；在途忙时点击「点击复制」保留条目不变，待空闲后由用户重新点击（不静默排队丢失手势）；手动点击、关闭 `×`、`15s` 超时绑定 `entryId`；统一 `.terminal-copy-feedback` 定时器归属；仅焦点仍属兜底按钮（或刚卸载落回 `body`）且桌面无弹层时恢复 `term.focus()`。
  - **15 秒可见窗口与手势契约**：隐藏态保留最新条目且暂停/不扣减计时，首次可见开始 `15s`（再次隐藏暂停）；自动路径仅在 `visible && hasFocus() && navigator.clipboard?.writeText` 时尝试，否则直接入兜底不抢焦；手动点击在无 `navigator.clipboard?.writeText` 时于同步点击栈内直走离屏只读 `<textarea>`（`inputMode="none"`），有 API 但异步拒绝时直接报「复制失败」不再 `await` 后调 `execCommand`；弹层打开时隐藏兜底条并兼顾顶部选区工具条与缩放提示同屏避让。
- **完成标准**：`npm --prefix web test` 与 `pnpm --dir web build` 全部通过（含 `699,052` 带 `=` 通过 / 无填充拒绝、`524,290` 带 `==` 拒绝、坏 UTF-8、BOM、非法填充、及 xterm.js 分片与同帧裸 `ESC` 集成测试）。

---

### 单元 3：内嵌构建、隔离环境 Playwright 专项与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端二进制，在独立临时 `LIMPET_HOME` 完成全套 OSC 52 端到端行为、竞态、安全红线、双主题×多视口同屏冲突实拍与 `S1–S10` 全量回归，并在结束后严格按顺序清理全部测试 worker 与临时产物。
- **涉及模块**：无产品代码变更（仅在独立隔离目录验证并清理）。
- **验收要点**：
  1. **隔离特例与前置预检**：明确本轮验收使用独立绝对路径临时 `LIMPET_HOME`（作为 `AGENTS.md` 开发目录 `~/.limpet-dev` 约定的隔离特例，防止污染 `~/.limpet-dev` 与正式 `~/.limpet`）。启动前预检真实绝对路径、绝对 `SERVER_BIN`、`127.0.0.1` loopback 地址与两个空闲端口（`PORT` 与 `PORT+2`），显式区分 `LIMPET_WORKER_LAUNCH=direct` 回归与 WSL `systemd-run` 启动核对；构建复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-023" ./server`。
  2. **Playwright 专项验证与截图核对**：
     - 新建会话子进程 `SSH_TTY` 为非空 `/dev/pts/...`；
     - 激活且聚焦会话接收中文/Emoji 与 `~100 KB` 大载荷 OSC 52（BEL 与 ST），验证剪贴板逐字一致及「已复制」反馈；
     - 重连半截 `cont` 验证：① 切点前发 `\x1b]52;c;SGVs` → 刷新并重开该会话 → 发尾部 `bG8=\x07`；② 切点前发短前缀 `\x1b]` → 刷新并重开该会话 → 发完整尾部 `52;c;SGVsbG8=\x07`；两组均断言 0 次写入、0 次兜底，随后发完整实时正对照验证成功；
     - 后台保活池积压/跨切换分片并在同帧以裸 `ESC` 结束旧序列并紧接新 `\x1b]52;c;T0s=\x07`，断言旧序列 0 次写入、新序列成功写入 `"OK"`；全局 `authExpired` 先失效而终端 WS 未断时断言 0 次写入且既有兜底条立即清空；
     - 页面级跨会话串行与忙时点击（会话 A 写入在途切到 B 收 B；忙时点击兜底保留条目、空闲后再点成功；手动点击 A 在途收 B），断言剪贴板最终为 B、旧回调无副作用且输入框焦点不被抢占；
     - 隐藏超 `15s` 切回可见仍显示兜底条并可点复制；自动拒绝 → 手动成功；删除 `navigator.clipboard` 模拟非 HTTPS 局域网 HTTP 同步 textarea 复制成功；手动仍拒绝报「复制失败」且不调 `execCommand`；
     - `\x1b]52;c;?\x07` 读取查询断言 `clipboard.readText` 0 次调用、PTY 0 回包；
     - 深/浅双主题 × 桌面 `1280×800` 与移动 `360×800` 实拍（覆盖兜底条、「已复制」、顶部行触控选区同屏及弹层打开隐藏兜底条），量化断言零横向溢出。
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（不修改该既有回归脚本），显式传入独立临时 `LIMPET_HOME`、绝对 `SERVER_BIN` 与空闲 `PORT`（预留 `PORT+2`）验证 `S1–S10` 全绿。
  4. **专项脚本清理顺序**：023 专项验收脚本在收尾阶段先按本轮会话 ID 经 API 关闭全部测试会话并限时（如 `15s`）等待本轮 worker socket 全部消失；全部消失后再用普通 `kill` 停本轮测试 server 并清理临时脚本、临时 `LIMPET_HOME`、截图与测试二进制。若超时仍有 worker 残留，须立即判定专项验收失败并明确记录残留会话 ID 与 PID（保留现场或显式清理后才删除目录，不得静默忽略残留 worker）。最后核对本轮 0 个残留 worker、正式 `~/.limpet` 与 `~/.limpet-dev` 未受扰动，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **只写不读**：Web 端永久拒绝 OSC 52 `?` 读取查询，不调 `readText()`，不向 PTY 回包。
2. **仅实时前台有效**：仅在收到 `ftLive` / `{"type":"live"}` 后新起始、且全程处于前台激活且未结束/未鉴权失效状态的完整 OSC 52 才允许触发写入；老 worker 与后台保活池零误写。
3. **串行防乱序与条目隔离**：同一页面在途最多 1 次 OSC 52 `writeText()`，等待期间只保留最新候选；手动/超时/关闭全部绑定 `entryId`，不抢非兜底焦点。
4. **严格解析与无损 UTF-8**：`Pc` 仅认 `""` 或 `/^[cps0-7]+$/` 且含 `c`；严格 Base64 填充校验与解码前精确 `512 KiB`（`524,288` 字节）上限；`TextDecoder('utf-8', { fatal: true, ignoreBOM: true })`。
5. **最小环境侵入**：`startSessionPTY` 仅规范化/补齐单一非空 `SSH_TTY`，完整保留既有的 WSLg 与 Spec 006 环境变量。

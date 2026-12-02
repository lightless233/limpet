# Plan 018：锁定原宽恢复宽屏与移动端双输入框原生 Bracketed Paste

- **关联 Spec**：[Spec 018](../specs/018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md)
- **执行模式**：委派 Codex 实施（按单元顺序落地，最后统一验证与回归）

---

## 整体架构与依赖顺序

改动横跨 Go 服务端（协议解析、Bridge 透传、Worker 会话宽屏记忆与恢复）和 Vue 前端（锁定单次恢复触发、双输入框统一 Bracketed Paste 编码）。两个需求在运行时互不耦合，但按「后端协议 → 前端联动与粘贴统一 → 跨端端到端验收」顺序推进可保证每个单元独立可编可测：

```text
单元 1（服务端协议、Bridge 与 Worker 宽屏恢复）
   └─▶ 单元 2（前端锁定恢复触发与布局同步）
单元 3（前端双输入框统一 Bracketed Paste，可与单元 2 同在前端层收敛）
   └─▶ 单元 4（构建、端到端专项验证与既有回归）
```

---

## 单元 1：服务端协议扩展、Bridge 透传与 Worker 宽屏恢复

- **目标**：支持 `ftResize` 可选 `restore` 字段，并在 worker 侧安全维护 `wideDims` 及锁定恢复逻辑，同时完整保留 Spec 006/007 既有行为与旧版 worker 兼容性。
- **涉及位置**：
  - `server/proto.go`：`resizeMsg` 与 `decodeResize`
  - `server/bridge.go`：WS 文本控制帧到 `ftResize` 的转发路径
  - `server/session.go`：`session` 结构、`startSession`、`resize` 及锁内恢复目标选取
  - `server/workerapp.go`：`readViewer` 的 `ftResize` 分支
  - `server/workerapp_test.go`、`server/bridge_test.go`（或既有协议单测文件）
- **关键边界与既有契约**：
  - `decodeResize` 须继续严格要求 `cols` 与 `rows` 显式存在（防止 `{}` 或 `{"cols":0,"rows":null}` 误清），可选解析 `restore`。
  - `bridge.go` 仅在 `cols == 0 && rows == 0 && restore == true` 时透传 `restore: true`，非零尺寸必须丢弃 `restore`。
  - `wideDims` 在 `startSession` 时以启动尺寸初始化，在 `resize` 成功更新 `curCols/curRows` 后按 `cols >= gridCols || cols >= wideDims.Cols` 更新。
  - `readViewer` 处理 `ftResize` 时，在持有 `inputMu` 下将 viewer 设为 `locked` 并清理其 `owner` 身份；仅当 `restore == true` 时按 Spec §2.2 优先级选取严格更宽（`target.Cols > curCols`）的目标并触发 `resize`，严格保持 `inputMu → gridMu → viewersMu` 锁序，绝不把锁定 viewer 设为 `s.owner`。
  - 既有 `TestCLIWorkerActiveSize` 中纯 `resizeMsg{}`（无 `restore`）保持原网格尺寸不变。
- **完成依据**：
  - `go test -race -count=1 ./server` 全绿，新增覆盖 Spec §5.1 全部场景（含在线宽屏 owner、在线宽屏非 owner、宽屏已断连、手机新建 `80×24` 压窄恢复、手机横竖屏切换不覆写 `wideDims`、桌面 `>= 80` 调窄更新 `wideDims`、已宽不缩、纯锁定不恢复、非零尺寸忽略 `restore`、Bridge 透传过滤、以及 `formatVT` 回放 `?2004h` 核验）。

---

## 单元 2：前端「锁定原宽」单次恢复触发与重绘同步

- **目标**：用户主动从自适应切入「锁定原宽」时发出单次 `restore: true` 锁定请求，并在收到 worker 回推的 `ftSize` 后即时刷新锁定容器宽度与横向滚动轨。
- **涉及位置**：
  - `web/src/components/TerminalView.vue`：`toggleLockWidth`、`reconcileActive`、`connect`（`socket.onopen`）、`drain`（处理远端 `Dimensions` 帧）
- **关键边界与既有契约**：
  - 仅在活跃且已连接终端上、点击「锁定原宽」由 `false → true` 时，为该次重建连接携带一次性恢复标记并在 `onopen` 发送 `{"type":"resize","cols":0,"rows":0,"restore":true}`。
  - 不把恢复意图写入 `localStorage`；保活池后台会话切回、刷新页面重连、断线自动重连在锁定状态下仍只发 `{"type":"resize","cols":0,"rows":0}`。
  - 收到 `ftSize` 经 `drain` 执行 `terminal.resize(cols, rows)` 后，主动触发锁定态布局同步（`syncLockedLayout`），确保横向滚动轨 `horizontalRange` 及时出现而不依赖偶然的外部容器尺寸变动。
  - 保持旧版 worker 降级逻辑不变（`supportsLockWidth === false` 时禁用按钮）。
- **完成依据**：
  - 前端类型检查与构建通过；切锁后网络帧可观察到仅当次连接带 `restore: true`，保活切回与刷新不带 `restore`。

---

## 单元 3：前端双输入框统一原生 Bracketed Paste

- **目标**：消除「实时输入」单行粘贴漏包、`insertFromPaste` 漏拦截以及「多行输入条」发送漏包三处缺口，使两处输入框共享同一套 Bracketed Paste 编码语义。
- **涉及位置**：
  - `web/src/mobile-input.ts`：用统一粘贴编码替换原 `multilinePaste`（同步迁移全部调用方并删除旧导出）
  - `web/src/components/TerminalView.vue`：`realtimePaste`、`realtimeBeforeInput`、`realtimeEdit`、`sendDraft`
  - `web/tests/mobile-input.test.mjs`：更新并扩充编码与增量边界单测
- **关键边界与既有契约**：
  - 统一编码规范化 `\r\n` / `\n` → `\r`；在 `bracketed === true` 时先剥离内嵌 `\x1b[200~` / `\x1b[201~]`，非空再包裹 `\x1b[200~...\x1b[201~]`。
  - 实时输入框：
    - `paste` 事件不再限制多行，单行/多行统一拦截、取消未完成组合态、熄灭粘性 `Ctrl`、编码发送并复位镜像；
    - `beforeinput`（`insertFromPaste` 且可取消且携带非空文本）优先拦截并阻止默认插入，避免单行 `<input>` 吃掉换行或触发重复发送；
    - `input`（`insertFromPaste`）作为不可取消/无前置数据场景的兜底，基于 `synced` 基线发送必要的 `\x7f` 与编码后的插入粘贴片段，并复位镜像，绝不与前两层重复发送。
  - 多行输入条（`sendDraft`）：
    - 保持本地 `<textarea>` 粘贴可编辑，仅在点击「仅发字」/「发送」或回车提交时编码发送；
    - 空草稿点「发送」仅发 `\r`；
    - `bracketed === true` 且编码正文非空时，先发送粘贴体并在发送成功后立刻清空草稿，随后若需回车则以独立发送调用发出 `\r`；正文发送失败时不清空草稿。
  - 既有普通实时打字、IME 组合上屏、哨兵退格与粘性 `Ctrl` 单测与行为不得退化。
- **完成依据**：
  - `npm --prefix web test` 全部通过（覆盖新编码单测及既有全部移动端/桌面输入测试）。

---

## 单元 4：全栈构建与端到端专项验收

- **目标**：用内嵌最新前端的 Go 测试服（`LIMPET_HOME=~/.limpet-dev`）在真实浏览器里验证两项修复的完整跨端链路，并确认未引入回归。
- **验证入口与范围**：
  1. `go test -race -count=1 ./server` 与 `npm --prefix web test`。
  2. `npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-018-test" ./server`。
  3. Playwright 专项验证（在隔离的 `~/.limpet-dev` 测试服上运行，不改动正式服务、既有 dev worker 及 `settings.json` / `order.json`）：
     - **锁定原宽恢复**：同一会话先由桌面宽屏（如 `1280×800`）输入建立宽屏尺寸，再由移动端视口（`390×844`，`hasTouch: true`）在未锁定下接入并输入压窄 PTY（核对 `stty size` 变窄），随后在移动端点击「锁定原宽」——验证 PTY `stty size` 自动恢复为桌面宽屏列数、页面出现横向滚动轨（`terminal-pan` 可见且 `scrollWidth > clientWidth`）、手机继续输入不压窄 PTY；刷新页面重进验证只发纯锁定帧不触发多余 `resize`；
     - **双输入框 Bracketed Paste**：在启用 `\x1b[?2004h` 且回显原始字节（如短命 Python/shell 探针进程）的会话中，分别验证：
       - 实时输入框单行粘贴、多行粘贴、`insertFromPaste`（`beforeinput` 与 `input` 兜底）均精确收到 `\x1b[200~...\x1b[201~]` 且只收到 1 份；
       - 多行输入条输入/粘贴单行与多行文本，点「仅发字」收到纯 `\x1b[200~...\x1b[201~]`，点「发送」收到 `\x1b[200~...\x1b[201~]` 后跟独立 `\r`，空草稿点「发送」仅收到 `\r`；
       - 关闭 `?2004l` 时两处均不包裹 `\x1b[200~`/`\x1b[201~]` 且换行已转为 `\r`。
  4. 仓库既有端到端回归：`LIMPET_HOME=~/.limpet-dev` 下运行 `tests/limet-reconnect-browser-test.mjs`（S1–S10 全过）。
  5. 清理：用普通 `SIGTERM` 停止测试服，关闭测试期间新建的临时会话，删除 `.runtime/limpet-server-018-test` 与临时验证脚本，核对工作树、`.runtime/` 与既有 dev/prod worker 完好无损。

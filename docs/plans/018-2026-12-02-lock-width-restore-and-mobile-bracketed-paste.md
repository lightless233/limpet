# Plan 018：锁定原宽恢复宽屏与移动端双输入框原生 Bracketed Paste

- **关联 Spec**：[Spec 018](../specs/018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md)
- **执行模式**：委派 Codex 实施（按单元顺序落地，最后在独立临时数据根统一验证与回归）

---

## 整体架构与依赖顺序

改动横跨 Go 服务端（协议解析、Bridge 透传、Worker 宽屏记忆与恢复、备用屏 `?2004l` 校准）和 Vue 前端（旧连接收口 + 新连接幂等恢复触发、双输入框统一 Bracketed Paste 编码与 S9 回归同步）。按以下顺序推进可保证每个单元独立可编可测：

```text
单元 1（服务端协议、Bridge、Worker 宽屏恢复与备用屏 2004 校准）
   └─▶ 单元 2（前端锁定恢复双发收口与布局同步）
单元 3（前端双输入框统一 Bracketed Paste 与选区/IME 接管）
   └─▶ 单元 4（S9 契约同步、全栈构建与隔离数据根端到端验收）
```

---

## 单元 1：服务端协议扩展、Bridge 透传、Worker 宽屏恢复与备用屏 2004 校准

- **目标**：支持 `ftResize` 可选 `restore` 字段，安全维护 `wideDims` 及 3 级宽屏恢复逻辑，同时修正备用屏快照的 `?2004l` 回放，完整保留 Spec 006/007 既有行为与旧版 worker 兼容性。
- **涉及位置**：
  - `server/proto.go`：`resizeMsg`、`decodeResize`
  - `server/bridge.go`：WS 文本控制帧到 `ftResize` 的转发路径
  - `server/session.go`：`session` 结构、`startSession`、`resize`（拆分锁内实现供恢复复用）、`rebuildFor` 备用屏分支
  - `server/workerapp.go`：`readViewer` 的 `ftResize` 分支
  - `server/workerapp_test.go`、`server/session_test.go`、`server/bridge_test.go`
- **关键边界与既有契约**：
  - `decodeResize` 继续严格要求 `cols` 与 `rows` 显式存在；对非零有效尺寸申报忽略 `restore`，`bridge.go` 仅在 `cols == 0 && rows == 0 && restore == true` 时透传 `restore: true`。
  - `wideDims` 在 `startSession` 以启动尺寸初始化，在锁内 `resize` 实际变更 `curCols/curRows` 后按 `cols >= gridCols || cols >= wideDims.Cols` 更新（纯列数规则，无设备类型判断）。
  - `readViewer` 处理 `ftResize` 时在持有 `inputMu` 下更新 `v.dims`、`v.locked` 与 `s.owner`；仅当 `v.locked && restore` 时，进入单次 `gridMu` 临界区按 Spec §2.2 三级优先级（在线 `>= 80` 最宽未锁定端 → `wideDims` → 在线 `> curCols` 最宽未锁定端，枚举时按 `gridMu → viewersMu`）比较 `target.Cols > curCols` 并直接调用锁内 resize 变更 PTY/网格与广播 `ftSize`（避免自锁与 TOCTOU，绝不把锁定 viewer 设为 `s.owner`）。
  - `rebuildFor` 在备用屏分支保留影子网格其余主屏模式（不剔除 `FormatterExtraModes`，保护 CLI `\x1b[?1049l` 退出备用屏时还原 DECOM `?6h` 等状态），仅在 `gridMu` 锁内抑制影子网格自身的 `ModeBracketedPaste` 输出（临时 `SetMode(ModeBracketedPaste, false)` 格式化后恢复），并按真实网格 `Mode(ModeBracketedPaste)` 判定：若为 `true`，在整份快照最开头前置 `\x1b[?2004h`（首块即生效）。
  - 既有 `TestCLIWorkerActiveSize` 中纯 `resizeMsg{}` 保持网格不变。
- **完成依据**：
  - `go test -race -count=1 ./server` 全绿，覆盖 Spec §5.1 全部场景（含旧连接窄屏在途 `ftInput` 与旧 `restore:true` 乱序恢复、旧连接 `>= 80` 列晚到输入合法更新 `wideDims` 两种情形、CLI owner 保留 `SIGWINCH`、4/4 主备屏 2004 组合在「仅解析首块」与「全量完成」两个节点的一致性、主屏 DECOM `?6h` 经 `?1049l` 保持断言，以及 Bridge 过滤）。

---

## 单元 2：前端「锁定原宽」旧连接收口、幂等恢复触发与重绘同步

- **目标**：用户主动从自适应切入「锁定原宽」时消除旧连接在途输入竞态，实现稳定宽屏恢复，并在 `ftSize` 到达后即时同步锁定态容器与横向滚动轨。
- **涉及位置**：
  - `web/src/components/TerminalView.vue`：`toggleLockWidth`、`reconcileActive`、`connect`（`socket.onopen`）、`drain`（处理远端 `Dimensions` 帧）
- **关键边界与既有契约**：
  - 点击「锁定原宽」由 `false → true`（且当前活跃并已连接）时：
    1. 先在当前旧 WebSocket 上发送 `{"type":"resize","cols":0,"rows":0,"restore":true}`（借同连接 FIFO 落在所有在途旧 `ftInput` 之后）；
    2. 持久化 `limpet.lock-width = 'true'` 并触发重建连接，该次新连接在 `onopen` 同样发送幂等的 `{"type":"resize","cols":0,"rows":0,"restore":true}`（兜底旧连接异常中断）。
  - 该恢复意图不写入 `localStorage`；Spec 016 保活命中、后台会话切回被动重建、页面刷新与断线自动重连在锁定模式下均只发纯锁定帧 `{"type":"resize","cols":0,"rows":0}`。
  - 收到 `ftSize` 经 `drain` 的 `terminal.write` 屏障执行 `terminal.resize(cols, rows)` 后，立即调用 `syncLockedLayout()` 刷新宽度与 `horizontalRange`。
  - 旧版无尺寸 worker 继续禁用按钮。
- **完成依据**：
  - 前端类型检查与构建通过；WS 帧观测确认仅主动从解锁切锁时在旧/新连接发送 `restore:true`，保活切回与刷新不发 `restore`。

---

## 单元 3：前端双输入框统一原生 Bracketed Paste

- **目标**：消除实时输入框单行粘贴漏包、三入口选区编辑分歧、IME 组合态竞争及多行输入条发送漏包，使两处输入框共享同一套 Bracketed Paste 编码语义。
- **涉及位置**：
  - `web/src/mobile-input.ts`：用统一粘贴编码与选区编辑纯函数替换原 `multilinePaste`（同步迁移调用方并删除旧导出）
  - `web/src/components/TerminalView.vue`：`realtimePaste`、`realtimeBeforeInput`、`realtimeEdit`、`sendDraft`
  - `web/tests/mobile-input.test.mjs`：更新并扩充粘贴编码与选区编辑单测
- **关键边界与既有契约**：
  - 统一编码规范化 `\r\n` / `\n` → `\r`；`bracketed === true` 时先剥离内嵌 `\x1b[200~` / `\x1b[201~]`，非空再包裹 `\x1b[200~...\x1b[201~]`。
  - 实时输入框三条入口（`paste`、`beforeinput(insertFromPaste)`、`input(insertFromPaste)` 兜底）共享同一套选区编辑语义（`'\x7f'.repeat(before.length - start)` + `encodePaste(pasted, bracketed)` + `suffix`，仅包裹粘贴片段本身）与 DOM 改写前 IME 基线固定规则：
    - `paste` 拦截单行与多行非空粘贴、`preventDefault()`，先处理挂起组合态（`ended` 同步 flush，未结束取消），再按当前逻辑选区发送并复位镜像；
    - `beforeinput(insertFromPaste)` 在 DOM 改写前先处理挂起组合态（避免后续 `flushComposition` 读到含粘贴 DOM 导致双发），记录编辑前逻辑选区与代次供兜底一次性消费；若事件可取消且携带非空文本，直接 `preventDefault()` 并提交；
    - `input(insertFromPaste)` 仅在前两层未取消时作为兜底，优先消费 `beforeinput` 记录的选区；若无前置记录且挂起组合态（DOM 已混入未提交预编辑文本与粘贴文本），直接取消组合态、熄灭粘性 `Ctrl`、复位镜像并安全降级为无操作（严禁再 `flushComposition` 或差分污染 DOM）；若无前置记录且无挂起组合态，按前后缀还原并在无前置记录且无 `event.data` 的同值替换下安全降级为无操作；明示单行 `<input type="search">` DOM 已丢失换行时仅使用浏览器仍保留的数据。
  - 多行输入条（`sendDraft`）：
    - 保持本地 `<textarea>` 粘贴可编辑及既有 `Enter` / `Shift+Enter` / IME 拦截；
    - 空草稿点「发送」仅发 `\r`；
    - `bracketed === true` 且编码正文非空时，正文全部排队成功后立即清空草稿，再以独立发送调用发送 `\r`；`bracketed === false` 时规范化正文与可选 `\r` 合发；断开或本地发送失败保留草稿。
- **完成依据**：
  - `npm --prefix web test` 全绿，覆盖编码、选区替换、同值替换、无前置且挂起 IME 组合态时的混合 DOM 安全复位无操作，以及全部既有移动/桌面输入测试。

---

## 单元 4：S9 契约同步、全栈构建与独立数据根端到端验收

- **目标**：更新 `tests/limet-reconnect-browser-test.mjs` 中 S9 对 composer 新帧格式的断言，在完全隔离的临时数据根完成全栈构建、Playwright 专项验收与既有 S1–S10 回归。
- **涉及位置**：
  - `tests/limet-reconnect-browser-test.mjs`：仅同步 S9（约 `L488-L502`）对 composer「仅发字 / 发送」WS 帧的断言，按终端当前实际是否开启 2004 校验对应帧数与内容（不靠特制假 Shell 绕过真实默认 Shell）
- **验证入口与隔离要求**：
  1. `go test -race -count=1 ./server` 与 `npm --prefix web test`。
  2. `npm --prefix web run build` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-018-test" ./server`。
  3. **独立临时数据根**：专项验收与原样 S1–S10 顺序使用同一新编译的 `SERVER_BIN`、同一独立临时 `LIMPET_HOME`（例如 `$PWD/.runtime/limpet-test-018`）与空闲端口，**绝不触碰 `~/.limpet`（正式服）与 `~/.limpet-dev`（5 个既有 dev worker）**。
  4. **Playwright 专项验证**：
     - **锁定原宽恢复**：在会话中运行独立 PTY 尺寸/SIGWINCH 探针（不借用另一自适应 viewer 输入 `stty size`），验证桌面宽屏建立 → 移动端未锁输入压窄 → 点击「锁定原宽」恢复宽屏并触发 `SIGWINCH`、出现横向滚动轨（`terminal-pan` 可见且 `scrollWidth > clientWidth`）、手机继续输入不压窄；同时按会话与连接统计 `restore:true` 帧，区分主动切锁、保活命中（零建连）、偏好变化后纯锁定重建与刷新重进；
     - **双输入框 Bracketed Paste**：在 raw/no-echo 探针会话中同时断言 WS 帧与 PTY 实际收到字节，覆盖：
       - 开启 `?2004h`：实时框真实剪贴板单行/多行粘贴、选中中间字符粘贴、IME `compositionend` 后紧接粘贴、`beforeinput`/`input` `insertFromPaste` 合成兜底（均仅发 1 份且只包裹粘贴片段）；多行输入条「仅发字」（1 帧纯粘贴体）、「发送」（2 帧：粘贴体 + 独立 `\r`）、空草稿点「发送」（仅 `\r`）；
       - 关闭 `?2004l` 及「主屏开 `?2004h` → 进备用屏关 `?2004l` → 重连」：验证前端最终 `bracketedPasteMode === false`，两处均不包裹 `\x1b[200~`/`\x1b[201~]` 且换行转为 `\r`。
  5. **仓库既有回归**：在同一独立临时 `LIMPET_HOME` 与新 `SERVER_BIN` 下跑通 `tests/limet-reconnect-browser-test.mjs`（S1–S10 全绿）。
  6. **清理**：先关闭本轮全部测试会话并等待 worker 退出，再用普通 `SIGTERM` 停止测试服，删除 `.runtime/limpet-server-018-test`、`.runtime/limpet-test-018` 与临时验证脚本；核对工作树、`.runtime/`（仅保留原有 handoff）、正式服与 5 个既有 dev worker 完好无损。

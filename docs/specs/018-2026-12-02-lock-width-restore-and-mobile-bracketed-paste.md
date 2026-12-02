# Spec 018：锁定原宽恢复宽屏与移动端双输入框原生 Bracketed Paste

- **状态**：已实施并上线验收通过（`3ad352d`）
- **日期**：2026-12-02
- **关联文档**：[Spec 006](./006-2026-11-26-local-cli-attach.md)、[Spec 007](./007-2026-11-26-web-ui-pwa-and-lock-width.md)、[Spec 016](./016-2026-12-01-session-keepalive-pool.md)、[Plan 018](../plans/018-2026-12-02-lock-width-restore-and-mobile-bracketed-paste.md)

## 1. 目标与背景

解决移动端真机使用中暴露的两个具体交互缺陷：

1. **「锁定原宽」无法从已被手机压窄的终端恢复宽屏（方案 A）**
   - 现状：手机端在未开启「锁定原宽」时进入会话并发过输入，worker 侧 PTY 尺寸会被改写为手机窄列数（如 `42×30`）。用户随后点击「锁定原宽」时，前端只发送 `{"type":"resize","cols":0,"rows":0}` 退出尺寸争夺，worker 未记录宽屏尺寸，也未做恢复，导致终端仍停留在 `42×30`、不重绘宽屏且不出现横向滚动条。
   - 目标：保持当前「默认不自动开启锁定原宽」的既定产品行为不变；当用户主动点击「锁定原宽」将当前会话从自适应切入锁定模式时，若该会话存在更宽的在线端或历史宽屏尺寸，worker 立即把 PTY 恢复并重绘到该宽屏尺寸，手机端按宽屏尺寸渲染并启用横向滚动查看，同时继续遵守「锁定端不抢占 `owner`、后续输入不再改窄 PTY」的既定契约。

2. **移动端 Limpet 自带双输入框粘贴未触发终端原生 Bracketed Paste（`[+xxxxx chars]`）**
   - 现状：
     - 底部「实时输入」单行框只对**含换行符**的 `paste` 事件包裹 `\x1b[200~...\x1b[201~]`，单行粘贴（即便数千字）被放行进入普通输入同步，以裸字节流逐字发给 PTY；
     - 手机键盘剪贴板条常绕过 `paste` 事件，只触发 `beforeinput` / `input`（`inputType === 'insertFromPaste'`），当前未做粘贴识别，同样以裸字节流发送；
     - 展开后的「多行输入条（composer）」在点击「发送」或「仅发字」时完全未按终端 `bracketedPasteMode` 包装，也未将换行统一为 `\r`；
     - 服务端备用屏快照回放时，若主屏开启 `?2004h`、备用屏关闭 `?2004l`，影子网格输出 `?2004h` 而真实网格因关闭态等于默认值省略 `?2004l`，会导致前端在备用屏下误判 `bracketedPasteMode === true`。
   - 目标：让底部「实时输入」单行框与展开后的「多行输入条」共享一致的原生 Bracketed Paste 编码语义，并修正备用屏快照的 `?2004l` 状态回放——在终端开启 Bracketed Paste Mode（`?2004h`）时，两处粘贴/发送正文均正确包裹 `\x1b[200~...\x1b[201~]`，使 Codex / Agy / Claude Code 等 TUI 稳定识别为原生粘贴（如折叠显示 `[+xxxxx chars]`），而非逐字键入。

---

## 2. 需求一：锁定原宽恢复宽屏（方案 A）

### 2.1 跨层协议契约（WS ↔ Bridge ↔ Worker）

沿用现有 `resize` 控制帧与 `ftResize` 帧，仅增加一个向后兼容的可选布尔字段 `restore`：

- **纯锁定控制帧**（保持 Spec 007 既定语义，绝不改动 PTY）：
  `{"type":"resize","cols":0,"rows":0}`
  - 适用场景：已处于锁定模式时的断线重连、刷新页面重进、Spec 016 保活池切换会话后被动对齐锁定状态，以及任何不需要触发恢复的只读锁定场景。
  - Worker 行为：仅设置 `v.locked = true`、清空 `v.dims`、若 `s.owner == v` 则置 `s.owner = nil`，**保持当前 PTY 尺寸不变**。
- **锁定并恢复宽屏控制帧**（幂等，仅在用户主动将当前活跃会话从「未锁定」切换为「锁定原宽」时发送）：
  `{"type":"resize","cols":0,"rows":0,"restore":true}`
  - 协议解析与转发：
    - `cols` 与 `rows` 继续要求显式存在（缺失或 `null` 按既有契约整体丢弃）；
    - 对非零有效尺寸申报，`restore` 字段一律忽略（不影响普通 `resize` 申报，Bridge 转发时剥离 `restore`）；
    - Bridge（`server/bridge.go`）**仅当 `cols == 0 && rows == 0 && restore == true`** 时向 worker 转发 `restore: true`。
  - Worker 收到 `cols == 0 && rows == 0 && restore == true` 后：
    1. 立即将该 viewer 置为锁定状态（`v.locked = true`、清空 `v.dims`、若 `s.owner == v` 则置 `s.owner = nil`）；
    2. 判定是否存在**严格更宽**的可恢复目标尺寸（见 §2.2）；若存在，将 PTY 与双网格调整到该尺寸（触发子进程 `SIGWINCH` 重绘，并向包括该锁定 viewer 在内的所有活跃 viewer 推送 `ftSize`）；若不存在（例如已经恢复完成），保持当前尺寸为幂等无操作；
    3. 本次恢复操作**不得**将该锁定 viewer 设为 `s.owner`；若原本存在其他有效 `s.owner`（例如活跃的 CLI 终端），保持其所有权与 `SIGWINCH` 能力不变。
- **旧版 Worker 向后兼容**：
  - 带有效 `ready` 尺寸的旧版 worker 解析 `ftResize` 时会忽略未知字段 `restore`，自然退化为 Spec 007 的纯锁定语义（不报错、不断连）；更早的无尺寸旧 worker 继续禁用「锁定原宽」按钮。

### 2.2 Worker 宽屏尺寸记录与恢复目标优先级

1. **会话宽屏记忆（纯列数规则，仅会话生命周期内内存维护，不区分设备类型）**：
   - 会话创建时，以初始 PTY 尺寸（CLI 启动尺寸或 Web 默认 `80×24`）初始化会话的宽屏记录 `wideDims`。
   - 此后每当 PTY 与网格实际完成一次尺寸变更 `(cols, rows)` 时：
     - 若 `cols >= 80`（与会话默认宽度 `gridCols` 一致）**或** `cols >= wideDims.Cols`，更新 `wideDims = {cols, rows}`。
     - 规则说明：桌面端在 `>= 80` 列之间调窄（如 `160×48` → `120×40`）会跟随更新为最新宽度 `120×40`；若某设备能申报 `>= 80` 列同样遵循该规则；低于 `80` 列的窄屏输入（如 `42×30`）不会覆写 `>= 80` 的 `wideDims`；若 CLI 原本就启动在低于 `80` 列的窄分屏（如 `60×30`）且后续被拉宽到 `72×20`，则 `wideDims` 更新为 `72×20`（不引入设备类型判断）。
2. **恢复目标判定（全部候选必须满足有效尺寸且 `target.Cols > curCols`）**：
   按以下 3 级优先级选择第一个满足条件的候选尺寸：
   1. **在线宽屏未锁定 viewer**：在其余在线（未关闭）、未锁定且 `dims.Cols >= 80` 且 `dims.Cols > curCols` 的 viewer 中，取列数最宽者（列数相同取行数较大者）；
   2. **会话宽屏记忆**：若 `wideDims` 有效且 `wideDims.Cols > curCols`，采用 `wideDims`（覆盖 PC 已断连，或手机端新建 `80×24` 会话被压窄的场景）；
   3. **兜底在线更宽 viewer**：在其余在线（未关闭）、未锁定且 `dims.Cols > curCols` 的 viewer 中，取列数最宽者（列数相同取行数较大者），覆盖全生命周期从未达到 80 列但存在更宽在线端的场景；
   4. 无候选时保持当前尺寸不变（**绝不因点击「锁定原宽」而把当前宽屏变窄**）。
3. **并发与锁序约束**：
   - 在 `readViewer` 持有 `inputMu` 的前提下，由会话在单次 `gridMu` 临界区内完成目标比较、枚举（按 `gridMu → viewersMu` 顺序读取在线 viewer 快照，选取瞬间在线即可）、PTY/网格尺寸变更与 `ftSize` 广播，避免自锁、锁反转与检查-修改竞态（TOCTOU）。

### 2.3 前端触发边界、旧连接在途输入隔离与重绘同步

1. **旧连接收口 + 新连接幂等兜底（消除旧连接在途输入覆盖）**：
   - 当用户在当前活跃且已连接的终端上点击「锁定原宽」，将状态从 `false` 切为 `true` 时：
     1. 前端**先在即将关闭的旧 WebSocket 上发送 `{"type":"resize","cols":0,"rows":0,"restore":true}`**，随后关闭旧连接并重建新连接；
     2. 新连接在 `onopen` **同样发送一次幂等的 `{"type":"resize","cols":0,"rows":0,"restore":true}`**。
   - 时序与收敛保证：
     - WebSocket 在同连接内严格 FIFO 且 `close()` 保留已排队帧：在旧连接正常交付排队帧的前提下，旧连接此前发出的任何在途 `ftInput` 必排在旧连接的 `restore:true` 之前，旧 `restore:true` 随后按**请求处理时的有效候选**（§2.2）恢复并锁死旧 viewer——若旧在途输入来自窄屏（`< 80` 列）短暂压窄 PTY，因 `wideDims` 未被覆写，旧 `restore:true` 会立即把 PTY 拉回原宽屏；若旧在途输入本身来自宽屏尺寸（`>= 80` 列，例如旧 viewer 先前申报过 `90` 列但尚未输入）并按 §2.2 纯列数规则合法更新了 `wideDims`，则后续旧 `restore:true` 按更新后的候选保持该宽屏尺寸（正常预期结果）；
     - 若旧连接在关闭前即已失效或被突发输出提前中断（未再交付后续旧输入），由新连接的 `restore:true` 兜底完成宽屏恢复；
     - 若旧连接已先完成恢复，新连接的 `restore:true` 命中 `target.Cols <= curCols` 为幂等无操作，不产生重复 `SIGWINCH`；
     - **已知传输异常边界**：为避免引入跨层 `viewerId` 交接令牌与额外握手复杂度，不处理「旧连接恰好在最后一刻 `ftInput` 已送达、紧跟其后的旧 `restore:true` 尚未送达之间突发断链」的极端传输故障；若发生该极端情况，用户再次切换「锁定原宽」即可恢复。
   - 该恢复意图仅绑定本次用户主动切换（`false → true`）发起的连接代次，不写入 `localStorage`；保活池（Spec 016）命中复用、后台会话切回因偏好变化触发的被动重连、页面刷新重进与断线自动重连，在锁定模式下均只发纯锁定帧 `{"type":"resize","cols":0,"rows":0}`。
   - 当用户将「锁定原宽」从 `true` 切回 `false`（切回自适应），维持既有重连后自适应 `fit` 流程不变。
2. **帧序与布局刷新**：
   - Worker 握手顺序保证 `ftReady` 与初始快照先于 `readViewer` 处理 `ftResize` 发出，因此恢复触发的 `ftSize` 必定在 `ftReady` 之后按序送达；
   - 前端锁定模式下收到 `ftSize` 并在写入屏障后完成 `terminal.resize(cols, rows)` 时，立即触发锁定态布局同步（更新容器宽度与底部横向滚动轨 `horizontalRange`）。

---

## 3. 需求二：移动端双输入框统一原生 Bracketed Paste

### 3.1 统一粘贴编码与备用屏模式回放契约

1. **统一粘贴编码规则**：
   - **换行规范化**：将 `\r\n` 与 `\n` 统一转换为 `\r`（与 xterm.js 原生 `paste()` 一致）。
   - **Bracketed Paste 包装**：
     - 以当前终端实例 `term.modes.bracketedPasteMode` 为准；
     - 当 `bracketedPasteMode === true` 时：先剥离正文内部夹带的 `\x1b[200~` 与 `\x1b[201~]`，若剩余非空则包装为 `\x1b[200~` + 正文 + `\x1b[201~]`；若为空则不发送空粘贴帧；
     - 当 `bracketedPasteMode === false` 时：规范化后非空则直接输出（不加转义包裹），为空则不发送。
   - **清理旧路径**：移除原有「仅多行才视为粘贴」的旧分支，不再保留单行/多行分叉。
2. **备用屏快照 `?2004` 首块生效与隔离（服务端）**：
   - 在 `rebuildFor` 的备用屏分支（主屏影子网格 `sh` + `\x1b[?1049h` + 备用屏真实网格 `rt`）中：
     1. 影子网格 `sh` **保留原有的其余主屏模式**（如 DECOM `?6h` 等，确保 CLI `limpet attach` 在 `\x1b[?1049h` 保存主屏光标状态并在 `\x1b[?1049l` 退出备用屏时正确还原），**仅抑制影子网格自身的 `ModeBracketedPaste`（`?2004h`）输出**（在 `gridMu` 锁内先读取影子网格 `Mode(ModeBracketedPaste)`，为 `true` 时临时置 `false` 完成 `formatVT(s.shadow)` 后立即还原为 `true`）；
     2. 查询真实网格当前 `Mode(ModeBracketedPaste)`：若为 `true`，在整份快照字节流的最开头（首块第 0 字节，位于 `sh` 之前）前置 `\x1b[?2004h`；若为 `false`，因 `sh` 与 `rt` 均不发出 `?2004h`，整份快照自首块至末尾全程保持 `2004` 关闭。
   - 由此保证主/备屏 2004 开关全部 4 种组合，无论在**仅解析完首块时**还是**全量回放结束后**，前端 `bracketedPasteMode` 均与真实网格一致，且不破坏 CLI 退出备用屏后的主屏模式还原，也无须新增协议帧。

### 3.2 底部「实时输入」单行框（`realtimeInput`）行为

在当前会话活跃、已连接且实时输入激活（非多行输入条模式）时，三条粘贴入口共享**同一套编辑与组合态接管语义**，且同一粘贴动作绝不重复发送：

1. **统一选区编辑语义（与既有尾部回放规则一致）**：
   - 设 `synced` 为已发送到 PTY 的本地镜像文本（`before = Array.from(synced)`），编辑前逻辑选区（扣除哨兵 `\u200b` 偏移后的 Unicode 码点区间）为 `[start, end]`，实际粘贴文本为 `pasted`：
     - 保留后缀 `suffix = before.slice(end).join('')`；
     - 需要从 PTY 尾部删除的字符数 `deletes = before.length - start`；
     - 发送序列按序为：① 若 `deletes > 0` 发送 `'\x7f'.repeat(deletes)`；② 发送按 §3.1 编码后的 `pasted`（**只包裹实际粘贴片段，绝不把 `suffix` 混入 `\x1b[200~...\x1b[201~]`**）；③ 若 `suffix` 非空发送 `suffix`（位于粘贴块之外）。
   - 该语义覆盖空输入、光标在末尾、替换中间选区；在可获取编辑前选区或事件文本的路径（`paste` 与有 `beforeinput` 前置记录的路径）下同样覆盖**用相同文本替换选区**。
2. **统一 IME 组合态与状态清理（DOM 改写前固定基线）**：
   - 凡在浏览器改写 DOM **之前**触发的入口（`paste` 与 `beforeinput(insertFromPaste)`）：若存在待处理的 IME 组合态，先处理组合态再读取基线与选区——
     - 若 `composition.ended === true`（`compositionend` 已触发、等待零延时 `flushComposition`），先**同步提交**该已结束的组合态（此时 DOM 仍为粘贴前内容，安全并入 `synced`），清除定时器，再记录/使用粘贴前逻辑选区；
     - 若 `composition.ended === false`（组合尚未结束），立即取消该组合态与定时器，避免延后 `flushComposition` 误把粘贴当裸文本发出或吞掉。
   - 若少数 WebView 跳过 `beforeinput` 直接触发 `input(insertFromPaste)` 且当时仍挂着待处理的 IME 组合态：此时 DOM 中同时混有未提交的预编辑文本与粘贴文本，无法从 DOM 差分可靠分离预编辑内容与粘贴边界，**严禁**调 `flushComposition → syncRealtime` 也**严禁**对混合 DOM 做前后缀差分发送——必须直接取消该组合态与定时器、熄灭粘性 `Ctrl`、复位镜像（`resetRealtimeInput()`）并安全降级为无操作（不发送被污染的粘贴内容）。
   - 接管粘贴时统一熄灭粘性 `Ctrl`；发送后调用 `resetRealtimeInput()` 复位镜像与哨兵光标并清除临时选区记录。
3. **三条入口的衔接与防重发**：
   - **入口 1：原生 `paste` 事件**：读取 `clipboardData.getData('text/plain')`（保留换行），非空时调用 `preventDefault()` 阻止后续 `beforeinput`/`input`，按步骤 2 固定基线后取当前逻辑选区走统一编辑语义发送；空字符串时忽略。
   - **入口 2：`beforeinput`（`inputType === 'insertFromPaste'`）**：若未被上游 `paste` 拦截，先按步骤 2 固定基线并记录当前编辑前逻辑选区 `[start, end]`（附输入代次，供入口 3 一次性消费）；若事件 `cancelable` 且 `dataTransfer?.getData('text/plain') || event.data` 非空，立即 `preventDefault()` 并走统一编辑语义发送（避免单行 `<input>` 剥离换行或触发 `input`）。
   - **入口 3：`input`（`inputType === 'insertFromPaste'`）兜底**：仅当前两层均未取消默认插入时进入；若存在匹配的入口 2 前置记录，消费该 `[start, end]` 与 `event.data` 或新值切片提取 `pasted` 走统一编辑语义；若无前置 `beforeinput` 记录且当时挂着 IME 组合态，按步骤 2 取消组合态、复位镜像并无操作；若无前置 `beforeinput` 记录且无挂起组合态，按 `synced` 与当前逻辑文本的最长公共前缀 + 最长公共后缀还原 `[start, end]`（若既无前置记录、又无 `event.data` 且新旧值完全相同，无法数学区分替换区间，安全降级为无操作）。注：若浏览器绕过 `paste` 与 `dataTransfer` 直接写入单行 `<input type="search">`，按 HTML 规范 DOM 值中的换行已被浏览器剥离，本兜底仅使用浏览器仍提供的数据。
4. **普通输入不受影响**：
   - 非粘贴的普通打字、中文 IME 组合上屏、语音输入、哨兵退格发 `\x7f`、粘性 `Ctrl` 单字母组合与方向/控制键均维持原有行为不变。

### 3.3 展开后的「多行输入条（`composerInput`）」行为

1. **本地编辑保持不变**：在 `<textarea>` 中粘贴文本时保留本地可预览/可编辑体验，不于粘贴瞬间自动发出；保持既有直接 `Enter` 提交、`Shift+Enter` 换行及 IME 组合拦截行为不变（移动端软键盘若仅派发 `beforeinput(insertLineBreak)` 仍按浏览器默认换行，用户可点「发送」提交）。
2. **点击「仅发字」或「发送」（含 Enter 提交）统一按 §3.1 编码**：
   - 若草稿为空：点击「发送」仅发送 `\r`（绝不发送空 `\x1b[200~\x1b[201~]`）；点击「仅发字」保持禁用无操作。
   - 若草稿非空且 `bracketedPasteMode === true`：
     - 先将草稿正文按 §3.1 编码为 `\x1b[200~...\x1b[201~]` 发送（沿用 64 KiB 分片与本地排队语义）；
     - 仅当正文全部成功排队后立即清空草稿（防止后续发送回车失败导致用户误重发整段正文）；
     - 若为「发送」（需要回车），紧接着在**独立的发送调用**中发送 `\r`（位于 `\x1b[201~` 之外，与粘贴体分帧）。
     - 若草稿经剥离 `\x1b[200~`/`\x1b[201~]` 后为空，则清空草稿，且在「发送」时仅发送 `\r`。
   - 若草稿非空且 `bracketedPasteMode === false`：
     - 将规范化后的正文（换行转 `\r`）与可选尾部 `\r` 合发，发送成功后清空草稿。
   - 若连接已断或本地发送报错，保留草稿内容不清空。

---

## 4. 约束与边界

- **向后兼容**：不破坏 Spec 006 CLI viewer 尺寸所有权语义、Spec 007 纯锁定语义（`TestCLIWorkerActiveSize`）与旧版 worker 兼容性；不修改 `AGENTS.md` 或现有正式会话持久格式。
- **交付与模式边界（明确接受的已知权衡）**：
  - `sendInput` 继续沿用 64 KiB 分片与本地 WS 排队语义，不引入跨端确认/重传协议（连接传输中途断开时 PTY 可能只收到前缀，多 viewer 输入可能在分片间交错）。
  - 服务端 `formatVT`（主屏）与 `rebuildFor` 备用屏前置策略均将真实 `?2004` 状态落在快照首块（第 0 字节起生效），不额外引入 `ftSnapshotEnd` 协议帧或前端延迟粘贴队列；`ready` 到达至快照首块在 xterm 解析完成之间的极短窗口作为可接受边界。
  - 旧连接关闭与新连接建立并发时，若旧连接恰好在最后一次 `ftInput` 送达后、紧跟其后的旧 `restore:true` 送达前突发断链，属于可接受的传输故障边界（不为此引入跨层 `viewerId` 交接令牌），用户可再次点击「锁定原宽」恢复。
  - 另一个未锁定端后续发出的真实用户输入仍按既有规则晋升并调整 PTY 尺寸。
- **明确不处理（Non-goals）**：
  - 不将移动端默认改为自动开启「锁定原宽」（方案 A）；
  - 不将 `wideDims` 持久化到磁盘；
  - 不对 `realtimeInput` 中的普通 `insertText` 引入基于字数阈值的启发式猜测；
  - 不改动侧栏 UI、终端顶栏视觉（Spec 017）或保活池淘汰策略（Spec 016）。

---

## 5. 验收标准

1. **后端协议、锁序与模式回放回归（`go test -race -count=1 ./server`）**：
   - `TestCLIWorkerActiveSize` 等全部既有测试保持通过；
   - 锁宽恢复覆盖：
     - 在线宽屏非 owner（如 PC 浏览器 `140×40` 在线、手机 `42×30` 压窄后发 `restore:true`）恢复到在线宽屏尺寸并推送 `ftSize`，锁定端不成为 `s.owner`，后续输入不改窄 PTY；
     - CLI 已是宽屏 owner 时，另一锁定端持续输入仍保留 CLI 的 `owner` 与 `SIGWINCH` 能力；
     - 宽屏端断连后（历史 `wideDims`）恢复宽屏；手机新建默认 `80×24` 会话被压窄后恢复到 `80×24`；全生命周期低于 80 列时的在线更宽端兜底恢复；
     - `wideDims` 纯列数规则：桌面 `160×48` → `120×40` 更新为 `120×40`；`>= 80` 存在时手机 `42×30` ↔ `72×20` 不覆写 `wideDims`；CLI 初始 `60×30` 压窄到 `42×30` 后若被 `72×20` 覆盖则记录 `72×20`；
     - 竞态与幂等：刻意扣住旧连接一帧在途 `ftInput`，旧连接紧随其后发 `restore:true` 且新连接先发 `restore:true`——明确区分两种情形：① 旧连接为窄屏（如 `42×30`）未改写 `wideDims`，最终恢复到原宽屏（如 `140×40`）；② 旧连接本身已申报 `>= 80` 列宽屏（如 `90×30`）且此前未输入，晚到输入合法更新 `wideDims` 为 `90×30`，最终按更新后的候选保持 `90×30`。此外覆盖：已宽时 `restore:true` 不变窄且幂等；纯 `cols=0, rows=0` 不触发恢复；非零有效尺寸携带 `restore:true` 忽略 `restore`；
     - `bridge.go` 仅对 `(0, 0, restore=true)` 透传 `restore`，对非零尺寸剥离 `restore`；
   - 备用屏 2004 与主屏模式回放覆盖：主屏开+备屏开、主屏开+备屏关、主屏关+备屏开、主屏关+备屏关 4/4 组合，同时验证**仅解析首块**（扣住后续快照分块）与**全量回放完成**两个节点上的 `ModeBracketedPaste` 均与真实网格一致；另覆盖一例主屏开启 DECOM（`?6h`）后进入备用屏、重放快照再执行 `\x1b[?1049l` 退出备用屏时，主屏 DECOM 状态保持开启。
2. **前端单测（`npm --prefix web test`）**：
   - 统一粘贴编码单测覆盖：单行/多行、`bracketed` 开/关、CRLF/LF 规范化、空串、内嵌 `\x1b[200~`/`\x1b[201~]` 剥离与剥离后为空；
   - 实时输入统一粘贴选区编辑逻辑覆盖：空输入、末尾追加、中间选区替换（仅粘贴片段被包裹、后缀保留在粘贴块外）、有前置选区/正文时的同值替换、无 `beforeinput` 且无挂起组合态时的前后缀还原，以及无 `beforeinput` 且挂起 IME 组合态（DOM 同时含预编辑与粘贴文本）时安全复位且不发送污染内容。
3. **真实浏览器端到端专项验收与仓库既有回归**：
   - 在与 `~/.limpet`（正式服）和 `~/.limpet-dev`（既有 dev worker）完全隔离的临时 `LIMPET_HOME` 下使用新构建内嵌二进制运行：
     - **锁定原宽恢复**：通过独立进程探针读取真实 PTY 尺寸与 `SIGWINCH`（不借用另一自适应 viewer 输入 `stty size` 污染尺寸），验证宽屏建立 → 移动端压窄 → 点击「锁定原宽」后 PTY 恢复宽屏、`terminal-pan` 出现且 `scrollWidth > clientWidth`、手机继续输入不再压窄；同时统计按会话/连接的 `restore:true` 帧，确认仅主动从解锁切锁时发送，保活命中（零建连）、跨会话偏好对齐重连与刷新重进均不发 `restore:true`；
     - **双输入框 Bracketed Paste**：通过 raw/no-echo 探针按原始字节与 WS 帧断言：
       - 开启 `?2004h` 时：实时框真实剪贴板单行/多行粘贴、选区中间粘贴、IME `compositionend` 紧接粘贴、以及 `beforeinput`/`input` `insertFromPaste` 合成兜底均准确送出且只送出 1 份 `\x1b[200~...\x1b[201~]`；多行输入条「仅发字」发 1 帧纯粘贴体、「发送」发 2 帧（粘贴体 + 独立 `\r`），空草稿点「发送」仅发 `\r`；
       - 关闭 `?2004l` 与主屏开/备屏关切换后重连，两处均不包裹 `\x1b[200~`/`\x1b[201~]` 且换行转为 `\r`；
     - **仓库既有回归**：同步更新 `tests/limet-reconnect-browser-test.mjs` 中 S9 对 composer 帧格式的断言以匹配 Spec 018 新契约（兼容开启/关闭 2004 的默认 Shell），并保证 S1–S10 全绿。
4. **人工真机终验（上线后由用户确认）**：
   - 手机真机验证「先适配窄屏 → 再点锁定原宽」自动重绘回桌面宽屏并可横向滚动；
   - 手机真机在 Codex / Agy 会话中分别通过「实时输入框」和「多行输入条」粘贴长文，确认显示原生 `[+xxxxx chars]` 折叠提示。

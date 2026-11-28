# Spec 011：基于 libghostty 的稳态快照历史录制（取代原始 PTY 字节流录制）

- 日期：2026-11-28
- 状态：已修订（已完成 GPT 评审收口，可交接实施）
- 来源：生产实测发现 `~/.limpet/history/` 仅运行数日即膨胀至 `1.2 GiB`（单条长期 `agy` 会话 `.log` 达 `737 MiB`、`.meta` 达 `6.7 MiB`、`270,259` 次写入）。抽样验证根因：`agy`、`codex` 等现代全屏/半全屏 TUI 在主屏以约 60fps 持续使用 Synchronized Output（`\x1b[?2026h`）与光标移动重绘动画帧，原 Spec 003 逐批追加原始 PTY 字节流（`<uuid>.log` + `<uuid>.meta`）把每一帧重绘原样落盘（约 `10 MiB/min`），而非记录真正留在终端屏幕与回滚历史中的内容。
- 关联：
  - **取代** [Spec 003](003-2026-11-23-libghostty-worker-host.md) 中关于原始字节流录制与事件旁路文件的契约（修订四、`Worker 契约` 的录制与事件记录条款、验收标准 19）；
  - **替代** [Spec 006](006-2026-11-26-local-cli-attach.md) 中关于 `<uuid>.meta` 记入初始尺寸 `S\t0\t140x40` 的验收条款（CLI 初始尺寸继续通过 `ftReady` 与命令输出验证）；
  - 保持 WebSocket 帧协议、实时流转发、多视图重建（`rebuildFor`）、Spec 009 回滚行数配置及 Spec 010 工作区/预设启动行为不变；
  - 历史读取 HTTP API 与前端只读历史视图仍不在本期范围（继续留给 Spec 002 后续重启）。

## 目标

1. **默认开启、按稳态去重落盘**：保留所有会话默认自动录制（无需用户提前手动开关），改为直接从 worker 内存已解析的 `libghostty` 双网格（`grid` / `shadow`）导出「去重后的回滚历史 + 当前屏」稳态快照，彻底消除 60fps TUI 动画重绘带来的体积爆炸。
2. **双格式同步落盘 + 标准压缩**：每个有输出的会话以原子覆盖方式保存两份 gzip 压缩快照——带 ANSI 样式的彩色 VT 快照（`<uuid>.vt.gz`）与可直接搜索阅读的纯文本快照（`<uuid>.txt.gz`），不引入第三方压缩依赖。
3. **热路径零阻塞、退出必落盘**：PTY 读循环与 resize 仅做无锁/低开销脏标记，不触发磁盘 I/O；后台低频检查点在锁外完成压缩与原子写入，会话正常或强制结束前保证完成最终落盘；无论启动还是运行期，历史目录异常都只降级录制，绝不阻断服务启动或拖垮实时终端。
4. **本期不设容量/保留上限，不触碰历史旧文件**：暂不做自动清理、截断或配额限制，也不自动删除或迁移 `~/.limpet/history/` 下已有的旧版 `*.log` / `*.meta` 文件。

## 一、磁盘产物格式与压缩契约

### 1.1 存储路径、文件名与权限

- 目录保持 `<LIMPET_HOME>/history/`（权限 `0o700`）。**将 `history/` 目录创建从 `manager` / `worker` 启动阶段移至录制写入路径**：若 `history` 路径不可写或被普通文件占坑，只降级录制并记录日志，不得阻止 `limpet-server` 启动或实时会话创建。
- 每个**产生过 PTY 输出**（`fedBytes > 0`）的会话产出两个文件，权限均为 `0o600`，通过同目录临时文件 + `os.Rename`（复用 `atomicWrite`）原子覆盖：
  1. **`<uuid>.vt.gz`（彩色 VT 快照）**：
     - 原始载荷：使用 `libghostty.Formatter` 配合 `libghostty.FormatterFormatVT`、`libghostty.FormatterExtrasAll &^ libghostty.FormatterExtraPalette`（严格排除 `OSC 4` 调色板写入，避免将来重放污染主题），并通过 `Formatter.WriteTo` 写入 Go `bytes.Buffer`（规避 `Format()` 的 C 侧整份分配及 `C.int` 约 2 GiB 长度溢出风险）；
     - 文件自身不内嵌终端尺寸，调用方重放 `.vt.gz` 时按采集尺寸准备终端容器；
     - 压缩格式：Go 标准库 `compress/gzip`（`gzip.DefaultCompression`）；可用 `gzip -dc <uuid>.vt.gz` 直接解压检视或喂回终端模拟器重放。
  2. **`<uuid>.txt.gz`（纯文本快照）**：
     - 原始载荷：使用 `libghostty.NewFormatter(t, libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain), libghostty.WithFormatterTrim(true), libghostty.WithFormatterUnwrap(true))` 并通过 `Formatter.WriteTo` 写入 Go `bytes.Buffer` 生成的 UTF-8 纯文本（无 ANSI 转义序列、自动裁去行尾空白、还原软折行为完整逻辑行）；
     - 压缩格式：Go 标准库 `compress/gzip`（`gzip.DefaultCompression`）；可用 `zgrep` / `gzip -dc <uuid>.txt.gz` 直接检索与阅读。
- **不再创建 `<uuid>.log` 与 `<uuid>.meta`**：
  - 原 `.meta` 是绑定 `.log` 字节偏移的时间/尺寸/目录/缺口旁路索引，随着原始字节流废弃一并移除；
  - 会话级元数据（`name`、`createdAt`、`endedAt`、`cwd`、`cmd`）继续由 `<LIMPET_HOME>/sessions.json` 维护，不重复落盘。
- **零输出与启动失败边界**：
  - 启动阶段**不提前创建**空历史文件；
  - 启动失败（需保留向调用方回报启动失败的握手应答路径）、CLI 首 viewer 超时未启动 PTY、或运行全程未产生任何 PTY 输出（`fedBytes == 0`，如执行 `/bin/true`）的会话退出后不遗留空 `.vt.gz` / `.txt.gz` 文件。
- **存量旧文件与升级兼容**：
  - 新版 worker / server 不删除、不修改 `~/.limpet/history/` 中既有的 `*.log` / `*.meta` 文件；
  - 升级重启期间，仍在运行的旧 worker 继续沿用旧进程逻辑直至各自会话结束（遵循 Spec 003 升级语义）。

### 1.2 主屏与备用屏（`grid` / `shadow`）一致化抽取

- **保留既有实时重连 `rebuildFor` 输出路径不变**：本期不修改实时接入重建 `rebuildFor` 的返回格式与字节序列，仅在归档快照路径做以下隔离处理。
- 当归档快照触发时，worker 须根据 `s.grid.ActiveScreen()` 抽取：
  - **主屏激活（常规场景，含 Shell、`agy`、`codex` 以及已退出 `vim` 的会话）**：
    - `.vt.gz` 载荷 = `formatVT(s.grid)`；
    - `.txt.gz` 载荷 = `formatPlain(s.grid)`。
  - **备用屏激活（例如会话在 `vim` / `htop` / `less` 运行期间触发检查点或被强制关闭）**：
    - `.vt.gz` 载荷 = `formatVTExtras(s.shadow, libghostty.FormatterExtrasNone) + "\x1b[0m\x1b[?1049h" + formatVT(s.grid)`：主屏归档段落不携带 `extras`（只保留文本与每格样式，从源头避免主屏 `DECSTBM`/`DECSLRM` 滚动区、终端模式、超链接或字符集越过切屏点泄漏到备用屏），切屏前显式插入 `\x1b[0m` 清除末尾单元格 SGR 属性，随后再以完整 `formatVT(s.grid)` 还原备用屏。**保真边界**：同尺寸重放保证备用屏文字内容、SGR 样式与布局一致（即使主屏曾设置过窄滚动区 `CSI 2;4r`），以及收到 `\x1b[?1049l` 后主屏历史文本与单元格颜色一致；
    - `.txt.gz` 载荷 = `formatPlain(s.shadow)` 与 `formatPlain(s.grid)` 合并：其中一方为空时直接输出非空一方；两者均非空时仅当 `!bytes.HasSuffix(sh, []byte("\n")) && !bytes.HasPrefix(rt, []byte("\n"))` 才在中间补一个 `"\n"`，既保证主屏与备用屏内容分界清晰，又不额外制造重复空行。

## 二、脏标记、检查点调度与锁边界

### 2.1 热路径非阻塞脏标记

- `session.handleOutput(batch)` 在持有 `s.gridMu` 喂完 `s.grid` / `s.shadow` 并更新 `s.fedBytes` 后，调用 `s.rec.markDirty()`；
- `session.resize(cols, rows)` 与 `session.syncScrollback(...)` 在持有 `s.gridMu` 实际改变网格尺寸或回滚上限后，若 `s.fedBytes.Load() > 0`，同样调用 `s.rec.markDirty()`；
- `markDirty()` 仅执行原子递增脏代数（`dirtyGen.Add(1)`）与非阻塞唤醒（带 1 槽缓冲的 `wake` 通道 `select/default`），**零内存分配、零磁盘 I/O、零通道阻塞**，且对 `nil` receiver 安全（方便不关注录制的单元测试）。

### 2.2 检查点调度策略（稳态防抖 + 最小间隔 + 最大兜底）

后台独立录制协程维护已成功落盘的代数 `flushedGen`，并按三项可注入参数调度（生产默认值如下，单测可注入毫秒级参数避免慢等待）：

| 参数 | 生产默认值 | 作用 |
| --- | --- | --- |
| `settleDelay` | `5s` | 距最近一次有效脏标记经过 `5s` 无新输出，视为画面进入稳态，触发检查点 |
| `minInterval` | `30s` | 上次落盘**完成时刻**（`lastAttempt`）起算的最小周期重试/写盘间隔（首次落盘不受限），防止低频心跳或连续失败时高频写盘 |
| `maxInterval` | `2m` | 正常运行期的检查点兜底目标：自进入脏状态（`dirtySince`）起算的最长等待时间；持续 60fps TUI 输出永远无法 settle 时，按此目标周期落盘以收敛 `kill -9` 等异常终止的损失窗口（因 `atomicWrite` 不调用 `fsync`，不对系统断电作硬持久承诺） |

调度与状态机细节要求：

1. **空闲零开销**：当 `dirtyGen.Load() == flushedGen` 时清除 `dirtySince` / `lastWake`，不启动任何定时器，协程静默阻塞在 `wake` / `stop` 上，CPU 与磁盘 I/O 均为 0。
2. **精确时钟与过期唤醒/到期复核防护**：
   - 记录协程自身维护上次看见的脏代数 `lastSeenGen`：在脏状态等待期间收到 `<-wake` 时，仅当当前 `dirtyGen.Load() > lastSeenGen` 才推进 `lastSeenGen` 与 `lastWake = now`，避免消费先前残留的 1 槽唤醒脉冲而无端推迟防抖；
   - **定时器到期复核**：当周期定时器触发（`<-timer.C`，非 `<-stop`）准备调用 `flushOnce()` 前（必要时可在 `capture` 内 `s.gridMu` 临界区核对之前先做原子读），复核当前 `cur := dirtyGen.Load()`：若 `cur > lastSeenGen` 且 `now.Before(dirtySince.Add(maxInterval))`（即到期临界点恰有新输出到达、`timer.C` 与 `wake` 在 `select` 中同时就绪），则按新突发处理——更新 `lastSeenGen = cur`、`lastWake = now` 并重设防抖定时器，而不提前采集刚更新的画面；若已达到 `dirtySince.Add(maxInterval)` 或收到 `<-stop` 最终落盘，则直接执行采集与写盘；
   - `earliestAllowed`：若 `lastAttempt.IsZero()` 为零值（首次落盘不受 `minInterval` 限），否则为 `lastAttempt.Add(minInterval)`；
   - 下次周期检查点触发时刻为 **`max(min(lastWake+settleDelay, dirtySince+maxInterval), earliestAllowed)`**——因此当写入较慢或前一次失败时，`minInterval` 优先于 `maxInterval` 生效，绝不忙等重试；
   - `flushOnce()` 完成后（无论成功还是失败）记录 `lastAttempt = time.Now()`，并立刻重读 `cur := dirtyGen.Load()`：若 `cur == flushedGen` 则清零脏时间戳回归空闲；若 `cur != flushedGen`（写盘期间有新输出到达，或本次写盘失败），重设 `dirtySince = lastAttempt`、`lastWake = lastAttempt` 与 `lastSeenGen = cur`，继续排入下一轮调度。
3. **锁粒度与 `scrollback=0` 体积边界**：
   - `capture` 回调短持 `s.gridMu`：检查 `s.grid != nil && s.fedBytes.Load() > 0`，读取 `capturedGen := r.dirtyGen.Load()`，调用 `formatArchiveVT` 与 `formatArchivePlain` 拿到 Go 字节切片后**立即释放 `s.gridMu`**；
   - `gzip` 压缩与两次 `atomicWrite` **全部在 `s.gridMu` 之外执行**，绝不因磁盘抖动阻塞 PTY 读取、resize 或 viewer 广播；
   - **大回滚边界说明**：在 Spec 009 下若将 `scrollback` 设为 `0`（无上限）或超大行数，每次全网格导出的 `gridMu` 持有耗时、Go 内存峰值、压缩落盘体积及退出收尾耗时都会随可见滚动历史线性增长；且 `POST /api/term/{id}/close`（`stopWorkerAndWait`）等待 worker socket 消失的固定预算为 `killGrace + reapAfterKill + frameBudget + exitWriteBudget + 1s`（约 `7.5s`），极端大历史导致最终落盘超过该预算时，HTTP `/close` 可能先行返回 `503`，worker 仍会在后台完成最终落盘后退出。
4. **失败隔离与退避**：
   - 写盘前按需创建 `<LIMPET_HOME>/history/`（`0o700`）；压缩、建目录或写入任一文件失败时记录明确日志（包含会话 ID、目标路径与错误），**不 panic、不退出 worker、不阻塞 PTY / viewer**；
   - `.vt.gz` 与 `.txt.gz` 分别独立写入，任一失败不影响另一份尝试写入；
   - **仅当两份文件均写入成功时推进 `flushedGen = capturedGen`**；若出现部分失败（例如 `.vt.gz` 成功而 `.txt.gz` 失败），`atomicWrite` 保证单文件本身完整不被破坏，允许磁盘两份文件暂时处于不同代数，`flushedGen` 保持不变以便后续写盘成功时共同收敛到最新状态。

### 2.3 退出必落盘顺序（竞态安全）

在 `session.finish(end)` 中（生产路径上 `s.run()` 此前已等待 `<-outputDone`）：

1. 通知全部已接入 viewer 退出并等待 `s.viewerWG` 排空（保持现有逻辑不变）；
2. **建立明确最终采集切点**：获取 `s.gridMu`，设置 `s.gridFrozen = true`（`handleOutput`、`resize` 与 `syncScrollback` 在 `s.gridMu` 临界区内同时检查 `if s.grid == nil || s.gridFrozen { return }`，彻底杜绝关闭窗口内仍有滞后变更绕过 `ending` 标记写入网格），然后立即释放 `s.gridMu`；
3. **在释放/销毁 `s.grid` / `s.shadow` 之前**调用 `s.rec.close()`：关闭 `stop` 信号并阻塞等待录制协程退出；
4. 录制协程收到 `stop` 后跳过所有周期定时等待，若已有正在执行的在途 `flushOnce()` 则等其结束，随后检查若仍有未落盘变更（`dirtyGen.Load() != flushedGen`），立即执行**最后一次同步采集与落盘**，即使写入失败也记录日志后正常收尾并关闭 `done`；
5. `s.rec.close()` 返回后，才在 `s.gridMu` 锁内 `Close()` 并置空 `s.grid` / `s.shadow`、关闭 `s.queryQueue`，最后关闭 `s.done`；
6. `wake` 通道永不关闭（仅关闭 `stop`），保证任何极端并发下都不会因向已关闭通道发送而 panic。

## 三、关联既有测试脚本与文档同步调整

仓库内现有两份端到端脚本此前把 `<uuid>.log` 当作“命令是否到达 Shell”的旁路探针，须同步解耦：

1. **`tests/limet-reconnect-browser-test.mjs`**：
   - 将原 `recordedCount()` 替换为基于独立标记文件（`join(LIMPET_HOME, \`marks-${runToken}.txt\`)`，以正确 Shell 单引号转义传参）的整行精确匹配计数 `markCount(marker, want)`；
   - **全部标记位点统一迁移**——覆盖 **S1（`MARK-1`）、S2（`MARK-2` 且复核 `MARK-1` 仍为 1 次）、S5（`MARK-5`）与 S9（`MARK-9`）**，通过 `echo MARK-X | tee -a '<markFile>'` 同时写出终端与标记文件；
   - 在 S6（Shell `exit` 退出）输入唯一结束标记并退出（`echo MARK-EXIT && exit`），**等待 `<LIMPET_HOME>/workers/<s1>.sock` 消失**后，再验证 `<LIMPET_HOME>/history/<s1>.vt.gz` 与 `<s1>.txt.gz` 均存在且合法 gzip、`.txt.gz` 包含 `MARK-1`、`MARK-2`、`MARK-5`、`MARK-EXIT` 且不含 `\x1b`，`.vt.gz` 不含 `\x1b]4;`，同时 `<s1>.log` 与 `<s1>.meta` 均不存在；
   - `finally` 收尾阶段按本轮创建的 `ids` 有界等待对应 worker socket 消失，替代固定 `3500ms` 盲等，并清理标记文件。
2. **`tests/limet-service-test.mjs`**：
   - 将 `attach` 参数化为 `attach(marker)`，写入拆参命令 `printf '%s%s\n' '<prefix>' '<suffix>'`（使完整 `marker` 只出现在实际执行结果中，不被命令行回显误判），在连接建立后有界等待实时输出命中完整 `marker`（移除原 `recorded()` 对 `.log` 的轮询）；
   - 末尾检查 `POST /api/term/${id}/close` 返回成功并等待 worker socket 消失后，再验证 `history/${id}.vt.gz` 与 `history/${id}.txt.gz` 存在且 `.txt.gz` 解压内容包含 `AFTER-KILL9`（无 `.log` / `.meta`）。
3. **`README.AGENT.md`**：
   - 同步更新第 30 行 `$LIMPET_HOME` 目录说明，将 `history/<uuid>.log` & `history/<uuid>.meta` 更正为 `history/<uuid>.vt.gz` & `history/<uuid>.txt.gz`。

## 四、非目标与备选退路

- **非目标**：
  - 不实现历史查询/下载 HTTP API、归档会话列表或前端历史浏览页；
  - 不实现历史目录配额限制、自动过期清理或自动删除/迁移既有 `*.log` / `*.meta`；
  - 不记录逐帧时间轴回放（asciinema 风格）或逐次 `cd` 历史轨；
  - 不改动 WebSocket 协议、前端代码、`rebuildFor` 重建格式、`sessions.json` 结构或 Spec 009 `scrollback` 默认值。
- **备选退路（本期不实现）**：
  - 若主方案在真实长期使用中遇到未预见的缺陷，后续备选方案为识别交互式 TUI / `vim` 进出边界并暂停期间录制（仅记录命令起止）。本期不引入任何相关探测或分支逻辑。

## 五、验收标准

### 5.1 后端 Go 单测（`go test -race -count=1 ./server`）

1. **双格式输出、压缩与权限**：
   - 会话输出含 ANSI 颜色（如 SGR 彩色文本）与超过列宽的软折行长文本后退出，生成 `<id>.vt.gz` 与 `<id>.txt.gz`（权限 `0o600`），且**不生成** `<id>.log` 或 `<id>.meta`；
   - `.vt.gz` 为合法 gzip，解压后保留 ANSI 样式且**不含** `OSC 4`（`\x1b]4;`）；
   - `.txt.gz` 为合法 gzip，解压后为干净 UTF-8 纯文本，**不含** `\x1b`，行尾空白已裁剪，软折行已还原为单行；
   - 启动前终止、启动失败或零输出（`fedBytes == 0`）会话不生成任何历史文件。
2. **60fps TUI 重绘去重（核心问题验证）**：
   - 向会话连续喂入模拟 TUI 高频动画突发流量（例如数千帧 `\x1b[?2026h` + 光标归位/清行重绘同一屏内容，原始总字节数达数 MiB）及最终稳态输出，退出落盘后验证：
     - 解压后的 `.txt.gz` 与 `.vt.gz` 包含最终稳态内容，无上千次重复动画帧；
     - 两个 `.gz` 文件总大小远小于原始字节流（数 MiB 原始突发压缩后控制在 `32 KiB` 以内）。
3. **备用屏快照保真与状态隔离（SGR 颜色 + 滚动区）**：
   - **SGR 颜色隔离**：先向主屏写入含颜色（以非默认 SGR 颜色结尾）的多行历史，再切入备用屏（`\x1b[?1049h`）执行 `\x1b[0m` 并写出默认样式文本（如 `ALT`），在**未退出备用屏**状态下触发快照：
     - `.vt.gz` 解压后喂入**同尺寸**全新 `libghostty.Terminal`，核对备用屏内容与样式已隔离（`ALT` 不继承主屏结尾颜色，如在结果 VT 末尾重置后检验其单元格格式），再喂入 `\x1b[?1049l` 退出备用屏后能完整还原之前的主屏历史与单元格颜色；
     - `.txt.gz` 解压后同时包含主屏历史与备用屏内容，且两者衔接处不因冗余换行产生多余空行；
   - **滚动区隔离（12×5 窄滚动区复现用例）**：在 12×5 终端先于主屏写入首屏内容并设置窄滚动区（`CSI 2;4r`），再切入备用屏（`\x1b[?1049h`）重置全屏滚动区（`\x1b[r`）并写出 5 行内容（`1` 到 `5`），在**未退出备用屏**状态下触发快照：`.vt.gz` 解压重放进全新 12×5 终端后，备用屏当前 5 行必须完整保留（不得因继承主屏 `2..4` 滚动区而丢行），且再喂入 `\x1b[?1049l` 后主屏历史内容仍在；
   - 随后退出备用屏（`\x1b[?1049l`）再触发快照，确认恢复为纯主屏输出且无备用屏残留。
4. **检查点调度（`settleDelay` / `minInterval` / `maxInterval`）、空闲零写入与写盘期间并发尾部更新**：
   - 使用注入的短时间调度参数验证：
     - 空闲会话不写盘；
     - 首次输出停止超过 `settleDelay` 后及时落盘，并在定时器到期临界点再到达新输出时复核脏代数顺延防抖而不提前采集；
     - 短时间内再次突发输出受 `minInterval` 节流，不频繁写盘；
     - 持续高频输出（间隔短于 `settleDelay`）仍会在 `maxInterval` 到期时落盘；
     - 多次检查点原子覆盖，历史目录内不残留 `*.tmp` 文件；
     - **写盘中并发尾标 + 关闭竞态**：构造阻塞在采集之后、写盘完成之前的测试钩子，在写盘期间继续写入唯一尾标并发起关闭，验证 `close()` 后两个 `.gz` 文件最终均包含该尾标。
5. **退出必落盘（正常退出、显式关闭与 `syncScrollback` 变更）**：
   - 输出后远短于 `settleDelay` 即退出（含 `exit 0`、`exit 42`、信号终止与 `shutdown()` / `close`），验证最终输出在 worker 退出前可靠落盘至 `.vt.gz` 与 `.txt.gz`；
   - 验证在有输出会话上执行 `syncScrollback`（且值发生变化）会触发脏标记与可重新采集。
6. **启动与运行期失败隔离、部分失败与并发安全**：
   - **启动隔离**：使用普通文件占据 `history` 路径（令 `MkdirAll` 失败），通过真实 `newManager` 与 worker 启动路径验证服务启动与实时会话 PTY 读写完全正常；
   - **部分失败与退避**：令 `.vt.gz` 可写而 `.txt.gz` 路径冲突（被目录占坑），验证 `.vt.gz` 成功写入但 `flushedGen` 不前进且按 `minInterval` 退避（不忙等），解除冲突后后续落盘使两份收敛到同一最新快照；
   - 将历史目录设为不可写（`0o500`）时，先前已落盘的 `.vt.gz` / `.txt.gz` 完好保留不被破坏，实时 PTY 与 viewer 不受影响；
   - 更新并跑通 `TestSessionConcurrentOutputResizeAndFinish`（保留并发 `handleOutput`/`resize`/`rebuildFor` 协程真实跨过 `finish()` 窗口，`finish()` 前同步写入唯一 `beforeFinish` 标记并在 `finish()` 返回后尝试可区分的 `afterFinish` 写入，验证两份归档均包含前者且不包含后者）、`TestViewerReplayAndResizeOrder`、`TestCLIWorkerGate` 与 `TestCLIWorkerOutputAndExit`（其中 `query` 用例：实时 viewer 流继续断言完整 `<\x1b[7;9R>`，初始尺寸从 `ftReady` 验证 `140x40`，归档 `.vt.gz`/`.txt.gz` 验证可见 `"<>"` 与 `"40 140"`）。

### 5.2 构建与隔离端到端回归

1. 带 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o .runtime/limpet-server-011 ./server` 编译通过（若未修改 `web/` 则沿用既有 `web/dist`）；
2. 在本轮授权专用隔离目录 `.runtime/dev-home-011` 与空闲端口对（`PORT` 与 `PORT+2` 空闲）下运行更新后的 `tests/limet-reconnect-browser-test.mjs`（`LIMPET_WORKER_LAUNCH=direct`），确认 **10/10 场景**及 S6 退出后（等 worker socket 消失）`.vt.gz` / `.txt.gz` 落盘与无 `.log` / `.meta` 断言全部通过；
3. 对 `tests/limet-service-test.mjs` 执行 `node --check` 语法检查（说明其为语法校验；若后续需验证真实 systemd 重启语义，再单独针对隔离临时 unit/端口/数据目录运行）；
4. 清理 `.runtime/dev-home-011`、`.runtime/limpet-server-011` 与临时测试产物，确认 `~/.limpet` 与 `~/.limpet-dev` 均未被触碰。

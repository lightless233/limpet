# Spec 011：基于 libghostty 的稳态快照历史录制（取代原始 PTY 字节流录制）

- 日期：2026-11-28
- 状态：待评审（准备转交实施）
- 来源：生产实测发现 `~/.limpet/history/` 仅运行数日即膨胀至 `1.2 GiB`（单条长期 `agy` 会话 `.log` 达 `737 MiB`、`.meta` 达 `6.7 MiB`、`270,259` 次写入）。抽样验证根因：`agy`、`codex` 等现代全屏/半全屏 TUI 在主屏以约 60fps 持续使用 Synchronized Output（`\x1b[?2026h`）与光标移动重绘动画帧，原 Spec 003 逐批追加原始 PTY 字节流（`<uuid>.log` + `<uuid>.meta`）把每一帧重绘原样落盘（约 `10 MiB/min`），而非记录真正留在终端屏幕与回滚历史中的内容。
- 关联：
  - **取代** [Spec 003](003-2026-11-23-libghostty-worker-host.md) 中关于原始字节流录制与事件旁路文件的契约（修订四、`Worker 契约` 的录制与事件记录条款、验收标准 19）；
  - 保持 WebSocket 帧协议、实时流转发、多视图重建（`rebuildFor`）、Spec 009 回滚行数配置及 Spec 010 工作区/预设启动行为不变；
  - 历史读取 HTTP API 与前端只读历史视图仍不在本期范围（继续留给 Spec 002 后续重启）。

## 目标

1. **默认开启、按稳态去重落盘**：保留所有会话默认自动录制（无需用户提前手动开关），改为直接从 worker 内存已解析的 `libghostty` 双网格（`grid` / `shadow`）导出「去重后的回滚历史 + 当前屏」稳态快照，彻底消除 60fps TUI 动画重绘带来的体积爆炸。
2. **双格式同步落盘 + 标准压缩**：每个有输出的会话以原子覆盖方式保存两份 gzip 压缩快照——带 ANSI 样式的彩色 VT 快照（`<uuid>.vt.gz`）与可直接搜索阅读的纯文本快照（`<uuid>.txt.gz`），不引入第三方压缩依赖。
3. **热路径零阻塞、退出必落盘**：PTY 读循环与 resize 仅做无锁/低开销脏标记，不触发磁盘 I/O；后台低频检查点在锁外完成压缩与原子写入，会话正常或强制结束前保证完成最终落盘；磁盘故障只降级录制，绝不阻塞或拖垮实时终端。
4. **本期不设容量/保留上限，不触碰历史旧文件**：暂不做自动清理、截断或配额限制，也不自动删除或迁移 `~/.limpet/history/` 下已有的旧版 `*.log` / `*.meta` 文件。

## 一、磁盘产物格式与压缩契约

### 1.1 存储路径、文件名与权限

- 目录保持 `<LIMPET_HOME>/history/`（权限 `0o700`）。
- 每个**产生过 PTY 输出**（`fedBytes > 0`）的会话产出两个文件，权限均为 `0o600`，通过同目录临时文件 + `os.Rename`（复用 `atomicWrite`）原子覆盖：
  1. **`<uuid>.vt.gz`（彩色 VT 快照）**：
     - 原始载荷：复用与 `rebuildFor` 一致的 VT 格式化结果——使用 `libghostty.FormatterFormatVT` 与 `libghostty.FormatterExtrasAll &^ libghostty.FormatterExtraPalette`（严格排除 `OSC 4` 调色板写入，避免将来重放污染主题）；
     - 压缩格式：Go 标准库 `compress/gzip`（`gzip.DefaultCompression`）；可用 `gzip -dc <uuid>.vt.gz` 直接解压检视或喂回终端模拟器重放。
  2. **`<uuid>.txt.gz`（纯文本快照）**：
     - 原始载荷：使用 `libghostty.NewFormatter(t, libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain), libghostty.WithFormatterTrim(true), libghostty.WithFormatterUnwrap(true))` 生成的 UTF-8 纯文本（无 ANSI 转义序列、自动裁去行尾空白、还原软折行为完整逻辑行）；
     - 压缩格式：Go 标准库 `compress/gzip`（`gzip.DefaultCompression`）；可用 `zgrep` / `gzip -dc <uuid>.txt.gz` 直接检索与阅读。
- **不再创建 `<uuid>.log` 与 `<uuid>.meta`**：
  - 原 `.meta` 是绑定 `.log` 字节偏移的时间/尺寸/目录/缺口旁路索引，随着原始字节流废弃一并移除；
  - 会话级元数据（`name`、`createdAt`、`endedAt`、`cwd`、`cmd`）继续由 `<LIMPET_HOME>/sessions.json` 维护，不重复落盘。
- **零输出与启动失败边界**：
  - 启动阶段**不提前创建**空历史文件；
  - 启动失败、CLI 首 viewer 超时未启动 PTY、或运行全程未产生任何 PTY 输出（`fedBytes == 0`，如执行 `/bin/true`）的会话退出后不遗留空 `.vt.gz` / `.txt.gz` 文件。
- **存量旧文件与升级兼容**：
  - 新版 worker / server 不删除、不修改 `~/.limpet/history/` 中既有的 `*.log` / `*.meta` 文件；
  - 升级重启期间，仍在运行的旧 worker 继续沿用旧进程逻辑直至各自会话结束（遵循 Spec 003 升级语义）。

### 1.2 主屏与备用屏（`grid` / `shadow`）一致化抽取

当快照触发时，worker 须正确处理 `s.grid.ActiveScreen()`：

- **主屏激活（常规场景，含 Shell、`agy`、`codex` 以及已退出 `vim` 的会话）**：
  - `.vt.gz` 载荷 = `formatVT(s.grid)`；
  - `.txt.gz` 载荷 = `formatPlain(s.grid)`。
- **备用屏激活（例如会话在 `vim` / `htop` / `less` 运行期间触发检查点或被强制关闭）**：
  - `.vt.gz` 载荷 = `formatVT(s.shadow) + "\x1b[?1049h" + formatVT(s.grid)`，与 `rebuildFor` 共用同一辅助函数，确保既保留主屏及其滚动历史，又保留当前备用屏画面；
  - `.txt.gz` 载荷 = `formatPlain(s.shadow)` 与 `formatPlain(s.grid)` 合并：两者均非空时按单换行边界拼接（`shadow` 末尾无 `\n` 时补一个 `\n`），避免强制关闭全屏程序时丢失主屏历史输出；其中一方为空时直接输出非空一方。

## 二、脏标记、检查点调度与锁边界

### 2.1 热路径非阻塞脏标记

- `session.handleOutput(batch)` 在持有 `s.gridMu` 喂完 `s.grid` / `s.shadow` 并更新 `s.fedBytes` 后，调用 `s.rec.markDirty()`；
- `session.resize(cols, rows)` 在持有 `s.gridMu` 重排网格后，若 `s.fedBytes.Load() > 0`，同样调用 `s.rec.markDirty()`，使重排后的布局可被后续检查点捕获；
- `markDirty()` 仅执行原子递增脏代数（`dirtyGen.Add(1)`）与非阻塞唤醒（带 1 槽缓冲的 `wake` 通道 `select/default`），**零内存分配、零磁盘 I/O、零通道阻塞**，且对 `nil` receiver 安全（方便不关注录制的单元测试）。

### 2.2 检查点调度策略（稳态防抖 + 最小间隔 + 最大兜底）

后台独立录制协程维护已成功落盘的代数 `flushedGen`，并按三项可注入参数调度（生产默认值如下，单测可注入毫秒级参数避免慢等待）：

| 参数 | 生产默认值 | 作用 |
| --- | --- | --- |
| `settleDelay` | `5s` | 距最近一次脏标记经过 `5s` 无新输出，视为画面进入稳态，触发检查点 |
| `minInterval` | `30s` | 两次周期性检查点之间的最小间隔（首次落盘不受限），防止低频心跳（如每 `6s` 闪一次）高频写盘 |
| `maxInterval` | `2m` | 自上次落盘后**首次变脏**起算的最长等待时间；持续 60fps TUI 输出永远无法 settle 时，最多每 `2m` 兜底落盘一次，控制异常强杀（`kill -9` / 断电）的数据损失窗口 |

调度细节要求：

1. **空闲零开销**：当 `dirtyGen == flushedGen` 时不启动任何定时器，协程静默阻塞在 `wake` / `stop` 上，CPU 与磁盘 I/O 均为 0。
2. **原子覆盖、体积有界**：每次检查点通过 `atomicWrite` 原地替换 `<uuid>.vt.gz` 与 `<uuid>.txt.gz`，磁盘占用始终与去重后的终端回滚规模成正比（`O(scrollback)`），不随运行时间线性增长。
3. **锁粒度最小化**：
   - `capture` 回调短持 `s.gridMu`：检查 `s.grid != nil && s.fedBytes.Load() > 0`，读取 `dirtyGen`，调用 `formatSessionVT` 与 `formatSessionPlain` 拿到字节切片后**立即释放 `s.gridMu`**；
   - `gzip` 压缩与两次 `atomicWrite` **全部在 `s.gridMu` 之外执行**，绝不因磁盘抖动阻塞 PTY 读取、resize 或 viewer 广播。
4. **失败隔离与退避**：
   - 压缩或写入任一文件失败时记录明确日志（包含会话 ID、目标路径与错误），**不 panic、不退出 worker、不阻塞 PTY / viewer**；
   - `.vt.gz` 与 `.txt.gz` 分别独立写入，任一失败不影响另一份尝试写入；
   - 仅当两份文件均写入成功时推进 `flushedGen = capturedGen`；若本次失败，**必须同样更新上次尝试时间**，使后续重试仍遵循 `minInterval` / `maxInterval`，严禁在磁盘只读/满盘场景下死循环狂刷日志与 CPU；
   - 因使用 `atomicWrite`，失败时磁盘上先前已落盘的完好快照保持不受损。

### 2.3 退出必落盘顺序（竞态安全）

在 `session.finish(end)` 中（此时 `s.run()` 已等待 `<-outputDone`，最后一批 PTY 输出已全部喂入网格）：

1. 通知全部已接入 viewer 退出并等待 `s.viewerWG` 排空（保持现有逻辑不变）；
2. **在关闭 `s.grid` / `s.shadow` 之前**调用 `s.rec.close()`：关闭 `stop` 信号并阻塞等待录制协程退出；
3. 录制协程收到 `stop` 后，若存在未落盘变更（`dirtyGen.Load() != flushedGen`），立即执行**最后一次同步采集与落盘**（不受 `settleDelay` / `minInterval` 限制），即使写入失败也记录日志后正常收尾并关闭 `done`；
4. `s.rec.close()` 返回后，才在 `s.gridMu` 锁内 `Close()` 并置空 `s.grid` / `s.shadow`、关闭 `s.queryQueue`，最后关闭 `s.done`。
5. `wake` 通道永不关闭（仅关闭 `stop`），保证并发 `handleOutput` 即使在极端测试场景下调用 `markDirty()` 也不会触发向已关闭通道发送的 panic。

## 三、关联既有测试脚本同步调整

仓库内现有两份端到端脚本此前把 `<uuid>.log` 当作“命令是否到达 Shell”的旁路探针，须同步解耦：

1. **`tests/limet-reconnect-browser-test.mjs`**：
   - 原 `recordedCount()` 通过轮询 `history/<id>.log` 验证 `MARK-1` / `MARK-2` / `MARK-5` 到达 Shell 且重连不重放输入；
   - 改为在测试会话中执行 `echo MARK-X | tee -a <本轮临时标记文件>`（既输出到终端又同步追加到隔离 `LIMPET_HOME` 内的标记文件），按标记文件行数验证命令到达与重连零重放；
   - 在 S6（Shell `exit` 退出）后补充断言：`<LIMPET_HOME>/history/<s1>.vt.gz` 与 `<s1>.txt.gz` 均存在且解压纯文本包含 `MARK-1`、`MARK-2`、`MARK-5`，且 `<s1>.log` / `<s1>.meta` 不存在。
2. **`tests/limet-service-test.mjs`**：
   - 原 `recorded()` 轮询 `history/<id>.log`，而脚本内的 `attach()` 本身已通过 WebSocket 收集并返回了命令输出 `out`；
   - 改为直接断言 `attach()` 返回的输出包含对应 marker，并在末尾 `POST /api/term/${id}/close` 后断言 `history/${id}.vt.gz` 与 `history/${id}.txt.gz` 存在且内容包含最后写入的 marker。

## 四、非目标与备选退路

- **非目标**：
  - 不实现历史查询/下载 HTTP API、归档会话列表或前端历史浏览页；
  - 不实现历史目录配额限制、自动过期清理或自动删除/迁移既有 `*.log` / `*.meta`；
  - 不记录逐帧时间轴回放（asciinema 风格）或逐次 `cd` 历史轨；
  - 不改动 WebSocket 协议、前端代码、`sessions.json` 结构或 Spec 009 `scrollback` 默认值。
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
3. **备用屏快照保真**：
   - 先向主屏写入多行历史，再切入备用屏（`\x1b[?1049h`）写入备用屏内容，在**未退出备用屏**状态下触发快照：
     - `.vt.gz` 解压后喂入全新 `libghostty.Terminal`，当前屏与备用屏一致，再喂入 `\x1b[?1049l` 退出备用屏后能完整还原之前的主屏历史；
     - `.txt.gz` 解压后同时包含主屏历史与备用屏内容；
   - 随后退出备用屏（`\x1b[?1049l`）再触发快照，确认恢复为纯主屏输出且无备用屏残留。
4. **检查点调度（`settleDelay` / `minInterval` / `maxInterval`）与空闲零写入**：
   - 使用注入的短时间调度参数验证：
     - 空闲会话不写盘；
     - 首次输出停止超过 `settleDelay` 后及时落盘；
     - 短时间内再次突发输出受 `minInterval` 节流，不频繁写盘；
     - 持续高频输出（间隔短于 `settleDelay`）仍会在 `maxInterval` 到期时兜底落盘；
     - 多次检查点原子覆盖，历史目录内不残留 `*.tmp` 文件。
5. **退出必落盘（正常退出与显式关闭）**：
   - 输出后远短于 `settleDelay` 即退出（含 `exit 0`、`exit 42`、信号终止与 `shutdown()` / `close`），验证最终输出在 worker 退出前可靠落盘至 `.vt.gz` 与 `.txt.gz`。
6. **失败隔离与并发安全**：
   - 将历史目录设为不可写（`0o500`）或指向无效路径，验证会话 PTY 读写与 viewer 实时流完全正常不阻塞，失败重试受间隔节流不空转，且进程干净退出；
   - 先成功落盘一次有效快照，再将历史目录设为不可写并触发后续快照，验证原有 `.vt.gz` / `.txt.gz` 完好保留不被破坏；
   - 更新后的 `TestSessionConcurrentOutputResizeAndFinish`、`TestViewerReplayAndResizeOrder`、`TestCLIWorkerStartAndUnclaimedStop`、`TestCLIWorkerOutputAndExit` 在 `-race` 下全部通过。

### 5.2 构建与隔离端到端回归

1. 带 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o .runtime/limpet-server-011 ./server` 编译通过（若未修改 `web/` 则沿用既有 `web/dist`）；
2. 在本轮专用隔离目录 `.runtime/dev-home-011` 与空闲端口对（`PORT` 与 `PORT+2` 空闲）下运行更新后的 `tests/limet-reconnect-browser-test.mjs`（`LIMPET_WORKER_LAUNCH=direct`），确认 **10/10 场景**及 S6 退出后 `.vt.gz` / `.txt.gz` 落盘与无 `.log` / `.meta` 断言全部通过；
3. 清理 `.runtime/dev-home-011`、`.runtime/limpet-server-011` 与临时测试产物，确认 `~/.limpet` 与 `~/.limpet-dev` 均未被触碰。

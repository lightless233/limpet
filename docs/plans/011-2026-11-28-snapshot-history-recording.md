# Plan 011：基于 libghostty 的稳态快照历史录制

- 日期：2026-11-28
- 对应 Spec：`docs/specs/011-2026-11-28-snapshot-history-recording.md`（已完成 GPT 评审收口，可交接实施）
- 执行方式：DELEGATED（面向 GLM / ZCode 执行实施与验收，按 `U1 → U2` 顺序推进）
- 约束基线：
  - **环境隔离与上线红线**：Go 单测统一使用 `t.TempDir()`；U2 端到端浏览器回归使用**本轮明确授权的专用隔离目录 `.runtime/dev-home-011`** 与独立空闲端口对（`PORT` 与 `PORT+2` 空闲），作为对根 `AGENTS.md` 通用 `~/.limpet-dev` 约定的本轮隔离例外；**严禁**执行 `deploy/install.sh`、**严禁**触碰 `/opt/limpet`、正式 `~/.limpet` 与 `~/.limpet-dev`；不要加入仅服务于测试的生产后门开关。
  - **工具链环境变量**：编译与运行 Go 测试需带 `PKG_CONFIG_PATH="$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`。
  - **进程与临时产物清理**：停自己启动的临时测试 server 只用普通 `kill`（禁止按进程树整棵清理）；测试完成后彻底清理 `.runtime/dev-home-011`、`.runtime/limpet-server-011` 以及在 `/tmp` 或仓库内产生的临时测试脚本、截图或浏览器 profile；若使用 `pgrep -f` / `pkill -f`，模式采用 `[x]yz` 形式。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（重构 server/recording.go 与 server/session.go 为双格式 gzip 稳态快照录制 + 补齐 Go -race 单测）
  └──▶ U2（同步解耦 tests/limet-reconnect-browser-test.mjs、tests/limet-service-test.mjs 与 README.AGENT.md + 隔离验收与收尾）
```

## 实施单元

### U1：双格式稳态快照录制器与 Go `-race` 单测

- **目标**：移除原始 PTY 字节流 `.log` / `.meta` 写入路径，将 `history` 目录创建移出启动路径，基于 `libghostty` 双网格实现 `vt.gz` + `txt.gz` 低频稳态检查点与退出必落盘，并通过完备的 `-race` 单测验证去重、备用屏颜色隔离、调度、容错与并发安全。
- **涉及文件**：`server/recording.go`、`server/session.go`、`server/manager.go`、`server/workerapp.go`、`server/session_test.go`、`server/workerapp_test.go`（可新增 `server/recording_test.go` 专注录制器与快照行为测试）。
- **关键改动与防坑点**：
  1. **格式化与压缩辅助（`server/session.go`、`server/recording.go`）**：
     - 保留现有 `formatVT(t)`（`FormatterFormatVT` + `FormatterExtrasAll &^ FormatterExtraPalette`，确保无 `OSC 4`）与既有 `rebuildFor` 输出语义不变（独立兼容路径，不改变实连重放格式），同时抽出 `formatVTExtras(t, extras)` 供复用；将 `formatVTExtras` 内部及新增的 `formatPlain(t)`（`FormatterFormatPlain` + `WithFormatterTrim(true)` + `WithFormatterUnwrap(true)`）改为使用 `Formatter.WriteTo(&buf)` 写进 Go `bytes.Buffer`，规避 `Format()` 的 C 侧整份分配及 `C.int` 长度截断风险。
     - 抽出归档专用辅助 `formatArchiveVT(grid, shadow *libghostty.Terminal)` 与 `formatArchivePlain(grid, shadow *libghostty.Terminal)`：
       - 主屏激活时直接导出 `grid`；
       - 备用屏激活（`grid.ActiveScreen() == libghostty.ScreenAlternate`）时，`formatArchiveVT` 输出 `formatVTExtras(shadow, libghostty.FormatterExtrasNone) + "\x1b[0m\x1b[?1049h" + formatVT(grid)`（主屏 `shadow` 不带 `extras` 避免滚动区/模式等越屏污染备用屏，切屏前以 `\x1b[0m` 清 SGR，从源头杜绝主屏颜色或 `DECSTBM` 窄滚动区破坏备用屏）；`formatArchivePlain` 输出 `formatPlain(shadow)` 与 `formatPlain(grid)`，两者均非空时仅在 `!bytes.HasSuffix(sh, []byte("\n")) && !bytes.HasPrefix(rt, []byte("\n"))` 时中间补单个 `"\n"`。
     - 使用 Go 标准库 `compress/gzip` 编写 `gzipBytes(data []byte) ([]byte, error)`，落盘复用 `server/manager.go` 已有的 `atomicWrite(path, data)`（`0o600` 原子替换）。
  2. **非阻塞脏标记与精确检查点状态机（`server/recording.go`）**：
     - 定义 `snapshotSchedule{settleDelay, minInterval, maxInterval time.Duration}`，默认 `5s` / `30s` / `2m`（允许单测注入短时长）。
     - `recording` 持有 `dirtyGen atomic.Uint64`、`wake chan struct{}`（容量 1，永不关闭）、`stop chan struct{}`、`done chan struct{}`、`closeOnce sync.Once`、`schedule snapshotSchedule` 与采集回调 `capture func() (vt, plain []byte, gen uint64, ok bool, err error)`。
     - `markDirty()` 须对 `nil` receiver 安全：`dirtyGen.Add(1)` + 非阻塞 `select { case r.wake <- struct{}{}: default: }`。
     - 后台 `run()` 状态机逻辑：
       - 空闲态（`dirtyGen.Load() == flushedGen`）：清零 `dirtySince` / `lastWake`，不持有活跃 timer，仅等待 `wake` 或 `stop`；
       - 脏态下收到 `<-wake` 时，仅当 `cur := dirtyGen.Load()` 确实大于 `lastSeenGen` 才更新 `lastSeenGen = cur` 与 `lastWake = now`（防止过期 1 槽唤醒推迟防抖）；若首次变脏则同时初始化 `dirtySince = now`；
       - **定时器到期复核**：`<-timer.C` 到期时，先复核 `if cur := r.dirtyGen.Load(); cur > lastSeenGen && now.Before(dirtySince.Add(maxInterval))` → 更新 `lastSeenGen = cur`、`lastWake = now` 并重设防抖定时器（处理 `timer.C` 与 `wake` 同时就绪的竞争），避免刚有新输出就提前采集；达到 `maxInterval` 或 `<-stop` 最终落盘时直接进入 `flushOnce()`；
       - 计算触发时刻：`earliestAllowed := time.Time{}`（首次尝试前为零值），否则 `lastAttempt.Add(minInterval)`；`deadline := max(min(lastWake+settleDelay, dirtySince+maxInterval), earliestAllowed)`，保证 `minInterval` 优先于 `maxInterval`，失败或慢写盘不忙等；
       - 执行 `flushOnce()` 时：先在采集前按需创建 `histDir`（`os.MkdirAll(histDir, 0o700)`），调 `capture()` 短持 `s.gridMu` 取走 Go 字节切片（及 `capturedGen`）后立即释放 `s.gridMu`；在锁外分别执行 `gzipBytes` + `atomicWrite` 到 `<histDir>/<id>.vt.gz` 与 `<histDir>/<id>.txt.gz`；
       - 两份文件独立尝试写入、各自记录错误；仅当两份均写入成功时才推进 `flushedGen = capturedGen`；**`flushOnce()` 完成后（无论成功与否）均设置 `lastAttempt = time.Now()`**，并重读 `cur := dirtyGen.Load()`：若 `cur == flushedGen` 回到空闲态，否则重设 `dirtySince = lastAttempt`、`lastWake = lastAttempt`、`lastSeenGen = cur` 继续调度；
       - 收到 `<-stop` 后跳过所有周期等待，等在途 `flushOnce()` 结束后再检查一次 `dirtyGen.Load() != flushedGen` 执行最终同步落盘，然后 `close(done)` 返回。
  3. **将 `history` 目录创建移出启动路径并接入 `session` 生命周期（`server/manager.go`、`server/workerapp.go`、`server/session.go`）**：
     - `newManager`（`server/manager.go`）与 `runWorker`（`server/workerapp.go`）中不再因为 `histDir` `MkdirAll` 失败而终止启动；`histDir` 目录创建改由录制写盘路径按需执行；
     - `startSession`（`server/session.go`）中移除提前创建 `<id>.log` 与 `<id>.meta` 的 `recordingFiles` 清理逻辑，**务必保留失败 `defer` 中的 `reportStartFailure(err)` 回调**，确保启动失败仍正确回报握手错误原因；在 PTY 启动成功后初始化并启动 `s.rec`；
     - `handleOutput` 在 `s.gridMu` 内喂完网格更新 `fedBytes` 后调用 `s.rec.markDirty()`；`resize` 与 `syncScrollback`（仅当 `lines != s.scrollback` 时）在 `s.gridMu` 内且 `s.fedBytes.Load() > 0` 时调用 `s.rec.markDirty()`；
     - `session` 新增受 `s.gridMu` 保护的 `gridFrozen bool`：仅在会修改网格的 `handleOutput`、`resize`、`syncScrollback` 的 `s.gridMu` 检查处判断 `if s.grid == nil || s.gridFrozen { return }`；`captureSnapshot` **不**受 `gridFrozen` 拦截（只检查 `s.grid != nil && s.fedBytes.Load() > 0`），以便 `s.rec.close()` 在冻结后完成最终采集；
     - `finish` 严格按顺序执行：排空 `viewerWG` → 获取 `s.gridMu` 置 `s.gridFrozen = true` 建立最终采集切点并释放锁 → 调用 `s.rec.close()` 等待最终落盘完成 → 获取 `s.gridMu` `Close()` 并置空 `s.grid`/`s.shadow`、关闭 `s.queryQueue` → `close(s.done)`。
  4. **更新既有单测并补齐新单测（`server/recording_test.go`、`server/session_test.go`、`server/workerapp_test.go`）**：
     - 更新 `server/session_test.go`：
       - `TestSessionConcurrentOutputResizeAndFinish`：保留并发 `handleOutput`/`resize`/`rebuildFor` 协程**真实跨过 `s.finish(...)`**（待 `s.finish(...)` 返回后再 `close(stop)` 并 `routines.Wait()`），在调用 `s.finish(...)` 前同步写入唯一 `beforeFinish` 标记，并在 `s.finish(...)` 返回后尝试写入一条可区分的 `afterFinish` 标记，最终断言 `.vt.gz` 与 `.txt.gz` 均包含 `beforeFinish` 且**不包含** `afterFinish`；
       - `TestViewerReplayAndResizeOrder`：移除旧 `recordingEvent` 初始化；
     - 更新 `server/workerapp_test.go`：
       - `TestCLIWorkerGate`（原测试实际名称）：断言启动前终止/失败退出不遗留 `.vt.gz` / `.txt.gz` / `.log` / `.meta`；
       - `TestCLIWorkerOutputAndExit`：保留实时 viewer 流对 `tc.out` 的原始断言，从 `ftReady` 帧校验初始 `140x40` 尺寸，并对归档 `.vt.gz` 与 `.txt.gz` 断言包含对应输出——其中 `query` 用例校验可见结果 `"<>"` 与 `"40 140"`（因 `\x1b[7;9R` 会被终端解析消费），且确认无 `.log` / `.meta` 生成；
     - 新增/完善 `server/recording_test.go` 覆盖 Spec 011 §5.1 全部项：双格式/权限/无 `OSC 4`/无 `\x1b`/软折行展开、零输出不落盘、数 MiB 60fps TUI 重绘去重与体积 `< 32 KiB`、备用屏状态隔离（既覆盖主屏 SGR 颜色隔离，也覆盖 12×5 下主屏 `CSI 2;4r` 窄滚动区 → `\x1b[?1049h` → `\x1b[r` 写入 `1..5` 全屏行不丢行、同尺寸重放及退出备用屏还原）、`settleDelay`/`minInterval`/`maxInterval`/空闲零写/定时器到期复核/无 `.tmp` 残留、写盘中并发尾标 + 关闭竞态、`syncScrollback` 触发脏标记、`history` 被普通文件占用时真实启动隔离、单文件部分失败 + 退避 + 解除后收敛、不可写目录不损毁既有完好快照。
- **完成证据**：带 `PKG_CONFIG_PATH` 执行 `go test -race -count=1 ./server` 100% 通过。

### U2：同步既有端到端脚本与文档并完成隔离验收

- **目标**：解除既有脚本对 `history/<id>.log` 的旧假设、更新 `README.AGENT.md` 目录说明，并在隔离环境完成真实内嵌二进制 S1–S10 浏览器重连回归与收尾清理。
- **涉及文件**：`tests/limet-reconnect-browser-test.mjs`、`tests/limet-service-test.mjs`、`README.AGENT.md`（不改动 `web/` 源码）。
- **关键改动与防坑点**：
  1. **更新 `tests/limet-reconnect-browser-test.mjs`**：
     - 引入 `node:zlib` 的 `gunzipSync`；在 `LIMPET_HOME` 下建本轮唯一标记文件 `marks-${runToken}.txt`，写辅助函数以正确 Shell 单引号转义拼接 `echo MARK-X | tee -a '<markFile>'`，并提供整行精确计数 `markCount(marker, want)`；
     - 将 **S1（`MARK-1`）、S2（`MARK-2` 且复核 `MARK-1` 仍恰好 1 次）、S5（`MARK-5`）与 S9（`MARK-9`）** 全部迁移到新探针，彻底移除 `recordedCount()` 与 `.log` 轮询；
     - 在 S6 执行 `echo MARK-EXIT && exit`，等待 `join(LIMPET_HOME, 'workers', `${s1}.sock`)` 消失后，读取并解压 `history/${s1}.vt.gz` 与 `history/${s1}.txt.gz`，验证两者为合法 gzip、`.txt.gz` 含 `MARK-1`/`MARK-2`/`MARK-5`/`MARK-EXIT` 且不含 `\x1b`，`.vt.gz` 不含 `\x1b]4;`，且 `history/${s1}.log`/`.meta` 不存在；
     - `finally` 收尾阶段有界等待本轮创建的 `ids` 对应 worker socket 消失（替代固定 3.5s 盲等）并删除标记文件。
  2. **更新 `tests/limet-service-test.mjs`**：
     - 移除 `recorded()` 对 `.log` 的轮询，改为参数化 `attach(marker)`：输入拆参命令（`printf '%s%s\n' ...`）避免命令回显假阳性，连接期间有界等待实时输出命中完整 `marker`；
     - 在末尾验证 `POST /api/term/${id}/close` 响应 `res.ok` 并等待 worker socket 消失后，断言 `history/${id}.vt.gz` 与 `history/${id}.txt.gz` 存在且 `.txt.gz` 解压内容含 `AFTER-KILL9`（无 `.log`/`.meta`）。
  3. **更新 `README.AGENT.md`**：
     - 第 30 行目录布局说明由 `history/<uuid>.log` & `history/<uuid>.meta` 更新为 `history/<uuid>.vt.gz` & `history/<uuid>.txt.gz`。
  4. **隔离构建、浏览器回归与清理**：
     - 确认 `web/dist/index.html` 存在（若缺失则执行 `cd web && pnpm build`），带 `PKG_CONFIG_PATH` 编译 `go build -tags limpet_embed -o .runtime/limpet-server-011 ./server`；
     - 使用 `SERVER_BIN="$PWD/.runtime/limpet-server-011"`、`LIMPET_HOME="$PWD/.runtime/dev-home-011"`、空闲 `PORT`（`PORT` 与 `PORT+2` 空闲）与 `LIMPET_WORKER_LAUNCH=direct` 运行 `node tests/limet-reconnect-browser-test.mjs`，确认 **10/10 场景** + S6 快照断言全部通过；
     - 执行 `node --check tests/limet-service-test.mjs` 验证语法（明确汇报为语法检查；实机服务重启测试仅针对指定临时测试 unit 时再单独运行）；
     - 清理 `.runtime/dev-home-011`、`.runtime/limpet-server-011` 与任何 `/tmp` 临时测试产物，核对 `git status` 干净、未触碰 `~/.limpet` 与 `~/.limpet-dev`。
- **完成证据**：`go test -race -count=1 ./server` 全绿、`go build -tags limpet_embed` 成功、`tests/limet-reconnect-browser-test.mjs` 10/10 + S6 快照断言通过、`node --check tests/limet-service-test.mjs` 通过、仓库与临时产物清理干净。

---

## GLM 执行与汇报要求

1. 严格按 `U1 → U2` 顺序实施；遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits + 实际执行的 agent / 模型 `Co-authored-by` 尾注，拿不准先向用户确认），**禁止主动 push**、**禁止触碰 `~/.limpet` 与 `~/.limpet-dev`**、**禁止执行 `deploy/install.sh`**，停自启临时 server 只用普通 `kill`。
2. 遵循 [glm-worker-handoff.md](file:///home/lightless/.gemini/config/rules/glm-worker-handoff.md)：
   - 同步覆盖「运行期周期检查点」与「冷启动/退出后从磁盘重新读取解压 `.vt.gz` / `.txt.gz`」两类验证；
   - 测完显式清理在 `.runtime/` 或 `/tmp` 创建的全部临时二进制、测试数据目录、临时脚本、截图与浏览器 profile，并在最终汇报中确认工作树与临时目录已清理干净。
3. 最终汇报先给出明确结论（通过/未通过、变更文件与 commit SHA、核心实测数据如 60fps 去重前后体积对比），再列验证明细。

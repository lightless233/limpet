# Plan 011：基于 libghostty 的稳态快照历史录制

- 日期：2026-11-28
- 对应 Spec：`docs/specs/011-2026-11-28-snapshot-history-recording.md`
- 执行方式：DELEGATED（面向 GLM / ZCode 执行实施与验收，按 `U1 → U2` 顺序推进）
- 约束基线：
  - **环境隔离与上线红线**：Go 单测统一使用 `t.TempDir()`；端到端浏览器回归使用本轮专用隔离目录 `.runtime/dev-home-011` 与独立空闲端口对（`PORT` 与 `PORT+2` 空闲）；**严禁**执行 `deploy/install.sh`、**严禁**触碰 `/opt/limpet`、正式 `~/.limpet` 与 `~/.limpet-dev`；不要加入仅服务于测试的生产后门开关。
  - **工具链环境变量**：编译与运行 Go 测试需带 `PKG_CONFIG_PATH="$HOME/.local/opt/limpet-toolchain/install-1.0.1/usr/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"`。
  - **进程与临时产物清理**：停自己启动的临时测试 server 只用普通 `kill`（禁止按进程树整棵清理）；测试完成后彻底清理 `.runtime/dev-home-011`、`.runtime/limpet-server-011` 以及在 `/tmp` 或仓库内产生的临时测试脚本、截图或浏览器 profile；若使用 `pgrep -f` / `pkill -f`，模式采用 `[x]yz` 形式。
  - **Git 规范**：遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits，`Co-authored-by` 尾注按实际执行的 agent / 模型填写，拿不准先向用户确认，**不主动 push**）。

## 总体顺序与依赖关系

```text
U1（重构 server/recording.go 与 server/session.go 为双格式 gzip 稳态快照录制 + 补齐 Go -race 单测）
  └──▶ U2（同步解耦 tests/limet-reconnect-browser-test.mjs 与 tests/limet-service-test.mjs + 隔离端到端验收与收尾清理）
```

## 实施单元

### U1：双格式稳态快照录制器与 Go `-race` 单测

- **目标**：移除原始 PTY 字节流 `.log` / `.meta` 写入路径，基于 `libghostty` 双网格实现 `vt.gz` + `txt.gz` 低频稳态检查点与退出必落盘，并通过完备的 `-race` 单测验证去重、备用屏、调度、容错与并发安全。
- **涉及文件**：`server/recording.go`、`server/session.go`、`server/session_test.go`、`server/workerapp_test.go`（可新增 `server/recording_test.go` 专注录制器与快照行为测试）。
- **关键改动与防坑点**：
  1. **格式化与压缩辅助（`server/session.go`、`server/recording.go`）**：
     - 保留现有 `formatVT(t)`（`FormatterFormatVT` + `FormatterExtrasAll &^ FormatterExtraPalette`，确保无 `OSC 4`），新增 `formatPlain(t)`（`FormatterFormatPlain` + `WithFormatterTrim(true)` + `WithFormatterUnwrap(true)`）。
     - 抽出共享的 `formatSessionVT(grid, shadow *libghostty.Terminal) ([]byte, error)` 与 `formatSessionPlain(grid, shadow *libghostty.Terminal) ([]byte, error)`：
       - `rebuildFor` 直接复用 `formatSessionVT`，消除重复逻辑；
       - 当 `grid.ActiveScreen() == libghostty.ScreenAlternate` 时，`formatSessionVT` 输出 `formatVT(shadow) + "\x1b[?1049h" + formatVT(grid)`；`formatSessionPlain` 输出 `formatPlain(shadow)` 与 `formatPlain(grid)`（两者均非空时以单 `\n` 拼接）。
     - 使用 Go 标准库 `compress/gzip` 编写 `gzipBytes(data []byte) ([]byte, error)`，落盘复用 `server/manager.go` 已有的 `atomicWrite(path, data)`（`0o600` 原子替换）。
  2. **非阻塞脏标记与检查点录制器（`server/recording.go`）**：
     - 定义 `snapshotSchedule{settleDelay, minInterval, maxInterval time.Duration}`，默认 `5s` / `30s` / `2m`（允许单测注入短时长，无需真等分钟级超时）。
     - `recording` 持有 `dirtyGen atomic.Uint64`、`wake chan struct{}`（容量 1，永不关闭）、`stop chan struct{}`、`done chan struct{}`、`closeOnce sync.Once`、`schedule snapshotSchedule` 与采集回调 `capture func() (vt, plain []byte, gen uint64, ok bool, err error)`。
     - `markDirty()` 须对 `nil` receiver 安全：`dirtyGen.Add(1)` + 非阻塞 `select { case r.wake <- struct{}{}: default: }`。
     - 后台 `run()` 循环逻辑：
       - 空闲态（`dirtyGen.Load() == flushedGen`）：不持有活跃 timer，仅等待 `wake` 或 `stop`；
       - 变脏后维护两个时间基准：`firstDirtyAt`（自上次尝试/落盘后首次变脏时间，用于 `maxInterval`）与 `lastDirtyAt`（最近一次唤醒时间，用于 `settleDelay`）；
       - 触发时机取 `min(max(lastDirtyAt+settleDelay, lastAttempt+minInterval), firstDirtyAt+maxInterval)`（首次落盘 `lastAttempt.IsZero()` 时不受 `minInterval` 约束）；注意每次收到新的 `wake` 时只顺延 `lastDirtyAt`，**不要**重置 `firstDirtyAt`；
       - 执行一次 `flushOnce()` 时：先调 `capture()`（仅此步短持 `s.gridMu`），拿到快照切片后在锁外分别 gzip + `atomicWrite` 到 `<histDir>/<id>.vt.gz` 与 `<histDir>/<id>.txt.gz`；
       - 两个文件独立尝试写入、各自记录错误；仅当两份均成功时推进 `flushedGen = gen`；**无论成功还是失败，都更新 `lastAttempt = now`**（若失败则同时重置 `firstDirtyAt = now`），确保目录不可写时按间隔退避而不死循环空转；
       - 收到 `<-r.stop` 时，若 `dirtyGen.Load() != flushedGen`，立即执行最后一次 `flushOnce()`，然后 `close(r.done)` 返回。
  3. **接入 `session` 生命周期（`server/session.go`）**：
     - `startSession` 中**移除**启动时提前 `os.OpenFile` 创建 `<id>.log` 与 `<id>.meta` 的代码及失败清理；在 PTY 启动成功后初始化并启动 `s.rec = newRecording(paths.histDir, id, defaultSnapshotSchedule, s.captureSnapshot)`。
     - `handleOutput`：在 `s.gridMu` 锁内 `s.fedBytes.Store(...)` 之后调用 `s.rec.markDirty()`（移除旧的 `s.rec.enqueue` 与不再需要的 `at := time.Now().UnixMilli()`）。
     - `resize`：在 `s.gridMu` 锁内更新 `s.curCols, s.curRows` 后，若 `s.fedBytes.Load() > 0` 调用 `s.rec.markDirty()`。
     - `finish`：**务必在关闭 `s.grid` / `s.shadow` 之前**调用 `s.rec.close()`（待 `viewerWG` 排空之后），待 `<-r.done` 返回后，再加 `s.gridMu` 关闭 `s.grid` / `s.shadow`、置空指针、关闭 `s.queryQueue` 与 `s.done`。严禁先关闭 `s.grid` 再刷快照，否则会产生 C 指针释放后访问或丢弃最终快照。
  4. **更新既有单测并补齐新单测（`server/recording_test.go`、`server/session_test.go`、`server/workerapp_test.go`）**：
     - 更新 `server/session_test.go` 的 `TestSessionConcurrentOutputResizeAndFinish`（验证并发输出/resize/rebuild + `finish` 后 `.vt.gz` / `.txt.gz` 均存在、合法 gzip 且含 `"concurrent output"`）与 `TestViewerReplayAndResizeOrder`（移除旧 `recordingEvent` 初始化）；
     - 更新 `server/workerapp_test.go` 的 `TestCLIWorkerStartAndUnclaimedStop`（断言无 `.vt.gz`/`.txt.gz`/`.log`/`.meta` 残留）与 `TestCLIWorkerOutputAndExit`（解压断言 `.vt.gz` 与 `.txt.gz` 含 `tc.out`，`query` 用例含 `"40 140"`，且不产生 `.log`/`.meta`）；
     - 在 `server/recording_test.go` 完整覆盖 Spec 011 §5.1 的全部条款：双格式/权限/无 `OSC 4`/无 `\x1b`/软折行展开、零输出不落盘、数 MiB 60fps TUI 重绘去重与体积断言（`< 32 KiB`）、备用屏中快照与退出备用屏后快照、短周期调度（空闲零写、`settleDelay`、`minInterval`、`maxInterval`、无 `.tmp` 残留）、退出立即落盘、不可写目录降级不阻塞不空转且保留先前完好快照。
- **完成证据**：带 `PKG_CONFIG_PATH` 执行 `go test -race -count=1 ./server` 100% 通过，输出无竞态与错误。

### U2：同步既有端到端脚本与隔离验收

- **目标**：解除既有测试脚本对 `history/<id>.log` 的旧假设，并用真实内嵌二进制在隔离环境中验证 S1–S10 浏览器重连回归与快照落盘全链路。
- **涉及文件**：`tests/limet-reconnect-browser-test.mjs`、`tests/limet-service-test.mjs`（不改动 `web/` 源码）。
- **关键改动与防坑点**：
  1. **更新 `tests/limet-reconnect-browser-test.mjs`**：
     - 用 `node:zlib` 的 `gunzipSync` 支持解压检查快照；
     - 在 `LIMPET_HOME` 下建本轮唯一标记文件（如 `join(LIMPET_HOME, \`marks-${runToken}.txt\`)`），将 S1/S2/S5 输入命令改为 `echo MARK-X | tee -a '${markFile}'`，用 `markCount(marker, want)` 轮询统计标记文件命中次数：验证命令到达 Shell 且 S2 重连不重放输入；
     - 在 S6（`exit` 会话结束）后增加断言：等待 `history/${s1}.vt.gz` 与 `history/${s1}.txt.gz` 均出现，验证两者合法 gzip、`.txt.gz` 解压内容包含 `MARK-1`、`MARK-2`、`MARK-5` 且不含 `\x1b`，`.vt.gz` 不含 `\x1b]4;`，同时 `history/${s1}.log` 与 `history/${s1}.meta` 均不存在；
     - 退出清理时删除标记文件。
  2. **更新 `tests/limet-service-test.mjs`**：
     - 移除 `recorded()` 对 `history/${id}.log` 的轮询，改为直接断言 `const out = await attach()` 返回的实时输出包含对应 `marker`（`BEFORE-1`、`AFTER-RESTART`、`AFTER-START`、`AFTER-KILL9`）；
     - 在 `POST /api/term/${id}/close` 后等待并断言 `history/${id}.vt.gz` 与 `history/${id}.txt.gz` 存在且 `.txt.gz` 解压内容包含 `AFTER-KILL9`（不产生 `.log`/`.meta`）。
  3. **隔离构建、浏览器回归与清理**：
     - 确认 `web/dist/index.html` 存在（若缺失则执行 `cd web && pnpm build`），带 `PKG_CONFIG_PATH` 编译 `go build -tags limpet_embed -o .runtime/limpet-server-011 ./server`；
     - 使用 `SERVER_BIN="$PWD/.runtime/limpet-server-011"`、`LIMPET_HOME="$PWD/.runtime/dev-home-011"`、空闲 `PORT`（确保 `PORT` 与 `PORT+2` 空闲）与 `LIMPET_WORKER_LAUNCH=direct` 运行 `node tests/limet-reconnect-browser-test.mjs`，确认 **10/10 场景** + S6 快照断言全部通过；
     - 检查 `tests/limet-service-test.mjs` 语法无误（`node --check tests/limet-service-test.mjs`）；
     - 清理顺序：确认本轮无残留测试进程 → 删除 `.runtime/dev-home-011`、`.runtime/limpet-server-011` 及任何 `/tmp` 下临时测试产物 → 核对 `git status` 干净、未触碰 `~/.limpet` 与 `~/.limpet-dev`。
- **完成证据**：`go test -race -count=1 ./server` 全绿、`go build -tags limpet_embed` 成功、`tests/limet-reconnect-browser-test.mjs` 10/10 + S6 快照断言通过、`node --check tests/limet-service-test.mjs` 通过、仓库与临时产物清理干净。

---

## GLM 执行与汇报要求

1. 严格按 `U1 → U2` 顺序实施；遵循 `AGENTS.md`，每完成一个可提交工作单元自动 `commit`（英文 Conventional Commits + 实际执行的 agent / 模型 `Co-authored-by` 尾注，拿不准先向用户确认），**禁止主动 push**、**禁止触碰 `~/.limpet` 与 `~/.limpet-dev`**、**禁止执行 `deploy/install.sh`**，停自启临时 server 只用普通 `kill`。
2. 遵循 [glm-worker-handoff.md](file:///home/lightless/.gemini/config/rules/glm-worker-handoff.md)：
   - 同步覆盖「运行期周期检查点」与「冷启动/退出后从磁盘重新读取解压 `.vt.gz` / `.txt.gz`」两类验证；
   - 测完显式清理在 `.runtime/` 或 `/tmp` 创建的全部临时二进制、测试数据目录、临时脚本、截图与浏览器 profile，并在最终汇报中确认工作树与临时目录已清理干净。
3. 最终汇报先给出明确结论（通过/未通过、变更文件与 commit SHA、核心实测数据如 60fps 去重前后体积对比），再列验证明细。

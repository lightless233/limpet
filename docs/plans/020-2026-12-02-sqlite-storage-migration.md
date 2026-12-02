# Plan 020：SQLite 本地存储底座迁移（统一收口 JSON 状态文件）

- 对应 Spec：[Spec 020](../specs/020-2026-12-02-sqlite-storage-migration.md)
- 日期：2026-12-02
- 范围：纯后端（`server/`、`go.mod`、`go.sum`）；零前端改动（`web/` 不变）、零 HTTP API 契约破坏、零 worker 通信帧变化，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3` 顺序推进，确保每个单元结束时均可独立编译并跑通对应测试：先引入 `modernc.org/sqlite` 并建立独立 `store` 层与迁移/只读单测（单元 1），再在**同一原子切换边界**内完成 `manager` / `settings` / `order` / `worker` / 离线 CLI / 优雅停服与全部既有测试的完整迁移（单元 2），最后执行发布形态内嵌构建与隔离环境真实迁移、离线 `limpet ls` 及 `S1–S10` 全量回归（单元 3）。

---

### 单元 1：引入 `modernc.org/sqlite` 与建立 `server/store.go` 存储层

- **目标**：添加 `modernc.org/sqlite` 依赖并实测核验其 DSN 参数语法；在 `server/store.go` 中落地 `limpet.db` 建库与权限控制、`PRAGMA user_version` 版本门禁与 `0 → 1` 事务迁移、单事务原子且带 `synchronous=FULL` + checkpoint 的旧 JSON 一次性导入、单行/单事务持久化接口，以及供 worker 和离线 CLI 复用的进程外三态只读查询接口。
- **涉及模块**：`go.mod`、`go.sum`、`server/store.go`（新文件）、`server/store_test.go`（新文件）。
- **关键边界与防错点**：
  - **前置核源闸门**：`go get modernc.org/sqlite` 后先核对模块源码/文档，确认 `file:` URI 转义（含空格、`?`、`#`、`%`）、`mode=rw` 及 `_pragma=busy_timeout(...)` / `_pragma=query_only(ON)` / `_pragma=journal_mode(WAL)` / `_pragma=synchronous(...)` / `_pragma=foreign_keys(ON)` 的精确写法，并写单测实证生效。
  - **权限与开库顺序**：新建 `limpet.db` 前确保 `0600` 创建（并断言实际生成的 `-wal`/`-shm` 不向 group/other 开放）；先读 `PRAGMA user_version`，若 `version > 1` 立即关闭拒启（绝不在版本确认前执行会改写库头的 WAL/DDL）；损坏库或已迁移库缺核心表拒启报错。
  - **时间字段无损映射**：`sessions.created_at` 允许 `NULL` 以无损映射 `time.Time{}.IsZero()`；校验非零时间在 `int64` 纳秒可表示范围内，超范围时间在提交与归档前报错并保留原件。
  - **旧 JSON 一次性迁移**：先完整读取并分类三份旧文件（`json.Unmarshal` 报错即丢弃部分填充结果整份判坏）；单事务写入导入数据 + `store_meta('legacy_json_migrated', '1')`（迁移期用 `synchronous=FULL`，提交后执行 `PRAGMA wal_checkpoint(TRUNCATE)` 并**扫描校验结果行 `busy == 0`** 后恢复 `NORMAL`）；确认 `busy == 0` 落稳主库后再对已导入文件做不覆盖目标的 `.migrated` 归档（若 `busy != 0` 或 checkpoint 报错则记告警并跳过本次归档，不阻断启动），损坏 `sessions/settings` 做 `.corrupt-<nano>` 备份（备份失败阻断启动）；已标记 `legacy_json_migrated == '1'` 的后续启动绝不再触碰任何旧 `.json` 文件。
  - **进程外三态只读打开**：`os.Stat` + `mode=rw` URI + 连接级 `query_only=ON`（绝不建空库，且在 server 清洁停服无 `-wal`/`-shm` 后仍可正常读）；缺表回退仅限 `user_version == 0` 的未建表状态（`user_version >= 1` 缺 `store_meta` 直接报错），回退读旧 JSON 后、采用任何回退结果前统一复核一次 `legacy_json_migrated`（若已迁移则改读 `limpet.db`）；不复用 server 的 `user_version > 1` 拒启逻辑以兼容后续 Spec 021 升级；为 worker 读取提供独立有界超时（`busy_timeout=500ms`，总 `context` 超时 `800ms < frameBudget 2s`）。
- **完成标准**：`go test ./server -run TestStore` 覆盖上述全部路径（含特殊字符路径、权限、高版本/坏库拒启、迁移全矩阵、零值时间、崩溃幂等、清洁停服后只读与超时控制）并全部通过。

---

### 单元 2：全量切换 Server / Worker / CLI / 优雅停服与既有测试

- **目标**：在同一可编译、可运行边界内，将 `manager`、`settings`、`order`、`worker`、`CLI` 及 `runServer` 收尾路径全部切到 `store`，并同步迁移全部既有 `server/*_test.go`（零弱化断言、完整保留并发与回滚不变量）。
- **涉及模块**：`server/main.go`、`server/manager.go`、`server/settings.go`、`server/order.go`、`server/control.go`、`server/session.go`、`server/workerapp.go`、`server/cli.go`，以及 `server/manager_test.go`、`server/settings_test.go`、`server/order_test.go`、`server/weblaunch_test.go`、`server/recording_test.go`、`server/status_test.go`、`server/workerapp_test.go`。
- **关键边界与防错点**：
  - **统一优雅停服与排空**：`runServer()` 统一覆盖 `SIGTERM`/`SIGINT`、HTTP 启动失败与 control 启动失败——先取消 `watchWorkers`、关 control 监听器、带有限超时（如 `10s`）执行 `srv.Shutdown(drainCtx)`，并在预算内等待 `serveControl` + 已派发 `handleControl` 与 `watchWorkers` 退出；仅在三类 DB 使用者全部干净排空后调用幂等的 `m.close()` 并检查/记录错误，最后释放 `server.lock`；若极端卡死超出预算，则调用 `srv.Close()`、记超时告警并跳过 `m.close()`（绝不提前向在途协程抽走 `*sql.DB`，由进程退出交 OS 回收句柄与 WAL 下次启动自动恢复）；补充在途写入期间停服的回归测试。
  - **锁序与单连接安全**：`store` 不回调 `manager`、不持连接/事务跨 worker RPC、事务内一律走 `*sql.Tx`；`saveScrollback` 保持「持 `settingsMu` 写库提交 → 更新 `m.mu` 快照 → 扫描并广播 worker」顺序。
  - **精确区分读/写语义**：
    - `GET /api/settings`、`GET /api/order`、`GET /api/workspaces` 纯内存读不写库；`GET /api/term` 与 control `list` 保留既有 `listSessions` 的发现与对账逻辑，仅在生命周期变化时定向写库；
    - `create`/`discover` 写库失败回滚内存并返回错误；`renameSession` 保持既有外部 HTTP 契约（不把 DB 写错误报为 `409`）；`renameSession` 与 `registryEndLocked` 落库失败均记日志并写入统一 `pendingRegistrySync` 集合，由既有对账循环（`needsReconcile()` + `reconcileWorkers()`）按 `m.registry[id]` 最新完整内存状态 upsert 补写落库。
  - **Worker 与离线 CLI 切换**：`sessionPaths.dbPath` 替代 `settingsPath`，`readScrollback(dbPath)` 使用单元 1 的三态只读 + 有界超时接口；`cliSessions(base)` 仅在既有 `staleSocket` 条件下走三态只读回退，保留 `CreatedAt.IsZero()` 补时逻辑；不双写 `settings.json`。
  - **既有测试等价迁移与加强**：
    - `server/settings_test.go` 的 `TestWebCreateScrollbackABA`（pending worker 实际读到中间值 B、两次 PUT 均未广播给它、登记后补同步 + 真实回放）与 `TestCLIStartRechecksScrollbackUnderGridLock`（已发布 worker 在 `gridMu` 内暂停重检、并发 PUT 已落库但广播阻塞、验证 `Applied`/帧序/真实回放）通过到达子进程真实读取路径的确定性同步点等价保留，绝不删减或弱化；
    - `server/order_test.go` 改为完整序列比对 PUT/GET/重开库及失败时双表与内存不变断言；`server/weblaunch_test.go` 保持登记失败清理（pending ID/不可见/socket）与独立库恢复元数据+改名持久化验证；`server/manager_test.go` 的 `TestDrainCrash` 先 seed 对应 DB 行再跨重开验证不复活；测试 `t.Cleanup` 先停 watcher/会话再关库。
- **完成标准**：`go test ./server/...`（含 `-race` 若环境耗时可控）全量通过，`git diff web/` 为空。

---

### 单元 3：发布形态内嵌构建、隔离环境真实迁移与 `S1–S10` 全量回归

- **目标**：按真实发布形态构建内嵌前端二进制，在隔离临时环境中验证旧 JSON 真实迁移、离线 `limpet ls`、优雅停服与 `S1–S10` 全量回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  1. 确认 `web/` 源码零改动；执行 `go test ./server/...` 全绿；若当前工作区无对应 revision 的 `web/dist` 则先执行 `pnpm --dir web build`（不改动源码），再带上 `deploy/install.sh` 相同的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-020" ./server`。
  2. 在独立绝对路径临时 `LIMPET_HOME`（如 `$PWD/.runtime/limpet-migrate-020`）预置真实格式的旧 `sessions.json`、`settings.json`（如 `scrollback: 25000`）、`order.json`：
     - 启动 `limpet-server-020`，验证 `limpet.db`（权限 `0600`，sidecar 不对 group/other 开放）生成、3 份旧文件归档为 `*.json.migrated`、`GET /api/settings` 返回 `25000`、`GET /api/order` 返回原排序、`GET /api/workspaces` 返回历史目录；
     - 创建一个活会话并重命名（如 `sqlite-alive`），以普通 `SIGTERM` 停服，验证停服干净且 WAL 正常收尾（sidecar 在最后连接关闭后清理）；
     - 创建指向测试二进制的临时 `limpet` 软链并在 server 停机状态下执行 `LIMPET_HOME=... ./limpet ls`，验证离线 CLI 确实从 `limpet.db` 恢复了改过名的 `sqlite-alive`；
     - 重启 server 验证会话、名称、设置、排序完整保持，清理测试会话后普通 `kill` 停服。
  3. 独立临时 `LIMPET_HOME` + 空闲端口运行 `SERVER_BIN="$PWD/.runtime/limpet-server-020" node tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全部通过。
  4. 清理临时目录、软链与 `.runtime/limpet-server-020`，核对正式 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **零外层契约破坏**：`web/` 前端代码、worker 帧协议、`history/` 录制目录与 `deploy/install.sh` 零破坏性改动；不引入系统级 `libsqlite3` 依赖、第三方迁移包或额外构建 tag。
2. **停服排空、锁序与数据安全铁律**：统一优雅停服先排空所有 DB 使用者再关库最后放锁；`limpet.db` 与 sidecar 严守 `0600`；先查 `user_version` 再改库头；损坏/高版本拒启；旧 JSON 单事务 + `synchronous=FULL` + checkpoint 后再归档，绝不重复导入或误动新文件。
3. **多进程 WAL 三态只读与失败补齐**：worker（有界超时 `< frameBudget`）与离线 CLI 以 `mode=rw` + `query_only=ON` 规避建空库与无 `-shm` 报错；`ended_at` 写失败由对账循环自动补写；`CreatedAt` 零值无损映射 `NULL`。

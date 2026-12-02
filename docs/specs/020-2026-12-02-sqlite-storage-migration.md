# Spec 020：SQLite 本地存储底座迁移（统一收口 JSON 状态文件）

- 日期：2026-12-02
- 状态：修订版（已完成首轮静态工程审计收口，待最终复审）
- 关联与范围：
  - **纯后端存储层迁移**（`server/`、`go.mod`、`go.sum`），将当前分散在 `LIMPET_HOME` 下的 3 份本地持久化 JSON 状态文件（`sessions.json`、`settings.json`、`order.json`）统一迁移并收口到单一 SQLite 数据库 `LIMPET_HOME/limpet.db`；
  - **零前端改动**（`web/` 不变）、**零对外 HTTP 正常/业务契约破坏**（`GET/PUT /api/settings`、`GET/PUT /api/order`、`GET/POST /api/term`、`GET /api/workspaces`、`GET/POST /api/dirs`、`GET /api/ws/*` 全部请求/响应格式保持向后兼容）、**零 worker 通信帧协议变更**（`proto.go` 不变）；
  - 保留 `LIMPET_HOME/history/` 快照录制文件、`LIMPET_HOME/workers/` socket 与日志、`LIMPET_HOME/server.lock` 与 `server.sock` 不变；
  - 完整兼容 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归与 `deploy/install.sh` 现有发布流程（**不得新增系统包依赖或额外构建 tag**）；
  - 严禁在开发/测试期间触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 目标

为 Limpet 建立面向终局的统一、事务安全、可扩展的本地存储底座，为后续 [Spec 021](021-2026-12-02-persistent-workspaces-and-close.md)（工作区常驻与关闭）、Spec 022（最近活动时间）以及未来历史会话检索/自定义工作区配置提供单一事实来源：

1. **消除多 JSON 文件碎片与全量重写**：用单一 `LIMPET_HOME/limpet.db`（WAL 模式 + `PRAGMA user_version` 顺序追加迁移）取代 `sessions.json`、`settings.json` 与 `order.json`，使跨实体状态变更具备原子事务能力。
2. **零外部服务、零部署门槛**：选用纯 Go `modernc.org/sqlite` 配合标准库 `database/sql`，不引入系统 `libsqlite3-dev` 依赖或 `-tags sqlite_fts5` 构建参数，开箱自带 WAL、FTS5、JSON1。
3. **无损、幂等、可回溯的冷升级**：老环境首次启动新 server 时，自动在单条事务中无损导入既有的 `sessions.json`、`settings.json`、`order.json`，持久化刷盘后将成功导入的旧文件归档为 `*.json.migrated`。

---

## 一、驱动选型、连接契约与优雅停服

### 1.1 驱动选型：`modernc.org/sqlite`（标准 `database/sql`）

- 引入 `modernc.org/sqlite`（驱动名 `"sqlite"`），经由 Go 标准库 `database/sql` 访问，不引入任何第三方数据库迁移框架；
- **未核实外部契约标注**：当前仓库尚未接入 `modernc.org/sqlite`，其精确 DSN 参数语法（如 `mode=rw`、`_pragma=busy_timeout(...)`、`_pragma=query_only(ON)` 与绝对路径 URI 转义规则）须在实施单元 1 执行 `go get modernc.org/sqlite` 后，直接核对本地模块源码/GoDoc 并以单测实证为准。

### 1.2 数据库文件权限、连接与锁序不变量

- **路径与权限**：`LIMPET_HOME/limpet.db`；新建数据库文件前须确保以 `0600` 创建（例如 `os.OpenFile(..., O_CREATE|O_EXCL|O_RDWR, 0o600)` 消除宽权限窗口），且实际生成的 `-wal` / `-shm` sidecar 文件不得对 group/other 开放权限；
- **开库校验顺序（防旧版误改新版库头）**：
  1. 先对绝对路径做统一 URI 转义（覆盖空格、`?`、`#`、`%`）打开连接；
  2. 先查询 `PRAGMA user_version`：若 `version > currentSchemaVersion`（当前为 `1`），**立即关闭连接并报错拒启**，在确认版本兼容前绝不执行 `journal_mode=WAL` 或任何会持久化修改数据库头的 PRAGMA / DDL；
  3. 确认版本兼容后，配置连接级 PRAGMA：`journal_mode = WAL`、`synchronous = NORMAL`、`busy_timeout = 5000`、`foreign_keys = ON`，并执行 schema 迁移与基本完整性检查（损坏库或已迁移库缺核心表直接报错拒启，绝不静默清空）；
- **Server 单写者连接与锁序规则**：
  - `server.lock` 保证同一 `LIMPET_HOME` 只有一个 `limpet-server` 写入者；
  - server 持有的 `*sql.DB` 设置 `SetMaxOpenConns(1)` 与 `SetMaxIdleConns(1)`；
  - **严格锁序与防自死锁**：
    1. `store` 层绝不回调 `manager`，绝不持有任何 SQLite 事务或结果集跨越 worker RPC / 磁盘扫描；
    2. 事务内所有 SQL 一律走 `*sql.Tx`（严禁在事务内经 `*sql.DB` 竞争唯一连接），`sql.Rows` 在返回前及时 `Close()`；
    3. `saveScrollback` 保持既有发布顺序：持 `settingsMu` 先完成 DB 持久化提交、再更新 `m.mu` 内存快照、再扫描并广播给 worker（DB 事务已在进入 `m.mu` 与 worker RPC 前提交释放）。

### 1.3 统一优雅停服路径（杜绝关库后在途写入）

`runServer()` 无论因 `SIGTERM`/`SIGINT`、`ListenAndServe` 失败还是 `listenControl` 失败退出，都必须走**同一条收尾路径**按序执行，再释放 `server.lock`：

1. **停止接收新请求与后台调度**：取消 `watchWorkers` 的 `ctx`，关闭 control 监听器停止 `Accept`，对 HTTP server 调用带有限超时（如 `10s`）的 `srv.Shutdown(drainCtx)`（自动等待非劫持 HTTP handler 及 WS 升级前 `m.get`/`m.dropStale` 阶段结束，不阻塞于已升级的终端/事件 WebSocket relay）；
2. **有界等待其余 DB 使用者退出**：在剩余收尾预算内等待 `serveControl` accept 循环与已派发 `handleControl` 协程退出，并等待 `watchWorkers` 当前一轮对账退出；
3. **仅在全部 DB 使用者排空后关闭数据库**：
   - 若 HTTP、`control` 与 `watchWorkers` 均在预算内干净排空：调用幂等的 `m.close()` 关闭 `*sql.DB`（触发 WAL checkpoint）并记录关闭错误；
   - 若存在极端卡死场景导致排空超时：调用 `srv.Close()` 并记录超时告警，**跳过 `m.close()`**（绝不无限阻塞停服，也绝不向仍在途的协程抽走 `*sql.DB` 引发 `sql: database is closed`；随后进程退出由 OS 回收句柄，SQLite WAL 下次启动自动恢复）；
4. **最后释放目录锁**：`server.lock` 保持到收尾结束、`m.close()` 返回后才释放。

---

## 二、Schema 设计与版本演进（`PRAGMA user_version = 1`）

使用 SQLite 原生 `PRAGMA user_version` 管理线性演进版本（已发布版本冻结只追加，每步 DDL 与 `PRAGMA user_version = v+1` 在**同一条事务**中提交）：

```sql
-- 1. 会话注册表（替代 sessions.json）
CREATE TABLE IF NOT EXISTS sessions (
  id         TEXT PRIMARY KEY,          -- 16 位 hex UUID
  name       TEXT NOT NULL,
  created_at INTEGER,                   -- Unix nanoseconds (UTC)；Go time.Time 零值可逆映射为 NULL
  ended_at   INTEGER,                   -- Unix nanoseconds (UTC)；活会话为 NULL
  cwd        TEXT NOT NULL DEFAULT '',  -- 启动绝对路径（同原 regEntry.Cwd）
  cmd        TEXT NOT NULL DEFAULT ''   -- 命令名（同原 regEntry.Cmd）
);

-- 2. 全局设置 KV（替代 settings.json）
CREATE TABLE IF NOT EXISTS settings (
  key   TEXT PRIMARY KEY,               -- 例如 'scrollback'
  value TEXT NOT NULL
);

-- 3. 工作区手动排序（替代 order.json.workspaces）
CREATE TABLE IF NOT EXISTS workspace_order (
  position      INTEGER PRIMARY KEY,    -- 0..N-1 顺序位
  workspace_key TEXT NOT NULL UNIQUE    -- "" 表示主目录，不含 "/tmp"
);

-- 4. 工作区内会话手动排序（替代 order.json.sessions）
CREATE TABLE IF NOT EXISTS session_order (
  workspace_key TEXT NOT NULL,          -- 含 "" 与 "/tmp"
  position      INTEGER NOT NULL,       -- 0..M-1 顺序位
  session_id    TEXT NOT NULL,
  PRIMARY KEY (workspace_key, position),
  UNIQUE (workspace_key, session_id)
);

-- 5. 内部元数据（与用户 settings 隔离，仅记录迁移完成标记等）
CREATE TABLE IF NOT EXISTS store_meta (
  key   TEXT PRIMARY KEY,               -- 例如 'legacy_json_migrated'
  value TEXT NOT NULL
);
```

- **时间字段无损映射**：
  - `CreatedAt.IsZero()` 映射为 `NULL`（保留 `discover` 与离线 CLI 依赖 `IsZero()` 从 worker 补齐创建时间的既有行为）；非零时间映射为 UTC Unix nanoseconds（`int64`）；
  - `EndedAt == nil` 映射为 `NULL`，非空指针映射为 UTC Unix nanoseconds；
  - 若旧 `sessions.json` 中存在超出 `int64` 纳秒可表示范围（早于 1678 年或晚于 2261 年）的时间戳，迁移在提交与归档前明确失败报错并保留原件，绝不静默写出未定义数值。
- **不预建无查询消费的索引**：当前 `sessions` 仅启动全表加载到内存，本 Spec 不预先建 `idx_sessions_ended_created`，待后续版本实际出现条件查询 SQL 时再通过新版本迁移追加。
- **`settings` 与 `order` 语义保持**：未写入 `scrollback` 时读取返回 `defaultScrollback`（`10000`），`GET /api/settings` 不写库；`order` 写入前仍经 `normalizeSessionOrder` 规范化并在单条事务中整体替换两张排序表。
- **降级边界声明**：`user_version` 防降级保护仅对认识 SQLite 的 020+ 二进制生效；若运维手动把二进制回退到 020 之前的老版本，老版本只认识旧 JSON 文件，不会读写 `limpet.db`。

---

## 三、旧 JSON 一次性自动迁移契约（`sessions.json` / `settings.json` / `order.json`）

保证正式服 `~/.limpet` 与开发目录升级到 Spec 020 时无损、崩溃安全且逻辑清晰：

1. **跳过条件**：打开 `limpet.db` 并完成 `user_version = 1` 建表后，检查 `store_meta['legacy_json_migrated']`。若已等于 `'1'`，直接跳过旧 JSON 迁移，**后续启动不再读写或移动任何旧 `.json` 文件**（彻底避免误动后续人工放置的同名文件）。
2. **先全量读取与分类（只读预检，未决前不动原文件）**：
   - `sessions.json`：缺失 → 跳过；合法 JSON（注意：`json.Unmarshal` 返回错误时丢弃其可能部分填充的 map，整份判坏！）→ 校验全部时间戳在 `int64` 纳秒范围内后列入待导入；JSON 损坏 → 标记待备份（`.corrupt-<nano>`）；其他 I/O 错（如路径为目录）→ 直接阻断启动返回错误。
   - `settings.json`：缺失 → 跳过；通过 `parseScrollback` 校验 → 列入待导入；JSON 损坏或值越界 → 标记待备份（`.corrupt-<nano>`）；其他 I/O 错 → 直接阻断启动返回错误。
   - `order.json`：缺失 → 跳过；合法 JSON（`json.Unmarshal` 出错即丢弃部分结果整份判坏）→ 经 `normalizeSessionOrder` 列入待导入；JSON 损坏 → 仅记日志、**保留原文件不动**、回退空排序；非 `ErrNotExist` I/O 错 → 仅记日志回退空排序（若 `order.json` 发生瞬态 I/O 错且其余已导入，按既有降级语义回退空排序，不因排序文件阻断主服务启动）。
3. **单事务原子提交 + 持久化刷盘（先落稳库，再动原文件）**：
   - 迁移事务前临时切换 `PRAGMA synchronous = FULL`，在同一条事务内写入全部待导入数据与 `store_meta('legacy_json_migrated', '1')` 并提交；
   - 事务提交后执行 `PRAGMA wal_checkpoint(TRUNCATE)` 并**读取校验返回结果行 `(busy, log, checkpointed)`**，再恢复日常 `PRAGMA synchronous = NORMAL`；
   - 若事务提交失败，绝不移动任何原始 `.json` 文件，启动失败返回错误；若 `wal_checkpoint(TRUNCATE)` 报错或返回 `busy != 0`（被外部读连接占用），数据已以 `synchronous = FULL` 持久化在 WAL 中，记录告警日志并跳过本次 `.migrated` 归档（不阻断启动）。
4. **旧文件处置（确认 `busy == 0` 落稳主库后执行，永不覆盖既有目标）**：
   - 对标记为**损坏待备份**的 `sessions.json` / `settings.json`：重命名为 `<name>.corrupt-<nano>`；若备份重命名失败则阻断启动返回错误（沿用既有 `loadRegistry` / `loadSettings` 契约）；
   - 对本次**成功导入**的原始 `.json` 文件（且 `wal_checkpoint(TRUNCATE)` 返回 `busy == 0`）：重命名为 `<name>.migrated`（若目标已存在则改为 `<name>.migrated-<nano>` 避免覆盖历史备份）；若重命名失败仅记告警日志，不回滚已提交的数据库。
   - 崩溃幂等性：若在事务已提交但尚未完成 `.migrated` 重命名的极短窗口内崩溃，下次启动检测到 `legacy_json_migrated == '1'` 直接以 `limpet.db` 为准，绝不重复覆盖库内新数据。

---

## 四、多进程只读消费者契约（Worker 与离线 CLI）

### 4.1 统一进程外只读打开规则

worker 与离线 CLI 访问 `limpet.db` 必须同时满足「绝不意外建库」「规避 WAL 洁净停服后 `mode=ro` 失败」「支持特殊路径字符」「超时严格受控」：

1. 先检查 `os.Stat(dbPath)`：若 `os.ErrNotExist` 则视为「无库」；若为权限/目录等其他 I/O 错则直接返回错误。
2. 文件存在时：用统一 URI 转义的绝对路径（正确转义空格、`?`、`#`、`%`）并以 **`mode=rw`（绝不使用默认 `rwc` 建库，也不使用会在无 `-shm` WAL 库上失败的 `mode=ro`）** + 连接级 `PRAGMA query_only = ON` + 有界 `busy_timeout` 打开单连接（`SetMaxOpenConns(1)`），执行查询后立即关闭连接。
3. **三态数据源判定**（区分「无库」「未完成迁移的半成品库」「已迁移库」）：
   - **无库**（`dbPath` 不存在，含 `Stat` 到 `Open` 之间文件刚好被删导致的 `mode=rw` 打开缺失错）：回退只读旧 JSON（CLI 读 `sessions.json`；worker 读 `settings.json`）；
   - **未完成迁移态**：打开库后先读 `PRAGMA user_version`：
     - 若 `user_version == 0`（尚未执行 `v1` 建表的空白/半成品库）→ 允许回退只读旧 JSON；
     - 若 `user_version >= 1` → 库已完成建表，此时**必须存在 `store_meta` 表**（若 `store_meta` 缺失直接报错，绝不误判为未迁移）；仅当 `store_meta` 存在且 `legacy_json_migrated != '1'` 时回退只读旧 JSON；
   - **回退旧 JSON 时的归档竞态复核**：若上述回退路径读旧 JSON 遇到 `os.ErrNotExist`，须复核一次 `limpet.db` 的 `legacy_json_migrated` 标记——若此时已变为 `'1'`（说明读取期间恰好撞上 server 提交并归档旧文件），立即改从 `limpet.db` 读取，绝不把刚刚归档的旧文件误判为空注册表或默认设置；
   - **已迁移态**（`user_version >= 1` 且 `legacy_json_migrated == '1'`）：以 `limpet.db` 为唯一事实来源，不再读取旧 JSON；若此时核心表缺失、坏库或权限错误，直接返回错误。
4. **版本前向兼容**：进程外只读消费者（如 020 worker 读 `settings`、020 离线 CLI 读 `sessions`）仅依赖各自查询的表结构契约，**不直接复用 server 的 `user_version > 1` 拒启检查**，确保未来 Spec 021 升至 `user_version = 2` 时既有 020 worker 仍可正常读取 `settings`。

### 4.2 Worker 读取 `scrollback`（`server/session.go` & `server/workerapp.go`）

- `sessionPaths` 将 `settingsPath` 迁移为 `dbPath`（`filepath.Join(base, "limpet.db")`）；
- **读库超时预算低于握手时限**：`readScrollback(dbPath)` 为整条打开+查询+关闭路径设定有界超时（`busy_timeout = 500ms`、总 `context.WithTimeout` 为 `800ms`，显著低于 `frameBudget = 2s` 与 `spawnWait = 5s`），防止锁竞争时在 `s.gridMu` 锁下阻塞 PTY 输出并拖垮 RPC 握手；
- 保留既有语义：
  - 启动初读（`startSession`）：失败时继续沿用既有行为（记录日志并回退默认值或按既有 `startSession` 错误传播——对照 `server/session.go:157` 保持原行为一致）；
  - 运行中同步（`syncScrollback`）：在 `s.gridMu` 下重读，若读库失败或值非法则拒绝应用返回错误；若 `expected != nil && lines != *expected` 返回 `"配置已过期"`；
- **滚动升级边界（显式声明，不双写 `settings.json`）**：升级前已在跑的老版本 worker 终端主体功能 100% 不受影响；仅在用户执行 `PUT /api/settings` 时按既有 `failed` 计数回报（若请求值恰好为 `10000` 且旧 `settings.json` 已归档则仍可成功）。

### 4.3 离线 CLI 读取会话注册表（`server/cli.go`）

- `cliSessions(base)` 优先走本机控制通道 `server.sock`，仅在现有 `staleSocket(err)` 条件下走离线回退；
- 离线回退按 §4.1 三态规则读取 `LIMPET_HOME/limpet.db` 的 `sessions` 表（恢复 `Name`、`CreatedAt`、`EndedAt`、`Cwd`、`Cmd`，并保持 `CreatedAt.IsZero()` 从 worker `ack.CreatedAt` 补齐的既有逻辑），为离线查询设定合理 `busy_timeout`（如 `2s`）。

---

## 五、Manager 持久化重构与写失败语义

- `manager` 将 `regPath` / `settingsPath` / `orderPath` 统一收口为 `store`（持有 `dbPath` 与 `*sql.DB`），保留内存 `m.registry`、`m.scrollback`、`m.order` 读快照：
  - `GET /api/settings`、`GET /api/order`、`GET /api/workspaces` 纯内存读，不写库；
  - `GET /api/term` 与 control `list` 保留既有 `listSessions` 行为（执行 `scanWorkers` 与 `reconcileWorker`，仅在发现未登记活会话或确认会话结束时定向写库）。
- **三类写路径的明确失败语义（不粗暴混为一谈）**：
  1. **登记会话（`create` / `discover`）**：写 `sessions` 表失败时回滚内存 `m.registry` 并返回错误（与既有契约一致）；
  2. **重命名会话（`renameSession`）**：保持既有外部 HTTP 契约（`handleRename` 仅在 `errNotFound` 返回 `404`、`errDuplicate` 返回 `409`，不把 DB 写错报为 `409`）；若定向更新 `sessions` 失败，记录错误日志并将该会话 ID 纳入统一待补写集合；
  3. **会话结束（`registryEndLocked` / `markEnded`）**：保留逻辑结束切点（内存记 `EndedAt`、从 `m.sessions` 移除、只广播一次 `session_ended`、不复活）；若定向更新 `sessions` 失败，记录错误日志并将该会话 ID 纳入同一待补写集合；
  - **统一对账补写**：`manager` 维护单一 `pendingRegistrySync`（会话 ID 集合）；当 `renameSession` 或 `registryEndLocked` 落库失败时写入该集合并触发 `wakeReconcile()`，由已有对账循环（`needsReconcile()` + `reconcileWorkers()`）按 `m.registry[id]` 的最新完整内存状态（含最新 `name` 与 `endedAt`）upsert 补写至 `sessions` 表，成功后移出。
- 移除 `manager` 上旧 JSON 文件路径与 3 份 JSON 的落盘代码（`atomicWrite` 若仍服务于 `.launch.json` 则保留）。

---

## 六、非目标（Explicit Non-Goals）

- **不包含常驻工作区 `open_workspaces` 表与手动关闭工作区功能**：由紧随其后的 [Spec 021](021-2026-12-02-persistent-workspaces-and-close.md)（`user_version = 2`）实现。
- **不包含会话 `lastActive` 追踪与相对时间展示**：由后续 Spec 022 实现。
- **不将 `history/` 终端快照录制文件迁入 SQLite**：保留独立文件系统目录。
- **不新增任何前端改动或 HTTP API 字段变更**。

---

## 七、验收标准

1. **构建与零新增部署门槛**：
   - `go.mod` / `go.sum` 仅新增 `modernc.org/sqlite` 及其传递依赖；
   - `go test ./server/...` 与发布形态构建（在生成当前 revision `web/dist` 并传入既有 `PKG_CONFIG_PATH` 后执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-020" ./server`）无需额外 SQLite build tag 或系统 `libsqlite3` 包；
   - `web/` 目录零改动。
2. **Go 单元与集成测试全绿（`go test ./server/...`）**：
   - **建库、权限与版本门禁**：空目录启动创建 `0600` 权限的 `limpet.db`（实际生成的 `-wal`/`-shm` 亦不向 group/other 开放），`PRAGMA user_version == 1`；高版本库（`user_version > 1`）在未修改库头的前提下拒启报错；损坏库或已迁移库缺核心表拒启报错；
   - **优雅停服与锁序**：模拟在途请求/对账写入期间触发停服，验证所有 DB 使用者排空后正常关库且零 `sql: database is closed` 错误；验证锁序与 worker `readScrollback` 有界超时（`< frameBudget`）；
   - **旧 JSON 迁移与零值时间**：完整迁移有效 `sessions.json`（含 `createdAt` 零值 ↔ `NULL` 与超范围时间拒迁保护）、`settings.json`、`order.json` 并归档为 `*.json.migrated`（不覆盖已有 `.migrated`）；损坏文件按既有策略备份/保留且丢弃 `json.Unmarshal` 部分填充结果；事务提交后未重命名即重启具备崩溃幂等性且不误动新文件；
   - **多进程 WAL 只读**：含空格/`?`/`#`/`%` 路径下的 `mode=rw` + `query_only=ON` 验证；覆盖无库回退旧 JSON、未迁移半成品库回退旧 JSON、已迁移库（server 运行中与清洁停服无 `-wal`/`-shm` 两种状态）正常只读；`ended_at` 瞬态写失败后经对账循环补写成功；
   - **既有回归无弱化保真**：`settings_test.go`（含 Web ABA 与 CLI `gridMu` 序列化重检，到达真实子进程读取路径并验证 `Applied`、帧序与真实回放）、`order_test.go`（完整序列与失败不变断言）、`weblaunch_test.go`、`manager_test.go`（含 `TestDrainCrash` 先 seed DB 行跨重开验证不复活）、`workerapp_test.go`、`recording_test.go`、`status_test.go` 全量通过。
3. **隔离环境真实端到端回归**：
   - 独立绝对路径临时 `LIMPET_HOME` 预置旧 `sessions.json`、`settings.json`、`order.json`，启动内嵌前端二进制验证自动迁移、重启保持、改过名的活 worker 在停服后经名为 `limpet` 的 CLI 入口跑 `ls` 确实从 `limpet.db` 恢复名称；
   - 独立临时 `LIMPET_HOME` + 空闲端口完整跑通 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10`；
   - 核对正式 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动。

# Spec 020：SQLite 本地存储底座迁移（统一收口 JSON 状态文件）

- 日期：2026-12-02
- 状态：草案（待审计）
- 关联与范围：
  - **纯后端存储层迁移**（`server/`、`go.mod`、`go.sum`），将当前分散在 `LIMPET_HOME` 下的 3 份本地持久化 JSON 状态文件（`sessions.json`、`settings.json`、`order.json`）统一迁移并收口到单一 SQLite 数据库 `LIMPET_HOME/limpet.db`；
  - **零前端改动**（`web/` 不变）、**零对外 HTTP API 变更**（`GET/PUT /api/settings`、`GET/PUT /api/order`、`GET/POST /api/term`、`GET /api/workspaces`、`GET/POST /api/dirs`、`GET /api/ws/*` 全部请求/响应格式与错误语义保持向后兼容）、**零 worker 通信帧协议变更**（`proto.go` 不变）；
  - 保留 `LIMPET_HOME/history/` 快照录制文件、`LIMPET_HOME/workers/` socket 与日志、`LIMPET_HOME/server.lock` 与 `server.sock` 不变；
  - 完整兼容 `tests/limet-reconnect-browser-test.mjs` 全部 `S1–S10` 回归与 `deploy/install.sh` 现有发布流程（**不得新增系统包依赖或额外构建 tag**）；
  - 严禁在开发/测试期间触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 目标

为 Limpet 建立面向终局的统一、事务安全、可扩展的本地存储底座，为后续 Spec 021（工作区常驻与关闭）、Spec 022（最近活动时间）以及未来历史会话检索/自定义工作区配置提供单一事实来源：

1. **消除多 JSON 文件碎片与全量重写**：用单一 `LIMPET_HOME/limpet.db`（WAL 模式 + `PRAGMA user_version` 版本化迁移）取代 `sessions.json`（只增不删且每次改名/开关全量重写）、`settings.json` 与 `order.json`，使跨实体状态变更具备原子事务能力。
2. **零外部服务、零部署门槛**：选用纯 Go `modernc.org/sqlite` 配合标准库 `database/sql`，不引入系统 `libsqlite3-dev` 依赖，无需在 `go test` / `go build` / `deploy/install.sh` 追加 `-tags sqlite_fts5` 等易错构建参数，同时天然具备 WAL、FTS5、JSON1 等终局能力。
3. **无损、幂等、可回溯的冷升级**：老环境首次启动新 server 时，自动在单条事务中无损导入既有的 `sessions.json`、`settings.json`、`order.json`，并将已迁移旧文件重命名为 `*.json.migrated` 留作回溯备份；启动崩溃后重跑具备严格幂等性。

---

## 一、驱动选型与数据库打开契约

### 1.1 驱动选型：`modernc.org/sqlite`（标准 `database/sql`）

- 引入 `modernc.org/sqlite`（驱动名 `"sqlite"`），经由 Go 标准库 `database/sql` 访问，不绑定非标准专有连接 API；
- **未核实外部契约标注**：当前仓库尚未接入 `modernc.org/sqlite`，其精确 DSN 参数语法（如 `_pragma=busy_timeout(5000)`、`_pragma=query_only(ON)` 与 `file:` URI 转义规则）须在实施单元 1 执行 `go get modernc.org/sqlite` 后，直接核对本地模块源码/GoDoc 并以单测实证为准，禁止凭猜测硬写。

### 1.2 数据库文件位置、权限与连接参数

- **路径**：`LIMPET_HOME/limpet.db`（WAL 运行期附带 `limpet.db-wal` / `limpet.db-shm`）；
- **文件权限**：新建数据库文件权限为 `0600`（与既有 `sessions.json` / `settings.json` / `order.json` 保持一致；可通过创建前 `os.OpenFile(..., O_CREATE|O_EXCL|O_RDWR, 0o600)` 消除建库初期宽权限窗口，已存在则不破坏原文件）；
- **Server 单写者连接配置**：
  - `server.lock` 继续保证同一 `LIMPET_HOME` 同时只有一个 `limpet-server` 写入者；
  - server 持有的 `*sql.DB` 设置 `SetMaxOpenConns(1)` 与 `SetMaxIdleConns(1)`（消除进程内多线程并发写 `SQLITE_BUSY`）；
  - 每条连接生效以下 PRAGMA：
    - `journal_mode = WAL`（支持 server 写入同时被 worker 与离线 CLI 并发读取）；
    - `synchronous = NORMAL`（WAL 模式下兼顾崩溃安全与写入延迟）；
    - `busy_timeout = 5000`（毫秒，抵御跨进程短暂锁竞争）；
    - `foreign_keys = ON`。
- **优雅关闭与 WAL Checkpoint**：
  - `runServer()` 退出时，在 HTTP server、本机控制通道与后台 `watchWorkers` 停止之后调用 `manager.close()` 关闭 `*sql.DB`，让 SQLite 正常执行 WAL checkpoint 收尾，避免异常遗留未合并 WAL。

---

## 二、Schema 设计与版本管理（`PRAGMA user_version = 1`）

通过 SQLite 内置 `PRAGMA user_version` 管理 schema 版本（本 Spec 落地 `user_version = 1`）：

- 若打开的数据库 `user_version > 1`（降级运行旧版二进制访问新版数据库），**拒绝启动并报错退出**，防止旧代码误破坏新表结构；
- 若 `limpet.db` 自身损坏导致打开、`PRAGMA quick_check` 或 schema 迁移失败，**拒绝启动并明确报错提示数据库路径**，严禁静默清空或覆盖用户数据库；
- **表结构（`user_version = 1`）**：

```sql
-- 1. 会话注册表（替代 sessions.json）
CREATE TABLE IF NOT EXISTS sessions (
  id         TEXT PRIMARY KEY,          -- 16 位 hex UUID
  name       TEXT NOT NULL,
  created_at INTEGER NOT NULL,          -- Unix nanoseconds (UTC)，保留 Go time.Time 精度与精确排序
  ended_at   INTEGER,                   -- Unix nanoseconds (UTC)，活会话为 NULL
  cwd        TEXT NOT NULL DEFAULT '',  -- 启动绝对路径（同原 regEntry.Cwd）
  cmd        TEXT NOT NULL DEFAULT ''   -- 命令名（同原 regEntry.Cmd）
);
CREATE INDEX IF NOT EXISTS idx_sessions_ended_created ON sessions (ended_at, created_at DESC);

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

-- 5. 内部元数据（用于一次性旧 JSON 迁移幂等标记等，与用户 settings 隔离）
CREATE TABLE IF NOT EXISTS store_meta (
  key   TEXT PRIMARY KEY,               -- 例如 'legacy_json_migrated'
  value TEXT NOT NULL
);
```

- **`settings` 默认值语义保持**：未写入 `scrollback` 键时读取返回 `defaultScrollback`（`10000`），`GET /api/settings` **不得**触发写库；仅当 `PUT /api/settings` 或迁移有效 `settings.json` 时写入 `('scrollback', '<lines>')`。
- **`order` 规范化语义保持**：写入前仍经既有 `normalizeSessionOrder` 过滤（`workspace_order` 排除 `"/tmp"` 与重复项，`session_order` 排除空串与重复项，空数组不留记录）；`PUT /api/order` 在单条事务中整体替换 `workspace_order` 与 `session_order`。

---

## 三、旧 JSON 一次性自动迁移契约（`sessions.json` / `settings.json` / `order.json`）

保证正式服 `~/.limpet` 与开发目录升级到 Spec 020 时无损、幂等、可审计：

1. **触发条件**：server 初始化打开 `limpet.db` 并完成 `user_version = 1` 建表后，检查 `store_meta['legacy_json_migrated']`。
   - 若已等于 `'1'`：跳过数据导入，仅对可能因上次崩溃遗留的同名旧文件（见第 4 点）做收尾重命名。
   - 若尚未标记：执行一次性迁移。
2. **三类旧文件解析与损坏兼容规则（100% 沿用既有容错契约）**：
   - `sessions.json`：
     - 缺失 → 跳过；
     - 合法 JSON → 导入全部记录到 `sessions`（保留原 `id`、`name`、`createdAt`、`endedAt`、`cwd`、`cmd`）；
     - JSON 损坏 → 沿用既有行为：重命名为 `sessions.json.corrupt-<nano>`、记日志、继续启动（不丢坏文件）。
   - `settings.json`：
     - 缺失 → 跳过；
     - 通过 `parseScrollback` 校验 → 写入 `settings('scrollback', strconv.Itoa(lines))`；
     - JSON 损坏或值越界 → 沿用既有行为：重命名为 `settings.json.corrupt-<nano>`、记日志、回退默认 `10000`。
   - `order.json`：
     - 缺失 → 跳过；
     - 合法 JSON → 经 `normalizeSessionOrder` 规范化后写入 `workspace_order` 与 `session_order`；
     - JSON 损坏 → 沿用既有行为：记日志、**保留损坏文件不破坏**、回退空排序。
   - 权限/目录读取类 I/O 错误（非 `os.ErrNotExist` 且非 JSON 解析错误，例如 `sessions.json` 或 `settings.json` 实际是目录导致无法读取）：对 `sessions.json` / `settings.json` 返回启动错误（与既有 `loadRegistry` / `loadSettings` 契约一致）；对 `order.json` 仅记日志回退空排序（与既有 `loadOrder` 一致）。
3. **原子提交与幂等标记**：
   - 上述所有合法导入数据与 `store_meta('legacy_json_migrated', '1')` 在**同一条 SQLite 事务**中提交；
   - 若事务提交失败，绝不触动原始 `.json` 文件，启动失败返回错误。
4. **旧文件归档重命名**：
   - 事务提交成功后，将本次成功导入的原始文件重命名为 `<name>.migrated`（即 `sessions.json.migrated`、`settings.json.migrated`、`order.json.migrated`；若目标 `.migrated` 已存在则带时间戳后缀避免覆盖历史备份），方便人工回溯且杜绝旧文件误导为活配置；
   - 崩溃幂等性：若在事务已提交但尚未完成重命名的窗口发生崩溃，下次启动检测到 `legacy_json_migrated == '1'` 时**绝不重复覆盖库中已变更的数据**，仅直接将残余的合法旧文件归档重命名（或若已非初次迁移且无须触碰则跳过——更安全策略：**在 `store_meta` 中记录实际需归档的旧文件名列表，全部重命名成功后清空该列表**，避免误动用户后续手动放进目录的同名文件）。

---

## 四、多进程只读消费者契约（Worker 与离线 CLI）

Limpet 单二进制存在另外两个读取本地状态的进程角色，必须同步迁移到 `limpet.db` 并规避 SQLite WAL 只读陷阱：

### 4.1 公共只读打开规则（规避 WAL 洁净停服后 `mode=ro` 失败）

当 `limpet-server` 正常关闭执行 WAL checkpoint 后，`-wal`/`-shm` 文件会被清理，而数据库头仍为 `WAL` 模式；此时外部进程若以操作系统只读 `mode=ro` 打开，SQLite 尝试创建/映射 `-shm` 会失败。因此 worker 与离线 CLI 读取 `limpet.db` 必须统一遵循：

1. 先执行 `os.Stat(dbPath)`：
   - 若 `os.ErrNotExist` → **绝不创建空数据库文件**，直接返回各自空/默认值（worker 返回 `defaultScrollback`，CLI 返回空注册表）；
   - 若非 `os.ErrNotExist` 错误 → 返回读取错误。
2. 文件存在时：以普通可打开模式（非 `mode=ro`）打开连接，立即生效 `PRAGMA query_only = ON` 与 `PRAGMA busy_timeout = 5000`（`SetMaxOpenConns(1)`），执行只读查询后**立即关闭连接**（不长持连接，避免阻塞 server 后续 WAL checkpoint）。

### 4.2 Worker 读取 `scrollback`（`server/session.go` & `server/workerapp.go`）

- `sessionPaths` 将 `settingsPath` 迁移为 `dbPath`（`filepath.Join(base, "limpet.db")`）；
- `readScrollback(dbPath)` 查询 `settings` 表 `key = 'scrollback'` 并校验整数范围 `[0, 1000000]`：
  - `limpet.db` 不存在或 `settings` 表无 `scrollback` 行（或尚未建表且库为空）→ 返回 `defaultScrollback`（`10000`）；
  - 值非法或数据库读错 → 返回错误（保持 `syncScrollback` 失败报错语义不变）；
- 完整保留 Spec 009 的并发同步不变量：worker 启动初读、CLI 接入前在 `gridMu` 锁下重检、以及 `PUT /api/settings` 下发 `scrollbackOp` 时核对 `expected != nil && lines != *expected` 返回 `"配置已过期"`；
- **滚动升级已知边界（显式声明，不留双写兼容层）**：
  - 升级新 server 并重启时，升级前已存活的老版本 worker 继续正常运行（终端输入输出、录制、重连、状态、关闭全部不受影响）；
  - 仅在用户主动修改 `PUT /api/settings` 时，尚未关闭的老版本 worker 仍尝试读旧 `settings.json` 并可能返回 `failed`（非致命，新值已持久化到 `limpet.db` 并对所有新 worker 生效）；本 Spec **刻意不对 `settings.json` 做永久双写**，避免引入双源分裂。

### 4.3 离线 CLI 读取会话注册表（`server/cli.go`）

- `cliSessions(base)` 优先走本机控制通道 `server.sock`（逻辑不变）；
- 当 server 未运行时（`staleSocket(err)` 离线回退路径）：
  - 改从 `LIMPET_HOME/limpet.db`（按 §4.1 只读规则）读取 `sessions` 表构造 `map[string]regEntry`；
  - 若 `limpet.db` 尚不存在（例如升级前只跑过老版本且未起过新 server），可顺滑回退读取旧 `sessions.json`（仅此只读兜底，或若 `sessions.json` 也不存在则返回空表），保证 server 停机状态下 `limpet ls` / `limpet attach` 始终可用。

---

## 五、Manager 持久化重构与锁边界

- `manager` 将 `regPath` / `settingsPath` / `orderPath` 统一收口为 `store`（持有 `dbPath` 与 `*sql.DB`），内存仍保留 `m.registry`、`m.scrollback`、`m.order` 读快照，保证高频读接口（`GET /api/term`、`GET /api/settings`、`GET /api/order`、`GET /api/workspaces`）延续既有低延迟内存读语义；
- **单行/定向写入替代全量重写**：
  - `create` / `discover` / `renameSession` / `registryEndLocked` 仅 upsert/update 单条 `sessions` 行（不再全量序列化整个注册表）；
  - `saveScrollback` 仅 upsert `settings('scrollback', ...)` 单行；
  - `saveOrder` 在单条事务中更新 `workspace_order` 与 `session_order`；
- **失败回滚语义保持**：`create` / `discover` / `renameSession` 写库失败时，内存 `m.registry` / `h.name` 必须恢复到写入前状态，与既有错误语义完全一致；
- 删除不再需要的 `atomicWrite` 对 3 份 JSON 文件的写入路径（若 `launch.json` 等临时启动文件仍使用 `atomicWrite`，则保留 `atomicWrite` 本身）。

---

## 六、非目标（Explicit Non-Goals）

- **不包含常驻工作区 `open_workspaces` 表与手动关闭工作区功能**：由紧随其后的 [Spec 021](021-2026-12-02-persistent-workspaces-and-close.md)（`user_version = 2`）实现。
- **不包含会话 `lastActive` 追踪与相对时间展示**：由后续 **Spec 022** 实现。
- **不将 `history/` 终端快照录制文件迁入 SQLite**：录制文件体积大且属于只追加快照流，保留独立文件系统目录。
- **不新增任何前端改动或 HTTP API 字段变更**。

---

## 七、验收标准

1. **构建与零新增部署门槛**：
   - `go.mod` / `go.sum` 仅新增 `modernc.org/sqlite` 及其传递依赖；
   - `go test ./server/...` 与 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-020" ./server` 无需额外 build tags 或系统 `libsqlite3` 包即可通过；
   - `web/` 目录零改动。
2. **Go 单元与集成测试全绿（`go test ./server/...`）**：
   - **建库与权限**：空目录启动自动创建 `0600` 权限的 `limpet.db`，开启 WAL 且 `PRAGMA user_version == 1`；`GET /api/settings`、`GET /api/order` 读操作不产生多余写入；
   - **旧 JSON 迁移全矩阵**：
     - 完整迁移有效 `sessions.json`、`settings.json`、`order.json`，数据在重启后完整保留，原文件归档为 `*.json.migrated`；
     - 损坏 `sessions.json` / `settings.json` 分别备份为 `.corrupt-<nano>` 并继续启动，损坏 `order.json` 保留原文件并回退空排序；
     - 模拟「事务已提交但旧文件尚未重命名」崩溃后重启，不覆盖库内新写入数据且完成旧文件归档；
     - `user_version > 1` 或 `limpet.db` 损坏时启动明确失败报错，不静默清空；
   - **多进程读写与 WAL 兼容**：
     - server 运行中与 server 优雅停机（checkpoint 清除 `-wal`/`-shm`）两种状态下，worker `readScrollback` 与离线 CLI `cliSessions` 均能正常只读查询且不报错、不残留空库；
     - 既有 `settings_test.go`（含 `scrollback` ABA 与 CLI 启动在 `gridMu` 下重检序列化不变量）、`order_test.go`（含并发 `PUT /api/order`）、`manager_test.go`、`weblaunch_test.go`、`workerapp_test.go`、`recording_test.go`、`status_test.go` 全部通过（无弱化断言）。
3. **隔离环境真实端到端回归**：
   - 独立绝对路径临时 `LIMPET_HOME` 下，放入真实结构的旧 `sessions.json` / `settings.json` / `order.json` 启动内嵌构建二进制，验证自动迁移、重启保持、`limpet ls` 离线读取与 `S1–S10`（`tests/limet-reconnect-browser-test.mjs`）全量通过；
   - 验证普通 `SIGTERM` 停服后 `limpet.db` WAL 正常收尾，且正式 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动。

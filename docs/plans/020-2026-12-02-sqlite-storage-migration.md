# Plan 020：SQLite 本地存储底座迁移（统一收口 JSON 状态文件）

- 对应 Spec：[Spec 020](../specs/020-2026-12-02-sqlite-storage-migration.md)
- 日期：2026-12-02
- 范围：纯后端（`server/`、`go.mod`、`go.sum`）；零前端改动（`web/` 不变）、零 HTTP API 契约变化、零 worker 通信帧变化，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2 → 单元 3 → 单元 4` 顺序推进：先引入 `modernc.org/sqlite` 并核实其 DSN/PRAGMA 契约、建立独立 `store` 层与一次性旧 JSON 迁移（单元 1），再切换 `manager` / `settings` / `order` 与优雅关闭路径（单元 2），再迁移 worker 与离线 CLI 只读读取路径并同步重构既有测试以无损保留全部并发不变量（单元 3），最后做内嵌构建与隔离环境迁移实测加 `S1–S10` 全量回归（单元 4）。

---

### 单元 1：引入 `modernc.org/sqlite` 与建立 `store` 存储层及旧 JSON 迁移

- **目标**：添加 `modernc.org/sqlite` 依赖、实测核验其 DSN 参数语法，并在 `server/store.go` 中落地 `limpet.db` 建库（`0600` 权限、WAL、PRAGMA）、`PRAGMA user_version = 1` schema 初始化、损坏/高版本拒启保护、一次性崩溃幂等的旧 JSON 迁移，以及单表/事务 CRUD 与进程外只读查询函数。
- **涉及模块**：`go.mod`、`go.sum`、`server/store.go`（新文件）、`server/store_test.go`（新文件）。
- **关键边界与防错点**：
  - **前置核源闸门**：`go get modernc.org/sqlite` 后先核对模块源码/文档确认 DSN `_pragma=...`（如 `busy_timeout`、`journal_mode`、`synchronous`、`foreign_keys`、`query_only`）的精确写法及路径含特殊字符（`?`/`#`/`%`）的 URI 转义规则，并用单测验证 PRAGMA 真实生效。
  - **权限与建库**：`limpet.db` 不存在时先以 `0600` 安全建空文件再打开，避免默认 umask 产生宽权限窗口；`SetMaxOpenConns(1)` / `SetMaxIdleConns(1)` 消除 server 进程内并发写锁争用。
  - **安全守卫**：`user_version > 1` 或损坏库（`PRAGMA quick_check` / 打开失败）直接报错拒启，绝不静默清空。
  - **旧 JSON 一次性迁移**：
    - 合法 `sessions.json`、`settings.json`、`order.json` 在单条 SQLite 事务中原子导入，并在 `store_meta` 写入 `legacy_json_migrated = '1'` 与待归档旧文件名列表；
    - 损坏 `sessions.json` / `settings.json` 沿用 `.corrupt-<nano>` 备份语义；损坏 `order.json` 保留原文件并回退空排序；非 `ErrNotExist` 的目录/权限读错沿用既有区分（`sessions`/`settings` 阻断启动，`order` 记日志降级）；
    - 事务提交后再将已导入旧文件归档为 `*.json.migrated`（若目标已存在则附加时间戳防覆盖），并清空待归档列表，保证崩溃重启严格幂等。
  - **进程外只读打开（规避 WAL `mode=ro` 陷阱）**：先 `os.Stat(dbPath)` 判断缺失即返回空/默认（绝不建空库）；文件存在时以非 `mode=ro` 模式打开 + `PRAGMA query_only = ON` + `busy_timeout = 5000`，读完即 `Close()`，确保 server 正常停服清掉 `-wal`/`-shm` 后仍可稳定读取。
- **完成标准**：`go test ./server -run TestStore` 覆盖建库权限、WAL、高版本/坏库拒启、迁移全矩阵（有效/损坏/崩溃幂等/目录错误）与停服后只读查询并全部通过。

---

### 单元 2：切换 `manager` / `settings` / `order` 至 SQLite 与优雅停服收尾

- **目标**：将 `manager` 中的 `sessions`、`settings`、`order` 读写全部切到 `store`（单行 upsert/update 与单事务 `saveOrder`），保持内存快照与对外 HTTP API 零变更，并在 `runServer()` 退出路径增加 `manager.close()` 完成 WAL checkpoint。
- **涉及模块**：`server/manager.go`、`server/settings.go`、`server/order.go`、`server/main.go`。
- **关键边界与防错点**：
  - **失败回滚一致性**：`create` / `discover` / `renameSession` 写库失败时准确回滚内存 `m.registry` / `h.name`；`saveOrder` / `saveScrollback` 失败时不污染内存快照。
  - **零冗余写入**：`GET /api/settings`、`GET /api/order`、`GET /api/term`、`GET /api/workspaces` 保持纯内存读，绝不触发写库。
  - **优雅关闭时序**：`runServer()` 需确保 `watchWorkers`（经 `ctx` 取消并等待退出）与 HTTP/control handler 结束后再调用 `m.close()`，避免停服瞬间后台对账访问已关闭的 `*sql.DB`。
  - **清理旧路径**：移除 `manager` 上不再使用的 `regPath`、`settingsPath`、`orderPath` 及旧 JSON 写盘逻辑（`atomicWrite` 若仍服务于 `.launch.json` 则保留，不留死代码）。
- **完成标准**：`server` 编译通过且 `manager` / `order` 相关核心单测通过。

---

### 单元 3：迁移 Worker 与离线 CLI 读取路径及既有测试全面更新

- **目标**：将 worker 的 `scrollback` 读取（`server/session.go`、`server/workerapp.go`）与离线 CLI 注册表回退读取（`server/cli.go`）切到 `limpet.db` 只读接口，并同步迁移 `server/*_test.go` 中直接依赖旧 JSON 路径的测试，完整保留所有并发与边界不变量。
- **涉及模块**：`server/session.go`、`server/workerapp.go`、`server/cli.go`、`server/main.go`、`server/manager_test.go`、`server/settings_test.go`、`server/order_test.go`、`server/weblaunch_test.go`、`server/recording_test.go`、`server/status_test.go`、`server/workerapp_test.go`。
- **关键边界与防错点**：
  - **Worker `sessionPaths` 迁移**：将 `settingsPath` 替换为 `dbPath`（`filepath.Join(base, "limpet.db")`）；`readScrollback(dbPath)` 缺失库或缺失键均返回 `defaultScrollback`（`10000`），值非法或读错仍报错；保留 `syncScrollback` 在 `gridMu` 下的重检与 `expected != nil && lines != *expected` 返回 `"配置已过期"` 语义。
  - **不弱化既有并发测试**：`server/settings_test.go` 中的 `TestWebCreateScrollbackABA` 与 `TestCLIStartRechecksScrollbackUnderGridLock` 原先借助 `mkfifo` 暂停 `settings.json` 读取来验证并发序；迁到 SQLite 后需通过干净可控的测试同步点（如可注入 reader 钩子或进程间确定性同步）**等价复现 ABA 与 `gridMu` 序列化断言**，绝不得删减或弱化这两项核心并发回归。
  - **离线 CLI 回退**：`cliSessions(base)` 在 `server.sock` 不可达时优先从 `limpet.db` 只读加载注册表；若 `limpet.db` 不存在则回退尝试只读 `sessions.json`（处理尚未启动新 server 的升级窗口）；补充离线 CLI 读 `limpet.db`（含 server 停服后）单测。
  - **不留 `settings.json` 永久双写**：按 Spec 020 §4.2 明确不双写 `settings.json`，验证老 worker 不受终端主体功能影响。
- **完成标准**：`go test -race ./server/...` 或 `go test ./server/...` 全量通过（零跳过、零弱化断言），`git diff web/` 为空。

---

### 单元 4：内嵌构建、隔离环境真实迁移实测与 `S1–S10` 全量回归

- **目标**：构建发布形态内嵌前端二进制，在隔离临时 `LIMPET_HOME` 下实测旧 JSON 真实迁移、停服重启、离线 CLI 与 `S1–S10` 全量浏览器回归。
- **涉及模块**：无产品代码变更（仅在独立绝对路径临时 `LIMPET_HOME` 下执行验证并清理临时产物）。
- **验收要点**：
  1. 确认 `web/` 零改动，`go test ./server/...` 全绿，`go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-020" ./server` 无需任何额外 SQLite build tag 构建成功。
  2. 在独立绝对路径临时 `LIMPET_HOME`（如 `$PWD/.runtime/limpet-migrate-020`）预置真实格式的旧 `sessions.json`、`settings.json`（如 `scrollback: 25000`）、`order.json`：
     - 启动 `limpet-server-020`，验证 `limpet.db`（权限 `0600`）生成、3 份旧文件归档为 `*.json.migrated`、`GET /api/settings` 返回 `25000`、`GET /api/order` 返回原排序、`GET /api/workspaces` 返回历史目录；
     - 普通 `SIGTERM` 停服，验证 WAL 收尾干净，再用离线 CLI（`limpet ls` 等价调用）验证停服后仍能无错读取 `limpet.db`；
     - 再次启动并创建/重命名/关闭会话，验证重启后状态完整保持。
  3. 独立临时 `LIMPET_HOME` + 空闲端口运行 `SERVER_BIN="$PWD/.runtime/limpet-server-020" node tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全部通过。
  4. 普通 `kill` 停测试服，清理临时目录与 `.runtime/limpet-server-020`，核对正式 `~/.limpet` 与既有 `~/.limpet-dev` 未受任何扰动，按 `AGENTS.md` 自动 commit（不 push、不部署）。

---

## 跨单元关键不变量

1. **零外层契约破坏**：HTTP API、`web/` 前端代码、worker 帧协议、`history/` 录制目录与 `deploy/install.sh` 零破坏性改动；不引入系统级 C 库依赖或额外构建 tag。
2. **数据安全与迁移幂等铁律**：`limpet.db` 权限 `0600`、损坏/高版本拒启绝不静默丢数据；旧 JSON 单事务原子导入 + `*.json.migrated` 归档 + 崩溃重跑幂等，损坏旧 JSON 完整保留既有备份策略。
3. **多进程 WAL 只读无坑**：worker 与离线 CLI 缺失库不建空文件、存在库以 `query_only = ON`（非 `mode=ro`）短连接读取，确保 server 正常停服后仍可稳定读取。

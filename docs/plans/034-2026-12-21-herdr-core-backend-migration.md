# Plan 034 后端迁移至 `herdr-core` 与父子终端视图

按 [Spec 034](../specs/034-2026-12-21-herdr-core-backend-migration.md) 分五个顺序工程单元实施：先建立并单测验证新的 `herdr-core` 协议客户端，再一次性完成 Go 后端切源与旧宿主清理（不保留双后端兼容壳），随后补齐前端父子视图/跨端已读/模板新建、清理部署脚本与文档，最后在隔离 `herdr-core` 实例上运行端到端浏览器回归。

---

## 1. `herdr-core` Framed 客户端与连接监督层（`server/`）

- **目标**：在不破坏现有代码的前提下，落地与 `herdr-core` Unix Socket 通信的纯 Go 协议层与订阅监督层，并用独立 mock Unix Socket 验证全部传输语义。
- **关键改动与边界**：
  - Socket 路径解析：`LIMPET_HERDR_SOCKET` 优先，缺省 `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock`。
  - Framed 协议编解码与多路复用：完成 `hello(framed: true, generation: 1)` 握手与 9 字节帧头 `[channel u32 LE][kind u8][len u32 LE][payload]`，支持 JSON-RPC 请求/响应分发、订阅事件 channel 消费（`created/labels/status/turn/title/size/lost/restarted/finished/removed`、`heartbeat`、`missed` 全量重同步）以及按实际消费回传 `CREDIT`（`kind=1`）。
  - 独立连接监督：支持 `herdr-core` 未启动时优雅启动与运行中断线后有界指数退避重连（`1s → 15s`），维护可用态与本机活终端快照（过滤 `state != "live"` 及含 `/` 的跨机器地址），对外暴露统一的不可用错误语义（映射 HTTP `503`）。
  - 封装所需 RPC（`terminal.list/get/run/kill/label/attach`、`templates.list`、`events.subscribe`）与每路独立 framed `attach` 连接能力（支持 `DATA`、`CREDIT`、`CLOSE`、`RESIZE`、`AUTOMATIC_INPUT`、`SIZE_CONTROL`）。
- **验证标准**：基于临时 Unix Socket mock `herdr-core` 的单测覆盖帧编解码、并发 RPC 与事件通道、`CREDIT` 流控、断线 `503` 与重连全量对账、跨机器地址过滤；`go test -race -count=1 ./server` 通过。

## 2. Go 后端切源、本地极简 SQLite 与旧宿主清理（`server/`、`go.mod`）

- **目标**：一次性把 `limpet-server` 切换为基于 Unit 1 的纯 Go `herdr-core` Web 网关，并彻底移除自建 `worker`、`libghostty-vt`（cgo）、`creack/pty` 与 `limpet` CLI。
- **关键改动与集成点**：
  - **保留能力迁出再删旧**：在删除 `session.go`、`workerapp.go`、`status.go`、`recording.go`、`altfilter.go`、`launch.go`、`control.go`、`cli.go`、`proto.go` 及对应 `*_test.go` 前，将仍需复用的 `lockServer`（`server.lock` 单实例锁）、`isTerminalReportOnly`（识别终端自动应答走 `AUTOMATIC_INPUT`）、`cleanStatusMessage`（BiDi/控制符净化与 120-rune 截断）、`displayCwd`、`newID`（供 `uploads.go` 使用）迁至保留模块。
  - **本地极简 SQLite（`server/store.go`）**：保留既有 `settings`、`workspace_order`、`session_order`、`open_workspaces`、`store_meta` 表与无损升级能力；停止读写旧 `sessions` 表；新增 schema migration 建立 `session_names(id, name, updated_at)` 存 Limpet 自定义显示名并在终端结束/清理时删除对应记录。
  - **会话投影与接口（`main.go`、`handlers.go`、`settings.go`、`workspaces.go`、`project.go`）**：
    - 移除 `worker` 子命令、`limpet` CLI 分发、`LIMPET_WORKER_LAUNCH` 与 `server.sock` 控制通道；
    - 投影 `GET /api/term`：有效 `cwd` 优先 `foreground.cwd` 回退 `terminal.cwd`；4 级默认显示名优先级；沿 `foreground.pid` 经 `/proc` 向下实证识别 `agy` / `codex`（保障 `Shift + Enter` 安全且兼容 `sh`/`node` 包装）；输出 `parent`、`template`、`attached`、`status`、`statusSeq`、`attentionSeq`、`seenSeq`；
    - 新增 `GET /api/templates` 与幂等单调的 `POST /api/term/{id}/seen`（仅当目标 `turn > 当前 herdr.seen` 时写回 `terminal.label`）；
    - 更新 `POST /api/term`（支持 `shell`/`agy`/`codex --no-daemon --yolo` 预设与 `template`+`task`，传 `no_parent: true` 与 `120×40` 初始尺寸，校验并存本地自定义 `name`）、`POST /api/term/{id}/rename`（写 `session_names` 并保持重名 `409`）、`POST /api/term/{id}/close`（调 `terminal.kill`，不删 `hc ls --all` 历史）、`POST /api/workspaces/close`（按有效工作区并发 `terminal.kill` 并保留 `expectedSessionIds` 并发守卫）；
    - `PUT /api/settings` 仅持久化 `scrollback` 并返回兼容结果，不再同步旧 worker；`ProjectPanel` 路由（`project.go`）改从 `herdr-core` 读取目标终端实时 `cwd`（同步更新 `project_test.go`、`project_git_test.go` 的测试夹具）；`uploads.go` 与 `order.go` 保持原契约。
  - **终端 WS 与事件流桥接（`bridge.go`、`events.go`）**：
    - `GET /api/ws/term/{id}` 为每条浏览器连接建立独立 framed `attach` 连接（传入远端当前 `cols×rows`、`history: currentScrollback`、`observe: false, resumed: true, resize_notifications: true`），保持既有 `ready`/`size`/`live`/`fullWidth`/`ping`/`pong`/`resize` 协议与 `1000`/`4001`/`4002`/`1011` 关闭码；实现锁宽跟进远端尺寸、全宽扩宽/判定、仅在 WS 写入完成后回传 `CREDIT`、自动应答走 `AUTOMATIC_INPUT`（kind 6）以及首帧重绘静默后发 `live`；
    - `GET /api/ws/events` 透传 `seenSeq`、`parent` 与 `backend` 可用态通知，`herdr-core` 离线或重启期间绝不广播虚假 `session_ended` 或返回 `200 []`。
  - **依赖清理**：更新 `go.mod` / `go.sum`，移除 `go.mitchellh.com/libghostty` 与 `github.com/creack/pty`。
- **验证标准**：在无 `PKG_CONFIG_PATH` 且 `CGO_ENABLED=0` 下 `go build ./server` 通过；`go test -race -count=1 ./server` 全绿（覆盖投影、`herdr.seen` 单调同步、Lock/Full Width、`AUTOMATIC_INPUT`、慢消费 `4001`、`503` 离线态、SQLite 升级兼容与全部既有 `project`/`uploads`/`order`/`workspaces` 测试）。

## 3. 前端父子终端视图、跨端已读同步与模板新建（`web/`）

- **目标**：让前端展示 `herdr-core` 父子终端层级、联动 `herdr.seen` 双向已读、支持 `hc` 模板新建并妥善呈现 `herdr-core` 离线状态，同时严守既有顶栏/壳层无障碍名称与 `lg: (64rem)` 断点契约。
- **关键改动与边界**：
  - **状态与未读同步（`web/src/attention.ts`、`web/src/sessions.ts`）**：
    - 扩展会话与状态字段支持 `parent`、`template`、`seenSeq` 及 `events` 流中的 `backend` 事件；
    - 移除“新标签页首个 `snapshot` 将已有关注态静默记为已读”的基线吞没逻辑，统一以 `Math.max(localSeen, serverSeenSeq)` 判定未读；用户点开或聚焦查看且 `attentionSeq > serverSeenSeq` 时异步去重调用 `POST /api/term/{id}/seen`；
    - 扩展工作区分组逻辑以构建父子展示序列：活父存在时子节点紧贴父节点下方（多级子孙平铺挂在根活父下并防环），父节点已退出时退化为普通顶层会话按其 `cwd` 分组；手动排序仅排顶层会话，子项随父移动；
    - 区分 `503` / `backend.available === false` 与 `authExpired`（重定向）：后端不可用时保留现有可见列表并显示明确离线错误与重试按钮，不误报“登录已失效”或伪装成空列表。
  - **侧边栏与快速切换器（`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css`）**：
    - 侧边栏、Icon Rail 与移动端 `#quick-switch` 按父子顺序渲染子终端，提供紧凑缩进与树形/子项标识（如 `↳`），兼顾桌面最窄宽度与手机 360/375px 宽度不溢出、不换行、不挤压相邻元素；
    - 拖拽排序限定顶层会话，禁用对子终端的独立拖拽；
    - 新建弹窗与工作区快捷新建菜单保留 `Shell`、`Codex`（标注 `--no-daemon --yolo`）、`Agy` 预设，并增加从 `GET /api/templates` 拉取的 `hc` 模板入口及可选初始任务输入框（无模板或拉取失败时平滑退回仅显预设）。
- **验证标准**：补充父子分组/防环/拖拽排序、跨端 `seenSeq` 未读同步、后端 `503` 离线态的前端单测；`pnpm --dir web test` 与 `pnpm --dir web build` 全绿。

## 4. 部署脚本、旧测试与文档同步（`deploy/`、`tests/`、`README*`）

- **目标**：让发布构建链路、测试目录和项目文档与纯 Go `herdr-core` 网关架构完全一致（**不执行 `deploy/install.sh` 上线生产服务**）。
- **关键改动**：
  - 更新 [deploy/install.sh](../../deploy/install.sh)：删除 `LIMPET_PKG_CONFIG` / `PKG_CONFIG_PATH`、`LIMPET_WORKER_LAUNCH=systemd-run` 与 `~/.local/bin/limpet` 软链逻辑；改为纯 Go `go build -tags limpet_embed`；保留既有监听端口、数据目录与 systemd unit 策略。
  - 删除旧 worker 私有协议脚本（`tests/limet-alt-reconnect-test.mjs`、`limet-bigpaste-test.mjs`、`limet-chunked-paste-test.mjs`、`limet-exit-test.mjs`、`limet-heartbeat-test.mjs`、`limet-launch-test.mjs`、`limet-lifecycle-test.mjs`、`limet-multi-view-test.mjs`、`limet-paste-test.mjs`、`limet-proto-test.mjs`、`limet-replay-test.mjs`、`limet-service-test.mjs`、`limet-size-probe.mjs`、`limet-u3-lifecycle-test.mjs`、`limet-u3-recovery-test.mjs`、`limet-u3-slow-consumer-test.mjs`），同步精简 `tests/README.md`。
  - 最小化更新 [README.md](../../README.md)、[README.en.md](../../README.en.md)、[README.AGENT.md](../../README.AGENT.md)、[deploy/README.md](../../deploy/README.md)，移除过时的 `libghostty-vt` / `limpet` CLI / `workers/` 说明并补充 `herdr-core` 前置依赖与 `LIMPET_HERDR_SOCKET` 环境变量。
- **验证标准**：`sh -n deploy/install.sh` 通过；检查上述文档无残留的矛盾旧命令或旧依赖说明。

## 5. 隔离实机端到端回归与收口验收（`tests/limet-reconnect-browser-test.mjs`）

- **目标**：在不触碰线上 `herdr-core` 与 `~/.limpet` 的前提下，以真实的隔离 `herdr-core` + 内嵌前端单二进制完成全链路端到端浏览器验收。
- **关键改动与验收范围**：
  - 改造 [limet-reconnect-browser-test.mjs](../../tests/limet-reconnect-browser-test.mjs)：测试脚手架在独立临时 `XDG_RUNTIME_DIR` + `XDG_DATA_HOME` + `XDG_CONFIG_HOME` 中启停隔离 `herdr-core`（含临时测试模板），并通过 `LIMPET_HERDR_SOCKET` 与临时 `LIMPET_HOME` 启动 `CGO_ENABLED=0` 构建的内嵌前端测试二进制（显式 `-o "$PWD/.runtime/limpet-server-034"`），退出时 `try/finally` 清理隔离 `herdr-core`、测试 server 与临时目录。
  - 适配并保留全部既有核心场景：会话 ID 断言更新为 `^t[0-9a-z]+$`；移除旧 `.vt.gz`/`.txt.gz` 快照断言；`S8` 改为强杀目标终端进程并验证进入 `"会话已结束"`；完整保留重连不丢不重、心跳超时、Access 重定向与 `"刷新页面"`、375px 移动端直输/草稿/传图/锁宽不抢宽、ProjectPanel、屏幕常亮及壳层无障碍断言。
  - 新增 `herdr-core` 专属端到端场景：
    1. 隔离 `herdr-core` 内通过 `hc run --bg` 创建父终端下的子终端，验证侧边栏与移动端 `#quick-switch` 缩进层级及接入收发；
    2. 跨端 `herdr.seen` 双向同步：新打开标签页即见未读红点 → 点开后 `hc get` 核实 `labels["herdr.seen"] == String(turn)`；另一会话用 `hc label` 模拟桌面端已读后网页红点实时消退；
    3. 网页通过 `GET /api/templates` 加载隔离测试模板并新建模板终端成功启动。
- **收口验证标准**：`CGO_ENABLED=0 go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-034" ./server`、`go test -race -count=1 ./server`、`pnpm --dir web test`、`pnpm --dir web build` 与改造后的浏览器回归全绿；清理 `.runtime/limpet-server-034` 及隔离临时目录，确认线上 `limpet-server.service` 与生产 `herdr-core` 会话零受影响。

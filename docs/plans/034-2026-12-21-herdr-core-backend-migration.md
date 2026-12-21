# Plan 034 后端迁移至 `herdr-core` 与父子终端视图

按 [Spec 034](../specs/034-2026-12-21-herdr-core-backend-migration.md) 分五个顺序工程单元实施：先建立并单测验证新的 `herdr-core` 协议客户端，再一次性完成 Go 后端切源与旧宿主清理（不保留双后端兼容壳），随后补齐前端父子视图/跨端已读/模板新建/基线重建、清理部署脚本与文档，最后在严格隔离的 `herdr-core` 实例上运行端到端浏览器回归。

---

## 1. `herdr-core` Framed 客户端与连接监督层（`server/`）

- **目标**：在不破坏现有代码的前提下，落地与 `herdr-core` Unix Socket 通信的纯 Go 协议层与订阅监督层，并用独立 mock Unix Socket 验证全部传输语义。
- **关键改动与边界**：
  - Socket 路径解析：`LIMPET_HERDR_SOCKET` 优先，缺省 `${XDG_RUNTIME_DIR:-/run/user/<uid>}/herdr-core/default.sock`。
  - Framed 协议编解码与多路复用：完成 `hello(framed: true, generation: 1)` 握手与 9 字节帧头 `[channel u32 LE][kind u8][len u32 LE][payload]`，支持 JSON-RPC 请求/响应分发、订阅事件 channel 消费（`created/labels/status/turn/title/size/lost/restarted/finished/removed`、`heartbeat`），收到 `missed` 时暂停应用残缺增量并直接消费原通道紧随的 `fresh snapshot` 对账（仅通道关闭/异常时重连），按实际消费回传 `CREDIT`（`kind=1`）。
  - 独立连接监督：支持 `herdr-core` 未启动时优雅启动与运行中断线后有界指数退避重连（`1s → 15s`），维护可用态与本机活终端快照（过滤 `state != "live"` 及含 `/` 的跨机器地址），对外暴露统一的不可用错误语义（映射 HTTP `503`）。
  - 封装所需 RPC（`server.status`、`terminal.list/get/run/kill/label/attach`、`templates.list`、`events.subscribe`）与每路独立 framed `attach` 连接能力（支持 `DATA`、`CREDIT`、`CLOSE`、`RESIZE`、`AUTOMATIC_INPUT`，不假设未在 `hc schema` 定义的 `SIZE_CONTROL` 载荷）。
- **验证标准**：基于临时 Unix Socket mock `herdr-core` 的单测覆盖帧编解码、并发 RPC 与事件通道、`missed` 原通道快照对账、`CREDIT` 流控、断线 `503` 与重连全量对账、跨机器地址过滤；`go test -race -count=1 ./server` 通过（注：Unit 1 期间尚未删旧文件，仍沿用当前环境跑单测）。

## 2. Go 后端切源、本地极简 SQLite 与旧宿主清理（`server/`、`go.mod`）

- **前置微探针（实施桥接 `live` 前）**：在严格隔离的 `herdr-core` 实例上验证 `terminal.attach` 首帧重绘的分帧方式及历史 OSC 52 是否进入重绘，据此敲定 `live` 切点。
- **目标**：一次性把 `limpet-server` 切换为基于 Unit 1 的纯 Go `herdr-core` Web 网关，并彻底移除自建 `worker`、`libghostty-vt`（cgo）、`creack/pty` 与 `limpet` CLI。
- **关键改动与集成点**：
  - **保留能力迁出再删旧**：
    - 迁出复用模块：`lockServer`（`server.lock` 单实例锁）、`isTerminalReportOnly`（含其自动报告单测与依赖）、`cleanStatusMessage`（BiDi/控制符净化与 120-rune 截断）、`displayCwd`、`newID`（供 `uploads.go` 使用）及 `proto.go` 中的浏览器侧 WS 协议编解码（`resizeMsg`/`sizeMsg`/`fullWidthMsg` 等）。
    - 删除旧宿主源码及专属测试：`session.go`、`workerapp.go`、`status.go`、`recording.go`、`altfilter.go`、`launch.go`、`control.go`、`cli.go`、`proto.go`、`terminal.go` 及对应 `*_test.go`（含 `weblaunch_test.go`、`terminal_test.go`）。
    - 重写 `manager.go`、`manager_test.go`、`settings_test.go`（移除 `libghostty` 依赖，保留有效设置断言）、`workspaces_test.go`、`bridge_test.go`、`events_test.go`，并更新 `project_test.go`、`project_git_test.go` 的测试夹具。
  - **本地极简 SQLite（`server/store.go`）**：
    - 保留既有 `settings`、`workspace_order`、`session_order`、`open_workspaces`、`store_meta` 表与旧库无损升级能力；新增 schema migration 建立 `session_names(id, name, updated_at)` 并在终端结束/清理时删除对应记录；
    - 停止读写旧 `sessions` 表，更新启动必需表校验为检查保留的 6 张表（不含 `sessions`），旧 JSON 一次性迁移路径不再导入 `sessions`。
  - **会话投影与接口（`main.go`、`handlers.go`、`settings.go`、`workspaces.go`、`project.go`）**：
    - 移除 `worker` 子命令、`limpet` CLI 分发、`LIMPET_WORKER_LAUNCH` 与 `server.sock` 控制通道；
    - `GET /api/term`、`POST /api/workspaces/close` 预检及 `ProjectPanel` 请求均读取新鲜 `terminal.list`/`terminal.get` 获取实时 `foreground.cwd`（弥补 `events.subscribe` 无 `cd` 事件）；投影本机活终端（核对本机 `address`、4 级默认显示名、沿 `foreground.pid` 经 `/proc` 向下实证识别 `agy`/`codex`、输出 `parent`/`template`/`attached`/`status`/`statusSeq`/`attentionSeq`/`seenSeq`）；
    - 新增 `GET /api/templates` 与幂等 `POST /api/term/{id}/seen`（对同终端 ID 串行化、写前重读 `terminal.get` 过滤旧值、网关内防回退 + 跨写者尽力单调）；
    - 更新 `POST /api/term`：预设模式（`shell` / 绝对路径或登录 Shell `exec` 启动 `agy --dangerously-skip-permissions` 与 `codex --no-daemon --yolo`，避免撞同名模板）；模板模式先校验命中 `templates.list()` 并核验返回 `template`，透传 `firstMessage: { sent, reason }`；并发创建/重命名沿用 `pendingNames` 预占（不在等待 `terminal.run` 期间持全局锁）；
    - 更新 `POST /api/term/{id}/rename`（写 `session_names` + 409 重名校验）、`POST /api/term/{id}/close`（调 `terminal.kill`）；
    - 更新 `POST /api/workspaces/close`：按实时 `cwd` 汇总直接目标并校验 `expectedSessionIds`；沿 `parent` 与 `die_with_parent`（`!outlive_parent`）检查跨工作区级联子终端，**存在跨组级联直接返回 `409` 并列出受影响子终端拒绝误杀**；保留部分失败报告与杀后新鲜复核；
    - `GET /api/workspaces` 改为汇总 `open_workspaces` 与 `terminal.list(all: true)` 历史有效目录去重；`PUT /api/settings` 仅持久化 `scrollback` 返回兼容结果；`uploads.go` 与 `order.go` 保持原契约。
  - **终端 WS 与事件流桥接（`bridge.go`、`events.go`）**：
    - `GET /api/ws/term/{id}` 建立独立 framed `attach` 连接，以 `AttachResult.terminal` 校准 `ready`；锁宽同步在 `AttachResult.resize_notifications == true` 时单路径听取 attach 通道内 `RESIZE` 帧并回跟同尺寸（禁止混用订阅通道迟到 `size`）；`expandOnly` 每次必回 `fullWidth` 回执（`>= remoteCols` 解锁并按需扩宽回 `exited`，`< remoteCols` 保持锁定回 `enabled`）；仅在 WS 写完成后回传 `CREDIT`，写超时（`5s`）有界退出释放 attach（可写时尽力发 `4001`）；自动应答走 `AUTOMATIC_INPUT`（kind 6）；仅权威 `finished`/`removed` 或核实消失发 `1000`，单纯 `CLOSE`/`lost`/重连异常走可重试关闭 `1011`；
    - `GET /api/ws/events` 透传 `seenSeq`、`parent` 与 `backend` 可用态通知，`herdr-core` 离线或重启期间绝不发空 `snapshot` 或虚假 `session_ended`。
  - **依赖清理**：更新 `go.mod` / `go.sum`，移除 `go.mitchellh.com/libghostty` 与 `github.com/creack/pty`。
- **验证标准**：
  - 剥离 `PKG_CONFIG_PATH` 且 `CGO_ENABLED=0 go build -o "$PWD/.runtime/limpet-server-034" ./server` 编译通过；
  - 默认 cgo 下 `go test -race -count=1 ./server` 全绿（覆盖全部 Spec 034 §6.1 后端验收点，含新/旧 SQLite 升级、跨工作区级联 `409`、静默 `cd` 目录刷新、`expandOnly` 回执与并发改宽、慢消费写超时释放、`herdr.seen` 串行去旧、模板 `sent=false` 与 `CLOSE` 可重试关闭）。

## 3. 前端父子终端视图、跨端已读同步与模板新建（`web/`）

- **目标**：让前端展示 `herdr-core` 父子终端层级、联动 `herdr.seen` 双向已读、处理网关重启基线重建、支持 `hc` 模板新建（含 `firstMessage.sent == false` 提示）并妥善呈现 `herdr-core` 离线态，同时严守既有壳层无障碍断言（`heading "Limpet"`、`"新建会话"`、`<aside aria-label="会话列表">`、`"刷新页面"`）与 `lg: (64rem)` 断点契约。
- **关键改动与边界**：
  - **状态、基线与未读同步（`web/src/attention.ts`、`web/src/sessions.ts`）**：
    - 扩展会话与状态字段支持 `parent`、`template`、`seenSeq` 及 `events` 流中的 `backend` 事件；
    - `useAttention` 以 `Math.max(localSeen, serverSeenSeq)` 判定未读，保留 `initialized` 仅用于抑制首次快照对历史未读播放 1.2s 完成闪光动画；点击打开与聚焦查看共用去重同步，当 `attentionSeq > serverSeenSeq` 时异步发 `POST /api/term/{id}/seen`（传实际查看 `turn`，失败可再同步）；
    - 收到 `/api/ws/events` 新连接的权威 `snapshot` 时，用该快照重建各会话 `statusSeq` 基线并推进 `refreshVersion` 使快照前在途旧 HTTP 响应失效，防止网关重启归 1 后永久拒收更新；
    - 共享防环父子分组逻辑（供 `SessionList.vue` 与 `TerminalView.vue` 共用）：活父存在时子节点紧贴父节点下方（多级平铺挂根活父并防环），父退出退化顶层；手动排序仅排顶层，子随父移动；
    - 区分 `503` / `backend.available === false` 与 `authExpired`：后端不可用时**绕开静默刷新有旧行隐藏错误的分支**，保留现有可见列表并显示明确离线提示与重试按钮，绝不误报登录失效。
  - **侧边栏、关闭确认与快速切换器（`web/src/components/SessionList.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css`）**：
    - 侧边栏、Icon Rail 与移动端 `#quick-switch` 按父子顺序缩进渲染子终端并带树形/子项标识（如 `↳`），兼顾桌面最窄宽与手机 360/375px 无溢出不换行；拖拽排序限定顶层、禁用子项独立拖拽；
    - **工作区关闭确认与展示切片解耦**：确认弹窗的会话数与 `expectedSessionIds` 严格按 `workspaceKey(session.cwd) === key` 统计，收到跨组级联 `409` 时清晰展示后端返回的跨组受影响提示；
    - 新建弹窗与工作区快捷菜单保留 `Shell`、`Codex`（标注 `--no-daemon --yolo`）、`Agy` 预设，并增加 `hc` 模板入口（`GET /api/templates`）与可选 `task`；若返回 `firstMessage?.sent === false`，打开已建终端同时保留原任务内容并展示未送达原因提示，不自动重发/重建。
- **验证标准**：更新并补充 `web/tests/` 单测（父子分组/防环/拖拽、工作区关闭按 `cwd` 统计、跨端 `seenSeq` 与首帧不闪动画、网关重启低序号重建基线与旧 HTTP 拦截、模板 `sent=false`、静默刷新 `503` 错误展示）；`pnpm --dir web test` 与 `pnpm --dir web build` 全绿。

## 4. 部署脚本、旧测试与文档同步（`deploy/`、`tests/`、`README*`）

- **目标**：让发布构建链路、测试目录和项目文档与纯 Go `herdr-core` 网关架构一致（**不执行 `deploy/install.sh` 上线生产服务**）。
- **关键改动**：
  - 更新 [deploy/install.sh](../../deploy/install.sh)：保持先构建前端再内嵌构建的顺序，发布构建显式设 `CGO_ENABLED=0` 并删除 `LIMPET_PKG_CONFIG` / `PKG_CONFIG_PATH`、`LIMPET_WORKER_LAUNCH=systemd-run` 与新建 `~/.local/bin/limpet` 软链逻辑；若升级时检测到 `~/.local/bin/limpet` 仍是指向 `$install_dir/limpet-server` 的软链，主动删除该失效软链避免旧 CLI 调用误落入服务启动分支；保留既有端口与 systemd 单元策略。
  - **删除危险全量清理脚本 `tests/cleanup.mjs`** 及 16 个旧 worker 私有协议脚本（`tests/limet-alt-reconnect-test.mjs`、`limet-bigpaste-test.mjs`、`limet-chunked-paste-test.mjs`、`limet-exit-test.mjs`、`limet-heartbeat-test.mjs`、`limet-launch-test.mjs`、`limet-lifecycle-test.mjs`、`limet-multi-view-test.mjs`、`limet-paste-test.mjs`、`limet-proto-test.mjs`、`limet-replay-test.mjs`、`limet-service-test.mjs`、`limet-size-probe.mjs`、`limet-u3-lifecycle-test.mjs`、`limet-u3-recovery-test.mjs`、`limet-u3-slow-consumer-test.mjs`）；更新 `tests/env.mjs` 默认不指向 `~/.limpet`，精简 `tests/README.md`。
  - 最小化更新 [README.md](../../README.md)、[README.en.md](../../README.en.md)、[README.AGENT.md](../../README.AGENT.md)、[deploy/README.md](../../deploy/README.md)，移除旧 `libghostty-vt` / `limpet` CLI / `workers/` 说明，补充 `herdr-core` 前置依赖、`LIMPET_HERDR_SOCKET` 及旧 `limpet` 软链退役提示。
- **验证标准**：`sh -n deploy/install.sh` 通过；检查上述文档无残留的矛盾旧命令或旧依赖说明。

## 5. 隔离实机端到端回归与收口验收（`tests/limet-reconnect-browser-test.mjs`）

- **目标**：在不触碰线上 `herdr-core` 与 `~/.limpet` 的前提下，以严格隔离的真实 `herdr-core` + `CGO_ENABLED=0` 内嵌前端单二进制完成全链路端到端浏览器验收。
- **关键改动与隔离守卫**：
  - **强隔离脚手架**：测试启动器显式清除继承的 `HC_TERMINAL_SOCKET`、`HC_TERMINAL_ID`、`HC_SCOPE`、`HC_SOCKET`，以独立 `HC_SESSION` + 临时 `XDG_RUNTIME_DIR` / `XDG_DATA_HOME` / `XDG_CONFIG_HOME`（含临时测试模板）启动隔离 `herdr-core`，通过 `server.status` 核实其 `core.id` 确为隔离实例后，再以显式 `LIMPET_HERDR_SOCKET` + 独立临时 `LIMPET_HOME`（置于 `~/.limpet-dev/` 下独立运行子目录，不删共享 `~/.limpet-dev`）启动测试二进制（`CGO_ENABLED=0 go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-034" ./server`）。
  - **本轮 ID 定向清理**：退出时仅按本轮创建的 ID 清单逐一回收并优雅停掉隔离 `herdr-core`（停前复核隔离 core ID），并在测试中预建一个非本轮终端验证清理绝不越界关闭。
  - **回归覆盖**：
    - 适配并保留既有核心场景：会话 ID 断言更新为 `^t[0-9a-z]+$`；移除旧 `.vt.gz`/`.txt.gz` 检查；`S8` 改用非 `keep` 隔离终端测真实终态进入 `"会话已结束"`，另补 `keep: true` 终端进程信号恢复用例验证自动重连且不误判终态；保留重连不丢不重、心跳超时、Access 重定向与 `"刷新页面"`、375px 移动端直输/草稿/传图/锁宽不抢宽、ProjectPanel、屏幕常亮及壳层无障碍断言；
    - 新增 `herdr-core` 专属场景：
      1. 隔离 `herdr-core` 内通过 `hc run --bg` 创建父终端下的子终端，验证侧边栏与移动端 `#quick-switch` 缩进层级及接入收发；
      2. 跨端 `herdr.seen` 双向同步：新开标签页即见未读红点（不闪历史完成动画）→ 点开后 `hc get` 核实 `labels["herdr.seen"] == String(turn)`；另一会话用 `hc label` 模拟桌面端已读后网页红点实时消退；
      3. 隔离配置临时模板：`GET /api/templates` 返回该模板且网页新建模板终端成功启动。
- **收口验证标准**：`CGO_ENABLED=0 go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-034" ./server`、`go test -race -count=1 ./server`、`pnpm --dir web test`、`pnpm --dir web build` 与改造后的浏览器回归全绿；清理 `.runtime/limpet-server-034` 及本轮临时子目录，确认线上 `limpet-server.service` 与生产 `herdr-core` 会话零受影响。

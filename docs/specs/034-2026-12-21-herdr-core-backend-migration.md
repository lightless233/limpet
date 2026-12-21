# Spec 034 后端迁移至 `herdr-core` 与父子终端视图

- 日期：2026-12-21
- 状态：占位（待细化）

## Summary

放弃 Limpet 自建的 `worker`、`libghostty-vt`（cgo）及 `limpet` CLI 宿主层，将 `limpet-server` 重构为面向本机 `herdr-core`（Unix Socket OpenRPC + 9 字节 framed 二进制流）的纯 Go 移动优先 Web 网关，消除「`herdr-core` 套娃 `limpet`」的双宿主架构并让手机/网页直接接管全部 `herdr-core` 终端（含 `hc run` 派生的子 Agent 终端）。

### 已定方向与边界

- **终端与实时流**：基于 `herdr-core` framed 协议（`DATA / CREDIT / CLOSE / RESIZE / FOCUS / AUTOMATIC_INPUT / SIZE_CONTROL`）与 `events.subscribe` 对接现有前端终端与全局事件流；手机「锁定原宽（Lock Width）」采用 `observe: false, resumed: true` 申报并跟随远端实际 `cols×rows` 的方案，保持不挤窄电脑端尺寸且具备毫秒级 `DATA` 直输（不把人类输入路由到会触发 1s–60s `draft_wait` 的 `terminal.send`）。
- **父子终端与创建能力**：列表展示 `herdr-core` 全部活跃终端及 `parent` 父子层级，支持原生 Shell、`agy`、`codex --no-daemon` 与 `hc` 模板创建；文件浏览与 Git Diff（`ProjectPanel`）改用 `herdr-core` 解析出的终端实时 `cwd`；图片上传评估直连 `terminal.put` 或沿用现上传路径。
- **跨端已读同步**：联动 `herdr-core` 原生 OSC 7501 `status`、`turn` 与 `labels["herdr.seen"]`，实现桌面 Herdr 与手机 Limpet 网页双向同步已读状态。
- **本地偏好独立管理**：排序、已打开工作区、设置等 Limpet UI 偏好继续由 Limpet 本地极简 SQLite 自行管理（删除旧 `sessions` 注册表），不写入 `herdr-core` 的 `doc` 存储，避免影响或污染 Herdr 配置。
- **构建与部署瘦身**：清理旧 `worker` / `libghostty-vt` 代码与专属测试，[install.sh](../../deploy/install.sh) 简化为纯 Go 内嵌前端单二进制构建（去掉 `pkg-config` / cgo 依赖与 `limpet` CLI 软链）。
- **后续显式后置**：`hc machine` 远端机器文件/Chat 扩展、桌面 `herdr.space` 空间双向编排不在本期范围。

# Spec 035 通用 Chat 模式框架与 `agy` 完整接入

- 日期：2026-12-21
- 状态：占位（待细化）
- 前置依赖：[Spec 034](034-2026-12-21-herdr-core-backend-migration.md)

## Summary

在 `herdr-core` 底座之上引入「同会话 Chat / 终端双视图」能力：建立后端统一的只读 `ChatAdapter` 抽象与分页/增量同步协议、上线面向手机竖屏优化的 `ChatView.vue` 阅读与输入界面，并完成主力 harness **`agy`**（Antigravity CLI）的端到端完整接入，解决手机竖屏阅读长屏幕输出吃力的核心痛点。

### 已定方向与边界

- **读写分离的混合模式**：Chat 正文从各 harness 原生落盘的结构化对话记录只读解析（不从 PTY 字符网格反推）；用户发消息、传图片与中断控制统一复用 `herdr-core`（发消息经 framed `DATA` 按远端当前尺寸毫秒级直写，传图走上传/`terminal.put`，中断走 `terminal.interrupt`），复杂审批菜单或斜杠交互可一键切回终端视图兜底。
- **通用 Chat 契约与性能边界**：
  - 后端定义统一的 `ChatAdapter`（会话定位、反向分页、增量监听、大工具输出按需懒展开），无法唯一绑定时显式返回 `unsupported` / `unresolved`；
  - 针对数百 KB 至数 MB 的长对话实施有界反向分页（首屏仅取最近段、上滚加载更早历史），禁止整文件全量下发；
  - 发消息采用本地 pending 回显并以原生落盘条目核销，状态条联动 `herdr-core` 原生 OSC 7501（`working / blocked / error`）。
- **`agy` 完整适配器**：沿终端进程树定位前台 `agy` PID，通过 `/proc/<pid>/fd` 读取常驻 `presence/<uuid>.lock`（并与 `labels["herdr.session_id"]` 互验，动态跟随 `/new` 与 `/resume` 切会话）；解析 `transcript.jsonl` 全部 6 类记录（`USER_INPUT` 含 `media`、`PLANNER_RESPONSE` 含 Markdown 正文/`thinking`/`tool_calls`/用量、`GENERIC` 工具输出、`SYSTEM_MESSAGE`、`CHECKPOINT`、`ERROR_MESSAGE`），遇到 `truncated_fields` 点开详情时按行号懒读 `transcript_full.jsonl`。
- **竖屏阅读体验**：复用现有 `marked` + `dompurify` + `highlight.js` + `@lucide/vue`，提供全宽自适应 Markdown、代码块与表格横滑、思考过程与工具调用默认折叠摘要行（点击展开）、底部多行输入/传图/中断栏及顶栏「Chat / 终端」一键切换。

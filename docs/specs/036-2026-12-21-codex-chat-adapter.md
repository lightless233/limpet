# Spec 036 `codex` Chat 模式完整接入

- 日期：2026-12-21
- 状态：占位（待细化）
- 前置依赖：[Spec 034](034-2026-12-21-herdr-core-backend-migration.md)、[Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md)

## Summary

在 [Spec 035](035-2026-12-21-chat-mode-and-agy-adapter.md) 建立的通用 Chat 框架与前端 `ChatView.vue` 之上，补齐 **`codex`**（Codex CLI）的完整只读 Chat 适配器与真机交互验收，使父终端中的 `codex` 及通过 `hc run` 派生的 `codex` 子 Agent（如 `codex-dev` / `codex-audit`）均可在手机竖屏直接以 Chat 模式查看长输出并续聊。

### 已定方向与边界

- **双运行模式会话定位**：
  - **`--no-daemon` 模式（`hc` 模板标配）**：沿终端进程树找到真实 `codex` PID，通过 `~/.codex/logs_2.sqlite` 的 `process_uuid`（`pid:<PID>:<uuid>`）按 `id` 倒序/游标增量查出精确 `thread_id`（严禁全表扫描大表），再查 `~/.codex/state_5.sqlite` 获取精确 `rollout_path`，确保同目录多开零串台；
  - **共享 `app-server` 模式**：优先读取启动参数 `resume <uuid>` 或 `labels["herdr.session_id"]`，其次按 `cwd` + 创建时间窗口在 `state_5.sqlite` 匹配唯一候选；存在多个模糊候选时显式返回 `unresolved`（支持手动绑定或切回终端，绝不静默串到其他对话）。
- **`rollout-*.jsonl` 语义解析**：
  - 过滤 `role=user` 下的 4 类系统注入前缀（`# AGENTS.md instructions for`、`<environment_context>`、`<user_instructions>`、`<INSTRUCTIONS>`），并将 `<hc from="...">` 标注为 Agent 间投递消息；
  - 区分 `assistant[final_answer]`（主回复 Markdown）与 `assistant[commentary]`（过程说明）；
  - `reasoning` 仅在 `summary` 非空时展示可读思考摘要（`encrypted_content` 密文且 `summary` 为空时不渲染空折叠块）；
  - 按 `call_id` 精确配对 `custom_tool_call` / `function_call` 与对应 `*_output`；结合 `task_started` / `task_complete` / `token_count` 展示轮次与用量；支持大文件（MB 级）反向分页与实时增量监听。
- **验收覆盖**：覆盖父终端 `codex` 与 `hc` 子 Agent 两类真实运行场景的长内容阅读、工具折叠、手机发追问与 `Esc` 中断。

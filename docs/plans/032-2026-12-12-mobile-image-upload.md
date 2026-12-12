# Plan 032 移动端与桌面端图片上传及草稿附件发送

按 [Spec 032](../specs/032-2026-12-12-mobile-image-upload.md) 分四个单元顺序实施；先完成后端接口与真实 CLI 时序前置闸门，再接入前端并联合验收。输入未变化时不机械重复全量单测与构建。

---

## 1. 后端上传接口与 TTL 清理（`server/`）

- **新增上传模块并挂载路由**：
  - 在 `manager` 中初始化 `uploadDir = filepath.Join(absLimpetHome, "uploads")`（启动时以 `filepath.Abs` 规范化 `LIMPET_HOME`）。
  - 注册 `POST /api/uploads`（受既有 `http.NewCrossOriginProtection()` 保护）：`http.MaxBytesReader` 限制 `10 MiB`，校验实际魔数白名单（PNG/JPEG/WebP/GIF），空体 `400`、超限 `413`、非白名单 `415`；按需创建 `0700` 目录，流式写同目录临时文件 → `0600` → 原子 `Rename` 为固定前缀纯 ASCII 文件名，返回 `{"path": "..."}`，失败清理临时文件。
  - 启动时执行一次 TTL 清理，随后每小时非递归扫描 `$LIMPET_HOME/uploads/`，仅删除符合本模块命名格式的 7 天过期普通文件与遗留临时文件，跳过目录、软链及其他文件；清理失败仅记日志，随 server `context` 退出。
- **单元测试（`server/uploads_test.go`）**：覆盖格式白名单、伪装后缀、空体 `400`、`10 MiB` 边界与 `413`、权限与原子发布、TTL 定向清理。
- **完成标准**：`go test ./server/...` 全绿后独立 commit。

## 2. 真实 CLI 多帧附件时序核验（前置闸门 — 已完成并定案）

- 已完成隔离 PTY 实测（含 403 B 与 9.85 MiB 两张 PNG）：Codex 0.177.3（4/4）与 Bash/Zsh（2/2）正常；Claude Code 2.1.288 复现异步读图竞态（图文连续带 `\r` 会先把正文提前提交、图片滞留至下一轮）；`agy 1.5.29` 隔离环境需登录未执行真机凭据测试。
- **已拍板方案 A**：纯文字草稿保持自动 `\r`；带附件草稿仅注入附件路径与可选正文、**不自动补 `\r`**，注入成功后清空并收起草稿回到实时视图，由用户确认终端附件就位后按 `↵` 提交。继续推进单元 3 与单元 4。

## 3. 前端上传接入与草稿附件条（`web/`）

- **复用既有基础设施，零重复造轮子**：
  - 复用 `sessions.ts` 既有 `request()`（已由 `App.vue` 传入 `TerminalView`）处理 `redirect: 'manual'`、`opaqueredirect`、`authExpired` 与 `AbortSignal`，不另写一套鉴权封装；
  - 附件列表直接随 `draft` 放在 `TerminalView.vue` 组件实例内（已按 `slot.id` 隔离），不建跨会话 `Map` Store；
  - 新增轻量纯逻辑模块（如 `web/src/image-upload.ts` 及单测），仅承接单图 `10 MiB` 预检、批量串行结果汇总文案与发送帧序列构造。
- **接入 `TerminalView.vue`、`AppIcon.vue` 与 `style.css`**：
  - 新增 Lucide `Image` 图标；在实时底栏（`38×44`）、普通草稿栏（`44×44`）、全屏草稿底栏（图标+文字）放置图片按钮，共用单个隐藏 `<input type="file" accept="image/png,image/jpeg,image/webp,image/gif" multiple>`，点击事件内同步打开并即时重置 `value`。
  - 原生 `paste` 贴图拦截：在桌面端 `host` 捕获阶段（先于 xterm `handlePasteEvent`，命中真实图片时同时调 `preventDefault()` 与 `stopPropagation()`）、移动端实时捕获阶段（防 `realtimePaste` 重复消费伴随文字）与草稿框 `@paste` 接入统一上传流程；保留「粘贴」按钮的纯文本 `readText()`。
  - 草稿独立附件条：在普通与全屏草稿框上方共享展示可横滑本地缩略图条（`URL.createObjectURL`）与移除按钮，移除/清稿/卸载/淘汰时 `URL.revokeObjectURL`；保持全屏背景既有固定 `122px` CSS 占位不变。
  - 上传忙态与取消：每会话独立 `uploading` + `AbortController`，实时模式直接写入连接（不碰 `textarea` 组词态），切会话/切模式/终态/卸载（及实时断线）中止并丢弃迟到结果；草稿发送区分纯文字（沿用自动 `\r` 留普通草稿）与带附件（注入附件与可选正文、不发 `\r`，成功后清空并收起草稿回实时视图），任一步失败完整保留全部草稿、全部附件与当前视图并提示先核对终端。
- **完成标准**：`npm --prefix web test` 与 `npm --prefix web run build` 全绿后 commit。

## 4. 联合验收与浏览器回归

- **扩展 `tests/limet-reconnect-browser-test.mjs`**：保留 `S1–S10` 全部既有回归，补充实时单/多图上传与分隔符、切会话/模式/重连中止防串台、草稿缩略图增删与仅发图/图文混发、重连期间草稿添图、发送失败完整保稿保附件、桌面（含 `stopPropagation` 防双发）与移动端原生 `paste` 贴图、超 `10 MiB`/`415`/`302` 鉴权失效，以及 `360×800`/`375×812` 外层容器零横向溢出、按钮不换行、附件条自身可横滑且末张可移除断言。
- **执行隔离验证**：
  - 统一使用 `LIMPET_HOME=~/.limpet-dev`，构建内嵌二进制显式 `-o "$PWD/.runtime/..."`，严禁触碰 `~/.limpet` 与 `deploy/install.sh`；
  - 联合验收跑内嵌前端构建与浏览器 `S1–S10`（输入未变更的 Go/前端单测复用前序有效结果）；测完仅清理本轮临时二进制及本轮测试产生的上传文件。
- **交付汇报**：分开列明自动化模拟证据、单元 2 本机三款 CLI 实测结果与 Android/iOS 真机待验边界。

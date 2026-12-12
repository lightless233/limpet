# Plan 031 移动端直接输入状态简化与草稿一致性修复

按 [Spec 031](../specs/031-2026-12-12-mobile-direct-input-simplification.md) 分四个单元顺序实施，范围限于前端代码、单测、浏览器回归与文档交叉说明。

## 核心减法方向

本计划刻意通过删除冗余状态机而非叠补丁来解决 Spec 030 遗留问题：

1. **实时输入取消长期镜像与延迟组词定时器**：继续复用 xterm.js 原生 `.xterm-helper-textarea`（换取原生焦点光标与 DECSET 1004，保留手势短按确认与默认 `disabled` 隔离，不截断 `mousedown` 鼠标协议），但在 `compositionend` 同步完成单次提交并立即复位哨兵。由此成片移除长期 `synced` 镜像、中段选区重放、`setTimeout(0)` 延迟 flush、跨回调去重对象、`startComposition` 补 flush 以及与 xterm 抢时序的 `blur` 捕获 flush——无需再为延迟 flush 发明「临时起始偏移量」。
2. **草稿输入脱离 Vue `v-model` 内部组词门控**：改为显式 `:value` 与 `@input` 实时同步（利用 Vue 3.5 同值跳过 DOM 写入的特性避免打断 IME），提交门禁仍由组件组词标志控制，失焦/失活只需复位该标志，无需从 DOM 反向回写草稿，从根上避免全屏发送清空后被 `blur` 复活旧稿。

---

## 1. 精简 `web/src/mobile-input.ts` 与单测

- **删除旧镜像与选区重放**：移除仅为可见 `<input>` 服务的长期镜像差分、隐藏框选区映射、中段区间重建与远端 `DEL`/尾部重放逻辑（如 `inputDelta`、`syncInput`、`inputSelection`、`PasteSelection`、`pasteEdit` 的删除/后缀回放、`changedInputRange`、`inputEdit` 及单行换行剥离假设）。
- **保留并收紧纯函数契约**：保留组件哨兵识别与真实 `\u200b` 区分、`encodePaste`（CRLF 归一、`?2004h` 包裹、内部 `200~`/`201~` 剥离）、32 Unicode 码点突增判定、混合未结束组合与原生粘贴的丢弃规则、导航键、粘性 `Ctrl` 与字号缩放工具。
- **同步更新 `web/tests/mobile-input.test.mjs`**：删除仅验证旧长期镜像与选区重放的用例，保留并补齐精简后纯函数的边界测试；草稿原生选区与 DOM 焦点/事件顺序留给单元 4 的浏览器回归，不强行抽组件逻辑进单测。
- **提交边界**：因本单元删除的导出由 `TerminalView.vue` 直接消费，本单元与单元 2 合并为同一个可提交工作单元，待单元 2 完成调用方迁移且单测与前端构建均通过后再统一 commit，不引入临时兼容包装层。

## 2. 重写 `TerminalView.vue` 移动端实时输入状态机

- **无长期镜像 + 同步 `compositionend`**：
  - 每次普通 `input`、同步 `compositionend`、粘贴或控制键提交完成后立即复位输入状态（聚焦且可输入时恢复哨兵与末尾光标，否则清空）；组词期间严禁改写 DOM。
  - 以当前有效组词结束时的最终 DOM 正文作为同步提交依据；组词期间不发送，失效组词的迟到 `compositionend` 不提交。提交并复位哨兵后，若尾 `input` 未产生新的逻辑正文，不得仅凭 `event.data` 再次发送（普通文本与 32+ 码点突增文本遵循同一单次提交规则）。对于尚无目标平台证据的异常事件顺序，不预设额外兼容状态机，也不承诺已经覆盖。连续选择相同候选词互不影响。
  - 组词态收束为单一活跃状态，删除 `compositionTimer`、`composition.ended`、`committedComposition`、`keepCompositionTail` 与旧 `acceptRealtimeMirror` 路径。
- **统一完整清理与失焦处理**：
  - 抽出单一实时输入清理入口，覆盖失焦、`deactivate()`、`finishConnection()`（含本地进入 `ended`/`authExpired`/`error` 终态时主动 `blur()` 并禁用，但不把整个终端区设为 `inert`）、`syncTextarea()`（粗/细指针切换）与 `stopLayout()`。
  - 移动端 `blur` 监听器可统一归口到 `host` 捕获阶段（不调用 `stopPropagation()`，放行 xterm 原生失焦、`ESC [ O` 与 `.focus` 移除），失焦后仅对仍处于失焦状态的粗指针 `textarea` 保持 `disabled = true`，不再回写任何旧正文。
- **统一回车、粘贴、控制键与小债**：
  - 按 Spec 031 来源优先级区分回车提交（含 `insertLineBreak`/`insertParagraph` 及非组词单字符 `\n`/`\r`）与明确粘贴（`paste`/一键粘贴/`insertFromPaste`）；不可取消的 `beforeinput` 交给后续 `input` 单次处理。
  - 控制键顺序固定为「提交/发送 → 清理本轮状态 → 按需失焦」，修复物理 `Shift+Enter` 与快捷键栏 `⇧↵` 尾差处理差异，移除粘性 `Ctrl` 对旧镜像为空的限制。
  - 实时粘贴检查发送返回值，失败时复用既有轻提示提醒先核对终端，不自动重试。
  - 删除 `reconcileActive()` 细指针分支中冗余的 `focus !== realtimeInput.value`；统一 `positionPreedit()` 与 `terminalFrame` 的定位坐标系并安全钳制范围，消除横屏安全区水平偏移。
- **完成标准（与单元 1 合并验收后提交）**：`npm --prefix web test` 全绿、无孤立未使用导出、桌面细指针 `terminalIme` 路径零回归，`npm --prefix web run build` 编译通过。

## 3. 草稿绑定修复与两项实测门控收口

- **草稿一致性**：将 `composerInput` 从 `v-model` 改为 `:value` + `@input` 实时同步；失焦与 `deactivate()` 仅复位 `composerComposing = false`，保持 Spec 029 普通/全屏编辑、选区与滚动不变，避免 `sendDraft()` 清稿后关全屏复活旧稿。
- **CSS 强制宽度覆写（实测门控）**：在 `web/src/style.css` 中优先尝试删除 `.xterm-helpers { width: 100% }` 及 `.xterm-helper-textarea` 的 `left: 0 !important; width: 100% !important`（保留 `font-size: 16px; caret-color: transparent; pointer-events: none`），在单元 4 浏览器回归中实测连续 30+ 汉字选词、长预编辑与全宽横向滚动。若全部通过则彻底删除；若长预编辑在 1 单元格宽度下仍出现异常，则仅在组词期间按需扩展可用宽度，不恢复永久左对齐覆盖。
- **按钮按压反馈 `actionEvents`（默认保留）**：与本次核心重构解耦，默认保留以避免引入 Blink `ShowPress` / WebKit `:active` 真机按压回归；仅核实禁用或失焦时是否存在可复现的 `data-down` 残留，若有则补最小清理。

## 4. 联合验收与文档收口

- **更新 `tests/limet-reconnect-browser-test.mjs`**：保留 `S1–S10` 全部有效回归，按 Spec 031 验收标准补齐移动端实时输入、草稿异常组词、尾 `input` 去重（普通中文与 32+ 码点）、失效组词迟到 `compositionend`、多源回车、终态失焦与定位/全宽回归；涉及跨 64 KiB 中文分块断言时先拼接原始二进制帧再做 UTF-8 解码。
- **执行验证**：
  - 运行 `npm --prefix web test` 与 `npm --prefix web run build`；
  - 构建内嵌前端二进制时显式指定 `-o "$PWD/.runtime/..."`，在隔离的 `LIMPET_HOME=~/.limpet-dev` 与空闲端口下运行 `tests/limet-reconnect-browser-test.mjs` 验证 `S1–S10` 全绿；严禁触碰 `~/.limpet` 与 `deploy/install.sh`；
  - 测完清理本轮新建的临时二进制与测试残留，保留 `.runtime/` 下既有 13 个 `limpet-029*` 文件与历史任务书。
- **文档收口**：在 [Spec 030](../specs/030-2026-12-12-mobile-direct-input.md) 顶部补充指向 Spec 031 的替代说明，不重写历史 Spec 全文。最终验收报告分开列明浏览器模拟证据与 Android/iOS 真机待验边界。

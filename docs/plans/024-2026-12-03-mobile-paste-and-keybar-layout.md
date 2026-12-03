# Plan 024：移动端快捷粘贴、实时框大段自动包裹与快捷栏排布调整

- 对应 Spec：[Spec 024](../specs/024-2026-12-03-mobile-paste-and-keybar-layout.md)
- 日期：2026-12-03
- 范围：纯前端改动（`web/src/mobile-input.ts`、`web/src/components/AppIcon.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css` 及对应单测）；零后端/SQLite 变更，不改动 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2` 顺序推进：先在 `web/src/mobile-input.ts` 与前端组件落地突增自动包裹纯逻辑、快捷栏重排（版本 1）与右侧固定一键「粘贴」按钮并跑通单测与构建（单元 1），再构建内嵌二进制在独立隔离环境完成 Playwright 专项（覆盖粘贴直发/草稿插入/权限失败/在途防串台、微信输入法突增 3 路径与逐字负例、`⇧↵` 与 `360×800`/`375×812` 双主题量测实拍）及 `S1–S10` 回归与清理（单元 2）。

---

### 单元 1：纯函数突增判定、快捷栏重排（版本 1）与一键「粘贴」按钮

- **目标**：在 `web/src/mobile-input.ts` 增加大段/含换行突增判定与粘贴载荷提取纯函数；在 `web/src/components/AppIcon.vue` 引入 `ClipboardPaste` 图标；在 `web/src/components/TerminalView.vue` 完成快捷栏版本 1 排布、一键「粘贴」按钮及实时框非 `insertFromPaste` / 组词突增兜底接入，并统一顶部轻反馈函数。
- **涉及模块**：`web/src/mobile-input.ts`、`web/src/components/AppIcon.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css`、`web/tests/mobile-input.test.mjs`。
- **关键边界与防错点**：
  - **严格保留既有 `S9` 精确名称与语义**：`Ctrl`（带 `:aria-pressed="ctrlSticky"`）、`Ctrl+C`（无 `aria-pressed`）、`输入条`（切换 `终端输入`/`仅发字`/`发送`）保持原样；移除上排重复 `Enter`；左侧滚动区顺序严格为 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl`、`↑`、`↓`、`←`、`→`、`Esc`；右侧固定区顺序为 `粘贴`、`输入条`。
  - **`⇧↵` 发送与键盘保活**：点击 `⇧↵` 发送 `\x1b[13;2u`（发前同步实时框尾部未发字符），在移动端不触发 `input.blur()`，方便换行后继续输入。
  - **一键「粘贴」分流与并发防串台**：
    - `@pointerdown` 在焦点位于 `realtimeInput` 或 `composerInput` 时阻止失焦；
    - 收起多行输入条时要求 `status === 'connected'`，读取后执行 `prepareRealtimePaste()` 并经 `pasteEdit(..., bracketed)` 直发终端；展开多行输入条时允许 `reconnecting` 期间使用，读取后按当前选区插入 `draft` 并在 `nextTick()` 恢复光标与焦点；
    - 用 `pasting` 标志防连点双发，用单调 `pasteSeq` 在 `deactivate()` / `disposeConnection()` / `finishConnection()` / `toggleComposer()` / `ended` / `authExpired` / 卸载时立即失效在途 `readText()`；
    - 泛化顶部 `.terminal-copy-feedback` 提示函数承载「剪贴板为空 / 无法读取剪贴板」，保持 Spec 023 `v-if="copyFeedback"` 优先于 `v-else-if="clipboardOffer"` 规则不丢 OSC 52 兜底条。
  - **突增自动包裹防误判与防双发**：
    - 仅在 `term.value?.modes.bracketedPasteMode === true` 时触发，判定基于**单次净新增文本**（含 `\n`/`\r` 或 `Array.from(inserted).length >= 32`），逐字打字累加绝不触发；
    - `beforeinput` 可取消且命中时 `preventDefault()` 直接发送（阻止后续 `input` 双发）；不可取消或无 `event.data` 时在 `input` 阶段复用选区/前后缀定位提取净新增文本；`flushComposition` 同样对净新增文本做突增检查，普通短词拼音上屏完全走原 `syncRealtime`。
- **完成标准**：`npm --prefix web test` 与 `pnpm --dir web build` 全部通过（覆盖 `isBurstPaste`、`burstPasteAfterInput`、31 vs 32 码点中文/Emoji、逐字累加负例与中段突增单测）。

---

### 单元 2：内嵌构建、隔离环境 Playwright 专项、`360/375` 实拍与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端二进制，在独立临时 `LIMPET_HOME` 完成 Spec 024 §5 全部端到端交互、异常路径、双主题移动布局量测实拍与既有 `S1–S10` 全量回归，并在结束后严格清理本轮测试 worker 与临时产物。
- **涉及模块**：无产品代码变更（验证后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离预检**：复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-024" ./server`；使用独立绝对路径临时 `LIMPET_HOME`（作为开发目录 `~/.limpet-dev` 的隔离特例）、`127.0.0.1` loopback 与空闲端口 `PORT` / `PORT+2`。
  2. **Playwright 专项验证与截图核对**：
     - 一键「粘贴」：收起输入条直发多行中文/换行（断言完整 `\x1b[200~...\x1b[201~]` 且熄灭粘性 `Ctrl`）；展开输入条在指定光标处插入草稿（含重连中可用）且保留光标与焦点；空剪贴板显示「剪贴板为空」、权限拒绝与删除 `readText` 显示「无法读取剪贴板」且 PTY 0 字节；在途 `readText()` 期间切换会话/切多行输入条/`authExpired` 断言 0 串台发送；在途连点不双发；
     - 实时框突增兜底：`?2004h` 开启下分别模拟可取消 `beforeinput(insertText)`、不可取消 `beforeinput + input(insertText)` 与 `compositionend` 一次性提交 `>= 32` 码点或含 `\n` 文本，断言单份 `\x1b[200~...\x1b[201~]`；对照普通打 `/`、`/copy`、逐字敲 40 字符与 15 字拼音上屏均不包裹；
     - 快捷栏顺序与 `⇧↵`：断言左侧 9 键顺序与右侧 2 键顺序及上排无 `Enter`；点击 `⇧↵` 断言发 `\x1b[13;2u]` 且移动端不 `blur()` 实时框；
     - 深/浅双主题 × `360×800` 与 `375×812` 移动视口实拍截图（默认态、多行输入条展开态、轻反馈提示态），DOM 量化断言：`⇧↵`、`Tab`、`Ctrl+C`、`Ctrl`、`粘贴`、`输入条` 均在首屏可视宽度内（`left >= 0 && right <= innerWidth`）、快捷栏不折行、整页 `scrollWidth <= clientWidth`。
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（不修改脚本），传入独立临时 `LIMPET_HOME`、绝对 `SERVER_BIN` 与空闲 `PORT`（预留 `PORT+2`），验证 `S1–S10`（含 `S9`）全绿。
  4. **严格清理顺序**：024 专项先按本轮会话 ID 经 `POST /api/term/:id/kill` 关闭全部测试会话并等待本轮 worker socket 全部消失（超时残留判失败并报告 ID/PID）→ 普通 `kill`（SIGTERM）停测试 server → 清理临时脚本、临时 `LIMPET_HOME`、截图与 `.runtime/limpet-server-024`（保留原有交接文档），核对 0 残留测试 worker、正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰，按 `AGENTS.md` 提交（不 push、不部署）。

---

## 跨单元关键不变量

1. **实时输入零回归**：保持 `<input type="search">` 结构与哨兵/IME 逻辑，逐字输入（即便累计超 32 字）与短词拼音上屏绝不误包裹 `\x1b[200~`。
2. **粘贴防串台与防双发**：在途 `readText()` 受 `pasting` + 单调 `pasteSeq` 双重保护，任何会话/模式/状态切换均令旧读取失效；`beforeinput` 消费后不进入 `input` 双发。
3. **`S9` 与视觉契约零回归**：精确保留 `Ctrl`、`Ctrl+C`、`输入条` 名称与语义，`360px` 首屏完整容纳核心高频键且零横向溢出。

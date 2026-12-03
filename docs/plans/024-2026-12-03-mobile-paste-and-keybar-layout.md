# Plan 024：移动端快捷粘贴、实时框大段自动包裹与快捷栏排布调整

- 对应 Spec：[Spec 024](../specs/024-2026-12-03-mobile-paste-and-keybar-layout.md)
- 日期：2026-12-03
- 范围：纯前端改动（`web/src/mobile-input.ts`、`web/src/components/AppIcon.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css` 及对应单测）；零后端/SQLite 变更，不改动 `tests/limet-reconnect-browser-test.mjs` 与 `deploy/install.sh`，不触碰正式 `~/.limpet` 与既有 `~/.limpet-dev`。

---

## 工程单元与集成顺序

按 `单元 1 → 单元 2` 顺序推进：先在 `web/src/mobile-input.ts` 与前端组件落地精准区间突增判定、快捷栏重排（版本 1）与独占忙态的一键「粘贴」按钮并跑通单测与构建（单元 1），再构建内嵌二进制在独立隔离环境完成 Playwright 专项（覆盖粘贴直发/草稿插入/IME 保护/独占忙态与失效释放、微信输入法突增 3 路径与中段/后缀负例、`⇧↵` 与 `360×800`/`375×812` 双主题容器级量测实拍）及 `S1–S10` 回归与清理（单元 2）。

---

### 单元 1：精准区间突增纯逻辑、快捷栏重排（版本 1）与一键「粘贴」按钮

- **目标**：在 `web/src/mobile-input.ts` 新增单次实际插入片段提取与 `isBurstPaste` 判定纯函数；在 `web/src/components/AppIcon.vue` 引入 `ClipboardPaste` 图标；在 `web/src/components/TerminalView.vue` 完成快捷栏版本 1 排布、独占忙态与 IME 安全的一键「粘贴」按钮、实时框突增兜底及统一顶部轻反馈函数。
- **涉及模块**：`web/src/mobile-input.ts`、`web/src/components/AppIcon.vue`、`web/src/components/TerminalView.vue`、`web/src/style.css`、`web/tests/mobile-input.test.mjs`。
- **关键边界与防错点**：
  - **严格保留 `S9` 精确名称与语义**：`Ctrl`（带 `:aria-pressed="ctrlSticky"`）、`Ctrl+C`（无 `aria-pressed`）、`输入条`（切换 `终端输入`/`仅发字`/`发送` 及草稿框物理 `Shift+Enter` 插本地换行）保持原样；移除上排重复 `Enter`；左侧滚动区严格为 `⇧↵`、`Tab`、`Ctrl+C`、`Ctrl`、`↑`、`↓`、`←`、`→`、`Esc`；右侧固定区严格为 `粘贴`、`输入条`。
  - **`⇧↵` 发送与保护**：点击 `⇧↵` 在未结束组词时保留预编辑且本次不发；空尾直发 `\x1b[13;2u`；有未发尾差时先以纯文本同步（不被粘性 `Ctrl` 劫持）再发 `\x1b[13;2u`；移动端不 `blur()` 实时框。
  - **一键「粘贴」独占忙态、IME 保护与双模式分流**：
    - `@pointerdown` 在焦点位于 `realtimeInput` 或 `composerInput` 时阻止失焦；
    - 目标输入框处于未结束 IME 组词时直接返回保留预编辑（实时框已结束组词先 flush）；
    - 用 `pasteSeq` + `activePasteId` 实现当前请求独占忙态：失效时递增 `pasteSeq` 并立即清 `activePasteId = 0`，`finally` 仅在 `activePasteId === id` 时释放；成功、空值、拒绝和 `nextTick` 均复核请求归属；
    - 直发绑定原连接与 `status === 'connected'`；草稿绑定原会话、`composerOpen === true` 及非终态（同时校验 `props` 与本地 `status`，普通重连 `reconnecting` 期间继续可用），插入前将 `\r\n`/`\r` 归一为 `\n` 并按 UTF-16 长度更新光标，且仅焦点仍归属本次操作时恢复草稿框焦点；
    - 统一 `.terminal-copy-feedback` 轻反馈函数与单一定时器归属，保留 Spec 023 `v-if="copyFeedback"` 优先于 `v-else-if="clipboardOffer"` 规则（轻提示消失后未过期 `clipboardOffer` 恢复显示）。
  - **突增自动包裹防误判与单次提交语义**：
    - 仅在 `term.value?.modes.bracketedPasteMode === true` 时触发，且仅按**实际插入片段**判定（含 `\n`/`\r` 或 `Array.from(inserted).length >= 32`），绝不计入保留后缀或逐字累加长度；
    - `beforeinput` 仅对 `inputType === 'insertText'` 且 `cancelable` 且命中阈值时提前 `preventDefault()` 消费；`insertReplacementText`、`''` 或不可取消/无数据的 `insertText` 记录带 `inputGen` 与来源标记的前置去哨兵选区（与原生 `beforeinput(insertFromPaste)` 严格隔离，原生粘贴分支绝不消费普通编辑记录，无匹配记录时沿用 Spec 018 无前置记录路径），在 `realtimeEdit` 验证单一编辑区间并按实际插入段判定（区间不可靠或纯删除回落 `syncRealtime`）；
    - `flushComposition` 同样提取单一替换区间（保留后缀在 `\x1b[201~` 外），维持 `boolean` 成功返回值，并在先行 flush 后对晚到的同次最终 `input` 保持单次提交去重，同时保留 Spec 018 混合预编辑与原生粘贴丢弃规则。
- **完成标准**：`npm --prefix web test` 与 `pnpm --dir web build` 全部通过（覆盖 31/32 码点中文/Emoji、已有 40 字后缀前插 1 字负例、中段替换、纯删除、哨兵偏移、逐字累加负例与 `bracketed=false` 回落）。

---

### 单元 2：内嵌构建、隔离环境 Playwright 专项、`360/375` 容器量测实拍与 `S1–S10` 回归

- **目标**：构建发布形态内嵌前端二进制，在独立临时 `LIMPET_HOME` 完成 Spec 024 §5 全部端到端交互、竞态/异常路径、双主题移动容器级量测实拍与既有 `S1–S10` 全量回归，并在结束后严格清理本轮测试 worker 与临时产物。
- **涉及模块**：无产品代码变更（验证后清理全部临时产物）。
- **验收要点**：
  1. **构建与隔离预检**：复用 `deploy/install.sh` 的 `PKG_CONFIG_PATH` 执行 `go build -tags limpet_embed -o "$PWD/.runtime/limpet-server-024" ./server`；使用独立绝对路径临时 `LIMPET_HOME`（作为开发目录 `~/.limpet-dev` 的隔离特例）、`127.0.0.1` loopback 与两个空闲端口 `PORT` / `PORT+2`。
  2. **Playwright 专项验证与截图核对**：
     - 一键「粘贴」：收起输入条直发多行中文/换行（断言完整 `\x1b[200~...\x1b[201~`，换行归一为 `\r` 且熄灭粘性 `Ctrl`）；展开输入条在指定光标处插入归一化 `\n` 草稿、验证 UTF-16 光标与焦点（含 `reconnecting` 中可用及本地进入终态后禁用/丢弃）；双模式未结束 IME 组词保留预编辑不读取；空剪贴板「剪贴板为空」、权限拒绝与删除 `readText`「无法读取剪贴板」且 PTY 0 字节，并验证轻提示消失后未到期 `clipboardOffer` 恢复显示；在途连点不双发、失效立即释放忙态且旧请求滞后结束既不串台也不误解锁新请求；
     - 实时框突增兜底：`?2004h` 开启下分别验证可取消 `beforeinput(insertText)`、`insertReplacementText` 与不可取消 `beforeinput + input`（含中段替换与哨兵）、`compositionend`（含 `synced` 非空、中段替换、纯删除、40 字后缀前插 1 字负例与晚到 `input` 去重），断言命中时单份 `\x1b[200~...\x1b[201~` 且后缀在包裹外；普通打 `/`、`/copy`、逐字 40 字符与 15 字拼音上屏均不包裹；
     - 快捷栏顺序与 `⇧↵`：断言左侧 9 键顺序、右侧 2 键顺序及上排无 `Enter`；验证 `⇧↵` 空尾直发 `\x1b[13;2u`、有尾差+粘性 `Ctrl` 先纯文本同步再发 `\x1b[13;2u`、未结束组词保留预编辑不发、移动端不 `blur()` 实时框、草稿框物理 `Shift+Enter` 只插本地换行；
     - 深/浅双主题 × `360×800` 与 `375×812` 移动视口实拍截图（默认态、多行输入条展开态、轻提示态），在 `scrollLeft === 0` 时 DOM 量化断言：`⇧↵`、`Tab`、`Ctrl+C`、`Ctrl` 完整落在**左侧滚动容器可视边界内**（`btn.left >= scrollRect.left && btn.right <= scrollRect.right`），右侧 `粘贴`、`输入条` 完整落在视口内无重叠，快捷栏单行无折行且整页 `scrollWidth <= clientWidth`。
  3. **既有回归**：原样执行 `tests/limet-reconnect-browser-test.mjs`（不修改脚本），传入独立临时 `LIMPET_HOME`、绝对 `SERVER_BIN` 与空闲 `PORT`（预留 `PORT+2`），验证 `S1–S10`（含 `S9`）全绿。
  4. **严格清理顺序**：024 专项先按本轮会话 ID 经 **`POST /api/term/:id/close`** 关闭全部测试会话并等待本轮 worker socket 全部消失（超时残留立即判失败并报告残留 ID/PID）→ 普通 `kill`（SIGTERM）停本轮测试 server → 清理临时脚本、临时 `LIMPET_HOME`、截图与 `.runtime/limpet-server-024`（保留原有交接文档），核对 0 残留测试 worker、正式 `~/.limpet` 与 `~/.limpet-dev` 未触碰，按 `AGENTS.md` 提交（不 push、不部署）。

---

## 跨单元关键不变量

1. **实时输入零回归**：保持 `<input type="search">` 结构与哨兵/IME 逻辑，逐字累加（即便超 32 字）、40 字后缀前插 1 字与短词拼音上屏绝不误包裹 `\x1b[200~`。
2. **粘贴独占忙态、IME 安全与防双发**：单请求独占 `activePasteId` 失效即释放、`finally` 仅解自身锁；未结束组词不读取不破坏预编辑；`beforeinput` 仅对明确范围的 `insertText` 提前消费，杜绝双发与错误追加。
3. **`S9` 与窄屏可视契约零回归**：精确保留 `Ctrl`、`Ctrl+C`、`输入条` 名称与语义，`360px` 下 `scrollLeft = 0` 时前四键完整落在左侧滚动容器内且整页零横向溢出。
